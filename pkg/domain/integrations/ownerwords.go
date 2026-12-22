package integrations

import (
	"fmt"
	"regexp"
	"strings"
)

// Owner words: the ONE place that turns what an integration said when it failed (a Go error, a git message, an HTTP status, a connector's text) into what the owner reads: a
// plain sentence that says what happened and what to do, and the page that fixes it. A failure is classed (Class), and each kind of integration maps each class to a sentence
// and to its fix links (Explain). The raw text is kept as Detail, shown behind a "Details" disclosure for debugging, never as the answer. A connector may name the class itself
// (the "class" of its check answer); where it does not, ClassOf reads the raw text. Nothing else in the product words a failed Check.

// Kind is the kind of integration whose Check failed.
type Kind string

// The integrations that have a Check.
const (
	KindProvider    Kind = "provider"
	KindCodeHost    Kind = "code host"
	KindToolServer  Kind = "tool server"
	KindSkillSource Kind = "skill source"
)

// Class is what went wrong, in the owner's terms.
type Class string

// The classes of a failed Check. The vocabulary is closed: a connector that names an unknown class gets ClassOther.
const (
	ClassAuth         Class = "auth"          // the credential was refused
	ClassNoCredential Class = "no_credential" // no credential is set, or it holds no value
	ClassForbidden    Class = "forbidden"     // the credential is known but may not do this (scope, rights)
	ClassUnreachable  Class = "unreachable"   // nothing answered at the address
	ClassNotFound     Class = "not_found"     // the address answered, but the thing is not there
	ClassLimit        Class = "limit"         // rate limit, quota or credit used up
	ClassBlocked      Class = "blocked"       // Paranoia's own rule refused the address
	ClassInternal     Class = "internal"      // Paranoia's own helper (broker, module) did not answer
	ClassOther        Class = "other"         // not told
	ClassPlain        Class = "plain"         // the Text is already the owner's sentence (a check with its own words, say the stdio server's "no image carries it")
)

var classes = []Class{ClassAuth, ClassNoCredential, ClassForbidden, ClassUnreachable, ClassNotFound, ClassLimit, ClassBlocked, ClassInternal, ClassOther} // the ones a connector may name; ClassPlain is Paranoia's own

// ParseClass reads a class a connector named; an empty or unknown one is "" (the caller then classes the raw text).
func ParseClass(s string) Class {
	for _, c := range classes {
		if string(c) == strings.TrimSpace(s) {
			return c
		}
	}
	return ""
}

// ClassOf classes a raw failure text: what a connector, the broker, the network or git printed. It is the FALLBACK for a failure whose connector named no class (Failed prefers the
// connector's). The first rule that matches wins, so the specific rules come first: Paranoia's own helper failing before the generic "did not answer", and the status codes only
// as a status ("HTTP 401", "status 401", "(401)", git's "returned error: 401"), never inside a port such as :8401. What matches none is ClassOther.
func ClassOf(raw string) Class {
	t := strings.ToLower(raw)
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(t, s) {
				return true
			}
		}
		return false
	}
	status := func(code string) bool {
		return regexp.MustCompile(`(?:\b(?:http|status)\s*:?\s*|\(|returned error:\s*)` + code + `\b`).MatchString(t)
	}
	switch {
	case has("no key is set", "no bot token", "has no token", "no value yet", "holds no value", "credential is not set"):
		return ClassNoCredential
	case has("never list", "not checked:", "is not allowed to be reached"):
		return ClassBlocked
	case has("broker did not answer", "the check did not run", "no broker", "fork/exec", "exec format error", "cannot execute", "answer breaks the contract", "not installed as the contract requires"): // Paranoia's own helper, or a program that could not start here: not the host's fault
		return ClassInternal
	case status("429") || has("rate limit", "too many requests", "quota", "credit"):
		return ClassLimit
	case status("401") || has("unauthorized", "authentication failed", "refused the key", "refused the token", "refused the credential", "bad credentials", "invalid token", "invalid api key", "missing authentication", "expired or was revoked"):
		return ClassAuth
	case status("403") || has("forbidden", "permission denied", "not allowed", "lacks the scope", "cannot push", "not push to"):
		return ClassForbidden
	case has("did not answer", "does not answer", "connection refused", "dial tcp", "no such host", "could not resolve host", "failed to connect", "could not connect to server", "timeout", "timed out", "deadline exceeded", "unreachable", "connect:", ": eof", "unexpected eof", "cannot be reached", "could not be reached", "network is", "tls", "x509", "connection reset"):
		return ClassUnreachable
	case status("404") || has("not found", "does not exist", "no such", "no repository"):
		return ClassNotFound
	}
	return ClassOther
}

// ClassOfCall classes the error of a call to a connector through the broker. Internal only when the helper itself failed: the broker did not answer, the connector did not run, or it
// answered with an invalid answer (those texts are ClassOf's internal rules). A connector that ran and exited with a failure is read by what it said (an address that does not
// answer is unreachable, not Paranoia's fault); what it said that matches no rule is "other", not "internal".
func ClassOfCall(raw string) Class {
	if c := ClassOf(raw); c != ClassOther {
		return c
	}
	if strings.Contains(strings.ToLower(raw), "the connector's") && strings.Contains(strings.ToLower(raw), " failed (") {
		return ClassOther
	}
	return ClassInternal // nothing was said by a connector: the call itself did not work
}

// Link is a page that fixes something: what the link says and where it goes.
type Link struct{ Label, Href string }

// Words is the owner's answer for one failed Check: the sentence and the pages that fix it (the first is the main one).
type Words struct {
	Text  string
	Fixes []Link
}

// Outcome is a Check as the page shows it: green or red, the sentence, the fix links of a red one, and the raw detail for the "Details" disclosure.
type Outcome struct {
	OK     bool
	Text   string
	Fixes  []Link
	Detail string
}

// Failed is the Check of a failure of this class: its plain sentence as Text, the class, and the raw text as Detail. The class is the connector's when it named one, else the raw
// text's. This is the only constructor of a failed Check.
func Failed(kind Kind, name string, class Class, raw string, at Check) Check {
	if class == ClassPlain { // the words are the owner's already
		at.OK, at.Class, at.Text, at.Detail = false, class, strings.TrimSpace(raw), ""
		return at
	}
	if class == "" || class == ClassOther { // a connector that says "other" has not said what; the text may
		class = ClassOf(raw)
	}
	at.OK, at.Class, at.Detail = false, class, strings.TrimSpace(raw)
	at.Text = Explain(kind, class, name).Text
	return at
}

// Owner is the Check as the page shows it. A failure saved before classes existed has the raw text as its Text and no class: it is classed now, and its raw text moves to Detail.
func (c Check) Owner(kind Kind, name string) Outcome {
	if c.OK {
		return Outcome{OK: true, Text: c.Text}
	}
	class, detail := c.Class, c.Detail
	if class == ClassPlain {
		return Outcome{Text: c.Text, Fixes: []Link{link("Open Health", "/health")}}
	}
	if class == "" {
		class, detail = ClassOf(c.Text), c.Text
	}
	w := Explain(kind, class, name)
	return Outcome{Text: w.Text, Fixes: w.Fixes, Detail: detail}
}

func link(label, href string) Link { return Link{label, href} }

// the pages that fix things
func providerKeyPage(name string) string { return providerPage(name) + "/key" }
func hostPage(name string) string        { return "/integrations/code-hosts/" + name }

func providerPage(name string) string { return "/integrations/providers/" + name }
func toolPage(name string) string     { return "/integrations/tools/" + name }

// Explain is the sentence and the fix links for a failure of this class on this integration. Every sentence says what happened and starts what to do with a verb and its object;
// none carries a status code, an address, a path or a Go or git error: those are the Detail.
func Explain(kind Kind, class Class, name string) Words {
	if class == "" {
		class = ClassOther
	}
	switch kind {
	case KindProvider:
		return explainProvider(class, name)
	case KindCodeHost:
		return explainCodeHost(class, name)
	case KindToolServer:
		return explainToolServer(class, name)
	case KindSkillSource:
		return explainSkillSource(class)
	}
	return Words{fmt.Sprintf("The check of this %s failed. Press Check now again, or open Details to see why.", kind), []Link{link("Open Health", "/health")}}
}

var health = link("Open Health", "/health")

func explainProvider(class Class, name string) Words {
	key := link("Change the key", providerKeyPage(name))
	switch class {
	case ClassAuth:
		return Words{"The provider did not accept the key. Make a new key on the provider's site, then paste it on the key page and press Save and check.", []Link{key}}
	case ClassNoCredential:
		return Words{"No key is set for this provider yet. Enter the key on the key page and press Save and check.", []Link{key}}
	case ClassForbidden:
		return Words{"The provider knows the key but does not let it do this. Give the key the rights the provider asks for, or make a new key, then press Check now.", []Link{key}}
	case ClassNotFound:
		return Words{"Nothing was found at the provider's address. Open Health to see what is set, then press Check now.", []Link{health}}
	case ClassLimit:
		return Words{"The provider says too many requests were made or the credit is used up. Wait a few minutes or add credit on the provider's site, then press Check now.", []Link{health}}
	case ClassBlocked:
		return Words{"A host this provider needs is on the list of hosts Paranoia never calls, so nothing was sent. Open Health to see which, then press Check now.", []Link{health}}
	case ClassInternal:
		return Words{"Paranoia's own helper for this provider did not answer. Press Check now again, and open Health if it keeps failing.", []Link{health}}
	case ClassUnreachable:
		return Words{"The provider did not answer. Wait a few minutes and press Check now, and open Health if it keeps failing.", []Link{health}}
	}
	return Words{"The check failed for a reason Paranoia could not name. Press Check now again, or open Details to see what the provider said.", []Link{health}}
}

func explainCodeHost(class Class, name string) Words {
	tok := link("Change the bot token", hostPage(name)+"#host-token-box")
	open := link("Open the code host", hostPage(name))
	switch class {
	case ClassAuth:
		return Words{"The code host did not accept the bot's token. Make a new token for the bot on the code host, then paste it under Change the bot token and press Save and check.", []Link{tok}}
	case ClassNoCredential:
		return Words{"This code host has no bot token yet. Make a token for the bot on the code host and enter it under Change the bot token.", []Link{tok}}
	case ClassForbidden:
		return Words{"The bot's token is not allowed to do this. Give the bot the rights Paranoia asks for on the code host, or make a new token, then press Check now.", []Link{tok}}
	case ClassNotFound:
		return Words{"Nothing was found at the code host's address. Remove this code host and add it again with the right address.", []Link{open}}
	case ClassLimit:
		return Words{"The code host says too many requests were made. Wait a few minutes, then press Check now.", []Link{open}}
	case ClassBlocked:
		return Words{"The code host's address is on the list of hosts Paranoia never calls, so nothing was sent. Remove this code host and add it again with another address.", []Link{open}}
	case ClassInternal:
		return Words{"Paranoia's own helper for this code host did not answer. Press Check now again, and open Health if it keeps failing.", []Link{open, health}}
	case ClassUnreachable:
		return Words{"The code host did not answer. Check that it is running and press Check now again; if the address is wrong, remove this code host and add it again.", []Link{open}}
	}
	return Words{"The check failed for a reason Paranoia could not name. Press Check now again, or open Details to see what the code host said.", []Link{open}}
}

func explainToolServer(class Class, name string) Words {
	page := toolPage(name)
	creds := link("Open Credentials", "/integrations/credentials")
	addr := link("Edit the address", page+"#t-url")
	switch class {
	case ClassAuth, ClassForbidden:
		return Words{"The tool server did not accept the credential it was given. Pick the right credential under Sign-in, or rotate that credential on the Credentials page, then press Check again.", []Link{creds, link("Change the sign-in", page+"#t-sign")}}
	case ClassNoCredential:
		return Words{"The tool server needs a credential and none is set. Pick one under Sign-in, or make one on the Credentials page, then press Check again.", []Link{creds, link("Change the sign-in", page+"#t-sign")}}
	case ClassNotFound:
		return Words{"The address answers, but no tool server is there. Correct the address below and press Check again.", []Link{addr, health}}
	case ClassLimit:
		return Words{"The tool server says too many requests were made. Wait a few minutes, then press Check again.", []Link{health}}
	case ClassBlocked:
		return Words{"The tool server's address is on the list of hosts Paranoia never calls. Use another address below and press Check again.", []Link{addr, health}}
	case ClassInternal:
		return Words{"Paranoia's own helper did not answer, so nothing was checked. Press Check again, and open Health if it keeps failing.", []Link{health}}
	case ClassUnreachable:
		return Words{"Nothing answers at the tool server's address. Start the tool server or correct its address below, then press Check again.", []Link{addr, health}}
	}
	return Words{"The check failed for a reason Paranoia could not name. Press Check again, or open Details to see what the tool server said.", []Link{health}}
}

func explainSkillSource(class Class) Words {
	add := link("Add it again", "/integrations/skills#src-add")
	creds := link("Open Credentials", "/integrations/credentials")
	switch class {
	case ClassAuth, ClassNotFound, ClassForbidden:
		return Words{"The git server did not let Paranoia in, or there is no repository at that address. Check the address and the credential, then remove this source and add it again.", []Link{add, creds}}
	case ClassNoCredential:
		return Words{"The credential of this source holds no value. Open Credentials, enter its value and press Fetch now.", []Link{creds}}
	case ClassLimit:
		return Words{"The git server says too many requests were made. Wait a few minutes, then press Fetch now.", []Link{health}}
	case ClassBlocked:
		return Words{"This address is on the list of hosts Paranoia never calls. Remove this source and add it again with another address.", []Link{add}}
	case ClassInternal:
		return Words{"Paranoia's own helper could not fetch it. Press Fetch now again, and open Health if it keeps failing.", []Link{health}}
	case ClassUnreachable:
		return Words{"The git server did not answer. Check that it is running and press Fetch now again; if the address is wrong, remove this source and add it again.", []Link{add}}
	}
	return Words{"The fetch failed for a reason Paranoia could not name. Press Fetch now again, or open Details to see what the git server said.", []Link{health}}
}
