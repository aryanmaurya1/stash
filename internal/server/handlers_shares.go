package server

import (
	"database/sql"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"stash/internal/auth"
	"stash/internal/markdown"
	"stash/internal/qr"
	"stash/internal/store"
)

func (a *App) createShare(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ttl, err := parseTTLDuration(r.FormValue("ttl"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if ttl == 0 {
		ttl = 24 * time.Hour // share links always expire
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

var errTooManyLookups = errors.New("too many share lookups")

// inspectShare looks up a share token without using a view, limiting how many wrong tokens one
// client may try.
func (a *App) inspectShare(r *http.Request) (*store.Share, *store.Item, error) {
	found, ok := a.auth.ReserveShareLookup(r)
	if !ok {
		return nil, nil, errTooManyLookups
	}
	sh, it, err := a.store.InspectShare(r.PathValue("token"))
	if err != nil {
		return nil, nil, err
	}
	found()
	return sh, it, nil
}

// shareErrorStatus maps a share lookup or consume failure to an HTTP status and message.
func shareErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, errTooManyLookups):
		return http.StatusTooManyRequests, auth.TooManyAttempts
	case errors.Is(err, store.ErrBurnInProgress):
		return http.StatusConflict, err.Error()
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound, "share link expired or invalid"
	default:
		log.Println("share:", err)
		return http.StatusInternalServerError, "internal error"
	}
}

func (a *App) apiShareInspect(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	sh, it, err := a.inspectShare(r)
	if err != nil {
		status, msg := shareErrorStatus(err)
		writeJSON(w, status, map[string]any{"expired": status == http.StatusNotFound, "error": msg})
		return
	}
	remaining := 0
	if sh.MaxViews > 0 {
		remaining = max(0, sh.MaxViews-sh.Views)
	}
	var files []apiBundleFile
	if it.Type == store.TypeBundle && !it.BurnAfterRead {
		files = toAPIBundleFiles(it.Files)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"expired":       false,
		"token":         tok,
		"type":          it.Type,
		"title":         it.Title,
		"filename":      it.Filename,
		"size":          it.Size,
		"files":         files,
		"burnAfterRead": it.BurnAfterRead,
		"expiresAt":     sh.ExpiresAt.UTC().Format(time.RFC3339),
		"ttlLeft":       ttlLeft(sh.ExpiresAt),
		"maxViews":      sh.MaxViews,
		"views":         sh.Views,
		"remaining":     remaining,
	})
}

// openedShare is a share whose view has been spent and whose item is ready to deliver.
type openedShare struct {
	share   *store.Share
	item    *store.Item
	burn    *store.Burn // non-nil for burn-after-read items
	payload *payload    // non-nil for files and bundles
}

func (o *openedShare) remaining() int {
	if o.share.MaxViews <= 0 {
		return 0
	}
	return max(0, o.share.MaxViews-o.share.Views)
}

func (o *openedShare) release() {
	if o.payload != nil {
		o.payload.close()
	}
	if o.burn != nil {
		o.burn.Abort()
	}
}

// openShare claims and opens the shared item first and spends a view last, so a request that cannot
// be served never uses up the link. The caller must call release.
func (a *App) openShare(r *http.Request, it *store.Item) (_ *openedShare, err error) {
	o := &openedShare{item: it}
	defer func() {
		if err != nil {
			o.release()
		}
	}()
	if it.BurnAfterRead {
		if o.item, o.burn, err = a.store.BeginBurn(it.ID); err != nil {
			return nil, err
		}
	}
	if it.Type == store.TypeFile || it.Type == store.TypeBundle {
		if o.payload, err = a.openPayload(o.item); err != nil {
			return nil, err
		}
	}
	if o.share, _, err = a.store.ConsumeShare(r.PathValue("token")); err != nil {
		return nil, err
	}
	return o, nil
}

func (a *App) apiShareConsume(w http.ResponseWriter, r *http.Request) {
	_, it, err := a.inspectShare(r)
	if err != nil {
		status, msg := shareErrorStatus(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	if it.Type == store.TypeFile || it.Type == store.TypeBundle {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use POST /s/{token} for file downloads"})
		return
	}
	o, err := a.openShare(r, it)
	if err != nil {
		status, msg := shareErrorStatus(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	defer o.release()
	if o.burn != nil {
		if err := o.burn.Commit(); err != nil {
			log.Println("burn shared item:", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
	}
	it = o.item
	remaining := o.remaining()
	var htmlOut string
	if it.Type == store.TypeNote {
		htmlOut = markdown.Render(it.Body)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"type":      it.Type,
		"title":     it.Title,
		"body":      it.Body,
		"html":      htmlOut,
		"maxViews":  o.share.MaxViews,
		"remaining": remaining,
		"burned":    it.BurnAfterRead,
	})
}

func (a *App) shareLanding(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if r.URL.Query().Get("qr") == "1" {
		if _, _, err := a.inspectShare(r); err != nil {
			status, msg := shareErrorStatus(err)
			http.Error(w, msg, status)
			return
		}
		svg, err := qr.RenderSVG([]byte(a.baseURL(r) + "/s/" + tok))
		if err != nil {
			http.Error(w, "qr error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		_, _ = w.Write(svg)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, _, err := a.inspectShare(r); err != nil {
		status, _ := shareErrorStatus(err)
		w.WriteHeader(status)
	}
	_, _ = w.Write(a.shareHTML)
}

func (a *App) shareConsume(w http.ResponseWriter, r *http.Request) {
	fail := func(err error) {
		status, msg := shareErrorStatus(err)
		if status == http.StatusNotFound {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			_, _ = w.Write(a.shareHTML)
			return
		}
		http.Error(w, msg, status)
	}
	_, it, err := a.inspectShare(r)
	if err != nil {
		fail(err)
		return
	}
	o, err := a.openShare(r, it)
	if err != nil {
		fail(err)
		return
	}
	defer o.release()
	it = o.item

	if o.payload != nil {
		// The view stays spent even if the recipient disconnects, otherwise a one-time link could be
		// read repeatedly by aborting early. The burn item itself is kept so the owner can re-share it.
		sendErr := a.sendPayload(w, o.payload)
		o.payload.close()
		if o.burn != nil {
			finishBurn(o.burn, sendErr)
		} else if sendErr != nil {
			log.Println("share download:", sendErr)
		}
		if sendErr != nil {
			abortTransfer()
		}
		return
	}

	if o.burn != nil {
		if err := o.burn.Commit(); err != nil {
			log.Println("burn shared item:", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	if r.URL.Query().Get("raw") == "1" || strings.HasPrefix(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, it.Body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"type":      it.Type,
		"title":     it.Title,
		"body":      it.Body,
		"maxViews":  o.share.MaxViews,
		"remaining": o.remaining(),
		"burned":    it.BurnAfterRead,
	})
}
