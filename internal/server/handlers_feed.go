package server

import (
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"stash/internal/store"
)

func (a *App) loginPage(w http.ResponseWriter, r *http.Request) {
	if a.auth.LoggedIn(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	_ = a.tpl.ExecuteTemplate(w, "login.html", map[string]any{})
}

func (a *App) loginPost(w http.ResponseWriter, r *http.Request) {
	a.auth.Login(w, r, func(msg string) {
		_ = a.tpl.ExecuteTemplate(w, "login.html", map[string]any{"Error": msg})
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

	items, hasMore, err := a.store.ListQuery(store.ListFilter{
		Type: typ, Q: q, Tag: tag, Sort: sortBy, Limit: defaultPageSize, Offset: offset,
	})
	if err != nil {
		log.Println("list:", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	tc := a.store.FilteredTypeCounts(q, tag)
	tags, _ := a.store.AllTags()

	// Optional PWA GET share prefill
	sharedTitle := store.TruncateRunes(strings.TrimSpace(qQuery.Get("shared_title")), 200)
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
		"User": a.auth.User(), "MaxBytes": a.max, "MaxMB": max(1, a.max>>20),
		"All": tc.All, "Snippets": tc.Snippets, "Notes": tc.Notes,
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
	title := store.TruncateRunes(strings.TrimSpace(r.FormValue("title")), 200)
	text := strings.TrimSpace(r.FormValue("text"))
	sharedURL := strings.TrimSpace(r.FormValue("url"))
	opts := store.ItemOpts{Tags: []string{"shared"}}

	var savedFiles int
	if r.MultipartForm != nil {
		var valid []*multipart.FileHeader
		var total int64
		for _, fh := range r.MultipartForm.File["files"] {
			if fh.Size > a.max || total+fh.Size > a.max {
				continue
			}
			total += fh.Size
			valid = append(valid, fh)
		}
		if len(valid) == 1 {
			if f, err := valid[0].Open(); err == nil {
				if _, err = a.store.AddFileOpts(title, valid[0].Filename, f, opts); err == nil {
					savedFiles = 1
				}
				f.Close()
			}
		} else if len(valid) > 1 {
			inputs := make([]store.BundleFileInput, len(valid))
			for i, fh := range valid {
				fhCopy := fh
				inputs[i] = store.BundleFileInput{
					Filename: fhCopy.Filename,
					Open:     func() (io.ReadCloser, error) { return fhCopy.Open() },
				}
			}
			if _, err := a.store.AddBundleOpts(title, inputs, opts); err == nil {
				savedFiles = len(valid)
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
		_, _ = a.store.AddTextOpts(store.TypeSnippet, title, combined, opts)
	} else if savedFiles == 0 && title != "" {
		_, _ = a.store.AddTextOpts(store.TypeSnippet, "", title, opts)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
