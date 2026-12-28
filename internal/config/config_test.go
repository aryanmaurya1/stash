package config

import (
	"testing"

	"stash/internal/crypto"
)

func TestPasswordHashStableAcrossRestarts(t *testing.T) {
	load := func(secret, pw string) string {
		t.Helper()
		t.Setenv("STASH_SECRET", secret)
		t.Setenv("STASH_PASSWORD", pw)
		t.Setenv("STASH_PASSWORD_HASH", "")
		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		if !crypto.VerifyPassword(pw, cfg.PasswordHash) || crypto.VerifyPassword(pw+"x", cfg.PasswordHash) {
			t.Fatal("configured password does not verify correctly")
		}
		return cfg.PasswordHash
	}
	base := load("secret-one-0123456789", "pw-one")
	if load("secret-one-0123456789", "pw-one") != base {
		t.Fatal("hash changed without a config change; every restart would sign users out")
	}
	if load("secret-one-0123456789", "pw-two") == base {
		t.Fatal("hash did not change with the password")
	}
	if load("secret-two-0123456789", "pw-one") == base {
		t.Fatal("hash is not salted per install")
	}
}

func TestLoadRotation(t *testing.T) {
	const old, strong = "old-secret-0123456789", "new-secret-0123456789-0123456789ab"
	for name, tc := range map[string]struct {
		secret, next string
		ok           bool
	}{
		"valid":              {old, strong, true},
		"no current secret":  {"", strong, false},
		"no new secret":      {old, "", false},
		"new secret short":   {old, "only-20-characters-x", false},
		"placeholder":        {old, "<output-of-openssl-rand-hex-32-xxxx>", false},
		"unchanged":          {strong, strong, false},
		"both too short yet": {"short", "short", false},
	} {
		t.Setenv("STASH_SECRET", tc.secret)
		t.Setenv("STASH_NEW_SECRET", tc.next)
		if _, err := LoadRotationFromEnv(); (err == nil) != tc.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, tc.ok)
		}
	}
}
