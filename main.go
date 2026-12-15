package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
)

//go:embed web
var assets embed.FS

type App struct {
	store *Store
	auth  *Auth
	tpl   *template.Template
	max   int64
}

const defaultPageSize = 50

var markdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(html.WithHardWraps()), // raw HTML is escaped, unsafe URLs are filtered
)

// renderMarkdown converts note text to HTML. Raw HTML in the input is not
// passed through (goldmark default), so the output is safe to embed.
func renderMarkdown(s string) template.HTML {
	var b bytes.Buffer
	if err := markdown.Convert([]byte(s), &b); err != nil {
		return template.HTML(template.HTMLEscapeString(s))
	}
	return template.HTML(b.String())
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func isPlaceholder(v string) bool {
	s := strings.TrimSpace(v)
	return len(s) >= 2 && strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")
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

func parseItemOpts(r *http.Request) ItemOpts {
	var opts ItemOpts
	ttlRaw := strings.TrimSpace(r.FormValue("ttl"))
	if strings.EqualFold(ttlRaw, "burn") {
		opts.BurnAfterRead = true
	} else if d, ok := parseTTLDuration(ttlRaw); ok {
		opts.ExpiresAt = time.Now().Add(d)
	}
	if parseBoolForm(r.FormValue("burn")) {
		opts.BurnAfterRead = true
	}
	opts.Tags = parseTags(r.FormValue("tags"))
	return opts
}

func newApp(dataDir, user, pwHash, secret string, maxUpload int64, trustedProxy string) (*App, error) {
	enc, mac := deriveKeys(secret)
	st, err := NewStore(dataDir, enc)
	if err != nil {
		return nil, err
	}
	if nText, nFiles, err := st.MigrateLegacy(deriveLegacyEncKey(secret)); err != nil {
		st.Close()
		return nil, fmt.Errorf("legacy migration: %w", err)
	} else if nText > 0 || nFiles > 0 {
		log.Printf("migrated %d text items and %d file blobs to new encryption format (old blobs removed)", nText, nFiles)
	}
	tpl, err := template.New("").Funcs(template.FuncMap{
		"md": renderMarkdown, "size": humanSize, "ago": ago,
		"ttlLeft": ttlLeft, "ttlUrgent": ttlUrgent,
		"joinTags":  func(tags []string) string { return strings.Join(tags, ", ") },
		"hasSuffix": func(s, suf string) bool { return strings.HasSuffix(strings.ToLower(s), strings.ToLower(suf)) },
		"mediaKind": mediaKind,
		"qrFits":    func(s string) bool { return len(s) <= MaxQRBytes },
		"stamp":     func(t time.Time) string { return t.Format("2006-01-02 15:04:05") },
	}).ParseFS(assets, "web/templates/*.html")
	if err != nil {
		st.Close()
		return nil, err
	}
	return &App{store: st, auth: NewAuth(user, pwHash, mac, st, trustedProxy), tpl: tpl, max: maxUpload}, nil
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(assets, "web/static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(sub)))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, sub, "icon.svg")
	})
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.loginPost)
	mux.HandleFunc("POST /logout", a.auth.Require(a.auth.Logout))

	// Public capability share routes
	mux.HandleFunc("GET /s/{token}", a.shareLanding)
	mux.HandleFunc("POST /s/{token}", a.shareConsume)

	// PWA Web Share Target
	mux.HandleFunc("POST /share-target", a.auth.RequireShareTarget(a.pwaShareTarget))

	// Authenticated workspace & API
	mux.HandleFunc("GET /{$}", a.auth.Require(a.feed))
	mux.HandleFunc("POST /markdown", a.auth.Require(a.previewMarkdown))
	mux.HandleFunc("POST /items", a.auth.Require(a.create))
	mux.HandleFunc("GET /items/{id}/body", a.auth.Require(a.itemBody))
	mux.HandleFunc("GET /items/{id}/download", a.auth.Require(a.download))
	mux.HandleFunc("GET /items/{id}/preview", a.auth.Require(a.preview))
	mux.HandleFunc("GET /items/{id}/thumb", a.auth.Require(a.thumb))
	mux.HandleFunc("GET /items/{id}/zip", a.auth.Require(a.zipList))
	mux.HandleFunc("GET /items/{id}/zip/entry", a.auth.Require(a.zipDownloadEntry))
	mux.HandleFunc("GET /items/{id}/qr", a.auth.Require(a.itemQR))
	mux.HandleFunc("POST /items/{id}/share", a.auth.Require(a.createShare))
	mux.HandleFunc("POST /items/{id}/toggle-task", a.auth.Require(a.toggleTask))
	mux.HandleFunc("POST /items/{id}/edit", a.auth.Require(a.edit))
	mux.HandleFunc("POST /items/{id}/pin", a.auth.Require(a.pin))
	mux.HandleFunc("POST /items/{id}/delete", a.auth.Require(a.delete))

	// Vault status, CLI API tokens, sessions, shares, and encrypted backup
	mux.HandleFunc("GET /vault/status", a.auth.RequireSession(a.vaultStatus))
	mux.HandleFunc("POST /vault/tokens", a.auth.RequireSession(a.createAPIToken))
	mux.HandleFunc("POST /vault/tokens/{id}/revoke", a.auth.RequireSession(a.revokeAPIToken))
	mux.HandleFunc("POST /vault/sessions/revoke-others", a.auth.RequireSession(a.revokeOtherSessions))
	mux.HandleFunc("POST /vault/sessions/revoke", a.auth.RequireSession(a.revokeSession))
	mux.HandleFunc("POST /vault/shares/{id}/revoke", a.auth.RequireSession(a.revokeShare))
	mux.HandleFunc("GET /vault/backup", a.auth.Require(a.downloadBackup))

	return secureHeaders(mux)
}

const defaultCSP = "default-src 'self'; img-src 'self' blob:; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"
const pdfPreviewCSP = "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'self'; object-src 'self'"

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
	if a.auth.isSecure(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (a *App) loginPage(w http.ResponseWriter, r *http.Request) {
	if a.auth.loggedIn(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.tpl.ExecuteTemplate(w, "login.html", map[string]any{})
}

func (a *App) loginPost(w http.ResponseWriter, r *http.Request) {
	a.auth.Login(w, r, func(msg string) {
		a.tpl.ExecuteTemplate(w, "login.html", map[string]any{"Error": msg})
	})
}

func normalizeSort(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "oldest", "updated", "largest", "title":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return "newest"
	}
}

func (a *App) feed(w http.ResponseWriter, r *http.Request) {
	qQuery := r.URL.Query()
	typ := qQuery.Get("type")
	q := qQuery.Get("q")
	tag := strings.ToLower(strings.TrimLeft(strings.TrimSpace(qQuery.Get("tag")), "#"))
	sortBy := normalizeSort(qQuery.Get("sort"))
	partial := qQuery.Get("partial")

	if partial == "tabs" {
		tc := a.store.FilteredTypeCounts(q, tag)
		data := map[string]any{
			"Type": typ, "All": tc.All, "Snippets": tc.Snippets, "Notes": tc.Notes,
			"Images": tc.Images, "Documents": tc.Documents, "Media": tc.Media, "Archives": tc.Archives,
			"Files": tc.Files, "Secrets": tc.Secrets,
		}
		if err := a.tpl.ExecuteTemplate(w, "tabs", data); err != nil {
			log.Println("render tabs:", err)
		}
		return
	}

	if partial == "tags" {
		tags, _ := a.store.AllTags()
		data := map[string]any{"Tags": tags, "ActiveTag": tag}
		if err := a.tpl.ExecuteTemplate(w, "tags", data); err != nil {
			log.Println("render tags:", err)
		}
		return
	}

	page := 1
	if p, err := strconv.Atoi(qQuery.Get("page")); err == nil && p > 1 {
		page = p
	}
	offset := (page - 1) * defaultPageSize

	items, hasMore, err := a.store.ListQuery(ListFilter{
		Type: typ, Q: q, Tag: tag, Sort: sortBy, Limit: defaultPageSize, Offset: offset,
	})
	if err != nil {
		log.Println("list:", err)
		http.Error(w, "internal error", 500)
		return
	}
	tc := a.store.FilteredTypeCounts(q, tag)
	tags, _ := a.store.AllTags()

	// Optional PWA GET share prefill
	sharedTitle := truncateRunes(strings.TrimSpace(qQuery.Get("shared_title")), 200)
	var sharedParts []string
	if st := strings.TrimSpace(qQuery.Get("shared_text")); st != "" {
		sharedParts = append(sharedParts, st)
	}
	if su := strings.TrimSpace(qQuery.Get("shared_url")); su != "" {
		sharedParts = append(sharedParts, su)
	}
	sharedBody := strings.Join(sharedParts, "\n")

	data := map[string]any{
		"Items": items, "Type": typ, "Q": q, "ActiveTag": tag, "Tags": tags, "Sort": sortBy,
		"User": a.auth.user, "MaxBytes": a.max, "MaxMB": max(1, a.max>>20),
		"HasAPIToken": a.auth.HasAPIToken(),
		"All":         tc.All, "Snippets": tc.Snippets, "Notes": tc.Notes,
		"Images": tc.Images, "Documents": tc.Documents, "Media": tc.Media, "Archives": tc.Archives,
		"Files": tc.Files, "Secrets": tc.Secrets,
		"Page": page, "PrevPage": page - 1, "NextPage": page + 1, "HasMore": hasMore,
		"SharedTitle": sharedTitle, "SharedBody": sharedBody,
	}
	name := "index.html"
	if partial == "1" {
		name = "feed"
	}
	if err := a.tpl.ExecuteTemplate(w, name, data); err != nil {
		log.Println("render:", err)
	}
}

func (a *App) previewMarkdown(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, string(renderMarkdown(r.FormValue("body"))))
}

func (a *App) pwaShareTarget(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, a.max+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		http.Error(w, "shared payload too large or malformed", http.StatusRequestEntityTooLarge)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	title := truncateRunes(strings.TrimSpace(r.FormValue("title")), 200)
	text := strings.TrimSpace(r.FormValue("text"))
	sharedURL := strings.TrimSpace(r.FormValue("url"))
	opts := ItemOpts{Tags: []string{"shared"}}

	var savedFiles int
	if r.MultipartForm != nil {
		for _, fh := range r.MultipartForm.File["files"] {
			if fh.Size > a.max {
				continue
			}
			f, err := fh.Open()
			if err != nil {
				continue
			}
			_, err = a.store.AddFileOpts(title, fh.Filename, f, opts)
			f.Close()
			if err == nil {
				savedFiles++
			}
		}
	}

	var parts []string
	if text != "" {
		parts = append(parts, text)
	}
	if sharedURL != "" && !strings.Contains(text, sharedURL) {
		parts = append(parts, sharedURL)
	}
	combined := strings.TrimSpace(strings.Join(parts, "\n"))
	if combined != "" {
		_, _ = a.store.AddTextOpts(TypeSnippet, title, combined, opts)
	} else if savedFiles == 0 && title != "" {
		_, _ = a.store.AddTextOpts(TypeSnippet, "", title, opts)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) create(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, a.max+1<<20)
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			http.Error(w, "request too large or malformed", http.StatusRequestEntityTooLarge)
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
	} else {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "request too large or malformed", http.StatusRequestEntityTooLarge)
			return
		}
	}

	typ := r.FormValue("type")
	title := truncateRunes(strings.TrimSpace(r.FormValue("title")), 200)
	opts := parseItemOpts(r)
	var id int64
	var err error
	switch typ {
	case TypeSnippet, TypeNote, TypeSecret:
		body := r.FormValue("body")
		if strings.TrimSpace(body) == "" {
			http.Error(w, "text is empty", http.StatusBadRequest)
			return
		}
		id, err = a.store.AddTextOpts(typ, title, body, opts)
	case TypeFile:
		f, hdr, ferr := r.FormFile("file")
		if ferr != nil {
			http.Error(w, "no file selected", http.StatusBadRequest)
			return
		}
		defer f.Close()
		if hdr.Size > a.max {
			http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
			return
		}
		id, err = a.store.AddFileOpts(title, hdr.Filename, f, opts)
	case "folder":
		id, err = a.createFolder(w, r, title, opts)
		if err == errHandled {
			return
		}
	default:
		http.Error(w, "bad type", http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Println("create:", err)
		http.Error(w, "internal error", 500)
		return
	}
	hasBearer, _ := a.auth.checkBearer(r)
	if hasBearer || strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
		return
	}
	if r.Header.Get("X-Requested-With") != "" {
		w.WriteHeader(http.StatusCreated)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

var errHandled = errors.New("handled")

const maxFolderFiles = 10000

// createFolder zips uploaded folder contents (files + relative paths) into one
// stored file item named "<folder>.zip" using a private temporary file to avoid OOM.
func (a *App) createFolder(w http.ResponseWriter, r *http.Request, title string, opts ItemOpts) (int64, error) {
	if r.MultipartForm == nil {
		http.Error(w, "bad request", 400)
		return 0, errHandled
	}
	files, paths := r.MultipartForm.File["files"], r.MultipartForm.Value["paths"]
	if len(files) == 0 || len(files) != len(paths) || len(files) > maxFolderFiles {
		http.Error(w, "invalid folder upload", 400)
		return 0, errHandled
	}
	tmp, err := os.CreateTemp("", "stash-zip-*.zip")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(tmpName)
	}()

	var total int64
	zw := zip.NewWriter(tmp)
	seen := map[string]bool{}
	for i, fh := range files {
		total += fh.Size
		if total > a.max {
			zw.Close()
			http.Error(w, "folder too large", http.StatusRequestEntityTooLarge)
			return 0, errHandled
		}
		name := sanitizeZipPath(paths[i])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		src, err := fh.Open()
		if err != nil {
			zw.Close()
			return 0, err
		}
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
		if err == nil {
			_, err = io.Copy(dst, src)
		}
		src.Close()
		if err != nil {
			zw.Close()
			return 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	root := sanitizeFilename(r.FormValue("name"))
	if root == "file" {
		root = "folder"
	}
	return a.store.AddFileOpts(title, root+".zip", tmp, opts)
}

func (a *App) item(w http.ResponseWriter, r *http.Request) *Item {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		var it *Item
		if it, err = a.store.Get(id); err == nil {
			return it
		}
	}
	http.NotFound(w, r)
	return nil
}

// itemBody returns the decrypted plaintext body for non-file items (including secrets) on demand.
func (a *App) itemBody(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type == TypeFile {
		http.NotFound(w, r)
		return
	}
	if it.BurnAfterRead {
		if r.URL.Query().Get("burn") != "1" && r.Header.Get("X-Stash-Burn") != "1" {
			http.Error(w, "burn confirmation required (?burn=1)", http.StatusConflict)
			return
		}
		_ = a.store.Delete(it.ID)
		w.Header().Set("X-Stash-Burned", "1")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, it.Body)
}

func (a *App) download(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != TypeFile {
		http.NotFound(w, r)
		return
	}
	rc, size, err := a.store.OpenFile(it)
	if err != nil {
		log.Println("open file:", err)
		http.Error(w, "file unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": it.Filename}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if it.BurnAfterRead {
		w.Header().Set("X-Stash-Burned", "1")
	}
	_, _ = io.Copy(w, rc)
	_ = rc.Close()
	if it.BurnAfterRead {
		_ = a.store.Delete(it.ID)
	}
}

// previewMIME maps every previewable file extension (and known config/dotfile names)
// to its UI kind and an explicit, hardcoded safe MIME type so http.ServeContent never sniffs HTML.
func previewMIME(filename string) (kind, contentType string) {
	base := strings.ToLower(filepath.Base(filename))
	switch base {
	case "dockerfile", "makefile", "caddyfile", "procfile", "vagrantfile", "gemfile", "rakefile",
		"kubeconfig", "config", "hosts", "license", "readme", "changelog",
		"env", "gitignore", "gitattributes", "dockerignore", "editorconfig", "bashrc", "zshrc", "profile":
		return "text", "text/plain; charset=utf-8"
	}
	if strings.HasPrefix(base, "dockerfile.") || strings.HasPrefix(base, ".env.") || strings.HasPrefix(base, "env.") {
		return "text", "text/plain; charset=utf-8"
	}

	switch strings.ToLower(filepath.Ext(filename)) {
	case ".png":
		return "image", "image/png"
	case ".jpg", ".jpeg":
		return "image", "image/jpeg"
	case ".gif":
		return "image", "image/gif"
	case ".webp":
		return "image", "image/webp"
	case ".avif":
		return "image", "image/avif"
	case ".bmp":
		return "image", "image/bmp"
	case ".ico":
		return "image", "image/x-icon"
	case ".mp4", ".m4v":
		return "video", "video/mp4"
	case ".webm":
		return "video", "video/webm"
	case ".mov":
		return "video", "video/quicktime"
	case ".ogv":
		return "video", "video/ogg"
	case ".mp3":
		return "audio", "audio/mpeg"
	case ".wav":
		return "audio", "audio/wav"
	case ".ogg", ".opus":
		return "audio", "audio/ogg"
	case ".m4a":
		return "audio", "audio/mp4"
	case ".flac":
		return "audio", "audio/flac"
	case ".aac":
		return "audio", "audio/aac"
	case ".pdf":
		return "pdf", "application/pdf"
	case ".txt", ".md", ".markdown", ".rst", ".json", ".jsonl", ".ndjson", ".log", ".csv", ".tsv",
		".yaml", ".yml", ".toml", ".ini", ".cfg", ".conf", ".properties", ".service", ".timer",
		".sh", ".bash", ".zsh", ".fish", ".ps1", ".bat", ".cmd",
		".xml", ".env", ".sql", ".graphql", ".proto",
		".go", ".mod", ".sum", ".py", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx",
		".rs", ".c", ".h", ".cpp", ".hpp", ".cc", ".java", ".kt", ".swift", ".cs", ".rb", ".php", ".lua", ".r", ".zig",
		".css", ".scss", ".less", ".vue", ".svelte",
		".tf", ".tfvars", ".hcl", ".nix", ".dockerfile", ".makefile", ".cmake",
		".pem", ".pub", ".crt", ".cer", ".csr", ".key", ".asc",
		".gitignore", ".gitattributes", ".dockerignore", ".editorconfig",
		".diff", ".patch":
		return "text", "text/plain; charset=utf-8"
	default:
		return "", ""
	}
}

func mediaKind(filename string) string {
	kind, _ := previewMIME(filename)
	return kind
}

func (a *App) preview(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	kind, ct := previewMIME(it.Filename)
	if it.Type != TypeFile || it.BurnAfterRead || kind == "" || ct == "" {
		http.NotFound(w, r)
		return
	}
	rc, _, err := a.store.OpenFile(it)
	if err != nil {
		log.Println("open file:", err)
		http.Error(w, "file unavailable", 500)
		return
	}
	defer rc.Close()
	if kind == "pdf" {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", pdfPreviewCSP)
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": it.Filename}))
	http.ServeContent(w, r, it.Filename, it.CreatedAt, rc)
}

func (a *App) thumb(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	kind, ct := previewMIME(it.Filename)
	if it.Type != TypeFile || it.BurnAfterRead || kind != "image" || ct == "" {
		http.NotFound(w, r)
		return
	}
	data, ok, err := a.store.GetOrCreateThumb(it)
	if err != nil {
		log.Println("thumb:", err)
		http.Error(w, "thumbnail unavailable", 500)
		return
	}
	if !ok {
		a.preview(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": "thumb.jpg"}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (a *App) zipList(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != TypeFile || it.BurnAfterRead || !strings.HasSuffix(strings.ToLower(it.Filename), ".zip") {
		http.NotFound(w, r)
		return
	}
	entries, truncated, err := a.store.ListZipEntries(it, 500)
	if err != nil {
		http.Error(w, "invalid or unreadable zip archive", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "truncated": truncated})
}

func (a *App) zipDownloadEntry(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != TypeFile || it.BurnAfterRead || !strings.HasSuffix(strings.ToLower(it.Filename), ".zip") {
		http.NotFound(w, r)
		return
	}
	entryName := r.URL.Query().Get("name")
	if entryName == "" {
		http.Error(w, "missing entry name", http.StatusBadRequest)
		return
	}
	rc, safeName, size, err := a.store.OpenZipEntry(it, entryName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to read archive entry", http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeName}))
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	_, _ = io.Copy(w, rc)
}

func (a *App) itemQR(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type == TypeFile {
		http.Error(w, "use share link QR for files", http.StatusBadRequest)
		return
	}
	if it.BurnAfterRead {
		http.Error(w, "use share link QR for burn-after-read items", http.StatusConflict)
		return
	}
	if len(it.Body) > MaxQRBytes {
		http.Error(w, fmt.Sprintf("text exceeds direct QR capacity (%d bytes); create a share link QR instead", MaxQRBytes), http.StatusRequestEntityTooLarge)
		return
	}
	svg, err := RenderQRSVG([]byte(it.Body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(svg)
}

func (a *App) createShare(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ttl, ok := parseTTLDuration(r.FormValue("ttl"))
	if !ok {
		ttl = 24 * time.Hour
	}
	maxViews := 1
	if mv, err := strconv.Atoi(strings.TrimSpace(r.FormValue("max_views"))); err == nil && mv >= 0 && mv <= 10000 {
		maxViews = mv
	}
	tok, sh, err := a.store.CreateShare(it.ID, ttl, maxViews)
	if err != nil {
		log.Println("create share:", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	shareURL := a.baseURL(r) + "/s/" + tok
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         sh.ID,
		"token":      tok,
		"url":        shareURL,
		"qr_url":     "/s/" + tok + "?qr=1",
		"expires_at": sh.ExpiresAt.Unix(),
		"ttl_left":   ttlLeft(sh.ExpiresAt),
		"max_views":  sh.MaxViews,
	})
}

func (a *App) shareLanding(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if r.URL.Query().Get("qr") == "1" {
		if _, _, err := a.store.InspectShare(tok); err != nil {
			http.NotFound(w, r)
			return
		}
		svg, err := RenderQRSVG([]byte(a.baseURL(r) + "/s/" + tok))
		if err != nil {
			http.Error(w, "qr error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		_, _ = w.Write(svg)
		return
	}
	sh, it, err := a.store.InspectShare(tok)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		_ = a.tpl.ExecuteTemplate(w, "share.html", map[string]any{"Expired": true})
		return
	}
	remaining := 0
	if sh.MaxViews > 0 {
		remaining = max(0, sh.MaxViews-sh.Views)
	}
	_ = a.tpl.ExecuteTemplate(w, "share.html", map[string]any{
		"Token":     tok,
		"Share":     sh,
		"Item":      it,
		"Remaining": remaining,
		"Revealed":  false,
	})
}

func (a *App) shareConsume(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	sh, it, err := a.store.ConsumeShare(tok)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			_ = a.tpl.ExecuteTemplate(w, "share.html", map[string]any{"Expired": true})
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if it.Type == TypeFile {
		rc, size, err := a.store.OpenFile(it)
		if err != nil {
			http.Error(w, "file unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": it.Filename}))
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		_, _ = io.Copy(w, rc)
		_ = rc.Close()
		if it.BurnAfterRead {
			_ = a.store.Delete(it.ID)
		}
		return
	}

	if it.BurnAfterRead {
		_ = a.store.Delete(it.ID)
	}
	if r.URL.Query().Get("raw") == "1" || strings.HasPrefix(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, it.Body)
		return
	}
	remaining := 0
	if sh.MaxViews > 0 {
		remaining = max(0, sh.MaxViews-sh.Views)
	}
	_ = a.tpl.ExecuteTemplate(w, "share.html", map[string]any{
		"Token":     tok,
		"Share":     sh,
		"Item":      it,
		"Remaining": remaining,
		"Revealed":  true,
	})
}

func (a *App) toggleTask(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	idx, err := strconv.Atoi(r.FormValue("index"))
	if err != nil || idx < 0 {
		http.Error(w, "invalid task index", http.StatusBadRequest)
		return
	}
	if err := a.store.ToggleTask(it.ID, idx); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) edit(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.max+1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	title := truncateRunes(strings.TrimSpace(r.FormValue("title")), 200)
	body := r.FormValue("body")
	if it.Type != TypeFile && strings.TrimSpace(body) == "" {
		http.Error(w, "Body is required", 400)
		return
	}
	var opts EditOpts
	if _, hasTags := r.Form["tags"]; hasTags {
		opts.HasTags = true
		opts.Tags = parseTags(r.FormValue("tags"))
	}
	if ttlSpec := strings.TrimSpace(r.FormValue("ttl")); ttlSpec != "" && ttlSpec != "keep" {
		opts.UpdateExpiry = true
		if d, ok := parseTTLDuration(ttlSpec); ok {
			opts.ExpiresAt = time.Now().Add(d)
		} else {
			opts.ExpiresAt = time.Time{}
		}
	}
	if _, hasBurn := r.Form["burn"]; hasBurn {
		opts.UpdateBurn = true
		opts.BurnAfterRead = parseBoolForm(r.FormValue("burn"))
	}
	if err := a.store.UpdateOpts(it.ID, title, body, opts); err != nil {
		log.Println("update:", err)
		http.Error(w, "internal error", 500)
		return
	}
	if r.Header.Get("X-Requested-With") != "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) pin(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if err := a.store.TogglePin(it.ID); err != nil {
		log.Println("pin:", err)
		http.Error(w, "internal error", 500)
		return
	}
	if r.Header.Get("X-Requested-With") != "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) delete(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if err := a.store.Delete(it.ID); err != nil {
		log.Println("delete:", err)
		http.Error(w, "internal error", 500)
		return
	}
	if r.Header.Get("X-Requested-With") != "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---- Vault Status, Sessions, Shares & Backup ----

func (a *App) vaultStatus(w http.ResponseWriter, r *http.Request) {
	st, err := a.store.Stats()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	curHash := a.auth.CurrentSessionHash(r)
	if curHash != "" {
		a.store.UpdateSessionLabel(curHash, a.auth.SessionLabel(r))
	}
	sessions, _ := a.store.ListSessions(curHash)
	shares, _ := a.store.ListShares()
	tokens, _ := a.store.ListAPITokens()
	writeJSON(w, http.StatusOK, map[string]any{
		"stats":         st,
		"sessions":      sessions,
		"shares":        shares,
		"tokens":        tokens,
		"has_env_token": a.auth.HasAPIToken(),
		"has_api_token": a.auth.HasAPIToken() || len(tokens) > 0,
		"max_upload_mb": max(1, a.max>>20),
		"base_url":      a.baseURL(r),
	})
}

func (a *App) createAPIToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	raw := "stsh_" + base64.RawURLEncoding.EncodeToString(b)
	prefix := raw[:10] + "…"
	info, err := a.store.CreateAPIToken(r.FormValue("name"), prefix, a.auth.HashAPIToken(raw))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token": raw,
		"info":  info,
	})
}

func (a *App) revokeAPIToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := a.store.RevokeAPIToken(id); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) revokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	curHash := a.auth.CurrentSessionHash(r)
	if curHash == "" {
		http.Error(w, "session required", http.StatusBadRequest)
		return
	}
	n, err := a.store.RevokeOtherSessions(curHash)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": n})
}

func (a *App) revokeSession(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	curHash := a.auth.CurrentSessionHash(r)
	if err := a.store.RevokeSessionPrefix(r.FormValue("id"), curHash); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) revokeShare(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := a.store.RevokeShare(id); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) downloadBackup(w http.ResponseWriter, r *http.Request) {
	fname := "stash-encrypted-backup-" + time.Now().UTC().Format("20060102-150405") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fname}))
	if err := a.store.WriteEncryptedBackup(w); err != nil {
		log.Println("backup:", err)
	}
}

// ---- CLI Commands (-hash and -push) ----

func runHashCLI() {
	var pw string
	if len(os.Args) == 3 {
		fmt.Fprintln(os.Stderr, "warning: passing password as a CLI argument exposes it in shell history and process lists; pipe via stdin instead")
		pw = os.Args[2]
	} else {
		if fi, err := os.Stdin.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
			fmt.Fprint(os.Stderr, "Password: ")
		}
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			log.Fatal(err)
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	if pw == "" {
		log.Fatal("password must not be empty")
	}
	h, err := hashPassword(pw)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(h)
}

func runPushCLI(args []string) {
	fs := flag.NewFlagSet("stash -push", flag.ExitOnError)
	serverURL := fs.String("url", env("STASH_URL", "http://127.0.0.1:8080"), "Stash base URL (or STASH_URL)")
	token := fs.String("token", os.Getenv("STASH_API_TOKEN"), "Bearer API token (or STASH_API_TOKEN)")
	typ := fs.String("type", "", "Item type: snippet, note, secret, or file")
	title := fs.String("title", "", "Optional item title")
	tags := fs.String("tags", "", "Optional comma-separated tags")
	ttl := fs.String("ttl", "", "Optional TTL: 15m, 1h, 24h, 7d")
	burn := fs.Bool("burn", false, "Burn after first read/download")
	_ = fs.Parse(args)

	if strings.TrimSpace(*token) == "" {
		log.Fatal("STASH_API_TOKEN or -token is required for stash -push")
	}

	target := strings.TrimRight(*serverURL, "/") + "/items"
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)

	writeFields := func(itemType string) {
		_ = mw.WriteField("type", itemType)
		if *title != "" {
			_ = mw.WriteField("title", *title)
		}
		if *tags != "" {
			_ = mw.WriteField("tags", *tags)
		}
		if *ttl != "" {
			_ = mw.WriteField("ttl", *ttl)
		}
		if *burn {
			_ = mw.WriteField("burn", "1")
		}
	}

	fileArg := ""
	if fs.NArg() > 0 {
		fileArg = fs.Arg(0)
	}
	if fileArg != "" && fileArg != "-" && (*typ == "" || *typ == TypeFile) {
		f, err := os.Open(fileArg)
		if err != nil {
			log.Fatal(err)
		}
		defer f.Close()
		writeFields(TypeFile)
		fw, err := mw.CreateFormFile("file", filepath.Base(fileArg))
		if err != nil {
			log.Fatal(err)
		}
		if _, err := io.Copy(fw, f); err != nil {
			log.Fatal(err)
		}
	} else {
		itemType := *typ
		if itemType == "" {
			itemType = TypeSnippet
		}
		var raw []byte
		var err error
		if fileArg != "" && fileArg != "-" {
			raw, err = os.ReadFile(fileArg)
		} else {
			raw, err = io.ReadAll(os.Stdin)
		}
		if err != nil {
			log.Fatal(err)
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			log.Fatal("input is empty")
		}
		writeFields(itemType)
		_ = mw.WriteField("body", string(raw))
	}
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, target, &bodyBuf)
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(*token))
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		log.Fatalf("push failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	fmt.Println(strings.TrimSpace(string(respBody)))
}

func main() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "-hash":
			runHashCLI()
			return
		case "-push":
			runPushCLI(os.Args[2:])
			return
		}
	}
	dataDir := env("STASH_DATA", "data")
	user := env("STASH_USER", "admin")
	secret := os.Getenv("STASH_SECRET")
	if len(secret) < 16 || isPlaceholder(secret) {
		log.Fatal("STASH_SECRET must be set to a non-placeholder secret (>=16 chars); e.g. openssl rand -hex 32")
	}
	pwHash := os.Getenv("STASH_PASSWORD_HASH")
	if pwHash == "" {
		pw := os.Getenv("STASH_PASSWORD")
		if pw == "" || isPlaceholder(pw) {
			log.Fatal("set a non-placeholder STASH_PASSWORD or STASH_PASSWORD_HASH (generate with: stash -hash)")
		}
		var err error
		if pwHash, err = hashPassword(pw); err != nil {
			log.Fatal(err)
		}
	}
	apiToken := strings.TrimSpace(os.Getenv("STASH_API_TOKEN"))
	if apiToken != "" && (len(apiToken) < 16 || isPlaceholder(apiToken)) {
		log.Fatal("STASH_API_TOKEN, when set, must be a non-placeholder token (>=16 chars)")
	}
	maxMB, err := strconv.ParseInt(env("STASH_MAX_UPLOAD_MB", "100"), 10, 64)
	if err != nil || maxMB <= 0 {
		log.Fatal("STASH_MAX_UPLOAD_MB must be a positive integer")
	}
	trustedProxy := env("STASH_TRUSTED_PROXY", "127.0.0.1,::1")
	app, err := newApp(dataDir, user, pwHash, secret, maxMB<<20, trustedProxy)
	if err != nil {
		log.Fatal(err)
	}
	if apiToken != "" {
		app.auth.SetAPIToken(apiToken)
	}
	addr := env("STASH_ADDR", "127.0.0.1:8080")
	srv := &http.Server{Addr: addr, Handler: app.routes(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute}
	log.Println("stash listening on", addr)
	log.Fatal(srv.ListenAndServe())
}
