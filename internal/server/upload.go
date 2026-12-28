package server

import (
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"stash/internal/store"
)

const (
	maxFolderFiles = 10000
	// maxFormParts allows a name or path field alongside every file of the largest folder.
	maxFormParts = 2*maxFolderFiles + 100
	// maxFormValueBytes caps the combined size of all non-file fields, which are held in memory.
	maxFormValueBytes = 18 << 20
)

var errBadForm = errors.New("request too large or malformed")

// uploadedFiles holds the files of one request by form field, in the order they were sent.
type uploadedFiles map[string][]*store.Upload

// discard deletes every file that was not attached to an item.
func (u uploadedFiles) discard() {
	for _, files := range u {
		for _, f := range files {
			f.Discard()
		}
	}
}

// readErrCatcher remembers why reading the request failed, to tell a bad request from a disk error.
type readErrCatcher struct {
	r   io.Reader
	err error
}

func (c *readErrCatcher) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err != nil && err != io.EOF {
		c.err = err
	}
	return n, err
}

// receiveForm reads a create request of at most a.max plus overhead. Files are encrypted straight to
// the store as they arrive, unlike http.Request.ParseMultipartForm, which spools large ones to a
// temporary directory in plain text. Afterwards r.FormValue returns the other fields.
//
// It writes the error response itself and returns ok=false on failure. The caller must discard the
// returned files.
func (a *App) receiveForm(w http.ResponseWriter, r *http.Request) (files uploadedFiles, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, a.max+1<<20)
	files = uploadedFiles{}
	var err error
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		err = a.readMultipart(r, files)
	} else if r.ParseForm() != nil {
		err = errBadForm
	}
	if err == nil {
		return files, true
	}
	files.discard()
	if errors.Is(err, errBadForm) {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
	} else {
		log.Println("receive upload:", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
	return nil, false
}

func (a *App) readMultipart(r *http.Request, files uploadedFiles) error {
	mr, err := r.MultipartReader()
	if err != nil {
		return errBadForm
	}
	values := url.Values{}
	valueBytes := int64(0)
	for parts := 0; ; parts++ {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil || parts >= maxFormParts {
			return errBadForm
		}
		name := part.FormName()
		if name == "" {
			continue
		}
		if part.FileName() != "" {
			body := &readErrCatcher{r: part}
			u, err := a.store.ReceiveUpload(part.FileName(), body)
			if body.err != nil {
				if u != nil {
					u.Discard()
				}
				return errBadForm
			}
			if err != nil {
				return err
			}
			files[name] = append(files[name], u)
			continue
		}
		var sb strings.Builder
		n, err := io.Copy(&sb, io.LimitReader(part, maxFormValueBytes-valueBytes+1))
		valueBytes += n
		if err != nil || valueBytes > maxFormValueBytes {
			return errBadForm
		}
		values.Add(name, sb.String())
	}
	r.PostForm = values
	r.Form = url.Values{}
	for _, src := range []url.Values{values, r.URL.Query()} {
		for k, vs := range src {
			r.Form[k] = append(r.Form[k], vs...)
		}
	}
	return nil
}

func totalSize(files []*store.Upload) (total int64) {
	for _, f := range files {
		total += f.Size
	}
	return total
}
