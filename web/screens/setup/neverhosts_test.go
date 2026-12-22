package setup_test

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func (s *site) never() (l []string) {
	var raw []byte
	s.pool.QueryRow(context.Background(), `SELECT value FROM ao.settings WHERE key='egress_never_hosts'`).Scan(&raw)
	json.Unmarshal(raw, &l)
	return
}

func neverForm(action, host string) url.Values { return url.Values{"action": {action}, "host": {host}} }

// The owner sees the never list on Settings (Limits), adds a host and removes it; each save is a history row. The Environment page shows the same list read-only, with the link to where it is edited.
func TestTheOwnerEditsTheNeverListOnSettings(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if code, body := s.post(boss, "/settings/never-hosts", neverForm("add", " Real.Example.Test ")); code != 303 {
		t.Fatalf("add: %d %s", code, body)
	}
	if got := s.never(); strings.Join(got, ",") != "Real.Example.Test" {
		t.Fatalf("the list after the add = %v", got)
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action='settings.never_hosts' AND summary LIKE '%added Real.Example.Test%'`); n != 1 {
		t.Fatalf("a history row says who added it: %d", n)
	}
	_, page := s.get(boss, "/settings/limits")
	if !strings.Contains(page, `id="never-list"`) || !strings.Contains(page, `data-never="Real.Example.Test"`) || !strings.Contains(page, `id="never-add"`) || !strings.Contains(page, "the file is the floor") {
		t.Fatalf("Settings shows the list, the add form and the one line about the file:\n%s", page)
	}
	_, env := s.get(boss, "/projects/demo/websites")
	if !strings.Contains(env, `id="env-never"`) || !strings.Contains(env, `data-never="Real.Example.Test"`) || !strings.Contains(env, `href="/settings/limits#never-list"`) {
		t.Fatalf("the Environment page shows the never list and the link to edit it:\n%s", env)
	}
	if never := env[strings.Index(env, `id="env-never"`):]; strings.Contains(never[:strings.Index(never, "</div>")], "<input") {
		t.Fatal("the Environment page has a second place to edit the never list")
	}
	if code, body := s.post(boss, "/settings/never-hosts", neverForm("add", "real.example.test.")); code != 422 || !strings.Contains(body, "already") {
		t.Fatalf("the same host twice (case, final dot) was not refused: %d", code)
	}
	if code, _ := s.post(boss, "/settings/never-hosts", neverForm("remove", "real.example.test")); code != 303 || len(s.never()) != 0 {
		t.Fatalf("remove: %d, list %v", code, s.never())
	}
	if code, _ := s.post(boss, "/settings/never-hosts", neverForm("remove", "real.example.test")); code != 422 {
		t.Fatalf("removing a host that is not on the list was not refused: %d", code)
	}
}

// A member reads the list and cannot change it; a host that is not a host name is refused by the one rule (ready.HostSyntax), the rule the env editor uses too; nothing is written.
func TestAMemberAndABadHostChangeNothingOnTheNeverList(t *testing.T) {
	s := newSite(t)
	guest, boss := s.client("guest"), s.client("boss")
	if code, body := s.post(guest, "/settings/never-hosts", neverForm("add", "real.example.test")); code != 403 || !strings.Contains(body, "Only the owner") {
		t.Fatalf("a member was not refused: %d %s", code, body)
	}
	_, page := s.get(guest, "/settings/limits")
	if !strings.Contains(page, `id="never-list"`) || strings.Contains(page, `id="never-add"`) {
		t.Fatal("a member sees the list and no add form")
	}
	for _, bad := range []string{"", "a b", "example.org:443", "*.example.org", "exämple.org", "a/b", "a#b"} {
		if code, _ := s.post(boss, "/settings/never-hosts", neverForm("add", bad)); code != 422 {
			t.Errorf("%q was not refused: %d", bad, code)
		}
		if code, body := s.envPost(boss, "/projects/demo/websites", envForm("registry.example/x:1", bad+" rw")); bad != "" && (code != 422 || (!strings.Contains(bad, " ") && !strings.Contains(body, "not a host name"))) { // "a b" is two words on an egress line: refused as a bad line, never reaches the host rule
			t.Errorf("the env editor did not refuse %q by the same rule: %d", bad, code)
		}
	}
	if got := s.never(); len(got) != 0 {
		t.Fatalf("the list changed: %v", got)
	}
}

// The env editor refuses an egress host the never list names, as the list stands after the owner's edit.
func TestAHostAddedToTheNeverListIsRefusedInAnEnvironment(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	s.post(boss, "/settings/never-hosts", neverForm("add", "real.example.test"))
	if code, body := s.envPost(boss, "/projects/demo/websites", envForm("registry.example/x:1", "real.example.test rw")); code != 422 || !strings.Contains(body, "no list, ever") {
		t.Fatalf("an env egress line naming a never host was saved: %d", code)
	}
}
