// Package evidence checks what a gate asks for (design 4.4): each required entry must be present and, where it names a
// check, qualify. Without a model: SQL over rows the broker and the engine wrote. A check this build cannot judge fails closed.
//
// Whose evidence counts (design 4.4 "Real-review rule"). Evidence belongs to a run: the broker writes every row with the run that produced it. A gate is judged by
//   - the evidence of THIS PLACEMENT of the card (an older placement's work is not the work in front of the gate), and
//   - for the entries that are the reviewer's own (kind reviewer_check, the approver's proof that it looked itself), by the approver's own SESSION: the runs of the same agent on
//     this card in the same placement as the approver's run (the run of the agent gate's review, or the run an agent gate consumes). One session spans several runs (a question
//     to the owner ends a turn, the answer starts the next run of the same session), so a read made before the question counts after it; another agent's evidence never does.
//     Before the approver's run exists those entries are not judged yet.
//
// The two rules are written once, in scope below.
package evidence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// Checker implements the engine's Evidence interface over the database.
type Checker struct{}

type check struct {
	ServerNot      string `json:"server_not"` // a read of the target system: a call on a server other than this one AND on no server that keeps notes (the start recall and an agent's own notebook are reads too)
	Class          string `json:"class"`
	ArtifactOrStep bool   `json:"artifact_or_step"`
	OrStep         bool   `json:"or_step"` // with server_not: a command Paranoia ran for the run (Looked) counts as the look too (ownLookFor)
}

// Typed names the kinds whose file must be of a content type, and says in words what the kind is. The importer (pkg/agentfs) judges the BYTES of the file once, when it stores it, and stores no artifact for a file
// of another type; so a typed kind's row has an artifact only if its content is of the type; the gate (present) and the visitor check read the artifact's stored mime against Mimes, one rule. A file stored before the importer judged it is judged the same way. R4-6: a gate once passed on an .html file the agent called a screenshot.
var Typed = map[string]struct {
	Mimes []string
	What  string
}{
	"screenshot": {[]string{"image/png", "image/jpeg", "image/webp"}, "an image: a screenshot must be a PNG, JPEG or WebP image"},
}

// screenKinds are the kinds of entry that rest on a screen: a project that declares another evidence kind (files: code with no screen) has none to show, so no gate asks it for them. A project that
// declares nothing yet is asked as before (it cannot pass a tester until it declares a kind: pkg/proof Unjudgeable). The diff, the report and the reviewer's own checks are asked of every kind.
var screenKinds = map[string]bool{"screenshot": true}

// Asked says whether a gate's entry of this kind is asked of a project whose declared evidence kind is projectKind (as projects.evidence holds it: any case, may be empty).
func Asked(kind, projectKind string) bool {
	projectKind = strings.ToLower(strings.TrimSpace(projectKind))
	return !screenKinds[kind] || projectKind == "" || projectKind == "web"
}

// ownLookFor is the gate's entry as THIS project is asked it (the evidence kind a project declares decides what a gate can ask, as Asked does for the screen). The reviewer's own look at the target is a read-class
// call on a tool server that keeps no notes: a project that declares files (code with no screen) may have no such server to read, so its reviewer's own look is that read OR a command or a read it made on the
// repository that Paranoia ran for it (Looked). Every other entry, and every other kind of project, is asked as the gate is written.
func ownLookFor(ev graph.Evidence, projectKind string) graph.Evidence {
	if ev.Kind != ownKind || strings.ToLower(strings.TrimSpace(projectKind)) != "files" {
		return ev
	}
	var ck check
	if len(ev.Check) == 0 || json.Unmarshal(ev.Check, &ck) != nil || ck.ServerNot == "" {
		return ev
	}
	ck.OrStep = true
	ev.Check, _ = json.Marshal(ck)
	return ev
}

// LabelFor is the gate entry's label as THIS project is asked it: the label the workflow wrote says what the entry asks of a project that has a target system (a read of a tool server); for a project that
// declares files the gate asks the own look the way ownLookFor words it (a command of its own that Paranoia ran, a tool server's read counts too), so the label says that, from the same
// rule, never a read of a system the project has none of. Every other entry keeps its label.
func LabelFor(ev graph.Evidence, projectKind string) string {
	if strings.ToLower(strings.TrimSpace(projectKind)) != "files" {
		return ev.Label
	}
	if l, ok := lookOf(ownLookFor(ev, projectKind)); ok && l.label != "" {
		return l.label
	}
	return ev.Label
}

// look is how one own-look entry is worded to the gate's page (label), to the agent's brief (how) and to the fake harness (marker): one table, so the three cannot drift.
type look struct{ label, how, marker string }

// lookOf reads an entry's check (after ownLookFor) and says which own look it asks. ok false: the entry is not an own look, its own label and kind decide.
func lookOf(ev graph.Evidence) (l look, ok bool) {
	var ck check
	if len(ev.Check) > 0 && string(ev.Check) != "null" {
		json.Unmarshal(ev.Check, &ck)
	}
	switch {
	case ck.ServerNot != "" && ck.OrStep:
		return look{"Reviewer looked at the change itself (had Paranoia run a check, or read a tool server)", "your own look, in this run: " + runCheckHow + " (a read of a tool server counts too)", ownCheck}, true
	case ck.ServerNot != "":
		return look{"", fmt.Sprintf("your own look, in this run: call a %s tool of an MCP server other than %s (the notes server does not count)", ck.Class, ck.ServerNot), "read-other:" + ck.ServerNot}, true
	case ck.ArtifactOrStep || (ev.Kind == ownKind && (len(ev.Check) == 0 || string(ev.Check) == "null")):
		return look{"Reviewer had Paranoia run a check (run_check)", "your own check, in this run: " + runCheckHow + "; reading another agent's report does not count", ownCheck}, true
	}
	return look{}, false
}

// ownCheck is the marker of an entry that only a command run by Paranoia meets (or, for a files project's reviewer, a tool server's read).
const ownCheck = "own-check"

const runCheckHow = "call the factory tool run_check with a command that looks at the change (its diff, its tests) and ends with exit code 0; a command in your own shell is not recorded as the look, and an attached file is not one"

// projectKindOf is the evidence kind the card's project declares ("" when none).
func projectKindOf(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, card int64) (string, error) {
	var k string
	err := q.QueryRow(ctx, `SELECT coalesce(p.evidence->>'kind','') FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&k)
	return k, err
}

// The product's own record of a card's change (kind branch_diff, written by cmd/ao/change.go from the project repository, never by an agent) is a diff, or one of two sentences that say why there is
// none. These three are the whole vocabulary of that record and every reader (the diff gate here, the tester's pass in pkg/proof) asks them, never a text of its own: NoRepositoryText and
// NoChange write it, Changed reads it. (pkg/evidence is the leaf both pkg/proof and pkg/visitor already stand on; pkg/proof imports pkg/visitor, so it cannot hold them.)
const (
	NoRepositoryText = "This project keeps no repository (its /work is scratch, one per agent), so there is no record of changed files to show; a pass rests on a command the run ran."
	NoChangeText     = "The branch has no change against main, so there is nothing to review."
	// NoRecordText is the gate's reason when the product has written no record of the branch at all: it writes one when every run starts, so none means the check did not run.
	NoRecordText = "The product has no record of the card's branch against main (it writes one when a run starts), so the change cannot be judged."
)

// NoChange is the sentence the record holds when the card's branch is main.
func NoChange(branch string) string {
	return "The card's branch " + branch + " changes no file against main."
}

// Changed says whether a record of the branch shows a change: it holds a diff. The two sentences (no repository, no change) and an empty body do not.
func Changed(body string) bool { return strings.Contains(body, "diff --git ") }

// Querier is what Published needs of a database handle (a pgx.Tx or the broker's pool).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Published is the ONE reading of a card's change once it has been merged (the publish connector's done effect, pkg/engine/connector.go afterMerge): after the merge main equals the branch, so the
// product's newest record of the branch against main (newest, which the caller read in its own scope) is the sentence NoChange, and no later run could ever rest on a change. The change a pass
// rests on is then the one that was published: the newest record of the CURRENT placement that holds a diff and was taken before the done publish (the deputy reads only that record's timestamp, not this record). A card that was never published keeps its newest record as it is, so a
// branch equal to main with no published change still has none. Every reader of the record (the diff gate here, filesMissing in pkg/proof) asks this, never the table, so they cannot disagree.
func Published(ctx context.Context, q Querier, card int64, newest string) (string, error) {
	if newest == NoRepositoryText || Changed(newest) {
		return newest, nil
	}
	sc, _ := scopeOf(graph.Evidence{Kind: "branch_diff"}, 0)
	rows, err := q.Query(ctx, `SELECT coalesce(e.body,'') FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE e.card_id=$1 AND e.kind='branch_diff' AND `+sc.sql+`
		AND EXISTS (SELECT 1 FROM ao.effects f WHERE f.card_id=$1 AND f.kind='publish' AND f.status='done' AND f.started_at > e.created_at) ORDER BY e.id DESC`, append([]any{card}, sc.args...)...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return "", err
		}
		if Changed(body) {
			return body, nil
		}
	}
	return newest, rows.Err()
}

// ChangeCut is the length, in bytes, a reader is shown of a published change at once; a longer one is cut (Change.Cut) and read in Change.Parts. No pass rests on a part of it.
const ChangeCut = 12000

// Change is the card's published change: what PublishedChange found, and why when it found none.
type Change struct {
	Body      string    // the diff of the change that landed, cut at ChangeCut; "" when there is none
	At        time.Time // when the product recorded that diff
	Published bool      // the diff is held and a done publish effect started after it was recorded
	Cut       bool      // the diff is longer than ChangeCut
	Parts     []string  // the whole record, in pieces of at most ChangeCut bytes; nil when there is no published change
	Capped    bool      // the record itself holds only the start of the change (CappedLine)
	Why       string    // when Published is false: in words, what the product's record lacks
}

// PublishedChange is the ONE reading of the change a card landed, for every reader that rests a pass on it (the deputy-owner's files check and the get_card it reads): the newest diff the product
// recorded of the card (of any of its runs: a run after the publish, such as the Live check, records only "no change"), if a publish effect of the card is done after it was recorded; "no change" records after a merge are passed over (the branch is main then). A diff that was
// never published (a branch not merged), or a card with only "no change" records, has no change that landed: Published is false, Body empty and Why says which.
func PublishedChange(ctx context.Context, q Querier, card int64) (Change, error) {
	rows, err := q.Query(ctx, `SELECT coalesce(e.body,''), e.created_at, EXISTS (SELECT 1 FROM ao.effects f WHERE f.card_id=$1 AND f.kind='publish' AND f.status='done' AND f.started_at > e.created_at)
		FROM ao.evidence e WHERE e.card_id=$1 AND e.kind='branch_diff' AND coalesce(e.body,'')<>'' ORDER BY e.id DESC`, card)
	if err != nil {
		return Change{}, err
	}
	defer rows.Close()
	c := Change{Why: "the product has no record of the changed files (branch_diff) of the card"}
	for rows.Next() {
		var body string
		var at time.Time
		var pub bool
		if err := rows.Scan(&body, &at, &pub); err != nil {
			return Change{}, err
		}
		switch {
		case Changed(body) && pub:
			c = Change{Body: body, At: at, Published: true, Parts: parts(body), Capped: strings.HasSuffix(strings.TrimRight(body, "\n"), "\n"+CappedLine)}
			if len(body) > ChangeCut {
				c.Body, c.Cut = body[:ChangeCut]+"\n... (cut)", true
			}
			return c, rows.Err()
		case Changed(body):
			c.Why = "the card's changes were never published (no done publish after the record of them), so they are not a change that landed"
			return c, rows.Err()
		case body == NoRepositoryText:
			c.Why = NoRepositoryText
		default:
			c.Why = "the card's branch changes no file against main (the product's record of it)"
		}
	}
	return c, rows.Err()
}

// ownKind is the kind of entry that is the approver's own: it proves what the reviewer itself did.
const ownKind = "reviewer_check"

// scope says which runs an entry may come from: SQL over runs r (alias r), with the arguments after $1 (the card).
type scope struct {
	sql  string
	args []any
}

// placementOf is the part of a run key that names the card and its placement (card:<uid>:p<n>:).
const placementOf = `substring(%s from '^card:[^:]+:p[0-9]+:')`

// scopeOf: the approver's session at its placement for the reviewer's own entries (ok=false while there is none), else any run of the card's current placement, or with "made by" the runs of that
// step only.
func scopeOf(ev graph.Evidence, approver int64) (s scope, ok bool) {
	if ev.Kind == ownKind {
		if approver == 0 {
			return scope{}, false
		}
		return scope{sql: `r.agent_id = (SELECT agent_id FROM ao.runs WHERE id=$2) AND ` + fmt.Sprintf(placementOf, "r.run_key") + ` = (SELECT ` + fmt.Sprintf(placementOf, "run_key") + ` FROM ao.runs WHERE id=$2)`, args: []any{approver}}, true
	}
	s = scope{sql: `r.run_key LIKE 'card:' || (SELECT uid::text FROM ao.cards WHERE id=$1) || ':p' || (SELECT placement_seq FROM ao.cards WHERE id=$1) || ':%'`}
	if ev.MadeBy != "" {
		s.sql += ` AND split_part(r.run_key, ':', 4) = $2`
		s.args = []any{ev.MadeBy}
	}
	return s, true
}

// Check returns the labels of the required entries that are missing. approver is the run the reviewer's own entries are judged by (0: none yet, they are skipped).
func (Checker) Check(ctx context.Context, tx pgx.Tx, card int64, gate *graph.Node, approver int64) ([]string, error) {
	return missingEvidence(ctx, tx, card, gate, func(ev graph.Evidence) (scope, bool) { return scopeOf(ev, approver) })
}

// CheckRuns is Check with every entry, the reviewer's own too, judged by these runs alone (a check of a Checks step: its runs of the round, on the commit).
func (Checker) CheckRuns(ctx context.Context, tx pgx.Tx, card int64, gate *graph.Node, runs []int64) ([]string, error) {
	return missingEvidence(ctx, tx, card, gate, func(graph.Evidence) (scope, bool) { return scope{sql: `r.id = ANY($2)`, args: []any{runs}}, true })
}

// NoRepository reads the newest record of the card's branch: whether it says the project keeps none. known is false while there is no record.
func (Checker) NoRepository(ctx context.Context, tx pgx.Tx, card int64) (none, known bool, err error) {
	var body string
	err = tx.QueryRow(ctx, `SELECT coalesce(body,'') FROM ao.evidence WHERE card_id=$1 AND kind='branch_diff' ORDER BY id DESC LIMIT 1`, card).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return body == NoRepositoryText, err == nil, err
}

func missingEvidence(ctx context.Context, tx pgx.Tx, card int64, gate *graph.Node, scopeFor func(graph.Evidence) (scope, bool)) ([]string, error) {
	var missing []string
	kind, err := projectKindOf(ctx, tx, card)
	if err != nil {
		return nil, err
	}
	for _, ev := range gate.Cfg.Evidence {
		if !ev.Required || !Asked(ev.Kind, kind) {
			continue
		}
		ev = ownLookFor(ev, kind)
		sc, judged := scopeFor(ev)
		if !judged {
			continue
		}
		ok, err := present(ctx, tx, card, gate.ID, ev, sc)
		if err != nil {
			return nil, err
		}
		if !ok {
			want := ev.Kind
			if l, own := lookOf(ev); own && l.marker == ownCheck {
				want += ": no command of this run's through " + contract.RunCheckTool + " ended with exit code 0"
			}
			missing = append(missing, fmt.Sprintf("%s (%s)", ev.Label, want))
		} else if ev.Kind == "diff" {
			// a file of kind diff is the run's word; the change itself is the product's record of the branch (changed)
			ev.MadeBy = "" // the record of the branch is the product's, whichever step's run it was taken at
			all, _ := scopeFor(ev)
			state, err := branchState(ctx, tx, card, all)
			if err != nil {
				return nil, err
			}
			if r := map[recordState]string{noRecord: NoRecordText, noChange: NoChangeText}[state]; r != "" && !slices.Contains(missing, r) {
				missing = append(missing, r)
			}
		}
	}
	return missing, nil
}

// reader is what the reading of the branch record needs of a database handle: a transaction (the gate) or the broker's pool (the checker's result).
type reader interface {
	Querier
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// NothingChanged says whether the product's record of the card's branch, at this placement, says the branch changes no file against main (and nothing was published): there is no change yet to
// judge, so a checker has nothing to grade a criterion against. False when the record shows a change, when the project keeps no repository (nothing is known) and when there is no record.
func NothingChanged(ctx context.Context, q reader, card int64) (bool, error) {
	sc, _ := scopeOf(graph.Evidence{Kind: "branch_diff"}, 0)
	st, err := branchState(ctx, q, card, sc)
	return st == noChange, err
}

// AwaitsChange is the ONE rule for whether a checker may grade a criterion now: the workflow expects a change (a gate asks for a diff) and the product's newest record of the card's branch, over
// every run of the card's placement, shows none. The broker (refusing grades at submit) and the brief (telling the run it may grade) both ask this, so they cannot disagree. A workflow that asks for
// no diff, a project with no repository and a card with no record are never held back.
func AwaitsChange(ctx context.Context, q reader, g *graph.Graph, card int64) (bool, error) {
	if !g.ExpectsChange() {
		return false, nil
	}
	return NothingChanged(ctx, q, card)
}

// Why a run's step takes no grades (GradesHeld).
const (
	HeldProposal = "this step judges a proposal"
	HeldNoChange = "the card's branch has no change yet"
)

// GradesHeld is the one rule for brief and broker: no grades at the gate that judges a proposal, and none while AwaitsChange. "" means the step grades.
func GradesHeld(ctx context.Context, q reader, g *graph.Graph, node string, card int64) (string, error) {
	if approver, ok := g.ProposalGate(node); approver && ok {
		return HeldProposal, nil
	}
	waiting, err := AwaitsChange(ctx, q, g, card)
	if err != nil || !waiting {
		return "", err
	}
	return HeldNoChange, nil
}

type recordState int

const (
	noRecord recordState = iota + 1 // the product wrote none
	noChange                        // the newest says the branch is main
	judged                          // a diff, or no repository: nothing to hold against the gate
)

// branchState reads the product's newest record of the card's branch against main (kind branch_diff, cmd/ao/change.go: the app reads the project repository, an agent cannot write that kind).
// The app writes one at every run's start (the sentence NoRepositoryText when the project keeps none), so no record at all is a check that did not run: it does not pass.
func branchState(ctx context.Context, tx reader, card int64, sc scope) (recordState, error) {
	var body string
	err := tx.QueryRow(ctx, `SELECT coalesce(e.body,'') FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE e.card_id=$1 AND `+sc.sql+` AND e.kind='branch_diff' ORDER BY e.id DESC LIMIT 1`,
		append([]any{card}, sc.args...)...).Scan(&body)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return noRecord, nil
	case err != nil:
		return 0, err
	}
	body, err = Published(ctx, tx, card, body)
	switch {
	case err != nil:
		return 0, err
	case body != NoRepositoryText && !Changed(body):
		return noChange, nil
	}
	return judged, nil
}

func present(ctx context.Context, tx pgx.Tx, card int64, gateID string, ev graph.Evidence, sc scope) (bool, error) {
	var ck check
	if len(ev.Check) > 0 && string(ev.Check) != "null" {
		if err := json.Unmarshal(ev.Check, &ck); err != nil {
			return false, nil // an unreadable check never passes
		}
	}
	args := append([]any{card}, sc.args...)
	next := fmt.Sprintf("$%d", len(args)+1) // the first argument after the scope's
	var n int
	switch {
	case ev.Kind == "restore_point":
		err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.effects f WHERE f.card_id=$1 AND f.kind='restore_point' AND f.status='done' AND f.output->>'verified'='true'
			AND f.key LIKE 'restore:%:card:' || (SELECT uid::text FROM ao.cards WHERE id=$1) || ':p' || (SELECT placement_seq FROM ao.cards WHERE id=$1) || ':%'
			AND f.ended_at > now() - make_interval(mins => coalesce((SELECT (value #>> '{}')::int FROM ao.settings WHERE key='restore_point_max_age_minutes'), 60))`, card).Scan(&n)
		return n > 0, err
	case ck.ServerNot != "":
		err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.tool_calls t JOIN ao.runs r ON r.id=t.run_id WHERE r.card_id=$1 AND `+sc.sql+` AND t.allowed AND t.status='ok' AND t.server <> `+next+` AND NOT EXISTS (SELECT 1 FROM ao.mcp_servers k WHERE k.name=t.server AND k.removed_at IS NULL AND k.keeps) AND t.class = `+fmt.Sprintf("$%d", len(args)+2),
			append(args, ck.ServerNot, ck.Class)...).Scan(&n)
		if err == nil && n == 0 && ck.OrStep {
			return Looked(ctx, tx, `r.card_id=$1 AND `+sc.sql, args...)
		}
		return n > 0, err
	case ck.ArtifactOrStep || (ev.Kind == ownKind && (len(ev.Check) == 0 || string(ev.Check) == "null")):
		return Looked(ctx, tx, `r.card_id=$1 AND `+sc.sql, args...)
	case len(ev.Check) > 0 && string(ev.Check) != "null":
		return false, nil // a check this build does not know fails closed
	}
	// a typed kind counts only with a stored file whose recorded type is one of the kind's (Typed): the type the importer read from the bytes, read again here from the artifact, never the claim or the name
	typed, isTyped := Typed[ev.Kind]
	stored, extra := "", []any{}
	if isTyped {
		stored = ` AND EXISTS (SELECT 1 FROM ao.artifacts a WHERE a.id=e.artifact_id AND a.mime = ANY($` + strconv.Itoa(len(args)+3) + `))`
		extra = append(extra, typed.Mimes)
	}
	err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE e.card_id=$1 AND `+sc.sql+` AND e.kind=`+next+stored+` AND (e.gate_node_id IS NULL OR e.gate_node_id=`+fmt.Sprintf("$%d", len(args)+2)+`)`,
		append(append(args, ev.Kind, gateID), extra...)...).Scan(&n)
	return n > 0, err
}

// Brief words what the gates ask of the run at node, from the gates' own config (the one source: Check above reads the same entries, for the same project kind). Only the REQUIRED entries a run can supply are listed; the
// restore point is the product's and a link needs the run's own address, so a run is asked for neither beyond its kind. The reviewer's own entries (kind reviewer_check, ownKind) go only to the
// approver's run (the gate itself, or the step whose result it consumes); every other entry only to a work step: a reviewer is never told to supply what it judges, a worker never told the
// reviewer's own look. Empty: nothing is asked. The harness-agnostic reader is the agent (ready.md) and the fake harness (a contract double) routes on the marker that ends each line:
// "- KIND "LABEL": how [MARKER]", under the heading, up to the blank line. Markers: [kind:K] attach_evidence of kind K; [read-other:SERVER] one read-class tool call on an MCP server other than
// SERVER; [own-check] one command Paranoia runs (run_check).
func Brief(gates []*graph.Node, node, projectKind string) string {
	var lines []string
	seen := map[string]bool{}
	for _, gn := range gates {
		approver := gn.ID == node || (gn.Cfg.Consumes != "" && gn.Cfg.Consumes == node)
		for _, ev := range gn.Cfg.Evidence {
			if !ev.Required || ev.Kind == "restore_point" || !Asked(ev.Kind, projectKind) {
				continue
			}
			if gn.Type == graph.Checks { // a check is asked for its own entries alone, the reviewer's kind among them
				if ev.MadeBy != node {
					continue
				}
			} else if (ev.Kind == ownKind) != approver || ev.MadeBy != "" && ev.Kind != ownKind && ev.MadeBy != node {
				continue
			}
			text, marker := how(ownLookFor(ev, projectKind))
			line := fmt.Sprintf("- %s %q: %s [%s]", ev.Kind, ev.Label, text, marker)
			if !seen[line] {
				seen[line] = true
				lines = append(lines, line)
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "# What the gate asks of you\n\nThe gate that judges this step refuses the card without the evidence below. Put each on the card with attach_evidence (a file you wrote under /outbox/evidence/) or do it with your tools, as each line says. The word in brackets ends each line and names its kind of task.\n" +
		strings.Join(lines, "\n") + "\n\n"
}

// how words one entry and gives its marker (see Brief).
func how(ev graph.Evidence) (text, marker string) {
	if l, ok := lookOf(ev); ok {
		return l.how, l.marker
	}
	if t, ok := Typed[ev.Kind]; ok {
		return "attach_evidence kind " + ev.Kind + ", " + t.What, "kind:" + ev.Kind
	}
	return "attach_evidence kind " + ev.Kind, "kind:" + ev.Kind
}

// Settled is a tool call of a run, read from its tool lines, that ended ok.
type Settled struct{ Name, Args, Out string }

// SettledCalls reads the calls of a run, in order, from its tool lines: "<name> <args>" opens a call, and a line that is only "ok" or "failed" (after "result", or after the tool's name)
// settles the call still open. Only a call that settled ok is returned. The visitor reads it (what a tester saw of a page); no gate takes it as proof that something ran.
func SettledCalls(lines []string) []Settled {
	type open struct {
		Settled
		ok bool
	}
	var all []*open
	var cur *open
	for _, l := range lines {
		l = strings.TrimSpace(l)
		name, rest, _ := strings.Cut(l, " ")
		rest = strings.TrimSpace(rest)
		if name == "output" && cur != nil { // what the open call answered (a harness that records it writes "output <text>")
			cur.Out += rest + "\n"
			continue
		}
		if rest == "ok" || rest == "failed" || (name == "result" && (rest == "ok" || rest == "failed")) {
			if cur != nil {
				cur.ok = rest == "ok"
				cur = nil
			}
			continue
		}
		cur = &open{Settled: Settled{Name: name, Args: rest}}
		all = append(all, cur)
	}
	var out []Settled
	for _, c := range all {
		if c.ok {
			out = append(out, c.Settled)
		}
	}
	return out
}

// Looked is the one reading of "it ran something": a command Paranoia itself ran for the run (the run_check tool, ao.run_checks) that ended with exit code 0. The run's log lines are the agent's to
// write and its files are its own words, so neither is one. where is SQL over runs r. The gate, the tester's pass (pkg/proof) and the invariant call it.
func Looked(ctx context.Context, q Querier, where string, args ...any) (bool, error) {
	rows, err := q.Query(ctx, `SELECT EXISTS (SELECT 1 FROM ao.run_checks c JOIN ao.runs r ON r.id=c.run_id WHERE c.state='`+contract.RunCheckDone+`' AND c.exit_code=0 AND `+where+`)`, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ok bool
	for rows.Next() {
		if err := rows.Scan(&ok); err != nil {
			return false, err
		}
	}
	return ok, rows.Err()
}

// WantsRunCheck is the one rule for which run of a card is given run_check: one whose step a gate asks for an own look (what Brief tells it), or a tester of a files project (its pass needs it).
func WantsRunCheck(g *graph.Graph, node, projectKind, role string) bool {
	if role == "tester" && strings.EqualFold(strings.TrimSpace(projectKind), "files") {
		return true
	}
	return g != nil && strings.Contains(Brief(g.GatesJudging(node), node, projectKind), "["+ownCheck+"]")
}
