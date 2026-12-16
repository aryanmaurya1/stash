// Package server wires Stash's HTTP routes, security headers, HTML templates, and request handlers.
package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"

	"stash/internal/auth"
	"stash/internal/crypto"
	"stash/internal/media"
	"stash/internal/qr"
	"stash/internal/store"
)

const (
	defaultPageSize = 50
	defaultCSP      = "default-src 'self'; img-src 'self' blob:; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"
	pdfPreviewCSP   = "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'self'; object-src 'self'"
)

// App holds the wired dependencies for serving the Stash web application.
type App struct {
	store *store.Store
	auth  *auth.Auth
	webFS fs.FS
	tpl   *template.Template
	max   int64
}

// New constructs an App from an initialized Store, Auth manager, and embedded web filesystem.
func New(st *store.Store, au *auth.Auth, webFS fs.FS, maxUpload int64) (*App, error) {
	tpl, err := template.New("").Funcs(template.FuncMap{
		"md":        renderMarkdown,
		"size":      humanSize,
		"ago":       ago,
		"ttlLeft":   ttlLeft,
		"ttlUrgent": ttlUrgent,
		"joinTags":  func(tags []string) string { return strings.Join(tags, ", ") },
		"hasSuffix": func(s, suf string) bool { return strings.HasSuffix(strings.ToLower(s), strings.ToLower(suf)) },
		"mediaKind": media.Kind,
		"hasImages": func(files []store.ItemFile) bool {
			for _, f := range files {
				if media.Kind(f.Filename) == "image" {
					return true
				}
			}
			return false
		},
		"qrFits": func(s string) bool { return len(s) <= qr.MaxBytes },
		"stamp":  func(t time.Time) string { return t.Format("2006-01-02 15:04:05") },
	}).ParseFS(webFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &App{
		store: st,
		auth:  au,
		webFS: webFS,
		tpl:   tpl,
		max:   maxUpload,
	}, nil
}

// Open initializes the Store (running any legacy encryption migrations), Auth, and App in one step.
func Open(dataDir, user, pwHash, secret string, maxUpload int64, trustedProxy string, webFS fs.FS) (*App, error) {
	encKey, macKey := crypto.DeriveKeys(secret)
	st, err := store.New(dataDir, encKey)
	if err != nil {
		return nil, err
	}
	nText, nFiles, err := st.MigrateLegacy(crypto.DeriveLegacyEncKey(secret))
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("legacy migration: %w", err)
	}
	if nText > 0 || nFiles > 0 {
		log.Printf("migrated %d text items and %d file blobs to new encryption format (old blobs removed)", nText, nFiles)
	}
	au := auth.New(user, pwHash, macKey, st, trustedProxy)
	app, err := New(st, au, webFS, maxUpload)
	if err != nil {
		st.Close()
		return nil, err
	}
	return app, nil
}

// Store returns the underlying Store instance.
func (a *App) Store() *store.Store { return a.store }

// Close releases underlying resources held by the application's store.
func (a *App) Close() error { return a.store.Close() }

// Routes builds the root http.Handler with all application routes and security headers.
func (a *App) Routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(a.webFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(sub)))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, sub, "icon.svg")
	})

	// Authentication
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.loginPost)
	mux.HandleFunc("POST /logout", a.auth.Require(a.auth.Logout))

	// Public capability share routes
	mux.HandleFunc("GET /s/{token}", a.shareLanding)
	mux.HandleFunc("POST /s/{token}", a.shareConsume)

	// PWA Web Share Target
	mux.HandleFunc("POST /share-target", a.auth.RequireShareTarget(a.pwaShareTarget))

	// Authenticated workspace & item routes
	mux.HandleFunc("GET /{$}", a.auth.Require(a.feed))
	mux.HandleFunc("POST /markdown", a.auth.Require(a.previewMarkdown))
	mux.HandleFunc("POST /items", a.auth.Require(a.create))
	mux.HandleFunc("GET /items/{id}/body", a.auth.Require(a.itemBody))
	mux.HandleFunc("GET /items/{id}/download", a.auth.Require(a.download))
	mux.HandleFunc("GET /items/{id}/preview", a.auth.Require(a.preview))
	mux.HandleFunc("GET /items/{id}/thumb", a.auth.Require(a.thumb))
	mux.HandleFunc("GET /items/{id}/zip", a.auth.Require(a.zipList))
	mux.HandleFunc("GET /items/{id}/zip/entry", a.auth.Require(a.zipDownloadEntry))
	mux.HandleFunc("GET /items/{id}/files/{fid}/download", a.auth.Require(a.bundleFileDownload))
	mux.HandleFunc("GET /items/{id}/files/{fid}/preview", a.auth.Require(a.bundleFilePreview))
	mux.HandleFunc("GET /items/{id}/files/{fid}/thumb", a.auth.Require(a.bundleFileThumb))
	mux.HandleFunc("GET /items/{id}/files/{fid}/zip", a.auth.Require(a.bundleFileZipList))
	mux.HandleFunc("GET /items/{id}/files/{fid}/zip/entry", a.auth.Require(a.bundleFileZipEntry))
	mux.HandleFunc("GET /items/{id}/qr", a.auth.Require(a.itemQR))
	mux.HandleFunc("POST /items/{id}/share", a.auth.Require(a.createShare))
	mux.HandleFunc("POST /items/{id}/toggle-task", a.auth.Require(a.toggleTask))
	mux.HandleFunc("POST /items/{id}/edit", a.auth.Require(a.edit))
	mux.HandleFunc("POST /items/{id}/pin", a.auth.Require(a.pin))
	mux.HandleFunc("POST /items/{id}/delete", a.auth.Require(a.delete))

	// Vault status, sessions, shares, and encrypted backup
	mux.HandleFunc("GET /vault/status", a.auth.Require(a.vaultStatus))
	mux.HandleFunc("POST /vault/sessions/revoke-others", a.auth.Require(a.revokeOtherSessions))
	mux.HandleFunc("POST /vault/sessions/revoke", a.auth.Require(a.revokeSession))
	mux.HandleFunc("POST /vault/shares/{id}/revoke", a.auth.Require(a.revokeShare))
	mux.HandleFunc("GET /vault/backup", a.auth.Require(a.downloadBackup))

	return secureHeaders(mux)
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", defaultCSP)
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) baseURL(r *http.Request) string {
	scheme := "http"
	if a.auth.IsSecure(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

var markdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(html.WithHardWraps()), // raw HTML is escaped, unsafe URLs are filtered
)

// renderMarkdown converts GFM note text to HTML. Raw HTML in the input is escaped by goldmark.
func renderMarkdown(s string) template.HTML {
	var b bytes.Buffer
	if err := markdown.Convert([]byte(s), &b); err != nil {
		return template.HTML(template.HTMLEscapeString(s))
	}
	return template.HTML(b.String())
}

func humanSize(n int64) string {
	const u = 1024
	if n < u {
		return fmt.Sprintf("%d B", n)
	}
	f, units := float64(n), []string{"KB", "MB", "GB", "TB"}
	i := -1
	for f >= u && i < len(units)-1 {
		f /= u
		i++
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hr ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d d ago", int(d.Hours()/24))
	}
	return t.Format("2 Jan 2006")
}

func ttlLeft(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Until(t)
	switch {
	case d <= 0:
		return "expired"
	case d < time.Minute:
		return fmt.Sprintf("%ds left", max(1, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm left", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh left", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd left", int(d.Hours()/24))
	}
}

func ttlUrgent(t time.Time) bool {
	return !t.IsZero() && time.Until(t) <= time.Hour
}

func parseTTLDuration(spec string) (time.Duration, bool) {
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "", "never", "0", "none", "clear":
		return 0, false
	case "15m":
		return 15 * time.Minute, true
	case "1h":
		return time.Hour, true
	case "24h", "1d":
		return 24 * time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, true
	case "30d":
		return 30 * 24 * time.Hour, true
	default:
		if d, err := time.ParseDuration(spec); err == nil && d > 0 && d <= 365*24*time.Hour {
			return d, true
		}
		return 0, false
	}
}

func parseBoolForm(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

func parseItemOpts(r *http.Request) store.ItemOpts {
	var opts store.ItemOpts
	ttlRaw := strings.TrimSpace(r.FormValue("ttl"))
	if strings.EqualFold(ttlRaw, "burn") {
		opts.BurnAfterRead = true
	} else if d, ok := parseTTLDuration(ttlRaw); ok {
		opts.ExpiresAt = time.Now().Add(d)
	}
	if parseBoolForm(r.FormValue("burn")) {
		opts.BurnAfterRead = true
	}
	opts.Tags = store.ParseTags(r.FormValue("tags"))
	return opts
}
