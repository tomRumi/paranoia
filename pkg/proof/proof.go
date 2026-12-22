// Package proof is the one rule for "a tester's pass rests on its own evidence that the change works for the change's user". What counts as that evidence depends on what the change IS, so the
// project declares the kind (projects.evidence, seeded from a project.json (ci/fixtures/projects/<slug> for the fixtures) "evidence"): {"kind": "web", "url": "...", "pages": [...]}. The rule is one table, kind -> what
// a pass needs; the broker applies it in submit_result (pkg/broker/result.go) and the run is told it in /inbox/ready.md (pkg/render), both through this package.
//
//	web      built (pkg/visitor): two screenshots stored as real images, and the target's own health at submit; how the tester looks is advice, not a rule
//	files    built: a change whose user meets files or code, no screen: the changed files from the product's own diff of the card branch, and a command the run's recorded tool calls show ended ok
//	cli      NOT built yet: the command run, its output and exit code shown
//	library  NOT built yet: the function called in a test, the result shown
//	api      NOT built yet: the endpoint called, the response shown
//	(none)   no kind declared: a pass is refused, in words that say where the owner sets it (the project's settings); a pass without a kind of proof is a pass without evidence
//
// A kind that is declared but not built refuses the pass, in words that name the kind. The product holds no knowledge of any one outside system: the kind says what proof is, not where.
package proof

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/proof/kinds"
	"agent_orchestrator/pkg/visitor"
)

// Kinds is the table of evidence kinds (pkg/proof/kinds, which imports nothing, so the projects service can check a kind without this package).
var Kinds = kinds.Known

// Describe is the kind in words, for the settings screen.
func Describe(kind string) string {
	switch kind {
	case "web":
		return "web: a page a visitor uses (screenshots stored as images, the site's own health)"
	case "files":
		return "files: files or code with no screen (the changed files shown, what was run with its output)"
	}
	return kind
}

// Declared is a project's declaration.
type Declared struct {
	Kind  string   `json:"kind"`
	URL   string   `json:"url"`   // web: the address the pages are opened on
	Pages []string `json:"pages"` // web: pages to open besides what the publish touched
}

// Parse reads projects.evidence ({} or empty: nothing declared).
func Parse(raw []byte) Declared {
	var d Declared
	json.Unmarshal(raw, &d)
	d.Kind, d.URL = strings.ToLower(strings.TrimSpace(d.Kind)), strings.TrimSpace(d.URL)
	return d
}

// Rule is what a pass needs from this project.
type Rule struct {
	Missing []string // what the run has not shown yet; a pass is refused while any is left
	// Owner is set when the pass is refused for the project's configuration, not for the run's work: the owner's sentence (Unjudgeable) and nothing the agent could do changes it.
	Owner string
}

// Unjudgeable is why this declaration can judge no pass at all, in the owner's words (what is wrong and where to set it), or "" when it can. Readiness (pkg/wfbind) and the refused
// submit (pkg/broker) both say this sentence, so the owner reads one thing on the project page and on the card. The field is "Evidence" in the project's settings.
func Unjudgeable(d Declared) string {
	const where = "Choose it under Evidence in the project's settings."
	switch built, known := Kinds[d.Kind]; {
	case d.Kind == "":
		return "The project declares no evidence kind, so a tester's pass is always refused. " + where
	case !known:
		return fmt.Sprintf("The project's evidence kind %q is not one the product knows (web or files). %s", d.Kind, where)
	case !built:
		return fmt.Sprintf("The project's evidence kind %q is not built yet, so the product cannot judge a pass (web or files). %s", d.Kind, where)
	case d.Kind == "web" && d.URL == "":
		return "The project declares the evidence kind web without the site address a tester opens. Add the address under Evidence in the project's settings."
	}
	return ""
}

// Check applies the rule of the project's kind to the run. touched are the pages the card's publish returned.
func Check(ctx context.Context, q visitor.Q, runID int64, d Declared, touched []string) (Rule, error) {
	owner := Unjudgeable(d)
	switch built, known := Kinds[d.Kind]; {
	case d.Kind == "":
		return Rule{Owner: owner, Missing: []string{"this project declares no evidence kind; the owner sets it in the project's settings (web, files, cli, library or api). Without it the product cannot say what proof a pass needs, so no pass is accepted. Report bug or fail with what you saw, or ask the owner"}}, nil
	case !known:
		return Rule{Owner: owner, Missing: []string{fmt.Sprintf("the project declares the evidence kind %q, which is not a kind (web, files, cli, library, api): the owner corrects the declaration", d.Kind)}}, nil
	case !built:
		return Rule{Owner: owner, Missing: []string{fmt.Sprintf("the project declares the evidence kind %q and its rule is not built yet, so the product cannot judge a pass: change the declaration or ask the owner. Report bug or fail with what you saw, or send the pass back to the owner", d.Kind)}}, nil
	}
	if d.Kind == "files" {
		m, err := filesMissing(ctx, q, runID)
		return Rule{Missing: m}, err
	}
	if d.URL == "" {
		return Rule{Owner: owner, Missing: []string{"the project declares the evidence kind web without the address to open (evidence.url): the owner completes the declaration"}}, nil
	}
	m, err := visitor.Missing(ctx, q, runID)
	return Rule{Missing: m}, err
}

// PagesUnderTest are the pages a web tester is told to look at: the pages the card's publish touched; the pages the card names with a link (evidence kind link, on the project's site: before a publish
// that is the draft or preview under test); the pages the project declares (evidence.pages). Only when none is named, any page of the site. What the tester is told (Brief) reads it; the rule (Check) does not.
func PagesUnderTest(ctx context.Context, q visitor.Q, runID int64, d Declared, touched []string) ([]string, error) {
	pages := append([]string{}, touched...)
	rows, err := q.Query(ctx, `SELECT e.url FROM ao.evidence e JOIN ao.runs r ON r.card_id=e.card_id WHERE r.id=$1 AND e.kind='link' AND coalesce(e.url,'')<>'' ORDER BY e.id`, runID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return nil, err
		}
		if visitor.SameSite(u, d.URL) {
			pages = append(pages, u)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pages = append(pages, d.Pages...)
	seen := map[string]bool{}
	var out []string
	for _, p := range pages {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// Brief is what a tester of this project is told in its ready.md about the proof its pass needs ("" for a role or project that has none to tell). pages are PagesUnderTest.
func Brief(d Declared, pages []string) string {
	switch built, known := Kinds[d.Kind]; {
	case d.Kind == "":
		return "Evidence: this project declares no evidence kind (the owner sets it in the project's settings), so a pass is refused. Report what you saw as bug or fail, or ask the owner.\n"
	case !known || !built:
		return fmt.Sprintf("Evidence: this project declares the evidence kind %q, whose rule is not built yet; a pass will be refused with that reason. Report what you saw as bug or fail.\n", d.Kind)
	}
	if d.Kind == "files" {
		return filesBrief
	}
	return visitor.Brief(d.URL, pages)
}

const filesBrief = "Evidence: this project's changes are files or code, so your pass needs evidence the product records itself, and the broker refuses a pass without it: (1) the changed files: the product reads the card's branch against main from the project repository when your run starts, you attach nothing for it; " +
	"(2) what you ran: run the command the acceptance names in your shell (the product reads your run's own recorded tool calls; a command that did not end ok does not count). Text you attach with attach_evidence kind diff or transcript is for the reviewer to read, it is not the proof. A change you could not run is a bug or a fail, not a pass.\n"

// filesMissing: the changed files and what was run come from the product's record, never from text the agent wrote (R3 of the slice-6 review). The changed files are the evidence row of kind branch_diff
// the app wrote when the run was prepared (cmd/ao/change.go recordChange: git diff of the card's branch against main, from the bare repository; attach_evidence cannot write that kind). What was run is
// the run's own tool lines (the same record the browser rule reads, ao.log_lines kind 'tool', via visitor.SettledCalls): at least one command call that ended ok.
func filesMissing(ctx context.Context, q visitor.Q, runID int64) ([]string, error) {
	var m []string
	// the run's newest record of the branch: a diff is a change; the sentence that says the branch is main is a record that there is none; a project with no repository says so in its own words
	var body string
	rows, err := q.Query(ctx, `SELECT coalesce(body,''), coalesce(card_id,0) FROM ao.evidence WHERE run_id=$1 AND kind='branch_diff' ORDER BY id DESC LIMIT 1`, runID)
	if err != nil {
		return nil, err
	}
	have := false
	var card int64
	for rows.Next() {
		have = true
		if err := rows.Scan(&body, &card); err != nil {
			rows.Close()
			return nil, err
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if have && body != "" {
		// a card that was published: its change is the one that was published, not the branch that is main now (evidence.Published)
		if body, err = evidence.Published(ctx, q, card, body); err != nil {
			return nil, err
		}
	}
	switch {
	case !have || body == "":
		m = append(m, "the product has no record of the changed files for this run (it reads the card's branch against main from the project repository when the run starts; a project with no repository has none), so a pass cannot rest on them: report what you saw as bug or fail, or ask the owner")
	case body != evidence.NoRepositoryText && !evidence.Changed(body):
		m = append(m, "the card's branch changes no file against main (the product's record of it), so there is no change for a pass to rest on: report what you saw as bug or fail, or ask the owner")
	}
	rows, err = q.Query(ctx, `SELECT text FROM ao.log_lines WHERE run_id=$1 AND kind='tool' ORDER BY seq`, runID)
	if err != nil {
		return nil, err
	}
	var lines []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return nil, err
		}
		lines = append(lines, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ran := false
	for _, c := range visitor.SettledCalls(lines) {
		if evidence.IsCommand(c) {
			ran = true
		}
	}
	if !ran {
		m = append(m, "the product's record of your run shows no command that ended ok: run what the acceptance names in your shell (text you attach is not the record). The product reads your run's log about once a second: if you ran it just now, wait a few seconds and submit again")
	}
	return m, nil
}
