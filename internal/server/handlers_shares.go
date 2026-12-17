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

func (a *App) apiShareInspect(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	sh, it, err := a.store.InspectShare(tok)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"expired": true,
			"error":   "share link expired or invalid",
		})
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

func (a *App) apiShareConsume(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	sh, it, err := a.store.ConsumeShare(tok)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "share link expired or exhausted"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	if it.Type == store.TypeFile || it.Type == store.TypeBundle {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use POST /s/{token} for file downloads"})
		return
	}
	if it.BurnAfterRead {
		_ = a.store.Delete(it.ID)
	}
	remaining := 0
	if sh.MaxViews > 0 {
		remaining = max(0, sh.MaxViews-sh.Views)
	}
	var htmlOut string
	if it.Type == store.TypeNote {
		htmlOut = renderMarkdown(it.Body)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"type":      it.Type,
		"title":     it.Title,
		"body":      it.Body,
		"html":      htmlOut,
		"remaining": remaining,
		"burned":    it.BurnAfterRead,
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, _, err := a.store.InspectShare(tok); err != nil {
		w.WriteHeader(http.StatusNotFound)
	}
	_, _ = w.Write(a.shareHTML)
}

func (a *App) shareConsume(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	sh, it, err := a.store.ConsumeShare(tok)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write(a.shareHTML)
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
	writeJSON(w, http.StatusOK, map[string]any{
		"type":      it.Type,
		"title":     it.Title,
		"body":      it.Body,
		"remaining": remaining,
		"burned":    it.BurnAfterRead,
	})
}
