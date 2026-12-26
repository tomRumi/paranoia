package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// A send the server took but the browser was told failed leaves the form with its key. Sent again as it was, it is the same message; edited, it must not pass as sent.
func TestARepeatedKeyWithAnotherTextIsNotCountedAsSent(t *testing.T) {
	x := newLife(t)
	id := x.start("k1", "First")
	if _, dup, err := x.cs.Start(x.ctx, "deputy-owner", x.owner, "k1", "First"); err != nil || !dup {
		t.Errorf("the same first message again: %v %v", dup, err)
	}
	got, _, err := x.cs.Start(x.ctx, "deputy-owner", x.owner, "k1", "First, edited")
	if !errors.Is(err, chat.ErrChanged) || got != id {
		t.Errorf("an edited first message: session %d, %v", got, err)
	}
	if _, _, err := x.cs.Send(x.ctx, id, x.owner, "k2", "Second", up("a.png", png)); err != nil {
		t.Fatal(err)
	}
	x.cs.Wait()
	if _, dup, err := x.cs.Send(x.ctx, id, x.owner, "k2", "Second", up("a.png", png)); err != nil || !dup {
		t.Errorf("the same message again: %v %v", dup, err)
	}
	if _, _, err := x.cs.Send(x.ctx, id, x.owner, "k2", "Second"); !errors.Is(err, chat.ErrChanged) {
		t.Errorf("the message without its picture: %v", err)
	}
	if _, _, err := x.cs.Send(x.ctx, id, x.owner, "k2", "Second, edited", up("a.png", png)); !errors.Is(err, chat.ErrChanged) {
		t.Errorf("an edited message: %v", err)
	}
	if n := x.count(`SELECT count(*) FROM ao.messages WHERE role='user'`); n != 2 {
		t.Errorf("%d messages of the user, want 2", n)
	}
}

// A run can be live with no message waiting for it (a sweep that could not reach it): Stop still ends it, and the session can be ended.
func TestStopEndsARunThatNoMessageWaitsFor(t *testing.T) {
	x := newLife(t)
	id := x.start("k1", "Hello")
	x.exec(`UPDATE ao.runs SET status='running', ended_at=NULL WHERE chat_id=$1`, id)
	if err := x.cs.Stop(x.ctx, id, x.owner); err != nil {
		t.Fatal(err)
	}
	x.cs.Wait()
	if n := x.count(`SELECT count(*) FROM ao.runs WHERE chat_id=$1 AND status IN ('starting','running')`, id); n != 0 {
		t.Errorf("%d runs still live", n)
	}
	if err := x.cs.End(x.ctx, id, x.owner); err != nil {
		t.Error(err)
	}
}

type noPodman struct {
	*fake
	down bool
}

func (n *noPodman) Inventory(ctx context.Context) ([]contract.ContainerInfo, error) {
	if n.down {
		return nil, errors.New("podman does not answer")
	}
	return n.fake.Inventory(ctx)
}

// A sweep that cannot reach podman leaves the run live, and a later one finishes it without touching what this process has made since.
func TestASweepWithoutPodmanIsFinishedLater(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &noPodman{fake: &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}}, down: true}
	r := &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat"}
	insert := func(key string) {
		t.Helper()
		if _, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: key, Agent: "deputy-owner", Mode: "rw"}); err != nil {
			t.Fatal(err)
		}
	}
	status := func(key string) (s string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE run_key=$1`, key).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	insert("chat:9:m1")
	if _, err := r.Sweep(ctx); err == nil || status("chat:9:m1") != "starting" {
		t.Fatalf("without podman: %v, run %s", err, status("chat:9:m1"))
	}
	insert("chat:9:m2")
	f.down = false
	f.inv = []contract.ContainerInfo{{Name: "chat-9-m1", Created: time.Now().Add(-time.Hour)}, {Name: "chat-9-m2", Created: time.Now().Add(time.Second)}}
	if n, err := r.Sweep(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if a, b := status("chat:9:m1"), status("chat:9:m2"); a != "lost" || b != "starting" || len(f.removed) != 1 || f.removed[0] != "chat-9-m1" {
		t.Errorf("old run %s, new run %s, removed %v", a, b, f.removed)
	}
}

func TestAnAnswerTooLongKeepsItsEnd(t *testing.T) {
	s := "The start. " + strings.Repeat("é", 4000) + " The conclusion."
	got := chat.CutMiddle(s, 1000, "[cut]")
	if !strings.HasPrefix(got, "The start.") || !strings.HasSuffix(got, "The conclusion.") || !strings.Contains(got, "[cut]") || len(got) > 1020 || !strings.ContainsRune(got, 'é') || strings.ContainsRune(got, '�') {
		t.Errorf("cut to %d bytes: %q", len(got), got)
	}
	if chat.CutMiddle("short", 1000, "[cut]") != "short" {
		t.Error("a short answer was cut")
	}
}

// Deleting a session takes the web addresses its runs were refused, and a picture that cannot be moved to the trash does not make the delete a failure.
func TestDeleteTakesRefusalsAndSurvivesAStuckPicture(t *testing.T) {
	x := newLife(t)
	id := x.start("k1", "Hello", up("a.png", png))
	var run int64
	x.scan(&run, `SELECT id FROM ao.runs WHERE chat_id=$1`, id)
	x.exec(`INSERT INTO ao.egress_refusals(run_id, at, method, target, result) VALUES ($1, now(), 'CONNECT', 'private.example:443', 'denied')`, run)
	x.exec(`INSERT INTO ao.run_checks(run_id,card_id,command) SELECT $1, id, 'go test' FROM ao.cards LIMIT 1`, run)
	x.cs.R.RunDir = "/dev/null"
	if err := x.cs.Delete(x.ctx, id, x.owner); err != nil {
		t.Error(err)
	}
	if n := x.count(`SELECT count(*) FROM ao.run_checks`); n != 0 {
		t.Errorf("%d check commands stayed", n)
	}
	if n := x.count(`SELECT count(*) FROM ao.egress_refusals`); n != 0 {
		t.Errorf("%d refusals stayed", n)
	}
}

// Only a run a person sits at is told it talks with one.
func TestOnlyAnAttendedRunIsToldItTalksWithAPerson(t *testing.T) {
	ctx := context.Background()
	x := newLife(t)
	id := x.start("k1", "Hello")
	var run int64
	x.scan(&run, `SELECT id FROM ao.runs WHERE chat_id=$1`, id)
	rd := &render.Renderer{Pool: x.cs.R.DB}
	told := func() bool {
		t.Helper()
		var key string
		x.scan(&key, `SELECT run_key FROM ao.runs WHERE id=$1`, run)
		files, err := rd.Render(ctx, contract.WakeSpec{RunKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(files["config/role.md"]), "talking with a person")
	}
	if !told() {
		t.Fatal("a typed turn is not told it talks with a person")
	}
	x.exec(`UPDATE ao.runs SET attended=false WHERE id=$1`, run)
	if told() {
		t.Error("an unattended run is told it talks with a person")
	}
}
