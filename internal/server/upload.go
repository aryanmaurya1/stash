package server

import (
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"stash/internal/store"
)

const (
	maxFolderFiles = 10000
	// maxFormParts allows a name or path field alongside every file of the largest folder.
	maxFormParts = 2*maxFolderFiles + 100
	// maxFormValueBytes caps the combined size of all non-file fields, which are held in memory.
	maxFormValueBytes = 18 << 20
)

// formError maps a failure to read a request body to a message and HTTP status.
func formError(err error) (string, int) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return "request is over the upload limit", http.StatusRequestEntityTooLarge
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "upload stalled: no data arrived for too long", http.StatusRequestTimeout
	default:
		return "request is malformed or was cut off", http.StatusBadRequest
	}
}

// badFormError is a failure caused by the request rather than by the server.
type badFormError struct{ error }

func (e badFormError) Unwrap() error { return e.error }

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
	files, err := a.readForm(w, r)
	if err != nil {
		msg, status := uploadError(err)
		http.Error(w, msg, status)
		return nil, false
	}
	return files, true
}

// uploadError maps a readForm failure to a message and HTTP status, logging it if it is the server's.
func uploadError(err error) (string, int) {
	var bad badFormError
	if errors.As(err, &bad) {
		return formError(err)
	}
	log.Println("receive upload:", err)
	return "internal error", http.StatusInternalServerError
}

// readForm does the work of receiveForm without writing a response.
func (a *App) readForm(w http.ResponseWriter, r *http.Request) (uploadedFiles, error) {
	a.limitUpload(w, r)
	files := uploadedFiles{}
	var err error
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		err = a.readMultipart(r, files)
	} else if perr := r.ParseForm(); perr != nil {
		err = badFormError{perr}
	}
	if err != nil {
		files.discard()
		return nil, err
	}
	return files, nil
}

// limitUpload prepares r.Body for a large request: at most a.max plus overhead, and for as long as it
// takes, provided data keeps arriving. The server's ReadTimeout covers the whole body, so on its own
// it would cut off big files on slow connections.
func (a *App) limitUpload(w http.ResponseWriter, r *http.Request) {
	body := &steadyBody{ReadCloser: r.Body, conn: http.NewResponseController(w), stall: a.uploadStall}
	r.Body = http.MaxBytesReader(w, body, a.max+1<<20)
}

// steadyBody moves the connection's read deadline forward on every read.
type steadyBody struct {
	io.ReadCloser
	conn  *http.ResponseController
	stall time.Duration
}

func (b *steadyBody) Read(p []byte) (int, error) {
	_ = b.conn.SetReadDeadline(time.Now().Add(b.stall)) // unsupported only in tests without a connection
	return b.ReadCloser.Read(p)
}

func (a *App) readMultipart(r *http.Request, files uploadedFiles) error {
	mr, err := r.MultipartReader()
	if err != nil {
		return badFormError{err}
	}
	values := url.Values{}
	valueBytes := int64(0)
	for parts := 0; ; parts++ {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return badFormError{err}
		}
		if parts >= maxFormParts {
			return badFormError{errors.New("too many form parts")}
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
				return badFormError{body.err}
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
		if err != nil {
			return badFormError{err}
		}
		if valueBytes > maxFormValueBytes {
			return badFormError{&http.MaxBytesError{Limit: maxFormValueBytes}}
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
