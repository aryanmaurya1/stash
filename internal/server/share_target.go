package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"

	"stash/internal/store"
)

// Outcomes of an OS share, passed to the web app in /?share_result= so it can tell the user.
const (
	shareSaved    = "saved"
	sharePartial  = "partial"   // some files did not fit in the upload limit
	shareTooLarge = "too_large" // nothing fit
	shareFailed   = "failed"
)

// maxSignedOutShare caps how much of a share is read from someone who is not signed in.
const maxSignedOutShare = 1 << 20

type sharedText struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Files bool   `json:"files"` // files were shared too, but could not be kept
}

func newSharedText(title, text, sharedURL string) sharedText {
	text, sharedURL = strings.TrimSpace(text), strings.TrimSpace(sharedURL)
	var parts []string
	if text != "" {
		parts = append(parts, text)
	}
	if sharedURL != "" && !strings.Contains(text, sharedURL) {
		parts = append(parts, sharedURL)
	}
	return sharedText{
		Title: store.TruncateRunes(strings.TrimSpace(title), 200),
		Body:  strings.Join(parts, "\n"),
	}
}

// pwaShareTarget saves text and files shared from the operating system's share menu.
func (a *App) pwaShareTarget(w http.ResponseWriter, r *http.Request) {
	finish := func(result string) {
		http.Redirect(w, r, "/?share_result="+result, http.StatusSeeOther)
	}
	files, err := a.readForm(w, r)
	if err != nil {
		result := shareFailed
		if _, status := uploadError(err); status == http.StatusRequestEntityTooLarge {
			result = shareTooLarge
		}
		finish(result)
		return
	}
	defer files.discard()
	shared := newSharedText(r.FormValue("title"), r.FormValue("text"), r.FormValue("url"))
	opts := store.ItemOpts{Tags: []string{"shared"}}

	var fits []*store.Upload
	var total int64
	for _, f := range files["files"] {
		if total+f.Size <= a.max {
			total += f.Size
			fits = append(fits, f)
		}
	}
	saved, failed := 0, false
	save := func(_ int64, err error) {
		if err != nil {
			log.Println("save share:", err)
			failed = true
			return
		}
		saved++
	}
	switch len(fits) {
	case 0:
	case 1:
		save(a.store.AddUpload(shared.Title, fits[0], opts))
	default:
		save(a.store.AddUploadBundle(shared.Title, fits, opts))
	}
	if shared.Body != "" {
		save(a.store.AddTextOpts(store.TypeSnippet, shared.Title, shared.Body, opts))
	} else if len(files["files"]) == 0 && shared.Title != "" {
		save(a.store.AddTextOpts(store.TypeSnippet, "", shared.Title, opts))
	}

	switch skipped := len(fits) < len(files["files"]); {
	case failed || (saved == 0 && !skipped):
		finish(shareFailed)
	case saved == 0:
		finish(shareTooLarge)
	case skipped:
		finish(sharePartial)
	default:
		finish(shareSaved)
	}
}

// shareTargetSignedOut hands shared text back to the web app, which keeps it while the user signs in
// and then opens it as a new entry. Nothing is stored, and the text stays out of the URL, where logs
// and browser history would keep it.
func (a *App) shareTargetSignedOut(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSignedOutShare)
	values := map[string]string{}
	files := false
	if mr, err := r.MultipartReader(); err == nil {
		// Browsers send the text fields before the files, so stop at the first file or error.
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			if part.FileName() != "" {
				files = true
				break
			}
			b, err := io.ReadAll(part)
			if err != nil {
				break
			}
			values[part.FormName()] = string(b)
		}
	} else if err := r.ParseForm(); err == nil {
		for _, k := range []string{"title", "text", "url"} {
			values[k] = r.PostFormValue(k)
		}
	}
	shared := newSharedText(values["title"], values["text"], values["url"])
	shared.Files = files

	data, err := json.Marshal(shared) // escapes <, > and &, so it cannot end the script element
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Browsers never run a script of this type; the web app reads it as data.
	tag := append([]byte(`<script type="application/json" id="stash-shared">`), data...)
	tag = append(tag, "</script></head>"...)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(bytes.Replace(a.indexHTML, []byte("</head>"), tag, 1))
}
