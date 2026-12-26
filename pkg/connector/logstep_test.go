package connector

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// PAR-207: the log step docs/integrations.md prints for a project of its own, run as printed against the stand-in Forgejo, gives ci_log the end of the job's log.
func TestTheDocumentedLogStepPostsWhatCILogReads(t *testing.T) {
	for _, p := range []string{"bash", "curl", "jq"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("needs " + p)
		}
	}
	doc, err := os.ReadFile("../../docs/integrations.md")
	if err != nil {
		t.Fatal(err)
	}
	_, step, ok := strings.Cut(string(doc), "### The log of a red job")
	_, step, ok2 := strings.Cut(step, "```yaml\n")
	step, _, ok3 := strings.Cut(step, "\n```")
	head, script, ok4 := strings.Cut(step, "run: |\n")
	if !ok || !ok2 || !ok3 || !ok4 {
		t.Fatal("docs/integrations.md has no log step")
	}
	exprs := regexp.MustCompile(`\$\{\{ (.*?) \}\}`)
	for _, event := range []string{"push", "pull_request"} {
		t.Run(event, func(t *testing.T) {
			f := newFakeForgejo(t)
			_, call := f.runner(t)
			sha := strings.Repeat("d", 40)
			in := openCard(f, call, "P1-10", sha)
			f.check(sha, "ci.yml / test ("+event+")", "ci.yml", event, "failure")
			// what Forgejo puts in the step's expressions: on pull_request the ref names the request, not the branch
			forge := map[string]string{"forgejo.token": f.token, "forgejo.server_url": f.srv.URL, "forgejo.repository": "o/r", "forgejo.ref_name": "card/P1-10", "forgejo.sha": sha}
			if event == "pull_request" {
				forge["forgejo.ref_name"], forge["forgejo.sha"] = "7/head", strings.Repeat("e", 40)
				forge["forgejo.head_ref"], forge["forgejo.event.pull_request.head.sha"] = "card/P1-10", sha
			}
			env := stepEnv(head, func(e string) string {
				return exprs.ReplaceAllStringFunc(e, func(m string) string {
					for _, name := range strings.Split(exprs.FindStringSubmatch(m)[1], " || ") {
						if forge[name] != "" {
							return forge[name]
						}
					}
					return ""
				})
			})
			ctx, stop := context.WithTimeout(context.Background(), time.Minute) // a step that finds no request waits for five
			defer stop()
			cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", script)
			cmd.Dir, cmd.Env, cmd.WaitDelay = t.TempDir(), append(os.Environ(), env...), time.Second
			if err := os.WriteFile(filepath.Join(cmd.Dir, "ci.log"), []byte(longLog()), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the step: %v\n%s", err, out)
			}
			l, err := call("ci_log", in)
			if err != nil {
				t.Fatal(err)
			}
			jobs := jobsOf(t, l)
			if len(jobs) != 1 || jobs[0].Name != "ci.yml / test" {
				t.Fatalf("jobs: %.600v", jobs)
			}
			if !strings.Contains(jobs[0].Log, "line 300 end\n~~~~~~~~") || !strings.Contains(jobs[0].Log, "line 210 end") { // the end of the log, in its fence
				t.Fatalf("the log is not the end of the job's: %.200q", jobs[0].Log)
			}
		})
	}
}

// stepEnv is the step's env: block with its expressions resolved.
func stepEnv(head string, resolve func(string) string) (env []string) {
	_, block, _ := strings.Cut(head, "env:\n")
	for _, line := range strings.Split(block, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ": "); ok {
			v, _, _ = strings.Cut(v, "   #") // a YAML comment
			env = append(env, k+"="+resolve(v))
		}
	}
	return env
}
