package integrations_test

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

// outside the "Details" disclosure: what an owner reads of a page
var detailsBlock = regexp.MustCompile(`(?s)<details[^>]*data-detail.*?</details>`)

func owner(page string) string { return detailsBlock.ReplaceAllString(page, "") }

// 2.2: a provider whose key is refused. The page shows the Check's result as the outcome (red, in plain words, with a link to the page that fixes it), never a green "added" bar over
// it; the module's raw words sit behind Details; the key page is the fix.
func TestARefusedKeyIsTheOutcomeOfAddingTheProvider(t *testing.T) {
	s := newProvSite(t)
	s.b.fail = &domain.CheckAnswer{OK: false, Text: "OpenRouter refused the key (HTTP 401: Missing Authentication header)."}
	c := s.login(t, "boss")
	code, _, loc := s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "auth": {"anthropic_oauth"}, "key": {maxToken}}, true)
	if code != 303 || loc != "/integrations/providers/claude-max?done=added" {
		t.Fatalf("add: %d %s", code, loc)
	}
	page := s.get(t, c, loc)
	read := owner(page)
	if strings.Contains(read, `id="prov-done"`) || !strings.Contains(read, `id="prov-check-bar"`) || !strings.Contains(read, `class="refuse"`) {
		t.Fatalf("a green bar over a failed check, or no red outcome:\n%s", read)
	}
	for _, bad := range []string{"HTTP 401", "Missing Authentication", "wire "} {
		if strings.Contains(read, bad) {
			t.Errorf("the owner reads %q", bad)
		}
	}
	if !strings.Contains(read, "did not accept the key") || !strings.Contains(read, `href="/integrations/providers/claude-max/key"`) {
		t.Fatalf("no plain sentence or no link to the fix:\n%s", read)
	}
	if d := detailsBlock.FindString(page); !strings.Contains(d, "HTTP 401: Missing Authentication header") || !strings.Contains(d, "<summary>Details</summary>") {
		t.Fatalf("the raw words are not behind Details: %q", d)
	}
	if k := s.get(t, c, "/integrations/providers/claude-max/key"); !strings.Contains(k, `id="prov-key-form"`) || !strings.Contains(k, `action="/integrations/providers/claude-max/key"`) {
		t.Fatalf("the key page:\n%s", k)
	}
	// a green check keeps the lead of what was done
	s.b.fail = nil
	if code, _, _ := s.send(t, c, "POST", "/integrations/providers/claude-max/check", nil, true); code != 303 {
		t.Fatal("check")
	}
	if p := s.get(t, c, "/integrations/providers/claude-max?done=added"); !strings.Contains(p, `id="prov-check-bar"`) || !strings.Contains(p, "Model provider added. The token has the form") || strings.Contains(p, `id="prov-done"`) {
		t.Fatalf("a green check:\n%s", p)
	}
}

// Every Remove asks first: its button opens the dialog (data-remove-dialog), which names what holds the object and what goes with it.
func TestEveryRemoveAsksFirst(t *testing.T) {
	ps := newProvSite(t)
	c := ps.login(t, "boss")
	ps.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"fake-provider"}, "auth": {"none"}}, true)
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"none"}}, true)
	s.send(t, boss, "POST", "/integrations/skills", url.Values{"name": {"team"}, "url": {"https://git.example.test/team/skills.git"}, "ref": {"main"}}, true)
	s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {"t"}}, true)
	for _, w := range []struct{ name, page, button string }{
		{"provider", ps.get(t, c, "/integrations/providers/fake-provider"), `id="prov-remove"`},
		{"tool server", s.get(t, boss, "/integrations/tools/notes"), `id="t-remove"`},
		{"skill source", s.get(t, boss, "/integrations/skills/team"), `id="src-remove"`},
		{"code host", s.get(t, boss, "/integrations/code-hosts"), `id="host-remove-forgejo"`},
	} {
		i := strings.Index(w.page, w.button)
		if i < 0 {
			t.Errorf("%s: no Remove button", w.name)
			continue
		}
		if !strings.Contains(w.page[i:i+200], "data-remove-dialog=") || !strings.Contains(w.page[i:i+300], "Remove…") || strings.Contains(w.page, "data-confirm=") {
			t.Errorf("%s: Remove does not open the dialog: %s", w.name, w.page[i:i+200])
		}
	}
}

// 2.7: the tool server's Check posts and redirects (a reload does not post again); the page shows the stored outcome: red, in plain words, with its fix links and the raw text behind Details.
func TestTheToolServerCheckRedirectsAndSaysWhatToDo(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:9/mcp"}, "sign_in": {"none"}}, true)
	s.chk.problem = `notes does not answer (calling "initialize": dial tcp 127.0.0.1:9: connect: connection refused).`
	code, _, loc := s.send(t, boss, "POST", "/integrations/tools/check", url.Values{"name": {"notes"}}, true)
	if code != 303 || loc != "/integrations/tools/notes?checked=1" {
		t.Fatalf("a check must post, redirect, get: %d %s", code, loc)
	}
	page := s.get(t, boss, loc)
	read := owner(page)
	bar := read[strings.Index(read, `id="tool-check"`):]
	bar = bar[:strings.Index(bar, "</div></div>")]
	if !strings.Contains(read, `class="refuse"`) || !strings.Contains(bar, "Nothing answers at the tool server") || strings.Contains(bar, "dial tcp") || !strings.Contains(bar, `href="/integrations/tools/notes#t-url"`) || !strings.Contains(bar, `href="/health"`) {
		t.Fatalf("the red check:\n%s", bar)
	}
	if !strings.Contains(detailsBlock.FindString(page), "connection refused") {
		t.Fatal("the raw error is not behind Details")
	}
	if list := owner(s.get(t, boss, "/integrations/tools")); strings.Contains(list, "dial tcp") || !strings.Contains(list, "Nothing answers") {
		t.Fatalf("the list shows the raw error:\n%s", list)
	}
}

// 2.9: a failed fetch is shown once, in plain words with its fix links, and never beside "Not fetched yet".
func TestAFailedFetchIsPlainAndDoesNotSayNotFetchedYet(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/skills", url.Values{"name": {"team"}, "url": {"https://git.example.test/team/skills.git"}, "ref": {"main"}}, true)
	page := s.get(t, boss, "/integrations/skills/team")
	read := owner(page)
	if strings.Contains(read, "Not fetched yet") || strings.Contains(read, "Authentication failed") || strings.Contains(read, "could not be cloned") || strings.Contains(read, `id="src-fetch"`) || !strings.Contains(read, "data-fetch") { // a plain visit: the row says it, there is no banner
		t.Fatalf("a failed fetch:\n%s", read)
	}
	if !strings.Contains(read, `href="/integrations/skills#src-add"`) || !strings.Contains(detailsBlock.FindString(page), "could not be cloned") {
		t.Fatalf("no fix link, or the raw text is not behind Details:\n%s", page)
	}
	code, _, loc := s.send(t, boss, "POST", "/integrations/skills/fetch", url.Values{"name": {"team"}}, true)
	if code != 303 || loc != "/integrations/skills/team?done=fetched" {
		t.Fatalf("fetch now must post, redirect, get: %d %s", code, loc)
	}
	if !strings.Contains(owner(s.get(t, boss, "/integrations/skills")), "fetch failed") && strings.Contains(owner(s.get(t, boss, "/integrations/skills")), "Authentication failed") {
		t.Fatal("the list shows the raw error")
	}
}

// 2.10: the code host's token is refused: the card says so in plain words with the page that fixes it; the vault's path is never shown; actions are labelled with one primary.
func TestACodeHostCardIsPlainAndItsActionsAreLabelled(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.hb.refuse = true
	code, _, loc := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {"made-up"}}, true)
	if code != 303 || !strings.HasPrefix(loc, "/integrations/code-hosts?done=registered&host=forgejo") {
		t.Fatalf("register: %d %s", code, loc)
	}
	page := s.get(t, boss, "/integrations/code-hosts?done=registered&host=forgejo")
	read := owner(page)
	if strings.Contains(read, `id="host-done"`) || !strings.Contains(read, "did not accept the bot") {
		t.Fatalf("the outcome of registering is the red check:\n%s", read)
	}
	if strings.Contains(read, "codehosts/") || strings.Contains(read, "401") || !strings.Contains(read, `href="/integrations/code-hosts/forgejo#host-token-box"`) {
		t.Fatalf("a vault path, a status or no fix link on the card:\n%s", read)
	}
	// journey 2.10 (2026-11-21): the card's own Last check row carries the sentence, the fix link and the Details; it never points elsewhere ("as said above"), and a failed press is not
	// told twice
	if strings.Contains(read, "as said above") || strings.Count(read, "did not accept the bot") != 1 || strings.Count(page, "data-detail") != 1 {
		t.Fatalf("the sentence, fixes and Details must be in the row, once, with no pointer to a banner:\n%s", page)
	}
	if row := regexp.MustCompile(`(?s)Last check.*?data-host-check>(.*?)</span>`).FindStringSubmatch(page); row == nil || !strings.Contains(row[1], "did not accept the bot") {
		t.Fatalf("the Last check row does not hold the sentence:\n%s", page)
	}
	if strings.Count(read, `class="btn s d"`) < 1 || !strings.Contains(read, "Change the bot token") || !strings.Contains(read, "Remove…") || strings.Contains(read, `id="host-token-forgejo"`) {
		t.Fatalf("the actions are not labelled, or the token form is still in the row:\n%s", read)
	}
	if hp := s.get(t, boss, "/integrations/code-hosts/forgejo"); !strings.Contains(hp, `id="host-token-form"`) {
		t.Fatalf("the host's page has no token form:\n%s", hp)
	}
}

// 2.5: a credential's Check tries what uses it, and says plainly when nothing does.
func TestACredentialHasACheck(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.declare(t, "unused", "", domain.ClassTool, "value")
	s.declare(t, "notes-token", "", domain.ClassTool, "value")
	s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"fixed"}, "cred": {"credentials/notes-token/value"}}, true)
	page := s.get(t, boss, "/integrations/credentials")
	if !strings.Contains(page, `data-check-form="unused"`) || strings.Contains(page, "agent_orchestrator/credentials") {
		t.Fatalf("each credential has a Check, and no vault path is shown:\n%s", page)
	}
	code, _, loc := s.send(t, boss, "POST", "/integrations/credentials/check", url.Values{"name": {"unused"}}, true)
	if code != 303 || !strings.HasPrefix(loc, "/integrations/credentials?checked=unused") {
		t.Fatalf("check: %d %s", code, loc)
	}
	if p := s.get(t, boss, loc); !strings.Contains(p, "Nothing uses this credential, so there is nothing to check it against.") {
		t.Fatalf("a credential nothing uses:\n%s", p)
	}
	n := len(s.chk.asked)
	s.chk.problem = "notes refused the credential (401)."
	_, _, loc = s.send(t, boss, "POST", "/integrations/credentials/check", url.Values{"name": {"notes-token"}}, true)
	if len(s.chk.asked) != n+1 || s.chk.asked[n] != "notes@" {
		t.Fatalf("the check must try the tool server that uses the credential: %v", s.chk.asked)
	}
	p := s.get(t, boss, loc)
	if !strings.Contains(p, `href="/integrations/tools/notes"`) || !strings.Contains(owner(p), "did not accept the credential") || strings.Contains(owner(p), "401") {
		t.Fatalf("the credential's check shows the user's outcome in plain words:\n%s", p)
	}
	if code, _, _ := s.send(t, s.login(t, "guest"), "POST", "/integrations/credentials/check", url.Values{"name": {"unused"}}, true); code != 403 {
		t.Fatalf("a member checks: %d", code)
	}
}

// With the broker down, a Check is not answered by the old result: the page shows this press's failure in plain words, with its time, from the tool server's page and from the
// credential's.
func TestACheckWithTheBrokerDownShowsThatNotTheOldGreen(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.declare(t, "notes-token", "", domain.ClassTool, "value")
	s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"fixed"}, "cred": {"credentials/notes-token/value"}}, true)
	if p := s.get(t, boss, "/integrations/tools/notes"); !strings.Contains(p, "Last check") || !strings.Contains(p, "ok") {
		t.Fatalf("the save's check is green first:\n%s", p)
	}
	s.chk.err = errors.New("the broker did not answer")
	_, _, loc := s.send(t, boss, "POST", "/integrations/tools/check", url.Values{"name": {"notes"}}, true)
	p := owner(s.get(t, boss, loc))
	if !strings.Contains(p, "own helper did not answer, so nothing was checked") || strings.Contains(p, "offers 2 tools") || !strings.Contains(p, `class="refuse"`) {
		t.Fatalf("the tool server's page shows the old green as the answer:\n%s", p)
	}
	_, _, loc = s.send(t, boss, "POST", "/integrations/credentials/check", url.Values{"name": {"notes-token"}}, true)
	if p := owner(s.get(t, boss, loc)); !strings.Contains(p, "own helper did not answer, so nothing was checked") || strings.Contains(p, "offers 2 tools") {
		t.Fatalf("the credential's check shows the old green:\n%s", p)
	}
}

// A credential's Check on a skill source is a read-only probe: the copy and the head do not move.
func TestACredentialCheckOfASkillSourceFetchesNothing(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.declare(t, "acc-skills-token", "", domain.ClassTool, "value")
	s.send(t, boss, "POST", "/integrations/skills", url.Values{"name": {"acc"}, "url": {accURL}, "ref": {"main"}, "cred": {"credentials/acc-skills-token/value"}}, true)
	s.tok.value = "bot-token"
	mirrors := len(s.sk.mirrors)
	_, _, loc := s.send(t, boss, "POST", "/integrations/credentials/check", url.Values{"name": {"acc-skills-token"}}, true)
	p := owner(s.get(t, boss, loc))
	if len(s.sk.mirrors) != mirrors || len(s.sk.probes) == 0 || !strings.Contains(p, "Nothing was fetched") || !strings.Contains(p, "skill source acc") || strings.Contains(p, "skill_source") {
		t.Fatalf("the check fetched, or did not probe (mirrors %v, probes %v):\n%s", s.sk.mirrors, s.sk.probes, p)
	}
}
