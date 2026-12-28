package server

import (
	"database/sql"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"

	"stash/internal/store"
)

// payload is a file or bundle item opened and ready to send as an attachment.
type payload struct {
	it   *store.Item
	rc   io.ReadCloser // nil for bundles, which are zipped while streaming
	size int64
}

func (a *App) openPayload(it *store.Item) (*payload, error) {
	if it.Type == store.TypeBundle {
		if err := a.store.CheckBundle(it); err != nil {
			return nil, err
		}
		return &payload{it: it}, nil
	}
	rc, size, err := a.store.OpenFile(it)
	if err != nil {
		return nil, err
	}
	return &payload{it: it, rc: rc, size: size}, nil
}

func (p *payload) close() {
	if p.rc != nil {
		_ = p.rc.Close()
	}
}

// sendPayload streams p to the client and returns an error unless every byte was written out.
func (a *App) sendPayload(w http.ResponseWriter, p *payload) error {
	h := w.Header()
	if p.it.BurnAfterRead {
		h.Set("X-Stash-Burned", "1")
	}
	if p.it.Type == store.TypeBundle {
		h.Set("Content-Type", "application/zip")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": bundleZipFilename(p.it)}))
		if err := a.store.WriteBundleZip(w, p.it); err != nil {
			return err
		}
	} else {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": p.it.Filename}))
		h.Set("Content-Length", strconv.FormatInt(p.size, 10))
		n, err := io.Copy(w, p.rc)
		if err != nil {
			return err
		}
		if n != p.size {
			return io.ErrUnexpectedEOF
		}
	}
	// Push buffered bytes out now so a dropped connection is noticed before the item is deleted.
	if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

// abortTransfer drops the connection after a download failed partway, so the client reports a failed
// download instead of keeping a cut-off file. Call it last: it does not return.
func abortTransfer() {
	panic(http.ErrAbortHandler)
}

// finishBurn deletes a burn-after-read item once it was delivered in full, or keeps it if not.
func finishBurn(b *store.Burn, sendErr error) {
	if sendErr != nil {
		b.Abort()
		log.Println("burn-after-read transfer incomplete, item kept:", sendErr)
		return
	}
	if err := b.Commit(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Println("burn after read:", err)
	}
}

// burnErrorStatus maps a BeginBurn failure to an HTTP status and message.
func burnErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, store.ErrBurnInProgress):
		return http.StatusConflict, err.Error()
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound, "item not found"
	default:
		log.Println("begin burn:", err)
		return http.StatusInternalServerError, "internal error"
	}
}
