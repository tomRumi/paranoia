package gate

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/store/dbtest"
)

// heldCI is the real connector on a host with no CI runner: while hold is set, the checks read as still running, so the first card stays at Publish long enough to be seen holding
// the turn. Every other answer, the merges and their refusals included, is Forgejo's own.
type heldCI struct {
	liveCode
	hold *atomic.Bool
}

func (h heldCI) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	if !h.hold.Load() || verb != "merge" && verb != "ci_status" {
		return h.liveCode.Call(ctx, project, verb, in)
	}
	raw, err := h.liveCode.Call(ctx, project, "ci_status", in)
	var ci map[string]any
	if err != nil || json.Unmarshal(raw, &ci) != nil {
		return raw, err
	}
	ci["state"] = "pending"
	if verb == "merge" {
		return json.Marshal(map[string]any{"result": "ci_not_green", "ci": ci, "url": ci["url"], "detail": "held by the test"})
	}
	return json.Marshal(ci)
}

// PAR-132 against a real Forgejo: two approved cards whose branches both lack the newest main are published one after the other. Run by ci/features/publish/queue-forgejo.sh,
// which makes the throwaway Forgejo and the empty repository (no workflows, no branch protection).
func TestTwoApprovedCardsArePublishedOnARealForgejo(t *testing.T) {
	dbtest.Parallel(t)
	url, repo, tok := os.Getenv("AO_TEST_QUEUE_FORGEJO_URL"), os.Getenv("AO_TEST_QUEUE_FORGEJO_REPO"), os.Getenv("AO_TEST_QUEUE_FORGEJO_TOKEN")
	if url == "" || repo == "" || tok == "" {
		t.Skip("no scratch Forgejo (ci/features/publish/queue-forgejo.sh)")
	}
	root := t.TempDir()
	os.Chmod(root, 0o755)
	exe, _ := os.ReadFile("../../../connectors/forgejo/connector")
	os.MkdirAll(filepath.Join(root, "forgejo"), 0o755)
	os.WriteFile(filepath.Join(root, "forgejo", "connector"), exe, 0o755)
	lc := liveCode{r: &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}, cfg: map[string]any{"forgejo_url": url, "repo": repo, "timeout_seconds": 60}, sec: map[string]string{"FORGEJO_TOKEN": tok}}
	hold := &atomic.Bool{}
	w := NewWorld(t, Options{WipLimit: 4, MaxAgents: 4})
	raw, err := lc.Call(w.Ctx, Project, "manifest", nil)
	var mf connector.Manifest
	if err != nil || json.Unmarshal(raw, &mf) != nil || mf.Git == nil {
		t.Fatalf("the manifest's git: %v %s", err, raw)
	}
	w.Conn = heldCI{lc, hold}
	w.Br = &gitsync.Store{Script: abs(t, "../../../ops/git/gitsync.sh"), Dir: t.TempDir(), Remote: func(context.Context, string) (gitsync.Remote, bool, error) {
		return gitsync.Remote{URL: mf.Git.URL, Base: mf.Git.Base, Token: tok}, true, nil
	}}
	w.Restart()
	api := func(method, path string, body any) []byte {
		t.Helper()
		sent, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, url+"/api/v1/repos/"+repo+path, bytes.NewReader(sent))
		req.Header.Set("Authorization", "token "+tok)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer res.Body.Close()
		var got bytes.Buffer
		got.ReadFrom(res.Body)
		if res.StatusCode >= 300 {
			t.Fatalf("%s %s: HTTP %d %s", method, path, res.StatusCode, got.String())
		}
		return got.Bytes()
	}
	// headOf is the commit a card's branch is at on the host, "" when it has none yet: a run is given that commit (WakeSpec.Head), and Publish merges only one that was judged (PAR-174).
	headOf := func(card string) string {
		req, _ := http.NewRequest("GET", url+"/api/v1/repos/"+repo+"/branches/card/"+card, nil)
		req.Header.Set("Authorization", "token "+tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return ""
		}
		defer res.Body.Close()
		var b struct {
			Commit struct {
				ID string `json:"id"`
			} `json:"commit"`
		}
		json.NewDecoder(res.Body).Decode(&b)
		return b.Commit.ID
	}
	w.FL.HeadOf = func(s contract.WakeSpec) string { return headOf(s.CardKey) }
	write := func(branch, file, text string) {
		t.Helper()
		api("POST", "/contents/"+file, map[string]any{"branch": branch, "message": file, "content": base64.StdEncoding.EncodeToString([]byte(text))})
	}
	commit := func(branch, file string) {
		t.Helper()
		write(branch, file, file+"\n")
	}
	// PAR-243: main marks its numbered files, and the two cards take the same number
	write("main", ".gitattributes", "migrations/*.sql numbered\n")
	// card brings a card to the owner's gate with one commit on its branch, made while its Implement step runs.
	card := func(title, file string) int64 {
		id := w.NewCard(title)
		w.WalkTo(id, "n8", "running")
		commit("card/"+cardKeyOf(w, id), file)
		w.WalkTo(id, "n15", "waiting_gate")
		return id
	}
	a, b := card("first", "migrations/0001_first.sql"), card("second", "migrations/0001_second.sql")
	commit("main", "newer-on-main.txt") // both branches now lack the newest main

	// the host itself, asked to merge a branch that lacks main's newest commit, is read as a moved base
	lc.Call(w.Ctx, Project, "mr_open", map[string]any{"card": cardKeyOf(w, b), "title": "second"})
	raw, err = lc.Call(w.Ctx, Project, "merge", map[string]any{"card": cardKeyOf(w, b), "sha": headOf(cardKeyOf(w, b))})
	if err != nil || !strings.Contains(string(raw), `"base_moved"`) {
		t.Fatalf("a merge at a moved base: %v %s", err, raw)
	}

	hold.Store(true)
	approve(t, w, a, b)
	look(w, b)
	if v, want := w.View(b), "Waiting for "+cardKeyOf(w, a)+" to be published"; v.Detail != want {
		t.Fatalf("the second card: %+v, want %q (first: %+v)", v, want, w.View(a))
	}
	hold.Store(false)
	merged := func(id int64) bool {
		return w.Int(`SELECT count(*) FROM ao.effects WHERE kind='publish' AND status='done' AND card_id=$1`, id) == 1
	}
	for end := time.Now().Add(3 * time.Minute); !merged(a) || !merged(b); {
		if time.Now().After(end) {
			t.Fatalf("not published: first %+v, second %+v", w.View(a), w.View(b))
		}
		look(w, a)
		look(w, b)
		time.Sleep(2 * time.Second)
	}
	for _, f := range []string{"migrations/0001_first.sql", "migrations/0002_second.sql", "newer-on-main.txt"} {
		api("GET", "/contents/"+f+"?ref=main", nil)
	}
	if words := w.Str(`SELECT string_agg(summary, ' ') FROM ao.history WHERE card_id=$1 AND action='connector.updated'`, b); !strings.Contains(words, "migrations/0001_second.sql is now migrations/0002_second.sql") {
		t.Fatalf("the second card does not name its renamed file: %q", words)
	}
	for _, id := range []int64{a, b} {
		if n := w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='connector.updated'`, id); n < 1 {
			t.Fatalf("card %s does not say it was brought up to date", cardKeyOf(w, id))
		}
	}
}
