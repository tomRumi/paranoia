package chat

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pkgchat "agent_orchestrator/pkg/chat"
)

var sha1 = strings.Repeat("ab", 32)

// The composer takes pictures: an attach button (file input, pictures only), the paste handler's target and the list of what is picked, sent as one multipart form with the text. The
// thread shows each sent picture as a small thumbnail that opens the full picture; a message of pictures alone draws no empty bubble.
func TestTheComposerTakesPicturesAndTheThreadShowsThumbnails(t *testing.T) {
	ms := Msgs([]pkgchat.Message{
		{ID: 1, Role: "user", Body: "What is wrong here?", RunID: 7, Attachments: []pkgchat.Attachment{{N: 1, Name: "shot.png", Mime: "image/png", SHA: sha1}}},
		{ID: 2, Role: "agent", Body: "The button is hidden.", RunID: 7},
		{ID: 3, Role: "user", RunID: 8, Attachments: []pkgchat.Attachment{{N: 1, Name: "b<i>.jpg", Mime: "image/jpeg", SHA: sha1}}},
	})
	body := string(Page(Templates(), ThreadVM{Agent: "deputy-owner", ChatID: 5, Key: "k-1", Msgs: ms}).Body)
	for _, want := range []string{
		`hx-encoding="multipart/form-data"`, `type="file"`, `name="file"`, `multiple`, `accept="image/png,image/jpeg,image/webp,image/gif"`, `data-pick="#chat-picked"`, `id="attach-file"`,
		`id="chat-picked"`, `aria-label="Attach pictures"`,
		`class="pic" href="/artifacts/` + sha1 + `"`, `<img src="/artifacts/` + sha1 + `" alt="shot.png"`, `alt="b&lt;i&gt;.jpg"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the thread lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, `class="mu-b"></div>`) || strings.Contains(body, "<i>") {
		t.Errorf("a pictures-only message draws an empty bubble, or a file name is not escaped:\n%s", body)
	}
	if n := strings.Count(body, `class="pics"`); n != 2 {
		t.Errorf("one row of thumbnails per message with pictures: %d", n)
	}
	shot(t, "chat-pictures", `<div class="main" style="flex:1;min-height:0;display:flex">`+body+`</div>`)
}

func multipartSend(t *testing.T, fields map[string]string, files map[string][]byte) *http.Request {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	for name, data := range files {
		fw, _ := mw.CreateFormFile("file", name)
		fw.Write(data)
	}
	mw.Close()
	r := httptest.NewRequest("POST", "/chat/a/1", &b)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return r
}

// A send is read as a multipart form (text, key and the files) or as a plain form; the body is bounded by what a message may carry, and a file that is too big is refused in words.
func TestUploadsAreReadFromTheForm(t *testing.T) {
	w := httptest.NewRecorder()
	r := multipartSend(t, map[string]string{"key": "k", "text": "hi"}, map[string][]byte{"a.png": []byte("AAA"), "": nil})
	ups, err := uploads(w, r, 1<<20)
	if err != nil || len(ups) != 1 || ups[0].Name != "a.png" || ups[0].Size != 3 {
		t.Fatalf("one upload (a file field left empty is none): %+v %v", ups, err)
	}
	if got := r.FormValue("text"); got != "hi" {
		t.Errorf("the text of a multipart form: %q", got)
	}
	f, _ := ups[0].Open()
	if b, _ := io.ReadAll(f); string(b) != "AAA" {
		t.Errorf("the upload opens its bytes: %q", b)
	}
	plain := httptest.NewRequest("POST", "/chat/a/1", strings.NewReader("key=k&text=hi"))
	plain.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if ups, err := uploads(httptest.NewRecorder(), plain, 1<<20); err != nil || len(ups) != 0 || plain.FormValue("text") != "hi" {
		t.Errorf("a plain form has no upload: %v %v", ups, err)
	}
	big := multipartSend(t, map[string]string{"key": "k"}, map[string][]byte{"big.png": make([]byte, 7<<20)})
	if _, err := uploads(httptest.NewRecorder(), big, 1<<20); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("a message over the bound is refused in words: %v", err)
	}
}
