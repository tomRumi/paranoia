package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type events struct {
	strings.Builder
	list string // the box-tests list the summary reads; "": the repository's own
}

func (in *events) ev(kv map[string]string) {
	b, _ := json.Marshal(kv)
	in.Write(append(b, '\n'))
}

func (in *events) test(pkg, name, action string, out ...string) {
	for _, o := range out {
		in.ev(map[string]string{"Package": pkg, "Test": name, "Action": "output", "Output": o + "\n"})
	}
	in.ev(map[string]string{"Package": pkg, "Test": name, "Action": action})
}

// summary runs ci/offbox/summary.py on the events of a red run: the whole output, and the end of it that the engineer is given.
func (in *events) summary(t *testing.T) (all, end string) {
	t.Helper()
	list := in.list
	if list == "" {
		list = "../offbox/box-tests.txt"
	}
	cmd := exec.Command("python3", "-I", "../offbox/summary.py", list)
	cmd.Env = []string{"OFFBOX_MIN_TESTS=0"}
	cmd.Stdin = strings.NewReader(in.String())
	out, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("the summary of a red run did not exit 1: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	end = strings.Join(lines[max(0, len(lines)-100):], "\n")
	return string(out), end[max(0, len(end)-6000):] // the rest of the 8000 is for ci/card-check.sh's own red gates
}

// The engineer is given the last 100 lines, at most 8000 bytes, of the card job's log (pkg/engine checks.go). What ci/offbox/summary.py prints last must still say what failed
// there, with many skips, a failed subtest, a long failure and a package that did not build.
func TestWhatFailedIsInTheEndOfTheSummary(t *testing.T) {
	var in events
	ev, test := in.ev, in.test
	test("m/a", "TestTop", "fail", "=== RUN   TestTop", "    a_test.go:9: top says why")
	test("m/b", "TestSub/case_42", "fail", "    b_test.go:7: case 42 says why")
	test("m/b", "TestSub", "fail", "--- FAIL: TestSub")
	var noisy []string
	for i := range 400 {
		noisy = append(noisy, fmt.Sprintf("    c_test.go:%d: noise %s", i, strings.Repeat("x", 90)))
	}
	test("m/c", "TestNoisy", "fail", append(noisy, "    c_test.go:999: the last word")...)
	ev(map[string]string{"ImportPath": "m/d", "Action": "build-output", "Output": "d/d.go:3: undefined: nope\n"})
	ev(map[string]string{"Package": "m/d", "Action": "fail", "FailedBuild": "m/d"})
	var listed strings.Builder
	for i := range 80 {
		test("agent_orchestrator/m/s", fmt.Sprintf("TestSkipped%d", i), "skip", "    s_test.go:1: needs a box")
		fmt.Fprintf(&listed, "skip m/s TestSkipped%d box: a reason\n", i)
	}
	in.list = filepath.Join(t.TempDir(), "box-tests.txt")
	if err := os.WriteFile(in.list, []byte(listed.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	_, end := in.summary(t)
	for _, want := range []string{"FAIL  m/a TestTop\n", "top says why", "FAIL  m/b TestSub/case_42\n", "case 42 says why", "FAIL  m/c TestNoisy\n", "the last word", "m/d (did not build)", "undefined: nope"} {
		if !strings.Contains(end, want) {
			t.Errorf("the end of the summary lacks %q", want)
		}
	}
	if t.Failed() {
		t.Log(end)
	}
}

// Many tests failing for one reason (a bad migration): the end gives the reason once, and the whole log keeps every failure's own.
func TestManyFailuresOfOneReasonStillSayIt(t *testing.T) {
	var in events
	for i := range 157 {
		in.test(fmt.Sprintf("m/p%d", i%4), fmt.Sprintf("TestOfTheDatabase%d", i), "fail",
			fmt.Sprintf("    db_test.go:%d: migrate ao_test_%x: 0750_bad.sql: syntax error", i, i*7919))
	}
	in.test("m/z", "TestAlone", "fail", "    z_test.go:1: another reason")
	all, end := in.summary(t)
	for _, want := range []string{"0750_bad.sql: syntax error", "and 156 more for this reason", "FAIL  m/z TestAlone\n", "another reason"} {
		if !strings.Contains(end, want) {
			t.Errorf("the end of the summary lacks %q", want)
		}
	}
	if n := strings.Count(all, "0750_bad.sql: syntax error"); n < 157 {
		t.Errorf("the whole log says why %d times, for 157 failures", n)
	}
	if t.Failed() {
		t.Log(end)
	}
}

// More different reasons than fit: the ones shown still have their reason, the rest are counted and named.
func TestMoreReasonsThanFit(t *testing.T) {
	for _, n := range []int{20, 30, 60, 200} {
		var in events
		for i := range n {
			word := string([]rune{rune('a' + i/26), rune('a' + i%26)})
			in.test("m/a", fmt.Sprintf("TestOne%d", i), "fail", "    a_test.go:1: the reason is "+word+" "+strings.Repeat("x", 100))
		}
		all, end := in.summary(t)
		shown := strings.Count(end[strings.Index(end, "FAIL  "):], "the reason is ")
		if shown < min(n, 15) || strings.Count(all, "the reason is ") < n {
			t.Errorf("%d reasons: %d at the end, %d in the whole log", n, shown, strings.Count(all, "the reason is "))
		}
		if n >= 60 && !strings.Contains(end, "more, their reasons are higher up") {
			t.Errorf("%d reasons: the rest are not named\n%s", n, end)
		}
	}
}

// A test cut off by a timeout or an exit is reported although another test of its package failed, and every package that did not build is named.
func TestWhatIsCutOffAndWhatDidNotBuild(t *testing.T) {
	var in events
	for pkg, last := range map[string]string{"m/hang": "panic: test timed out after 3s", "m/quit": "fatal: cannot open store"} {
		in.test(pkg, "TestFails", "fail", "    a_test.go:3: an ordinary failure")
		in.ev(map[string]string{"Package": pkg, "Test": "TestCutOff", "Action": "output", "Output": last + "\n"})
		in.ev(map[string]string{"Package": pkg, "Action": "output", "Output": "FAIL\t" + pkg + "\t3.0s\n"})
		in.ev(map[string]string{"Package": pkg, "Action": "fail"})
	}
	for _, pkg := range []string{"m/lib", "m/user1", "m/user2"} {
		in.ev(map[string]string{"ImportPath": pkg + "-build", "Action": "build-output", "Output": "lib/l.go:2: undefined: nope\n"})
		in.ev(map[string]string{"Package": pkg, "Action": "fail", "FailedBuild": pkg + "-build"})
	}
	_, end := in.summary(t)
	for _, want := range []string{"did not finish: TestCutOff", "panic: test timed out after 3s", "fatal: cannot open store", "m/hang", "m/quit", "m/lib (did not build)", "m/user1, m/user2", "undefined: nope"} {
		if !strings.Contains(end, want) {
			t.Errorf("the end of the summary lacks %q", want)
		}
	}
	if t.Failed() {
		t.Log(end)
	}
}

// PAR-214 A3: a program that is not there is named with the test that needs it, at the very end, also beside 30 other failures. The messages are what Go, bash and sh really say.
func TestAMissingProgramIsNamedWithItsTest(t *testing.T) {
	var in events
	err := exec.Command("ao-no-such-program").Run()
	if err == nil {
		t.Fatal("the planted program exists")
	}
	in.test("m/go", "TestRunsAProgram", "fail", "    a_test.go:9: "+err.Error())
	for shell, program := range map[string]string{"bash": "ao-not-for-bash", "sh": "ao-not-for-sh"} {
		script := filepath.Join(t.TempDir(), shell+"-step.sh")
		if err := os.WriteFile(script, []byte("true\n"+program+" --flag\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, _ := exec.Command(shell, script).CombinedOutput()
		in.test("m/sh", "TestRunsAScriptIn_"+shell, "fail", "    b_test.go:9: exit status 127", "        "+strings.TrimSpace(string(out)))
	}
	for i := range 30 {
		word := string([]rune{rune('a' + i/26), rune('a' + i%26)})
		in.test("m/other", fmt.Sprintf("TestOther%d", i), "fail", "    c_test.go:1: the reason is "+word+" "+strings.Repeat("x", 150))
	}
	_, end := in.summary(t)
	for _, want := range []string{"MISSING PROGRAM ao-no-such-program, needed by m/go TestRunsAProgram", "MISSING PROGRAM ao-not-for-bash, needed by m/sh TestRunsAScriptIn_bash",
		"MISSING PROGRAM ao-not-for-sh, needed by m/sh TestRunsAScriptIn_sh"} {
		if !strings.Contains(end, want) {
			t.Errorf("the end of the summary lacks %q", want)
		}
	}
	if t.Failed() {
		t.Log(end)
	}
}
