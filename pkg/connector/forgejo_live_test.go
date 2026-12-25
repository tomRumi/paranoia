package connector

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/gitsync"
)

// TestLiveForgejo runs the code profile end to end on a real Forgejo with its runner: AO_TEST_FORGEJO_URL (the instance's address), AO_TEST_FORGEJO_REPO (owner/name of a
// THROWAWAY repository whose main this test merges into, protected like a project's main: merge whitelist with the bot, required check "smoke / vet-build (push)", the fence
// as protected file patterns) and FORGEJO_TOKEN (the bot's token, in the environment only). Skipped without them; AO_TEST_GIT_IMAGE as for pkg/gitsync.
//
// The card's commits reach Forgejo the way they will in the product: gitsync Prepare (pull), the test plays the agent in /work, TakeBack (push). A plain card: branch_open, mr_open,
// ci_status waits for its Actions run, merge fast-forwards. A card touching a fence path: green CI, then merge answers needs_owner with the link and nothing is merged.
func TestLiveForgejo(t *testing.T) {
	url, repo, tok, img := os.Getenv("AO_TEST_FORGEJO_URL"), os.Getenv("AO_TEST_FORGEJO_REPO"), os.Getenv("FORGEJO_TOKEN"), os.Getenv("AO_TEST_GIT_IMAGE")
	if url == "" || repo == "" || tok == "" || img == "" {
		t.Skip("no live Forgejo (AO_TEST_FORGEJO_URL, AO_TEST_FORGEJO_REPO, FORGEJO_TOKEN, AO_TEST_GIT_IMAGE)")
	}
	r := installExe(t, forgejoExe, "forgejo")
	cfg := map[string]any{"forgejo_url": url, "repo": repo, "timeout_seconds": 60}
	sec := map[string]string{"FORGEJO_TOKEN": tok}
	call := func(verb string, in map[string]any) map[string]any {
		t.Helper()
		out, err := r.Run(context.Background(), "forgejo", "live", verb, in, cfg, sec)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		if strings.Contains(string(out), tok) {
			t.Fatalf("%s: the answer carries the token", verb)
		}
		t.Logf("%s %v -> %s", verb, in, out)
		var m map[string]any
		json.Unmarshal(out, &m)
		return m
	}
	if h := call("health", nil); h["ok"] != true {
		t.Fatalf("health: %v", h)
	}
	gs := &gitsync.Store{Script: mustAbs(t, "../../ops/git/gitsync.sh"), Dir: t.TempDir(), Image: img,
		Remote: func(context.Context, string) (gitsync.Remote, bool, error) {
			return gitsync.Remote{URL: strings.TrimRight(url, "/") + "/" + repo + ".git", Token: tok}, true, nil
		}}
	stamp := time.Now().UTC().Format("0102-150405")
	// agentCommits plays the agent: the card's clone from gitsync, a change, a commit on the card's branch, the take-back that pushes it.
	agentCommits := func(card string, change func(work string)) {
		t.Helper()
		work := filepath.Join(t.TempDir(), "work")
		os.MkdirAll(work, 0o777)
		os.Chmod(work, 0o777)
		if _, err := gs.Prepare(context.Background(), "live", card, work, false); err != nil {
			t.Fatalf("prepare %s: %v", card, err)
		}
		change(work)
		hostGit(t, work, "add", "-A")
		hostGit(t, work, "commit", "-qm", "card "+card)
		if err := gs.TakeBack(context.Background(), "live", card, work); err != nil {
			t.Fatalf("take-back %s: %v", card, err)
		}
	}
	waitCI := func(card string) map[string]any {
		t.Helper()
		for end := time.Now().Add(6 * time.Minute); ; time.Sleep(10 * time.Second) {
			c := call("ci_status", map[string]any{"card": card})
			if c["state"] != CIPending || time.Now().After(end) {
				return c
			}
		}
	}

	// withCI writes the repository's CI into the card when main has none yet (the required check's name: workflow smoke, job vet-build); run is its one step.
	withCI := func(w, run string) {
		wf := filepath.Join(w, ".github", "workflows", "smoke.yml")
		if _, err := os.Stat(filepath.Join(w, ".forgejo", "workflows")); err == nil {
			return
		}
		if _, err := os.Stat(wf); err == nil && run == "true" {
			return
		}
		os.MkdirAll(filepath.Dir(wf), 0o755)
		os.WriteFile(wf, []byte("name: smoke\non: push\njobs:\n  vet-build:\n    runs-on: docker\n    steps:\n      - run: "+run+"\n"), 0o644)
	}

	red := "LT-" + stamp + "-red" // its CI fails: merge must not even ask Forgejo
	call("branch_open", map[string]any{"card": red})
	agentCommits(red, func(w string) { withCI(w, "exit 1") })
	call("mr_open", map[string]any{"card": red, "title": "live test, red CI"})
	if c := waitCI(red); c["state"] != CIRed {
		t.Fatalf("the red card's CI: %v", c)
	}
	if m := call("merge", map[string]any{"card": red, "sha": waitCI(red)["sha"]}); m["result"] != CINotGreen {
		t.Fatalf("merge of a red card: %v", m)
	}

	plain := "LT-" + stamp + "-plain"
	b := call("branch_open", map[string]any{"card": plain})
	if b["created"] != true || call("branch_open", map[string]any{"card": plain})["sha"] != b["sha"] {
		t.Fatalf("branch_open twice: %v", b)
	}
	agentCommits(plain, func(w string) {
		withCI(w, "true")
		os.WriteFile(filepath.Join(w, "live-"+plain+".txt"), []byte(plain+"\n"), 0o644)
	})
	mr := call("mr_open", map[string]any{"card": plain, "title": "live test"})
	if mr["created"] != true || call("mr_open", map[string]any{"card": plain})["number"] != mr["number"] {
		t.Fatalf("mr_open twice: %v", mr)
	}
	if c := waitCI(plain); c["state"] != CIGreen {
		t.Fatalf("the plain card's CI: %v", c)
	}
	m := call("merge", map[string]any{"card": plain, "sha": mr["sha"]})
	if m["result"] != Merged {
		t.Fatalf("merge of the plain card: %v", m)
	}
	if again := call("merge", map[string]any{"card": plain, "sha": mr["sha"]}); again["result"] != Merged || again["already"] != true {
		t.Errorf("merge asked again: %v", again)
	}

	fence := "LT-" + stamp + "-fence"
	call("branch_open", map[string]any{"card": fence})
	agentCommits(fence, func(w string) {
		f := filepath.Join(w, "ops", "deploy.sh")
		os.MkdirAll(filepath.Dir(f), 0o755)
		old, _ := os.ReadFile(f)
		os.WriteFile(f, append(old, []byte("# "+fence+"\n")...), 0o644)
	})
	mr = call("mr_open", map[string]any{"card": fence, "title": "live test, fence path"})
	if c := waitCI(fence); c["state"] != CIGreen {
		t.Fatalf("the fence card's CI: %v", c)
	}
	m = call("merge", map[string]any{"card": fence, "sha": mr["sha"]})
	if m["result"] != NeedsOwner || m["url"] != mr["url"] {
		t.Fatalf("merge of a fence card: %v (want needs_owner with %v)", m, mr["url"])
	}
	if c := call("ci_status", map[string]any{"card": fence}); c["url"] != mr["url"] {
		t.Errorf("after needs_owner the request is still open: %v", c)
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// hostGit is the test playing an agent in its /work (test code, not the product: the product never runs git there).
func hostGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "core.hooksPath=/dev/null", "-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
