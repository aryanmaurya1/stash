package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"mime"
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
		"md": renderMarkdown, "size": humanSize, "ago": ago, "hasSuffix": strings.HasSuffix,
		"mediaKind": mediaKind,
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
	mux.HandleFunc("GET /{$}", a.auth.Require(a.feed))
	mux.HandleFunc("POST /items", a.auth.Require(a.create))
	mux.HandleFunc("GET /items/{id}/body", a.auth.Require(a.itemBody))
	mux.HandleFunc("GET /items/{id}/download", a.auth.Require(a.download))
	mux.HandleFunc("GET /items/{id}/preview", a.auth.Require(a.preview))
	mux.HandleFunc("GET /items/{id}/thumb", a.auth.Require(a.thumb))
	mux.HandleFunc("POST /items/{id}/edit", a.auth.Require(a.edit))
	mux.HandleFunc("POST /items/{id}/pin", a.auth.Require(a.pin))
	mux.HandleFunc("POST /items/{id}/delete", a.auth.Require(a.delete))
	return secureHeaders(mux)
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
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

func (a *App) feed(w http.ResponseWriter, r *http.Request) {
	typ, q := r.URL.Query().Get("type"), r.URL.Query().Get("q")
	partial := r.URL.Query().Get("partial")

	if partial == "tabs" {
		all, sn, no, fi, sec := a.store.Counts()
		data := map[string]any{
			"Type": typ, "All": all, "Snippets": sn, "Notes": no, "Files": fi, "Secrets": sec,
		}
		if err := a.tpl.ExecuteTemplate(w, "tabs", data); err != nil {
			log.Println("render tabs:", err)
		}
		return
	}

	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 1 {
		page = p
	}
	offset := (page - 1) * defaultPageSize

	items, hasMore, err := a.store.List(typ, q, defaultPageSize, offset)
	if err != nil {
		log.Println("list:", err)
		http.Error(w, "internal error", 500)
		return
	}
	all, sn, no, fi, sec := a.store.Counts()
	data := map[string]any{
		"Items": items, "Type": typ, "Q": q, "User": a.auth.user,
		"All": all, "Snippets": sn, "Notes": no, "Files": fi, "Secrets": sec,
		"Page": page, "PrevPage": page - 1, "NextPage": page + 1, "HasMore": hasMore,
	}
	name := "index.html"
	if partial == "1" {
		name = "feed"
	}
	if err := a.tpl.ExecuteTemplate(w, name, data); err != nil {
		log.Println("render:", err)
	}
}

func (a *App) create(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, a.max+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		http.Error(w, "request too large or malformed", http.StatusRequestEntityTooLarge)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	typ := r.FormValue("type")
	title := truncateRunes(strings.TrimSpace(r.FormValue("title")), 200)
	var err error
	switch typ {
	case TypeSnippet, TypeNote, TypeSecret:
		body := r.FormValue("body")
		if strings.TrimSpace(body) == "" {
			http.Error(w, "text is empty", http.StatusBadRequest)
			return
		}
		_, err = a.store.AddText(typ, title, body)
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
		_, err = a.store.AddFile(title, hdr.Filename, f)
	case "folder":
		err = a.createFolder(w, r, title)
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
func (a *App) createFolder(w http.ResponseWriter, r *http.Request, title string) error {
	if r.MultipartForm == nil {
		http.Error(w, "bad request", 400)
		return errHandled
	}
	files, paths := r.MultipartForm.File["files"], r.MultipartForm.Value["paths"]
	if len(files) == 0 || len(files) != len(paths) || len(files) > maxFolderFiles {
		http.Error(w, "invalid folder upload", 400)
		return errHandled
	}
	tmp, err := os.CreateTemp("", "stash-zip-*.zip")
	if err != nil {
		return err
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
			return errHandled
		}
		name := sanitizeZipPath(paths[i])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		src, err := fh.Open()
		if err != nil {
			zw.Close()
			return err
		}
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
		if err == nil {
			_, err = io.Copy(dst, src)
		}
		src.Close()
		if err != nil {
			zw.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	root := sanitizeFilename(r.FormValue("name"))
	if root == "file" {
		root = "folder"
	}
	_, err = a.store.AddFile(title, root+".zip", tmp)
	return err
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
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": it.Filename}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	_, _ = io.Copy(w, rc)
}

// previewMIME maps every previewable file extension to its UI kind and an explicit,
// hardcoded safe MIME type so http.ServeContent never falls back to HTML sniffing.
func previewMIME(filename string) (kind, contentType string) {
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
	case ".txt", ".md", ".json", ".log", ".csv", ".yaml", ".yml", ".toml", ".ini", ".sh", ".ps1", ".xml", ".env":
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
	if it.Type != TypeFile || kind == "" || ct == "" {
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
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": it.Filename}))
	// Preserve Cache-Control: no-store set by secureHeaders so decrypted previews are not cached on disk.
	http.ServeContent(w, r, it.Filename, it.CreatedAt, rc)
}

func (a *App) thumb(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	kind, ct := previewMIME(it.Filename)
	if it.Type != TypeFile || kind != "image" || ct == "" {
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
		// Unsupported image format for stdlib decode (e.g. webp/avif/ico): fall back to full preview.
		a.preview(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": "thumb.jpg"}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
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
	if err := a.store.Update(it.ID, title, body); err != nil {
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

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "-hash" {
		runHashCLI()
		return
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
	maxMB, err := strconv.ParseInt(env("STASH_MAX_UPLOAD_MB", "100"), 10, 64)
	if err != nil || maxMB <= 0 {
		log.Fatal("STASH_MAX_UPLOAD_MB must be a positive integer")
	}
	trustedProxy := os.Getenv("STASH_TRUSTED_PROXY")
	app, err := newApp(dataDir, user, pwHash, secret, maxMB<<20, trustedProxy)
	if err != nil {
		log.Fatal(err)
	}
	addr := env("STASH_ADDR", "127.0.0.1:8080")
	srv := &http.Server{Addr: addr, Handler: app.routes(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute}
	log.Println("stash listening on", addr)
	log.Fatal(srv.ListenAndServe())
}
