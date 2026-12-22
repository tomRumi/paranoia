package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/redact"
)

// Fence (decision D9): read_journal reads only the units UnitsFor names, by code; any other unit is refused in words and journalctl is never run for it.
func TestReadJournalRefusesEveryOtherUnit(t *testing.T) {
	var ran [][]string
	s := New(Deps{Who: chatRun, Journal: func(_ context.Context, a []string) ([]byte, error) {
		ran = append(ran, a)
		return []byte("line\n"), nil
	}}, "tok")
	for _, u := range []string{"sshd", "ao.service", "../ao", "postgresql", "ao-squid;id", "", "AO"} {
		ran = nil
		out, err := s.Call(context.Background(), 1, "read_journal", `{"unit":`+jsonStr(u)+`}`)
		if err == nil || !strings.Contains(err.Error(), "refused") || len(ran) != 0 {
			t.Errorf("unit %q: answer %q, err %v, journalctl runs %v; want a refusal and no run", u, out, err, ran)
		}
	}
	for name, want := range map[string][]string{"ao": {"-u", "ao.service"}, "ao-broker": {"-u", "ao-broker.service"}, "ao-squid": {"--user", "-u", "ao-squid.service"}} {
		ran = nil
		if _, err := s.Call(context.Background(), 1, "read_journal", `{"unit":"`+name+`","lines":9999}`); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := strings.Join(ran[0], " ")
		if !strings.HasPrefix(got, strings.Join(want, " ")) || !strings.Contains(got, "-n 500") {
			t.Errorf("%s: journalctl %s; want %v and at most 500 lines", name, got, want)
		}
	}
}

// read_journal's output goes through pkg/redact, and a journal the app may not read is said in words (the grant of ops/install.sh is missing).
func TestReadJournalRedactsAndNamesAMissingGrant(t *testing.T) {
	out := "Nov 12 ao[1]: token supersecretvalue123 used\n"
	s := New(Deps{Who: chatRun, Redact: redact.New("supersecretvalue123"), Journal: func(context.Context, []string) ([]byte, error) { return []byte(out), nil }}, "tok")
	got, err := s.Call(context.Background(), 1, "read_journal", `{"unit":"ao"}`)
	if err != nil || strings.Contains(got, "supersecretvalue123") || !strings.Contains(got, redact.Mask) {
		t.Errorf("not redacted: %q %v", got, err)
	}
	out = "Hint: You are currently not seeing messages from other users and the system.\n-- No entries --\n"
	if _, err := s.Call(context.Background(), 1, "read_journal", `{"unit":"ao-broker"}`); err == nil || !strings.Contains(err.Error(), "systemd-journal") {
		t.Errorf("a missing grant is not said in words: %v", err)
	}
}

// Fence: the server answers only the broker's gateway, which presents the per-boot token. No token, a wrong one, another scheme, and a server started without a token are 401.
func TestTheServerRefusesWithoutItsToken(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	call := func(s *Server, auth string) int {
		ts := httptest.NewServer(s.Handler())
		defer ts.Close()
		req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	s := New(Deps{}, "the-boot-token")
	for _, a := range []string{"", "Bearer wrong", "Basic the-boot-token", "Bearer the-boot-tokenX", "the-boot-token"} {
		if c := call(s, a); c != 401 {
			t.Errorf("Authorization %q: HTTP %d, want 401", a, c)
		}
	}
	if c := call(New(Deps{}, ""), "Bearer "); c != 401 {
		t.Errorf("a server with no token answered %d, want 401", c)
	}
	if c := call(s, "Bearer the-boot-token"); c != 200 {
		t.Errorf("the right token: HTTP %d, want 200", c)
	}
}

// The seed classes every tool of the server as the server says (a tool the seed forgot would start as write, a read tool the seed calls write would vanish from ro runs), and
// there is no move or decide tool.
func TestSeedClassesEveryTool(t *testing.T) {
	raw, err := os.ReadFile("../../../seed/system.json")
	if err != nil {
		t.Fatal(err)
	}
	var rf struct {
		MCP struct {
			Servers []struct {
				Name  string
				Tools map[string]string
			}
		}
	}
	json.Unmarshal(raw, &rf)
	var seeded map[string]string
	for _, s := range rf.MCP.Servers {
		if s.Name == "deputy_tools" {
			seeded = s.Tools
		}
	}
	if len(seeded) != len(Classes) || len(defs) != len(Classes) {
		t.Fatalf("seed %v, Classes %v, %d tools served", seeded, Classes, len(defs))
	}
	for n, c := range Classes {
		if seeded[n] != c {
			t.Errorf("%s: seeded %q, server %q", n, seeded[n], c)
		}
		if _, ok := defs[n]; !ok {
			t.Errorf("%s is classed and not served", n)
		}
	}
	for _, n := range []string{"move_card", "decide"} {
		if _, ok := defs[n]; ok {
			t.Errorf("%s is served; moves and decisions are the engine's", n)
		}
	}
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

func chatRun(context.Context, int64) (deputy.Caller, error) {
	return deputy.Caller{RunID: 1, Kind: "chat"}, nil
}

// B1 fix 8: read_journal masks secret shapes besides the known values: every shape of ci/canary-patterns.txt, bearer and basic credentials, and key=value pairs (the key stays).
func TestReadJournalMasksSecretShapes(t *testing.T) {
	raw, err := os.ReadFile("../../../ci/canary-patterns.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if l = strings.TrimSpace(l); l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		ok := false
		for _, p := range JournalPatterns {
			ok = ok || strings.HasPrefix(p, l)
		}
		if !ok {
			t.Errorf("the canary shape %q is not among JournalPatterns", l)
		}
	}
	b, err := os.ReadFile("testdata/journal.canary") // line 1: a journal line full of secret shapes; then the parts that must not come out (a .canary file: ci/gates/canary.sh leaves it out)
	if err != nil {
		t.Fatal(err)
	}
	fx := strings.Split(strings.TrimSpace(string(b)), "\n")
	line := fx[0] + "\n"
	s := New(Deps{Who: chatRun, Journal: func(context.Context, []string) ([]byte, error) { return []byte(line), nil }}, "the-boot-token-value")
	got, err := s.Call(context.Background(), 1, "read_journal", `{"unit":"ao"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range fx[1:] {
		if strings.Contains(got, leak) {
			t.Errorf("%s leaks: %s", leak, got)
		}
	}
	if !strings.Contains(got, "password="+redact.Mask) {
		t.Errorf("a key=value pair loses its key: %s", got)
	}
}

// B1 fix 9: when the token cannot be written to the vault, the server refuses every call and an alert says "deputy tools unavailable: <why>"; it retries, and once written the
// alert is resolved and the token works.
func TestTheTokenIsRetriedAndItsFailureIsAnAlert(t *testing.T) {
	alerts := &deputy.MemAlerts{}
	s := New(Deps{Alerts: alerts}, "")
	var written string
	tries := 0
	done := make(chan struct{})
	go func() {
		s.Register(context.Background(), func(_ context.Context, tok string) error {
			tries++
			if tries < 3 {
				return errors.New("the broker's admin socket does not answer")
			}
			written = tok
			return nil
		}, time.Millisecond)
		close(done)
	}()
	<-done
	l, _ := alerts.List(context.Background())
	if tries != 3 || len(l) != 1 || l[0].Open() || !strings.HasPrefix(l[0].Text, "deputy tools unavailable: ") || !strings.Contains(l[0].Text, "does not answer") {
		t.Fatalf("tries %d, alerts %+v", tries, l)
	}
	if c := post(t, s, "Bearer "+written); c != 200 {
		t.Errorf("the registered token: HTTP %d", c)
	}
}

func post(t *testing.T, s *Server, auth string) int {
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", auth)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// fakeCode is the projects' connectors: the verbs each manifest offers, and the ci_runs answer of each.
type fakeCode struct {
	verbs map[string][]string
	runs  map[string]string
	asked []string
}

func (f *fakeCode) Call(_ context.Context, project, verb string, in any) ([]byte, error) {
	f.asked = append(f.asked, project+"/"+verb)
	if verb == "manifest" {
		b, _ := json.Marshal(map[string]any{"profile": "code", "verbs": f.verbs[project]})
		return b, nil
	}
	if r, ok := f.runs[project]; ok {
		return []byte(r), nil
	}
	return nil, errors.New("the code host does not answer")
}

const (
	redBase = `{"base":{"branch":"main","state":"failure","sha":"abc123","url":"u","detail":"long","runs":[{"workflow":"smoke.yml","state":"failure","url":"https://f/runs/9"}]},
		"prs":[{"number":4,"title":"A change","branch":"card/A-1","url":"https://f/pulls/4","ci":{"state":"pending","sha":"d4","runs":[{"workflow":"smoke.yml","state":"pending","url":"https://f/runs/10"}]}}],"more":0}`
	greenBase = `{"base":{"branch":"main","state":"success","sha":"fff999","url":"u","runs":[{"workflow":"ci.yml","state":"success","url":"https://g/runs/1"}]},"prs":[],"more":0}`
)

func ciDeps(c *fakeCode, projects ...string) Deps {
	return Deps{Who: chatRun, CI: &ops.CICode{List: func(context.Context) ([]string, error) { return projects, nil }, Call: c}}
}

// get_ci with no slug answers for every project whose repository has CI (not an error asking for a slug), short: per project the base head and the open requests. A project that cannot be
// read, or whose connector offers no CI, is said in words inside the answer and does not hide the others.
func TestGetCIWithNoSlugAnswersForEveryProjectWithCI(t *testing.T) {
	c := &fakeCode{
		verbs: map[string][]string{"paranoia": {"manifest", "ci_runs"}, "second": {"manifest", "ci_runs"}, "site": {"manifest"}, "down": {"manifest", "ci_runs"}},
		runs:  map[string]string{"paranoia": redBase, "second": greenBase},
	}
	s := New(ciDeps(c, "down", "paranoia", "site", "second"), "tok")
	out, err := s.Call(context.Background(), 1, "get_ci", `{}`)
	if err != nil {
		t.Fatalf("no slug: %v", err)
	}
	for _, want := range []string{`"project": "paranoia"`, `"project": "second"`, `"sha": "abc123"`, `"state": "failure"`, "https://f/runs/9", `"number": 4`, "https://f/runs/10", `"sha": "fff999"`, "the CI cannot be read: the code host does not answer"} {
		if !strings.Contains(out, want) {
			t.Errorf("get_ci lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `"project": "site"`) || strings.Contains(out, "long") {
		t.Errorf("a project without CI is listed, or the answer is not short:\n%s", out)
	}
	one, err := s.Call(context.Background(), 1, "get_ci", `{"project":"second"}`)
	if err != nil || strings.Contains(one, "paranoia") || !strings.Contains(one, "fff999") {
		t.Errorf("a named project: %v\n%s", err, one)
	}
	if named, _ := s.Call(context.Background(), 1, "get_ci", `{"project":"site"}`); !strings.Contains(named, "no CI to read") {
		t.Errorf("a connector without CI: %s", named)
	}
}
