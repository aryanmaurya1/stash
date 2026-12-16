package server

import (
	"database/sql"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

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
		svg, err := qr.RenderSVG([]byte(a.baseURL(r) + "/s/" + tok))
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

	if it.Type == store.TypeBundle {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": bundleZipFilename(it)}))
		if err := a.store.WriteBundleZip(w, it); err != nil {
			log.Println("share bundle zip:", err)
			return
		}
		if it.BurnAfterRead {
			_ = a.store.Delete(it.ID)
		}
		return
	}

	if it.Type == store.TypeFile {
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
