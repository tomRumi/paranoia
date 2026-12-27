package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// PAR-231: the limit counters and the last started tool call are read from the outbox of a run that ended badly; a file that is missing, broken or too big says nothing.
func TestInspectReadsTheLimitCountersAndTheLastStartedCall(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncase \"$1\" in container) exit 0;; inspect) echo 'exited 13 false';; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Step{Podman: stub, RunDir: t.TempDir()}
	outbox := filepath.Join(s.Dir("ao-x"), "outbox")
	os.MkdirAll(outbox, 0o755)
	os.WriteFile(filepath.Join(outbox, "events.jsonl"), []byte(`{"t":1,"kind":"tool","text":"Read {\"file_path\":\"a\"}"}
{"t":2,"kind":"tool","text":"Bash {\"command\":\"make\"}"}
{"t":3,"kind":"tool","text":"result failed"}
{"t":4,"kind":"tool","text":"the shell said no -- result failed"}
{"t":5,"kind":"tool","text":"helper: Grep {\"pattern\":\"x\"}"}
{"t":6,"kind":"tool","text":"helper: result ok"}
not json
`), 0o644)
	for _, c := range []struct {
		name, file string
		pids       int64 // -1: not known
	}{
		{"missing", "", -1},
		{"as written", `{"pids_max":7,"oom":0,"oom_kill":0}`, 7},
		{"broken", `{"pids_max":7,`, -1},
		{"not a number", `{"pids_max":"7"}`, -1},
		{"oversized", `{"pids_max":7,"x":"` + strings.Repeat("a", limitsMax) + `"}`, -1},
	} {
		os.Remove(filepath.Join(outbox, "limits.json"))
		if c.file != "" {
			os.WriteFile(filepath.Join(outbox, "limits.json"), []byte(c.file), 0o644)
		}
		st, err := s.Inspect(context.Background(), "ao-x")
		if err != nil {
			t.Fatal(err)
		}
		got := int64(-1)
		if st.Limits != nil && st.Limits.PidsMax != nil {
			got = *st.Limits.PidsMax
		}
		if got != c.pids || st.LastCall != `helper: Grep {"pattern":"x"}` {
			t.Errorf("%s: pids %d, last call %q", c.name, got, st.LastCall)
		}
	}
}

// The harnesses' own writer, run against a made-up counter folder: every ending that runs a trap leaves the file, the exit code is kept and a counter that cannot be read is null.
func TestTheHarnessWritesTheLimitCountersWhenItEnds(t *testing.T) {
	cg, out := t.TempDir(), filepath.Join(t.TempDir(), "limits.json")
	os.WriteFile(filepath.Join(cg, "pids.events"), []byte("max 3\n"), 0o644)
	os.WriteFile(filepath.Join(cg, "memory.events"), []byte("low 0\nhigh 0\nmax 9\noom 2\noom_kill 1\noom_group_kill 0\n"), 0o644)
	run := func(dir string, code string) (int, string) {
		cmd := exec.Command("bash", "-c", `. ../../harness/lib/common.sh; limits_watch; trap 'exit 143' TERM; exit `+code)
		cmd.Env = append(os.Environ(), "FACTORY_CGROUP_DIR="+dir, "FACTORY_LIMITS_FILE="+out)
		err := cmd.Run()
		if err != nil && cmd.ProcessState == nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(out)
		return cmd.ProcessState.ExitCode(), strings.TrimSpace(string(b))
	}
	for _, code := range []string{"0", "13", "254"} {
		if got, file := run(cg, code); file != `{"pids_max":3,"oom":2,"oom_kill":1}` || code != strconv.Itoa(got) {
			t.Errorf("exit %s: ended %d, wrote %q", code, got, file)
		}
	}
	if _, file := run(t.TempDir(), "13"); file != `{"pids_max":null,"oom":null,"oom_kill":null}` {
		t.Errorf("no counters: %q", file)
	}
}
