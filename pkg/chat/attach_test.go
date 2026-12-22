package chat_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store"
)

var png = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xfc\xff\x9f\xa1\x1e\x00\x07\x82\x02\x7f=\xc8H\xef\x00\x00\x00\x00IEND\xaeB`\x82")

func up(name string, b []byte) chat.Upload {
	return chat.Upload{Name: name, Size: int64(len(b)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }}
}

// attachSite is a chat of the owner with the deputy-owner, a launcher that renders as the walls do, and the artifact store of the cards.
func attachSite(t *testing.T) (context.Context, *chat.Chats, *fake, int64, int64) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "I see it."}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}, Files: &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, cs, f, id, owner
}

// A picture sent with a message is stored once in the artifact store, linked to the message, and reaches the turn's run as /inbox/attachments/<n>.<ext>, named in the message; the thread
// lists it with the message. A model that sees pictures is given the file.
func TestAPictureReachesTheRunsInboxAndIsListedWithTheMessage(t *testing.T) {
	ctx, cs, f, id, owner := attachSite(t)
	m, dup, err := cs.Send(ctx, id, owner, "k1", "What is wrong here?", up("Screen Shot.PNG", png), up("again.png", png))
	if err != nil || dup {
		t.Fatal(err, dup)
	}
	cs.Wait()
	if string(f.files["inbox/attachments/1.png"]) != string(png) || string(f.files["inbox/attachments/2.png"]) != string(png) {
		t.Fatalf("the run's inbox lacks the pictures: %v", f.files)
	}
	if len(f.msgs) != 1 || !strings.HasPrefix(f.msgs[0], "What is wrong here?") || !strings.Contains(f.msgs[0], "/inbox/attachments/1.png, /inbox/attachments/2.png") {
		t.Errorf("the message names the paths: %q", f.msgs)
	}
	ms, err := cs.Messages(ctx, id)
	if err != nil || len(ms) != 2 || ms[0].ID != m || len(ms[0].Attachments) != 2 || ms[0].Attachments[0].Name != "Screen Shot.PNG" || ms[0].Attachments[0].Mime != "image/png" || len(ms[0].Attachments[0].SHA) != 64 || ms[0].Attachments[1].N != 2 {
		t.Fatalf("thread %+v %v", ms, err)
	}
	if again, dup, _ := cs.Send(ctx, id, owner, "k1", "What is wrong here?", up("x.png", png)); !dup || again != m {
		t.Errorf("a double send is the same message: %d %v", again, dup)
	}
	if ms, _ = cs.Messages(ctx, id); len(ms[0].Attachments) != 2 {
		t.Errorf("a double send adds no picture: %+v", ms[0].Attachments)
	}
	var art int
	cs.R.DB.QueryRow(ctx, `SELECT count(*) FROM ao.artifacts`).Scan(&art)
	if art != 1 {
		t.Errorf("the same bytes are one artifact: %d", art)
	}
}

// A picture alone is a message; a model without vision is given no file and the turn is told why.
func TestAPictureAloneIsAMessageAndAModelWithoutVisionIsToldItCannotSee(t *testing.T) {
	ctx, cs, f, id, owner := attachSite(t)
	cs.R.DB.Exec(ctx, `UPDATE ao.provider_models SET vision=false WHERE model='claude-opus-5-5'`)
	if _, _, err := cs.Send(ctx, id, owner, "k1", "  ", up("a.png", png)); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	if len(f.files) == 0 || len(f.msgs) != 1 {
		t.Fatalf("the turn did not run: %v %v", f.msgs, f.files)
	}
	for k := range f.files {
		if strings.HasPrefix(k, "inbox/attachments/") {
			t.Errorf("a model that cannot see was handed %s", k)
		}
	}
	if !strings.Contains(f.msgs[0], "claude-opus-5-5") || !strings.Contains(f.msgs[0], "cannot see") || strings.Contains(f.msgs[0], "/inbox/attachments") {
		t.Errorf("the turn says why there is no picture: %q", f.msgs[0])
	}
	ms, _ := cs.Messages(ctx, id)
	if len(ms[0].Attachments) != 1 {
		t.Errorf("the owner still sees what was sent: %+v", ms[0])
	}
}

// Nothing is stored for a message that breaks a bound: pictures only (by the bytes, not the name), at most MaxImages, none over the file cap, and no pictures when the app has no store.
func TestABadPictureStoresNothingAndStartsNoTurn(t *testing.T) {
	ctx, cs, f, id, owner := attachSite(t)
	many := make([]chat.Upload, chat.MaxImages+1)
	for i := range many {
		many[i] = up("a.png", png)
	}
	for name, ups := range map[string][]chat.Upload{
		"a PDF":     {up("a.png", []byte("%PDF-1.4\n%....\n"))},
		"an svg":    {up("a.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`))},
		"too many":  many,
		"too large": {up("big.png", append(append([]byte{}, png...), make([]byte, 2<<20)...))},
		"empty":     {up("e.png", nil)},
	} {
		if _, _, err := cs.Send(ctx, id, owner, "k-"+name, "look", ups...); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, _, err := cs.Send(ctx, id, owner, "k-none", "look", up("a.png", png), up("b.pdf", []byte("%PDF-1.4\n"))); err == nil || !strings.Contains(err.Error(), "b.pdf") {
		t.Errorf("a bad file among good ones names itself: %v", err)
	}
	cs.Wait()
	var msgs, atts, arts int
	cs.R.DB.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.messages), (SELECT count(*) FROM ao.message_attachments), (SELECT count(*) FROM ao.artifacts)`).Scan(&msgs, &atts, &arts)
	if msgs != 0 || atts != 0 || arts != 0 || len(f.started) != 0 {
		t.Errorf("a refused message leaves messages %d, pictures %d, artifacts %d, runs %d", msgs, atts, arts, len(f.started))
	}
	bare := &chat.Chats{R: cs.R}
	if _, _, err := bare.Send(ctx, id, owner, "k-bare", "look", up("a.png", png)); err == nil || !strings.Contains(err.Error(), "pictures") {
		t.Errorf("an app with no picture store says so: %v", err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k-empty", ""); err == nil {
		t.Error("no text and no picture is no message")
	}
}
