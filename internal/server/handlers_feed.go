package server

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"stash/internal/markdown"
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
	Preview       string          `json:"preview,omitempty"`
	MediaKind     string          `json:"mediaKind"`
	IsZip         bool            `json:"isZip"`
	Files         []apiBundleFile `json:"files,omitempty"`
	CreatedAt     string          `json:"createdAt"`
	UpdatedAt     string          `json:"updatedAt"`
	ExpiresAt     string          `json:"expiresAt,omitempty"`
	BurnAfterRead bool            `json:"burnAfterRead"`
	Tags          []string        `json:"tags"`
	Pinned        bool            `json:"pinned"`
	Damaged       bool            `json:"damaged,omitempty"`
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

// Text over longTextBytes is listed by its first previewBytes.
const (
	longTextBytes = 4 << 10
	previewBytes  = 2 << 10
)

// textPreview returns the start of text, cut at the end of a line where possible.
func textPreview(text string) string {
	cut := previewBytes
	if nl := strings.LastIndexByte(text[:cut], '\n'); nl > cut/2 {
		return text[:nl]
	}
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// toListItem is toAPIVaultItem with long text replaced by a preview. Body is left out rather than cut
// short, so that nothing can copy or save the start of a text as if it were all of it.
func toListItem(it *store.Item) apiVaultItem {
	isText := it.Type == store.TypeSnippet || it.Type == store.TypeNote
	if !isText || it.BurnAfterRead || it.Damaged || len(it.Body) <= longTextBytes {
		return toAPIVaultItem(it)
	}
	short := *it
	short.Body = textPreview(it.Body)
	out := toAPIVaultItem(&short)
	out.Preview, out.Body = out.Body, ""
	out.QRFits = len(it.Body) <= qr.MaxBytes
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
		Damaged:       it.Damaged,
	}
	if !it.ExpiresAt.IsZero() {
		out.ExpiresAt = it.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if !it.BurnAfterRead && !it.Damaged {
		switch it.Type {
		case store.TypeSnippet:
			out.Body = it.Body
			out.QRFits = len(it.Body) <= qr.MaxBytes
		case store.TypeNote:
			out.Body = it.Body
			out.HTML = markdown.Render(it.Body)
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
		apiItems[i] = toListItem(it)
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

// apiGetItem returns one item with its full text, which the list shortens. Like the list, it leaves out
// the text of secrets and burn-after-read items.
func (a *App) apiGetItem(w http.ResponseWriter, r *http.Request) {
	if it := a.item(w, r); it != nil {
		writeJSON(w, http.StatusOK, toAPIVaultItem(it))
	}
}

func (a *App) previewMarkdown(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, markdown.Render(r.FormValue("body")))
}
