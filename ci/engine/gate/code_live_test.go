package gate

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/store/dbtest"
)

// liveCode is the engine's connector as production has it for a code project: the Forgejo connector run by pkg/connector's Runner with the project's config and token.
type liveCode struct {
	r   *connector.Runner
	cfg map[string]any
	sec map[string]string
}

func (l liveCode) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	return l.r.Run(ctx, "forgejo", project, verb, in, l.cfg, l.sec)
}

// TestLiveCodeProject runs the engine with the real Forgejo connector against a THROWAWAY repository on a real Forgejo with its runner (the env of pkg/connector TestLiveForgejo:
// AO_TEST_FORGEJO_URL, AO_TEST_FORGEJO_REPO, FORGEJO_TOKEN, AO_TEST_GIT_IMAGE; skipped without them). The repository's main must carry a CI workflow that passes.
//
// A plain card: the Implement step opens its branch on Forgejo; the agent's commit reaches it through gitsync, whose address is the connector manifest's "git" (what the broker's
// /git route serves); after the publish gate the engine opens the merge request, waits for its CI, records it as ci_run and merges fast-forward. A card that changes a fence path:
// green CI, then one owner notice with the link, nothing merged.
func TestLiveCodeProject(t *testing.T) {
	dbtest.Parallel(t)
	url, repo, tok, img := os.Getenv("AO_TEST_FORGEJO_URL"), os.Getenv("AO_TEST_FORGEJO_REPO"), os.Getenv("FORGEJO_TOKEN"), os.Getenv("AO_TEST_GIT_IMAGE")
	if url == "" || repo == "" || tok == "" || img == "" {
		t.Skip("no live Forgejo (AO_TEST_FORGEJO_URL, AO_TEST_FORGEJO_REPO, FORGEJO_TOKEN, AO_TEST_GIT_IMAGE)")
	}
	root := t.TempDir()
	os.Chmod(root, 0o755)
	exe, _ := os.ReadFile("../../../connectors/forgejo/connector")
	os.MkdirAll(filepath.Join(root, "forgejo"), 0o755)
	os.WriteFile(filepath.Join(root, "forgejo", "connector"), exe, 0o755)
	lc := liveCode{r: &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}, cfg: map[string]any{"forgejo_url": url, "repo": repo, "timeout_seconds": 60}, sec: map[string]string{"FORGEJO_TOKEN": tok}}
	w := NewWorld(t, Options{})
	w.Conn = lc
	w.Restart()
	w.X(`UPDATE ao.projects SET prefix=$1 WHERE slug=$2`, "LE"+time.Now().UTC().Format("01021504"), Project) // card keys no earlier run used: the branches are new
	raw, err := lc.Call(w.Ctx, Project, "manifest", nil)
	var mf connector.Manifest
	if err != nil || json.Unmarshal(raw, &mf) != nil || mf.Git == nil || mf.Git.TokenEnv != "FORGEJO_TOKEN" {
		t.Fatalf("the manifest's git: %v %s", err, raw)
	}
	gs := &gitsync.Store{Script: abs(t, "../../../ops/git/gitsync.sh"), Dir: t.TempDir(), Image: img,
		Remote: func(context.Context, string) (gitsync.Remote, bool, error) {
			return gitsync.Remote{URL: mf.Git.URL, Base: mf.Git.Base, Token: tok}, true, nil
		}}
	keyOf := func(id int64) string {
		return w.Str(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, id)
	}
	// card runs a card to its publish gate, committing change as the agent of its Implement step, approves it and lets the engine work the merge until it stops waiting for CI.
	card := func(title string, change func(work string)) int64 {
		id := w.NewCard(title)
		w.WalkTo(id, "n8", "running")
		key := keyOf(id)
		work := filepath.Join(t.TempDir(), "work")
		os.MkdirAll(work, 0o777)
		os.Chmod(work, 0o777)
		if _, err := gs.Prepare(w.Ctx, Project, key, work, false); err != nil {
			t.Fatalf("prepare %s (the branch the Implement step opened): %v", key, err)
		}
		change(work)
		liveGit(t, work, "add", "-A")
		liveGit(t, work, "commit", "-qm", "card "+key)
		if err := gs.TakeBack(w.Ctx, Project, key, work); err != nil {
			t.Fatalf("take-back %s: %v", key, err)
		}
		w.WalkTo(id, "n15", "waiting_gate")
		if err := w.ApproveGate(id); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(6 * time.Minute); ; {
			w.Drain()
			v := w.View(id)
			t.Logf("%s: %s %s (%s)", key, v.Node, v.State, v.Detail)
			if !strings.Contains(v.Detail, "Waiting for the checks of") || time.Now().After(end) {
				return id
			}
			time.Sleep(10 * time.Second)
			w.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, id)
		}
	}
	ci := func(id int64) string {
		return w.Str(`SELECT coalesce(string_agg(title||' '||coalesce(url,''), '; '),'') FROM ao.evidence WHERE card_id=$1 AND kind='ci_run'`, id)
	}

	plain := card("live plain code card", func(work string) {
		os.WriteFile(filepath.Join(work, "live-engine-"+time.Now().UTC().Format("150405")+".txt"), []byte("engine\n"), 0o644)
	})
	if st := w.Str(`SELECT status FROM ao.effects WHERE kind='publish' AND card_id=$1`, plain); st != "done" || !strings.HasPrefix(ci(plain), "CI success for ") {
		t.Fatalf("the plain card: publish %q, ci_run %q, %s", st, ci(plain), w.Str(`SELECT coalesce(state_detail,'') FROM ao.cards WHERE id=$1`, plain))
	}
	t.Logf("plain card merged: %s; %s", w.Str(`SELECT output::text FROM ao.effects WHERE kind='publish' AND card_id=$1`, plain), ci(plain))

	fence := card("live fence code card", func(work string) {
		f := filepath.Join(work, "ops", "deploy.sh")
		os.MkdirAll(filepath.Dir(f), 0o755)
		old, _ := os.ReadFile(f)
		os.WriteFile(f, append(old, []byte("# live engine fence card\n")...), 0o644)
	})
	v := w.View(fence)
	item := w.Str(`SELECT coalesce(string_agg(title||' | '||coalesce(sub,'')||' | '||body, ';'),'') FROM ao.inbox_items WHERE card_id=$1 AND kind='notice' AND status='open'`, fence)
	if !strings.Contains(v.Detail, "Waiting for the owner to merge") || !strings.Contains(item, "/pulls/") || !strings.Contains(item, "protected") {
		t.Fatalf("the fence card: %s (%s); notice %q", v.State, v.Detail, item)
	}
	t.Logf("fence card: %s; notice %q; %s", v.Detail, item, ci(fence))
}

func abs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// liveGit is the test playing the agent in its /work (test code: the product never runs git there).
func liveGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "core.hooksPath=/dev/null", "-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
