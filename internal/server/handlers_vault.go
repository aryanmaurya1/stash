package server

import (
	"log"
	"mime"
	"net/http"
	"strconv"
	"time"
)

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
	writeJSON(w, http.StatusOK, map[string]any{
		"stats":         st,
		"sessions":      sessions,
		"shares":        shares,
		"max_upload_mb": max(1, a.max>>20),
		"base_url":      a.baseURL(r),
	})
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
