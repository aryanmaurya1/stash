package server

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"stash/internal/media"
	"stash/internal/qr"
	"stash/internal/store"
)

type apiBundleFile struct {
	ID        int64  `json:"id"`
	Ord       int    `json:"ord"`
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	MediaKind string `json:"mediaKind"`
	IsZip     bool   `json:"isZip"`
}

type apiVaultItem struct {
	ID            int64           `json:"id"`
	Type          string          `json:"type"`
	Title         string          `json:"title"`
	Filename      string          `json:"filename"`
	Size          int64           `json:"size"`
	Body          string          `json:"body,omitempty"`
	HTML          string          `json:"html,omitempty"`
	MediaKind     string          `json:"mediaKind"`
	IsZip         bool            `json:"isZip"`
	Files         []apiBundleFile `json:"files,omitempty"`
	CreatedAt     string          `json:"createdAt"`
	UpdatedAt     string          `json:"updatedAt"`
	ExpiresAt     string          `json:"expiresAt,omitempty"`
	BurnAfterRead bool            `json:"burnAfterRead"`
	Tags          []string        `json:"tags"`
	Pinned        bool            `json:"pinned"`
	QRFits        bool            `json:"qrFits"`
}

func toAPIBundleFiles(files []store.ItemFile) []apiBundleFile {
	if len(files) == 0 {
		return nil
	}
	out := make([]apiBundleFile, len(files))
	for i, f := range files {
		out[i] = apiBundleFile{
			ID:        f.ID,
			Ord:       f.Ord,
			Filename:  f.Filename,
			Size:      f.Size,
			MediaKind: media.Kind(f.Filename),
			IsZip:     strings.HasSuffix(strings.ToLower(f.Filename), ".zip"),
		}
	}
	return out
}

func toAPIVaultItem(it *store.Item) apiVaultItem {
	tags := it.Tags
	if tags == nil {
		tags = []string{}
	}
	out := apiVaultItem{
		ID:            it.ID,
		Type:          it.Type,
		Title:         it.Title,
		Filename:      it.Filename,
		Size:          it.Size,
		MediaKind:     media.Kind(it.Filename),
		IsZip:         strings.HasSuffix(strings.ToLower(it.Filename), ".zip"),
		Files:         toAPIBundleFiles(it.Files),
		CreatedAt:     it.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:     it.UpdatedAt.UTC().Format(time.RFC3339),
		BurnAfterRead: it.BurnAfterRead,
		Tags:          tags,
		Pinned:        it.Pinned,
	}
	if !it.ExpiresAt.IsZero() {
		out.ExpiresAt = it.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if !it.BurnAfterRead {
		switch it.Type {
		case store.TypeSnippet:
			out.Body = it.Body
			out.QRFits = len(it.Body) <= qr.MaxBytes
		case store.TypeNote:
			out.Body = it.Body
			out.HTML = renderMarkdown(it.Body)
			out.QRFits = len(it.Body) <= qr.MaxBytes
		case store.TypeSecret:
			// Never include secret plaintext in list responses; fetched on demand via /body.
			out.QRFits = len(it.Body) <= qr.MaxBytes
		}
	}
	return out
}

func (a *App) apiHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *App) authSessionPayload() map[string]any {
	return map[string]any{
		"authenticated":  true,
		"username":       a.auth.User(),
		"maxUploadBytes": a.max,
		"maxUploadMB":    max(1, a.max>>20),
	}
}

func (a *App) apiAuthMe(w http.ResponseWriter, r *http.Request) {
	if !a.auth.LoggedIn(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if curHash := a.auth.CurrentSessionHash(r); curHash != "" {
		a.store.UpdateSessionLabel(curHash, a.auth.SessionLabel(r))
	}
	writeJSON(w, http.StatusOK, a.authSessionPayload())
}

// maxLoginBody caps login requests, which arrive before authentication. It is also the in-memory
// limit for multipart parsing, so a login can never spool data to disk.
const maxLoginBody = 64 << 10

func parseLoginForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	if err := r.ParseForm(); err != nil {
		return err
	}
	if err := r.ParseMultipartForm(maxLoginBody); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		return err
	}
	return nil
}

func (a *App) apiAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
	} else {
		if err := parseLoginForm(w, r); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		req.Username = r.FormValue("username")
		req.Password = r.FormValue("password")
	}

	status, msg := a.auth.Authenticate(w, r, req.Username, req.Password)
	if status != http.StatusOK {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusOK, a.authSessionPayload())
}

func (a *App) apiAuthLogout(w http.ResponseWriter, r *http.Request) {
	if !a.auth.SameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	a.auth.ClearSession(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": false})
}

func (a *App) loginPage(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) loginPost(w http.ResponseWriter, r *http.Request) {
	if err := parseLoginForm(w, r); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	a.auth.Login(w, r, func(status int, msg string) {
		writeJSON(w, status, map[string]string{"error": msg})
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

func (a *App) apiListItems(w http.ResponseWriter, r *http.Request) {
	qQuery := r.URL.Query()
	typ := qQuery.Get("type")
	q := qQuery.Get("q")
	tag := strings.ToLower(strings.TrimLeft(strings.TrimSpace(qQuery.Get("tag")), "#"))
	sortBy := normalizeSort(qQuery.Get("sort"))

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
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	apiItems := make([]apiVaultItem, len(items))
	for i, it := range items {
		apiItems[i] = toAPIVaultItem(it)
	}

	tc := a.store.FilteredTypeCounts(q, tag)
	tags, _ := a.store.AllTags()
	if tags == nil {
		tags = []store.TagCount{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":   apiItems,
		"counts":  tc,
		"tags":    tags,
		"page":    page,
		"hasMore": hasMore,
	})
}

func (a *App) previewMarkdown(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, renderMarkdown(r.FormValue("body")))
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
