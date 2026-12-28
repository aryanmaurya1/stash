package server

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"stash/internal/media"
	"stash/internal/qr"
	"stash/internal/store"
)

var errHandled = errors.New("handled")

const maxFolderFiles = 10000

func (a *App) create(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, a.max+1<<20)
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			http.Error(w, "request too large or malformed", http.StatusRequestEntityTooLarge)
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
	} else {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "request too large or malformed", http.StatusRequestEntityTooLarge)
			return
		}
	}

	typ := r.FormValue("type")
	title := store.TruncateRunes(strings.TrimSpace(r.FormValue("title")), 200)
	opts := parseItemOpts(r)
	var id int64
	var err error

	switch typ {
	case store.TypeSnippet, store.TypeNote, store.TypeSecret:
		body := r.FormValue("body")
		if strings.TrimSpace(body) == "" {
			http.Error(w, "text is empty", http.StatusBadRequest)
			return
		}
		id, err = a.store.AddTextOpts(typ, title, body, opts)
	case store.TypeFile:
		if r.MultipartForm != nil && (len(r.MultipartForm.File["files"]) > 1 || len(r.MultipartForm.File["file"]) > 1) {
			id, err = a.createBundle(w, r, title, opts)
			if err == errHandled {
				return
			}
			break
		}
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
		id, err = a.store.AddFileOpts(title, hdr.Filename, f, opts)
	case store.TypeBundle:
		id, err = a.createBundle(w, r, title, opts)
		if err == errHandled {
			return
		}
	case "folder":
		id, err = a.createFolder(w, r, title, opts)
		if err == errHandled {
			return
		}
	default:
		http.Error(w, "bad type", http.StatusBadRequest)
		return
	}

	if err != nil {
		log.Println("create:", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusCreated, map[string]any{"id": id})
		return
	}
	if r.Header.Get("X-Requested-With") != "" {
		w.WriteHeader(http.StatusCreated)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *App) createBundle(w http.ResponseWriter, r *http.Request, title string, opts store.ItemOpts) (int64, error) {
	if r.MultipartForm == nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return 0, errHandled
	}
	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		files = r.MultipartForm.File["file"]
	}
	if len(files) == 0 || len(files) > maxFolderFiles {
		http.Error(w, "invalid bundle upload", http.StatusBadRequest)
		return 0, errHandled
	}
	names := r.MultipartForm.Value["names"]
	var total int64
	inputs := make([]store.BundleFileInput, len(files))
	for i, fh := range files {
		total += fh.Size
		if fh.Size > a.max || total > a.max {
			http.Error(w, "bundle too large", http.StatusRequestEntityTooLarge)
			return 0, errHandled
		}
		fname := fh.Filename
		if i < len(names) && strings.TrimSpace(names[i]) != "" {
			fname = strings.TrimSpace(names[i])
		}
		fhCopy := fh
		inputs[i] = store.BundleFileInput{
			Filename: fname,
			Open:     func() (io.ReadCloser, error) { return fhCopy.Open() },
		}
	}
	return a.store.AddBundleOpts(title, inputs, opts)
}

// createFolder zips uploaded folder contents (files + relative paths) into one
// stored file item named "<folder>.zip" using a private temporary file to avoid OOM.
func (a *App) createFolder(w http.ResponseWriter, r *http.Request, title string, opts store.ItemOpts) (int64, error) {
	if r.MultipartForm == nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return 0, errHandled
	}
	files, paths := r.MultipartForm.File["files"], r.MultipartForm.Value["paths"]
	if len(files) == 0 || len(files) != len(paths) || len(files) > maxFolderFiles {
		http.Error(w, "invalid folder upload", http.StatusBadRequest)
		return 0, errHandled
	}
	tmp, err := os.CreateTemp("", "stash-zip-*.zip")
	if err != nil {
		return 0, err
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
			return 0, errHandled
		}
		name := store.SanitizeZipPath(paths[i])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		src, err := fh.Open()
		if err != nil {
			zw.Close()
			return 0, err
		}
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
		if err == nil {
			_, err = io.Copy(dst, src)
		}
		src.Close()
		if err != nil {
			zw.Close()
			return 0, err
		}
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	root := store.SanitizeFilename(r.FormValue("name"))
	if root == "file" {
		root = "folder"
	}
	return a.store.AddFileOpts(title, root+".zip", tmp, opts)
}

func (a *App) item(w http.ResponseWriter, r *http.Request) *store.Item {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		if it, err := a.store.Get(id); err == nil {
			return it
		}
	}
	http.NotFound(w, r)
	return nil
}

// itemBody returns the decrypted plaintext body for text items (including secrets) on demand.
// Burn-after-read items are refused: a GET can be triggered by a link on another site.
func (a *App) itemBody(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type == store.TypeFile || it.Type == store.TypeBundle {
		http.NotFound(w, r)
		return
	}
	if it.BurnAfterRead {
		http.Error(w, "burn-after-read item: use POST to read and destroy it", http.StatusConflict)
		return
	}
	writeItemBody(w, it)
}

func writeItemBody(w http.ResponseWriter, it *store.Item) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, it.Body)
}

// beginItemBurn claims the burn-after-read item in the request path, writing the error response itself.
func (a *App) beginItemBurn(w http.ResponseWriter, r *http.Request, wantFile bool) (*store.Item, *store.Burn) {
	it := a.item(w, r)
	if it == nil {
		return nil, nil
	}
	if isFile := it.Type == store.TypeFile || it.Type == store.TypeBundle; isFile != wantFile {
		http.NotFound(w, r)
		return nil, nil
	}
	if !it.BurnAfterRead {
		http.Error(w, "not a burn-after-read item", http.StatusConflict)
		return nil, nil
	}
	it, burn, err := a.store.BeginBurn(it.ID)
	if err != nil {
		status, msg := burnErrorStatus(err)
		http.Error(w, msg, status)
		return nil, nil
	}
	return it, burn
}

// burnItemBody deletes a burn-after-read text item and returns its plaintext to exactly one caller.
func (a *App) burnItemBody(w http.ResponseWriter, r *http.Request) {
	it, burn := a.beginItemBurn(w, r, false)
	if burn == nil {
		return
	}
	defer burn.Abort()
	if err := burn.Commit(); err != nil {
		log.Println("burn item:", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Stash-Burned", "1")
	writeItemBody(w, it)
}

func bundleZipFilename(it *store.Item) string {
	if strings.TrimSpace(it.Title) != "" {
		base := store.SanitizeFilename(it.Title)
		if !strings.HasSuffix(strings.ToLower(base), ".zip") {
			base += ".zip"
		}
		return base
	}
	return fmt.Sprintf("stash-bundle-%d.zip", it.ID)
}

func (a *App) download(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != store.TypeFile && it.Type != store.TypeBundle {
		http.NotFound(w, r)
		return
	}
	if it.BurnAfterRead {
		http.Error(w, "burn-after-read item: use POST to download and destroy it", http.StatusConflict)
		return
	}
	p, err := a.openPayload(it)
	if err != nil {
		log.Println("open file:", err)
		http.Error(w, "file unavailable", http.StatusInternalServerError)
		return
	}
	defer p.close()
	if err := a.sendPayload(w, p); err != nil {
		log.Println("download:", err)
	}
}

// burnDownload sends a burn-after-read file or bundle to one caller at a time and deletes it once the
// transfer completes. An interrupted transfer keeps the item so the owner can retry.
func (a *App) burnDownload(w http.ResponseWriter, r *http.Request) {
	it, burn := a.beginItemBurn(w, r, true)
	if burn == nil {
		return
	}
	defer burn.Abort()
	p, err := a.openPayload(it)
	if err != nil {
		log.Println("open file:", err)
		http.Error(w, "file unavailable", http.StatusInternalServerError)
		return
	}
	sendErr := a.sendPayload(w, p)
	p.close()
	finishBurn(burn, sendErr)
}

func (a *App) serveBlobPreview(w http.ResponseWriter, r *http.Request, blobName, filename string, modTime time.Time) {
	kind, ct := media.PreviewMIME(filename)
	if kind == "" || ct == "" {
		http.NotFound(w, r)
		return
	}
	rc, _, err := a.store.OpenBlob(blobName)
	if err != nil {
		log.Println("open preview blob:", err)
		http.Error(w, "file unavailable", http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	if kind == "pdf" {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", pdfPreviewCSP)
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": filename}))
	http.ServeContent(w, r, filename, modTime, rc)
}

func (a *App) preview(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != store.TypeFile || it.BurnAfterRead {
		http.NotFound(w, r)
		return
	}
	a.serveBlobPreview(w, r, it.BlobName, it.Filename, it.CreatedAt)
}

func (a *App) thumb(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	kind, ct := media.PreviewMIME(it.Filename)
	if it.Type != store.TypeFile || it.BurnAfterRead || kind != "image" || ct == "" {
		http.NotFound(w, r)
		return
	}
	data, ok, err := a.store.GetOrCreateThumb(it)
	if err != nil {
		log.Println("thumb:", err)
		http.Error(w, "thumbnail unavailable", http.StatusInternalServerError)
		return
	}
	if !ok {
		a.serveBlobPreview(w, r, it.BlobName, it.Filename, it.CreatedAt)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": "thumb.jpg"}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (a *App) zipList(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != store.TypeFile || it.BurnAfterRead || !strings.HasSuffix(strings.ToLower(it.Filename), ".zip") {
		http.NotFound(w, r)
		return
	}
	entries, truncated, err := a.store.ListZipEntries(it, 500)
	if err != nil {
		http.Error(w, "invalid or unreadable zip archive", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "truncated": truncated})
}

func (a *App) zipDownloadEntry(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type != store.TypeFile || it.BurnAfterRead || !strings.HasSuffix(strings.ToLower(it.Filename), ".zip") {
		http.NotFound(w, r)
		return
	}
	entryName := r.URL.Query().Get("name")
	if entryName == "" {
		http.Error(w, "missing entry name", http.StatusBadRequest)
		return
	}
	rc, safeName, size, err := a.store.OpenZipEntry(it, entryName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to read archive entry", http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeName}))
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	_, _ = io.Copy(w, rc)
}

func (a *App) bundleItemFile(w http.ResponseWriter, r *http.Request) (*store.Item, *store.ItemFile) {
	it := a.item(w, r)
	if it == nil {
		return nil, nil
	}
	if it.Type != store.TypeBundle || it.BurnAfterRead {
		http.NotFound(w, r)
		return nil, nil
	}
	fid, err := strconv.ParseInt(r.PathValue("fid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return nil, nil
	}
	bf, ok := a.store.FindBundleFile(it, fid)
	if !ok {
		http.NotFound(w, r)
		return nil, nil
	}
	return it, bf
}

func (a *App) bundleFileDownload(w http.ResponseWriter, r *http.Request) {
	_, bf := a.bundleItemFile(w, r)
	if bf == nil {
		return
	}
	rc, size, err := a.store.OpenBlob(bf.BlobName)
	if err != nil {
		log.Println("open bundle file:", err)
		http.Error(w, "file unavailable", http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": bf.Filename}))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	_, _ = io.Copy(w, rc)
}

func (a *App) bundleFilePreview(w http.ResponseWriter, r *http.Request) {
	it, bf := a.bundleItemFile(w, r)
	if bf == nil {
		return
	}
	a.serveBlobPreview(w, r, bf.BlobName, bf.Filename, it.CreatedAt)
}

func (a *App) bundleFileThumb(w http.ResponseWriter, r *http.Request) {
	it, bf := a.bundleItemFile(w, r)
	if bf == nil {
		return
	}
	kind, ct := media.PreviewMIME(bf.Filename)
	if kind != "image" || ct == "" {
		http.NotFound(w, r)
		return
	}
	data, ok, err := a.store.GetOrCreateBlobThumb(bf.BlobName)
	if err != nil {
		log.Println("bundle thumb:", err)
		http.Error(w, "thumbnail unavailable", http.StatusInternalServerError)
		return
	}
	if !ok {
		a.serveBlobPreview(w, r, bf.BlobName, bf.Filename, it.CreatedAt)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": "thumb.jpg"}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (a *App) bundleFileZipList(w http.ResponseWriter, r *http.Request) {
	_, bf := a.bundleItemFile(w, r)
	if bf == nil {
		return
	}
	if !strings.HasSuffix(strings.ToLower(bf.Filename), ".zip") {
		http.NotFound(w, r)
		return
	}
	entries, truncated, err := a.store.ListBlobZipEntries(bf.BlobName, 500)
	if err != nil {
		http.Error(w, "invalid or unreadable zip archive", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "truncated": truncated})
}

func (a *App) bundleFileZipEntry(w http.ResponseWriter, r *http.Request) {
	_, bf := a.bundleItemFile(w, r)
	if bf == nil {
		return
	}
	if !strings.HasSuffix(strings.ToLower(bf.Filename), ".zip") {
		http.NotFound(w, r)
		return
	}
	entryName := r.URL.Query().Get("name")
	if entryName == "" {
		http.Error(w, "missing entry name", http.StatusBadRequest)
		return
	}
	rc, safeName, size, err := a.store.OpenBlobZipEntry(bf.BlobName, entryName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "failed to read archive entry", http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeName}))
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	_, _ = io.Copy(w, rc)
}

func (a *App) itemQR(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if it.Type == store.TypeFile || it.Type == store.TypeBundle {
		http.Error(w, "use share link QR for files", http.StatusBadRequest)
		return
	}
	if it.BurnAfterRead {
		http.Error(w, "use share link QR for burn-after-read items", http.StatusConflict)
		return
	}
	if len(it.Body) > qr.MaxBytes {
		http.Error(w, fmt.Sprintf("text exceeds direct QR capacity (%d bytes); create a share link QR instead", qr.MaxBytes), http.StatusRequestEntityTooLarge)
		return
	}
	svg, err := qr.RenderSVG([]byte(it.Body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(svg)
}

func (a *App) toggleTask(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	idx, err := strconv.Atoi(r.FormValue("index"))
	if err != nil || idx < 0 {
		http.Error(w, "invalid task index", http.StatusBadRequest)
		return
	}
	if err := a.store.ToggleTask(it.ID, idx); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) edit(w http.ResponseWriter, r *http.Request) {
	it := a.item(w, r)
	if it == nil {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.max+1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	title := store.TruncateRunes(strings.TrimSpace(r.FormValue("title")), 200)
	body := r.FormValue("body")
	if it.Type != store.TypeFile && it.Type != store.TypeBundle && strings.TrimSpace(body) == "" {
		http.Error(w, "Body is required", http.StatusBadRequest)
		return
	}
	var opts store.EditOpts
	if _, hasTags := r.Form["tags"]; hasTags {
		opts.HasTags = true
		opts.Tags = store.ParseTags(r.FormValue("tags"))
	}
	if ttlSpec := strings.TrimSpace(r.FormValue("ttl")); ttlSpec != "" && ttlSpec != "keep" {
		opts.UpdateExpiry = true
		if d, ok := parseTTLDuration(ttlSpec); ok {
			opts.ExpiresAt = time.Now().Add(d)
		} else {
			opts.ExpiresAt = time.Time{}
		}
	}
	if _, hasBurn := r.Form["burn"]; hasBurn {
		opts.UpdateBurn = true
		opts.BurnAfterRead = parseBoolForm(r.FormValue("burn"))
	}
	if err := a.store.UpdateOpts(it.ID, title, body, opts); err != nil {
		log.Println("update:", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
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
		http.Error(w, "internal error", http.StatusInternalServerError)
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
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("X-Requested-With") != "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
