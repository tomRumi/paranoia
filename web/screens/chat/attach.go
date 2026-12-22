package chat

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	pkgchat "agent_orchestrator/pkg/chat"
)

// PicVM is a picture of a message as drawn: a thumbnail that opens the picture. It is served by the artifacts route (web/screens/work: a picture inline, nothing runnable).
type PicVM struct{ Href, Name string }

// pics are the pictures of a message as drawn.
func pics(as []pkgchat.Attachment) []PicVM {
	var out []PicVM
	for _, a := range as {
		out = append(out, PicVM{Href: "/artifacts/" + a.SHA, Name: a.Name})
	}
	return out
}

// maxUpload is the cap of one picture: the card attachments' (store.Cards.MaxFile), which a chat shares; the default when this app has no store of its own (tests).
func (c *C) maxUpload() int64 {
	if c.Chats.Files != nil {
		return c.Chats.Files.MaxUpload()
	}
	return 10 << 20
}

// post reads the send form and sends the message: the text, the key, and the pictures of the file field. The body is bounded by what one message may carry (MaxImages pictures of max bytes,
// and room for the text); a form without files may be sent plain.
func (c *C) post(w http.ResponseWriter, r *http.Request, by, chatID int64) error {
	ups, err := uploads(w, r, c.maxUpload())
	if err != nil {
		return err
	}
	_, _, err = c.Chats.Send(r.Context(), chatID, by, r.FormValue("key"), r.FormValue("text"), ups...)
	return err
}

// uploads reads the files of the form's "file" field. A file field left empty is none.
func uploads(w http.ResponseWriter, r *http.Request, max int64) ([]pkgchat.Upload, error) {
	r.Body = http.MaxBytesReader(w, r.Body, int64(pkgchat.MaxImages)*max+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var big *http.MaxBytesError
		switch {
		case errors.Is(err, http.ErrNotMultipart):
			return nil, nil
		case errors.As(err, &big):
			return nil, fmt.Errorf("the pictures are too large together: at most %d pictures of %d MB each", pkgchat.MaxImages, max>>20)
		}
		return nil, fmt.Errorf("the message could not be read: %v", err)
	}
	var ups []pkgchat.Upload
	for _, fh := range r.MultipartForm.File["file"] {
		if fh.Filename == "" {
			continue
		}
		fh := fh
		ups = append(ups, pkgchat.Upload{Name: fh.Filename, Size: fh.Size, Open: func() (io.ReadCloser, error) { return fh.Open() }})
	}
	return ups, nil
}
