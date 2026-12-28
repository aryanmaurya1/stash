package auth

import (
	"bytes"
	"fmt"
	"log"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLimiterKeyGroupsIPv6BySubnet(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7",
		"::ffff:203.0.113.7": "203.0.113.7",
		"2001:db8:1:2::1":    "2001:db8:1:2::/64",
		"2001:db8:1:2:a::ff": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":    "2001:db8:1:3::/64",
		"fe80::1%eth0":       "fe80::/64",
		"not-an-ip":          "not-an-ip",
	} {
		if got := limiterKey(in); got != want {
			t.Errorf("limiterKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLimiterReserveRefundAndExpiry(t *testing.T) {
	l := newLimiter(2, 40*time.Millisecond)
	first, ok := l.reserve("a")
	if !ok {
		t.Fatal("first attempt refused")
	}
	if _, ok := l.reserve("a"); !ok {
		t.Fatal("second attempt refused")
	}
	if _, ok := l.reserve("a"); ok {
		t.Fatal("third attempt allowed over a limit of 2")
	}
	if _, ok := l.reserve("b"); !ok {
		t.Fatal("unrelated client refused")
	}
	l.refund("a", first)
	if _, ok := l.reserve("a"); !ok {
		t.Fatal("refunded slot not reusable")
	}
	time.Sleep(60 * time.Millisecond)
	if _, ok := l.reserve("a"); !ok {
		t.Fatal("attempts did not expire with the window")
	}
}

func TestLimiterTracksBoundedClients(t *testing.T) {
	l := newLimiter(1, time.Hour)
	for i := range maxTrackedIPs + 50 {
		l.reserve(fmt.Sprint(i))
	}
	if len(l.hits) > maxTrackedIPs {
		t.Fatalf("tracking %d clients, cap is %d", len(l.hits), maxTrackedIPs)
	}
}

func TestUntrustedProxyWarning(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	call := func(a *Auth, remote string, forwarded bool) {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if forwarded {
			r.Header.Set("X-Forwarded-For", "203.0.113.9")
		}
		a.clientIP(r)
	}
	a := New("u", "h", nil, nil, "127.0.0.1")
	call(a, "172.17.0.1:1", false)  // no forwarding headers
	call(a, "127.0.0.1:1", true)    // trusted
	call(a, "198.51.100.7:1", true) // public client sending fake headers
	call(New("u", "h", nil, nil, "none"), "172.17.0.1:1", true)
	if buf.Len() != 0 {
		t.Fatalf("unexpected warning: %s", buf.String())
	}
	call(a, "172.17.0.1:1", true)
	call(a, "172.17.0.1:1", true)
	if n := strings.Count(buf.String(), "untrusted proxy 172.17.0.1"); n != 1 {
		t.Fatalf("want exactly one warning naming the proxy, got %d: %s", n, buf.String())
	}
}
