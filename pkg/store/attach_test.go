package store_test

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

var png1x1 = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xfc\xff\x9f\xa1\x1e\x00\x07\x82\x02\x7f=\xc8H\xef\x00\x00\x00\x00IEND\xaeB`\x82")

// Server-side limits for attachments (design 20, artifacts): the type comes from the bytes, never from what the browser says it is; size is bounded.
func TestAttachChecksTheBytesNotTheBrowsersWord(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','u') RETURNING id`).Scan(&actor)
	var wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	cards := &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", By: 1})
	if err != nil {
		t.Fatal(err)
	}
	attach := func(name, claimed string, b []byte) (string, error) {
		return cards.AttachDetected(ctx, key, name, claimed, bytes.NewReader(b), 1)
	}
	if mime, err := attach("shot.png", "text/plain", png1x1); err != nil || mime != "image/png" {
		t.Errorf("a real PNG the browser called text/plain must be stored as image/png: %q %v", mime, err)
	}
	for _, c := range []struct{ name, claimed, body string }{
		{"evil.png", "image/png", "<html><script>alert(1)</script></html>"},
		{"evil.svg", "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`},
		{"prog", "application/octet-stream", "\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00"},
	} {
		if _, err := attach(c.name, c.claimed, []byte(c.body)); err == nil {
			t.Errorf("%s (%s) was accepted", c.name, c.claimed)
		} else if _, ok := err.(store.ErrInput); !ok || !strings.Contains(err.Error(), "type") {
			t.Errorf("%s: the refusal must be words about the type: %v", c.name, err)
		}
	}
	if _, err := attach("big.png", "image/png", append(append([]byte{}, png1x1...), make([]byte, 2<<20)...)); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a file over the limit: %v", err)
	}
	if mime, err := attach("notes.txt", "application/x-whatever", []byte("plain notes\n")); err != nil || !strings.HasPrefix(mime, "text/plain") {
		t.Errorf("plain text is allowed: %q %v", mime, err)
	}
	if mime, err := attach("a.pdf", "application/pdf", []byte("%PDF-1.4\n%....\n")); err != nil || mime != "application/pdf" {
		t.Errorf("a PDF is allowed (served as a download): %q %v", mime, err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.evidence WHERE kind='attachment'`).Scan(&n)
	if n != 3 {
		t.Errorf("only the three good files are stored, got %d", n)
	}
}

// The Inbox rule of migration 0004 also repairs what the old code left behind: requests about a card that is not at that gate (or not blocked) any more.
func TestMigrationRepairsStaleInboxItems(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor, wf, proj, card, card2 int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','u') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	proj = dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	pool.QueryRow(ctx, `INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,state) VALUES ($1,1,'idle but asked','backlog',$2,'idle') RETURNING id`, proj, actor).Scan(&card)
	pool.QueryRow(ctx, `INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,state,engine_node) VALUES ($1,2,'waits at n4','build',$2,'waiting_gate','n4') RETURNING id`, proj, actor).Scan(&card2)
	for _, q := range []struct {
		key, kind string
		card      int64
		node      *string
	}{{"k1", "approval", card, ptr("n4")}, {"k2", "failure", card, nil}, {"k3", "approval", card2, ptr("n4")}} {
		if _, err := pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,gate_node_id,from_actor,title) VALUES ($1,$2,$3,$4,$5,'t')`, q.key, q.kind, q.card, q.node, actor); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `SELECT ao.repair_inbox_in_step()`); err != nil {
		t.Fatal(err)
	}
	var open []string
	rows, _ := pool.Query(ctx, `SELECT idempotency_key FROM ao.inbox_items WHERE status='open' ORDER BY 1`)
	for rows.Next() {
		var k string
		rows.Scan(&k)
		open = append(open, k)
	}
	rows.Close()
	if strings.Join(open, ",") != "k3" {
		t.Fatalf("after the repair only the request of the card that waits at its gate stays open, got %v", open)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action IN ('gate.withdrawn','inbox.closed')`).Scan(&n)
	if n != 2 {
		t.Fatalf("each repair leaves a history row: %d", n)
	}
}

func ptr(s string) *string { return &s }

// Chat pictures use the card attachments' own store (content-addressed files, ao.artifacts, the sniff of the bytes, the same size cap) and allow pictures only: a PDF or a text file,
// fine on a card, is refused, and so is anything that could run in a browser.
func TestPutImageStoresPicturesOnlyByTheirBytes(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	cards := &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}
	art, mime, err := cards.PutImage(ctx, "paste.txt", bytes.NewReader(png1x1))
	if err != nil || mime != "image/png" || art == 0 {
		t.Fatalf("a PNG named .txt is a PNG: %d %q %v", art, mime, err)
	}
	var sha string
	pool.QueryRow(ctx, `SELECT sha256 FROM ao.artifacts WHERE id=$1`, art).Scan(&sha)
	if _, err := os.Stat(cards.Path(sha)); err != nil {
		t.Errorf("the file is in the artifact store: %v", err)
	}
	if again, _, err := cards.PutImage(ctx, "other.png", bytes.NewReader(png1x1)); err != nil || again != art {
		t.Errorf("the same bytes are the same artifact: %d %d %v", again, art, err)
	}
	for _, c := range []struct{ name, body string }{
		{"a.pdf", "%PDF-1.4\n%....\n"},
		{"notes.png", "plain notes\n"},
		{"evil.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`},
		{"evil.png", "<html><script>alert(1)</script></html>"},
	} {
		if _, _, err := cards.PutImage(ctx, c.name, strings.NewReader(c.body)); err == nil || !strings.Contains(err.Error(), "type") {
			t.Errorf("%s is not a picture and must be refused in words about the type: %v", c.name, err)
		}
	}
	if _, _, err := cards.PutImage(ctx, "big.png", bytes.NewReader(append(append([]byte{}, png1x1...), make([]byte, 2<<20)...))); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a picture over the cap: %v", err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.artifacts`).Scan(&n)
	if n != 1 {
		t.Errorf("a refused file leaves no artifact: %d", n)
	}
	if err := cards.CheckImage("a.pdf", 10, []byte("%PDF-1.4\n")); err == nil {
		t.Error("CheckImage lets a PDF through")
	}
	if err := cards.CheckImage("a.png", 2<<20, png1x1); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("CheckImage on size: %v", err)
	}
	if err := cards.CheckImage("a.png", int64(len(png1x1)), png1x1); err != nil {
		t.Errorf("CheckImage on a PNG: %v", err)
	}
}
