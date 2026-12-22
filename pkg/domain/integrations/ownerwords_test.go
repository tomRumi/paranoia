package integrations_test

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	domain "agent_orchestrator/pkg/domain/integrations"
)

var allKinds = []domain.Kind{domain.KindProvider, domain.KindCodeHost, domain.KindToolServer, domain.KindSkillSource}
var allClasses = []domain.Class{domain.ClassAuth, domain.ClassNoCredential, domain.ClassForbidden, domain.ClassUnreachable, domain.ClassNotFound, domain.ClassLimit, domain.ClassBlocked, domain.ClassInternal, domain.ClassOther}

// the owner's rules for a red answer, as the journey gate reads them (ci/acceptance/journeys/words.js judgeRed): no status code, no address, path, error chain or Go/git text, and an
// instruction that starts with a verb and has an object. The journey's own table is run over these messages too (OWNER_WORDS_OUT, ci/gates/owner-words.sh).
var (
	jargon      = regexp.MustCompile(`(?i)dial tcp|connection refused|\bHTTP\b|\b[1-5]\d\d\b|exit status|\bremote:|\bfatal:|Authentication failed|://|\blocalhost|\b\d{1,3}(\.\d{1,3}){3}\b|[{}]|\bnil\b|\bEOF\b|context deadline|x509|/[a-z]+/[a-z]+`)
	verbs       = `press|click|retry|check|make|give|add|open|set|fill|sign in|log in|paste|enter|start|restart|try|fix|change|edit|pick|choose|install|update|rotate|use|turn on|switch|ask|go to|see|make sure|remove|create|select|save|type|upload|wait for|wait|read|replace|connect|correct`
	instruction = regexp.MustCompile(`(?i)(?:^|[.;:!?,]\s+|\b(?:please|then|first|and then|and|or|you can|next|otherwise|now)\s+)(?:` + verbs + `)\s+([A-Za-z0-9'"#/_-]+)`)
	notObject   = map[string]bool{"again": true, "now": true, "later": true, "first": true, "nothing": true, "anything": true, "it": true, "up": true, "out": true, "off": true, "on": true, "in": true, "to": true, "and": true, "or": true, "but": true, "please": true, "not": true, "no": true, "never": true}
)

// saysWhatToDo is words.js's hasAction: a verb that starts an instruction, followed by an object ("press Check now", not "try again").
func saysWhatToDo(text string) bool {
	for _, m := range instruction.FindAllStringSubmatch(text, -1) {
		if !notObject[strings.ToLower(m[1])] {
			return true
		}
	}
	return false
}

func TestEveryOwnerSentenceIsPlainAndSaysWhatToDo(t *testing.T) {
	for _, k := range allKinds {
		for _, c := range allClasses {
			w := domain.Explain(k, c, "x1")
			if m := jargon.FindString(w.Text); m != "" {
				t.Errorf("%s/%s: %q has jargon %q", k, c, w.Text, m)
			}
			if !saysWhatToDo(w.Text) {
				t.Errorf("%s/%s: %q says nothing to do", k, c, w.Text)
			}
			if len(strings.Fields(w.Text)) < 8 {
				t.Errorf("%s/%s: %q is too short to say what happened and what to do", k, c, w.Text)
			}
			if len(w.Fixes) == 0 {
				t.Errorf("%s/%s: no page fixes it", k, c)
			}
			for _, l := range w.Fixes {
				if !strings.HasPrefix(l.Href, "/") || strings.HasPrefix(l.Href, "//") || l.Label == "" {
					t.Errorf("%s/%s: the fix link %+v is not a page of this product", k, c, l)
				}
			}
		}
	}
}

// What each integration printed when it failed, as the product meets it (the journey's red list), is classed and worded: the raw text is the Detail, never the answer.
func TestRawErrorsBecomeOwnerWords(t *testing.T) {
	rows := []struct {
		kind  domain.Kind
		raw   string
		class domain.Class
	}{
		{domain.KindProvider, "OpenRouter refused the key (HTTP 401: Missing Authentication header).", domain.ClassAuth},
		{domain.KindProvider, "OpenRouter did not answer (dial tcp: lookup openrouter.ai: no such host).", domain.ClassUnreachable},
		{domain.KindProvider, "No key is set for this provider.", domain.ClassNoCredential},
		{domain.KindProvider, "Anthropic refused the key (HTTP 429: rate limit).", domain.ClassLimit},
		{domain.KindToolServer, `acc_bad does not answer (calling "initialize": rejected by transport: dial tcp 127.0.0.1:9: connect: connection refused).`, domain.ClassUnreachable},
		{domain.KindToolServer, "acc refused the credential (401 Unauthorized). Check the secret credentials/acc/value.", domain.ClassAuth},
		{domain.KindSkillSource, "remote: Unauthorized; Authentication failed for 'http://127.0.0.1:3030/paranoia-bot/no-such-repository.git/'", domain.ClassAuth},
		{domain.KindSkillSource, "fatal: repository 'http://127.0.0.1:3030/x/y.git/' not found", domain.ClassNotFound},
		{domain.KindCodeHost, "Forgejo refused the token (401): it is not a token of this instance, or it was deleted", domain.ClassAuth},
		{domain.KindCodeHost, "the instance did not answer its version: HTTP 0 ", domain.ClassUnreachable},
		{domain.KindCodeHost, "Forgejo refused to say who the token belongs to (403): token does not have at least one of required scope(s)", domain.ClassForbidden},
	}
	for _, r := range rows {
		c := domain.Failed(r.kind, "x1", "", r.raw, domain.Check{At: time.Now()})
		if c.OK || c.Class != r.class {
			t.Errorf("%q: class %q, want %q", r.raw, c.Class, r.class)
		}
		if c.Detail != strings.TrimSpace(r.raw) || jargon.MatchString(c.Text) || strings.Contains(c.Text, r.raw) {
			t.Errorf("%q: the answer is %q (detail %q): the raw text must be behind Details only", r.raw, c.Text, c.Detail)
		}
		o := c.Owner(r.kind, "x1")
		if o.OK || o.Text != c.Text || o.Detail != strings.TrimSpace(r.raw) || len(o.Fixes) == 0 {
			t.Errorf("%q: the page shows %+v", r.raw, o)
		}
	}
}

// A connector that names the class is believed; one that names a class outside the vocabulary is not.
func TestAConnectorsClassWinsOverTheText(t *testing.T) {
	c := domain.Failed(domain.KindProvider, "p", domain.ParseClass("forbidden"), "HTTP 401", domain.Check{})
	if c.Class != domain.ClassForbidden {
		t.Fatalf("the connector's class: %q", c.Class)
	}
	if domain.ParseClass("catastrophe") != "" || domain.ParseClass("") != "" || domain.ParseClass("plain") != "" {
		t.Fatal("a class outside the vocabulary is read as none")
	}
}

// A failure saved before classes existed holds its raw text as its Text: the page classes it and moves the raw text to Details.
func TestAnOldRawFailureIsWordedWhenShown(t *testing.T) {
	old := domain.Check{At: time.Now(), Text: "The fetch failed: remote: Unauthorized; Authentication failed for 'http://127.0.0.1:3030/x.git'."}
	o := old.Owner(domain.KindSkillSource, "src")
	if jargon.MatchString(o.Text) || o.Detail != old.Text || len(o.Fixes) == 0 {
		t.Fatalf("an old failure: %+v", o)
	}
	if ok := (domain.Check{At: time.Now(), OK: true, Text: "Fetched branch main."}).Owner(domain.KindSkillSource, "src"); !ok.OK || ok.Text != "Fetched branch main." || ok.Detail != "" || len(ok.Fixes) != 0 {
		t.Fatalf("a green check is shown as it is: %+v", ok)
	}
	plain := domain.Failed(domain.KindToolServer, "t", domain.ClassPlain, "Not by: template.", domain.Check{})
	if o := plain.Owner(domain.KindToolServer, "t"); o.Text != "Not by: template." || o.Detail != "" {
		t.Fatalf("a check with its own words keeps them: %+v", o)
	}
}

// OWNER_WORDS_OUT=file: write every message (kind, class, text) as JSON, for the journey gate's words.js (ci/gates/owner-words.sh) to judge.
func TestDumpOwnerWords(t *testing.T) {
	out := os.Getenv("OWNER_WORDS_OUT")
	if out == "" { // only the owner-words gate dumps
		return
	}
	type row struct{ Kind, Class, Text string }
	var rows []row
	for _, k := range allKinds {
		for _, c := range allClasses {
			rows = append(rows, row{string(k), string(c), domain.Explain(k, c, "x1").Text})
		}
	}
	b, _ := json.MarshalIndent(rows, "", " ")
	if err := os.WriteFile(out, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The traps of reading a class from raw text (the cause of the wrong-class bugs): each row is a text that used to be classed wrong.
func TestClassOfTraps(t *testing.T) {
	rows := []struct {
		raw   string
		class domain.Class
	}{
		{"the broker did not answer", domain.ClassInternal},                                                                            // "did not answer" is not the broker's rule's to lose
		{"the check did not run: the broker did not answer (connection refused)", domain.ClassInternal},                                //
		{"Forgejo at http://10.0.0.5:8401 does not answer: timed out", domain.ClassUnreachable},                                        // 401 inside a port
		{"GitHub at http://host:8403 does not answer: connection refused", domain.ClassUnreachable},                                    // 403 inside a port
		{"dial tcp 10.0.0.5:8429: i/o timeout", domain.ClassUnreachable},                                                               // 429 inside a port
		{"dial tcp 10.0.0.5:8404: connect: connection refused", domain.ClassUnreachable},                                               // 404 inside a port
		{"the host answered HTTP 401", domain.ClassAuth},                                                                               //
		{"the host answered status 403", domain.ClassForbidden},                                                                        //
		{"the host answered HTTP 429", domain.ClassLimit},                                                                              //
		{"Forgejo refused the token (401): deleted", domain.ClassAuth},                                                                 //
		{"the connector's host_check failed (exit status 1): fork/exec /usr/lib/x/connector: permission denied", domain.ClassInternal}, // a local exec error is ours
		{"remote: Permission denied to bot.", domain.ClassForbidden},                                                                   // the git server's is the host's
		{"fatal: unable to access 'https://x/y.git/': Failed to connect to x port 443 after 3 ms: Could not connect to server", domain.ClassUnreachable},
		{"Could not connect to server", domain.ClassUnreachable},
		{"probe: fatal: unable to access 'https://x/y.git/': The requested URL returned error: 401", domain.ClassAuth},
		{"probe: fatal: unable to access 'https://x/y.git/': The requested URL returned error: 403", domain.ClassForbidden},
		{"probe: fatal: unable to access 'https://x/y.git/': The requested URL returned error: 404", domain.ClassNotFound},
		{"probe: fatal: unable to access 'https://x/y.git/': The requested URL returned error: 429", domain.ClassLimit},
		{"probe: fatal: unable to access 'https://x:8403/y.git/': Failed to connect to x port 8403 after 3 ms: Could not connect to server\nprobe: https://x:8403/y.git could not be reached", domain.ClassUnreachable},
		{"probe: https://x/y.git could not be reached", domain.ClassUnreachable},
		{"the connector's answer breaks the contract: host_check: no ok", domain.ClassInternal},
		{"something nobody foresaw", domain.ClassOther},
	}
	for _, r := range rows {
		if got := domain.ClassOf(r.raw); got != r.class {
			t.Errorf("ClassOf(%q) = %q, want %q", r.raw, got, r.class)
		}
	}
}

// A connector's own class is preferred; "other" from a connector is "not said", so the text may say.
func TestFailedPrefersTheConnectorsClass(t *testing.T) {
	c := domain.Failed(domain.KindCodeHost, "h", domain.ClassUnreachable, "HTTP 401 in the text", domain.Check{})
	if c.Class != domain.ClassUnreachable {
		t.Fatalf("the connector's class lost: %q", c.Class)
	}
	if c := domain.Failed(domain.KindCodeHost, "h", domain.ClassOther, "Forgejo refused the token (401)", domain.Check{}); c.Class != domain.ClassAuth {
		t.Fatalf("other from a connector is read from its text: %q", c.Class)
	}
}

// What a call to a connector through the broker printed: internal only when the helper itself failed.
func TestClassOfCall(t *testing.T) {
	for raw, want := range map[string]domain.Class{
		"the connector's answer breaks the contract: host_check: x":                                         domain.ClassInternal,
		"the connector is not installed as the contract requires: /x does not exist":                        domain.ClassInternal,
		"the connector's host_check failed (exit status 1): Forgejo at http://h:1 does not answer: refused": domain.ClassUnreachable,
		"the connector's host_check failed (exit status 1): Traceback KeyError":                             domain.ClassOther,
		"broker: no reply": domain.ClassInternal,
	} {
		if got := domain.ClassOfCall(raw); got != want {
			t.Errorf("ClassOfCall(%q) = %q, want %q", raw, got, want)
		}
	}
}
