package main

import (
	"archive/zip"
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

func newApp(dataDir, user, pwHash, secret string, maxUpload int64) (*App, error) {
	enc, mac := deriveKeys(secret)
	st, err := NewStore(dataDir, enc)
	if err != nil {
		return nil, err
	}
	tpl, err := template.New("").Funcs(template.FuncMap{
		"md": renderMarkdown, "size": humanSize, "ago": ago, "hasSuffix": strings.HasSuffix,
		"mediaKind": mediaKind,
		"stamp": func(t time.Time) string { return t.Format("2006-01-02 15:04:05") },
	}).ParseFS(assets, "web/templates/*.html")
	if err != nil {
		return nil, err
	}
	return &App{store: st, auth: NewAuth(user, pwHash, mac), tpl: tpl, max: maxUpload}, nil
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(assets, "web/static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(sub)))
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.loginPost)
	mux.HandleFunc("POST /logout", a.auth.Require(a.auth.Logout))
	mux.HandleFunc("GET /{$}", a.auth.Require(a.feed))
	mux.HandleFunc("POST /items", a.auth.Require(a.create))
	mux.HandleFunc("GET /items/{id}/download", a.auth.Require(a.download))
	mux.HandleFunc("GET /items/{id}/preview", a.auth.Require(a.preview))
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
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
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
	items, err := a.store.List(typ, q)
	if err != nil {
		log.Println("list:", err)
		http.Error(w, "internal error", 500)
		return
	}
	all, sn, no, fi, sec := a.store.Counts()
	data := map[string]any{
		"Items": items, "Type": typ, "Q": q, "User": a.auth.user,
		"All": all, "Snippets": sn, "Notes": no, "Files": fi, "Secrets": sec,
	}
	name := "index.html"
	if r.URL.Query().Get("partial") == "1" {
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
	title := strings.TrimSpace(r.FormValue("title"))
	if len(title) > 200 {
		title = title[:200]
	}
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
// stored file item named "<folder>.zip".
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
	var total int64
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	seen := map[string]bool{}
	for i, fh := range files {
		total += fh.Size
		if total > a.max {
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
			return err
		}
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
		if err == nil {
			_, err = io.Copy(dst, src)
		}
		src.Close()
		if err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	root := sanitizeFilename(r.FormValue("name"))
	if root == "file" {
		root = "folder"
	}
	_, err := a.store.AddFile(title, root+".zip", &buf)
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

func (a *App) download(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != TypeFile {
		http.NotFound(w, r)
		return
	}
	data, err := a.store.ReadFile(it)
	if err != nil {
		log.Println("read file:", err)
		http.Error(w, "file unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": it.Filename}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

func mediaKind(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp", ".ico":
		return "image"
	case ".mp4", ".webm", ".mov", ".m4v", ".ogv":
		return "video"
	case ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac", ".opus":
		return "audio"
	case ".txt", ".md", ".json", ".log", ".csv", ".yaml", ".yml", ".toml", ".ini", ".sh", ".ps1", ".xml", ".env":
		return "text"
	default:
		return ""
	}
}

func (a *App) preview(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	kind := mediaKind(it.Filename)
	if it.Type != TypeFile || kind == "" {
		http.NotFound(w, r)
		return
	}
	data, err := a.store.ReadFile(it)
	if err != nil {
		log.Println("read file:", err)
		http.Error(w, "file unavailable", 500)
		return
	}
	if kind == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	} else if ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(it.Filename))); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": it.Filename}))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, it.Filename, it.CreatedAt, bytes.NewReader(data))
}

func (a *App) edit(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if len(title) > 200 {
		title = title[:200]
	}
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

func main() {
	if len(os.Args) == 3 && os.Args[1] == "-hash" {
		h, err := hashPassword(os.Args[2])
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(h)
		return
	}
	dataDir := env("STASH_DATA", "data")
	user := env("STASH_USER", "admin")
	secret := os.Getenv("STASH_SECRET")
	if len(secret) < 16 {
		log.Fatal("STASH_SECRET must be set (>=16 chars); e.g. a long random string")
	}
	pwHash := os.Getenv("STASH_PASSWORD_HASH")
	if pwHash == "" {
		pw := os.Getenv("STASH_PASSWORD")
		if pw == "" {
			log.Fatal("set STASH_PASSWORD or STASH_PASSWORD_HASH (generate with: stash -hash)")
		}
		var err error
		if pwHash, err = hashPassword(pw); err != nil {
			log.Fatal(err)
		}
	}
	maxMB, _ := strconv.ParseInt(env("STASH_MAX_UPLOAD_MB", "100"), 10, 64)
	app, err := newApp(dataDir, user, pwHash, secret, maxMB<<20)
	if err != nil {
		log.Fatal(err)
	}
	addr := env("STASH_ADDR", "127.0.0.1:8080")
	srv := &http.Server{Addr: addr, Handler: app.routes(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute}
	log.Println("stash listening on", addr)
	log.Fatal(srv.ListenAndServe())
}
