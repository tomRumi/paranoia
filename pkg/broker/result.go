package broker

// The typed result (design 4.3, 19): submit_result carries a verdict and a summary, and from a checker also the graded acceptance criteria and what it ruled out. The broker checks it at once, as a tool
// error the agent can fix inside its run, so a result that would only fail at the gate never gets that far. The rules are written here and nowhere else:
//   - the verdict is one of the words the graph accepts at this step (the values of the verdict condition that follows the run's node: store.RunVerdicts), or could_not_finish; where no such condition
//     follows, an agent's gate that reads the verdict accepts graph.GateWords, and elsewhere any word is taken. The same words are in the run's ready.md;
//   - could_not_finish carries a cause (infra, owner or agent) and needs (one line, what is missing or wrong): the engine blocks the card with that tag and reason;
//   - a reviewer or tester (the roles that check) names what it ruled out, and grades every criterion row of the card (ao.card_criteria, by the row's id) on its own, with what it saw. The grades
//     are written with the result, the latest grade wins, and a card with no criteria cannot be graded: the checker is told to say so (could_not_finish);
//   - a result that passes or approves cannot carry a failed criterion;
//   - a tester's pass on a project that declares an evidence kind is accepted only with that kind's proof (pkg/proof): for `web`, the visitor evidence (pkg/visitor:
//     two screenshots stored as images), and, when the project has a connector, the target's own `health` (Broker.Health, below);
//   - a verdict that leads to an owner gate carries the owner's decision, whole (decision.go);
//   - embedded_instructions_seen opens an Inbox notice for the owner (the text was data, the agent did not follow it).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/visitor"
)

type gradedLine struct {
	ID       string `json:"id"`
	Grade    string `json:"grade"`
	Evidence string `json:"evidence"`
}

type typedResult struct {
	Verdict                  string       `json:"verdict"`
	Summary                  string       `json:"summary"`
	Cause                    string       `json:"cause,omitempty"`   // could_not_finish only: infra, owner or agent (the engine's INFRA, OWNER, AGENT tag)
	Needs                    string       `json:"needs,omitempty"`   // could_not_finish only: what is missing or wrong, one line
	Missing                  []string     `json:"missing,omitempty"` // could_not_finish, cause infra: the programs the run's environment lacks (the image's gap)
	Criteria                 []gradedLine `json:"criteria,omitempty"`
	RuledOut                 []string     `json:"ruled_out,omitempty"`
	EmbeddedInstructionsSeen bool         `json:"embedded_instructions_seen,omitempty"`
	UxIdeas                  []uxIdea     `json:"ux_ideas,omitempty"`
	Places                   []string     `json:"places,omitempty"` // what the card will change, from the step before the first one that writes (store.PlacesStep)

	Decision *decision.Decision `json:"decision,omitempty"` // what the owner decides at the gate this verdict leads to (decision.go)
}

// uxIdea is an idea a run had that is not part of its card (design 4.3): the broker files it as a linked Backlog card when the result is recorded (submitResult).
type uxIdea struct {
	Title  string `json:"title"`
	BodyMD string `json:"body_md,omitempty"`
}

// checkVerdictWord refuses a verdict the next condition of the graph would not route, in words naming the ones it does (else the card would only Block at that condition: "No route").
func checkVerdictWord(allowed []string, verdict string) error {
	if len(allowed) == 0 || verdict == graph.CouldNotFinish {
		return nil
	}
	for _, a := range allowed {
		if a == verdict {
			return nil
		}
	}
	return fmt.Errorf("the verdict %q is not one this step accepts: use %s (or %s if you cannot finish). Submit again with one of them", verdict, strings.Join(allowed, " or "), graph.CouldNotFinish)
}

// checkCouldNotFinish: the one stop word carries why it stopped and what is needed, so the card's Blocked tag and reason come from the agent's own typed words, not from reading its summary.
func checkCouldNotFinish(r typedResult) error {
	if r.Verdict != graph.CouldNotFinish {
		return nil
	}
	var missing []string
	if r.Cause != "infra" && r.Cause != "owner" && r.Cause != "agent" {
		missing = append(missing, "cause (infra, owner or agent)")
	}
	if strings.TrimSpace(r.Needs) == "" {
		missing = append(missing, "needs (one line: what is missing or wrong)")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s needs both a cause and needs; missing: %s. Submit again with them", graph.CouldNotFinish, strings.Join(missing, " and "))
	}
	return nil
}

func passes(verdict string) bool { return verdict == "pass" || verdict == "approve" }

// checkResult returns what is wrong with a result, in words the agent can act on, or nil.
func (lr *liveRun) checkResult(ctx context.Context, r typedResult) error {
	allowed, err := store.RunVerdicts(ctx, lr.b.Pool, lr.grant.RunID)
	if err != nil {
		return fmt.Errorf("the result could not be checked, so it was not recorded: %v", err)
	}
	if err := checkVerdictWord(allowed, r.Verdict); err != nil {
		return err
	}
	if err := cmp.Or(checkCouldNotFinish(r), lr.checkPlaces(ctx, r)); err != nil {
		return err
	}
	var role string
	if err := lr.b.Pool.QueryRow(ctx, `SELECT a.move_role FROM ao.agents a WHERE a.id=$1`, lr.grant.AgentID).Scan(&role); err != nil {
		return fmt.Errorf("the result could not be checked, so it was not recorded: %v", err)
	}
	if len(r.Criteria) > 0 && r.Verdict != graph.CouldNotFinish {
		if w := lr.grant.Refusal("criteria_grades"); w != "" {
			return fmt.Errorf("refused: %s, so a grade from this agent is not recorded. Send the result without criteria", w)
		}
	}
	for _, c := range r.Criteria {
		if strings.TrimSpace(c.Evidence) == "" {
			return fmt.Errorf("criterion %s has no evidence: say what you saw", c.ID)
		}
	}
	if !lr.grant.Perms.Grades() || r.Verdict == graph.CouldNotFinish {
		return nil // an agent that may not grade owes none of this; and a checker that says it could not finish has nothing to grade, so its honest "I could not" is never turned into a second failure
	}
	if len(r.RuledOut) == 0 {
		return fmt.Errorf("ruled_out is required from a %s: list what you checked and found fine", role)
	}
	if stop, err := lr.holdGrades(ctx, r, role); err != nil || stop {
		return err
	}
	rows, err := store.Criteria(ctx, lr.b.Pool, lr.grant.CardID)
	if err != nil {
		return fmt.Errorf("the result could not be checked, so it was not recorded: %v", err)
	}
	if len(rows) == 0 { // a result graded against none would pass whatever the owner meant
		return fmt.Errorf("this card has no acceptance criteria to grade, so a %s result cannot be recorded. Say so with could_not_finish (cause owner, needs: acceptance criteria on the card)", role)
	}
	known := map[string]bool{}
	var ids []string
	for _, c := range rows {
		known[c.ID] = true
		ids = append(ids, c.ID)
	}
	graded := map[string]string{}
	for _, c := range r.Criteria {
		k := store.CriterionID(c.ID)
		if !known[k] {
			return fmt.Errorf("criterion %s is not a row of this card; its criteria are %s: grade those, by id", k, strings.Join(ids, ", "))
		}
		if _, dup := graded[k]; dup {
			return fmt.Errorf("criterion %s is graded twice: give each criterion one grade, with what you saw", k) // else a fail could be overwritten by a pass inside one result
		}
		graded[k] = c.Grade
	}
	var missing, failed []string
	for _, id := range ids {
		switch graded[id] {
		case "":
			missing = append(missing, id)
		case "fail":
			failed = append(failed, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("criteria must grade every criterion of the card on its own (pass or fail, with what you saw); missing: %s", strings.Join(missing, ", "))
	}
	if passes(r.Verdict) && len(failed) > 0 {
		return lr.reworded(ctx, fmt.Errorf("the verdict %q cannot carry a failed criterion (%s): report the failure (bug or send_back) or grade the criterion again", r.Verdict, strings.Join(failed, ", ")))
	}
	if role == "tester" && passes(r.Verdict) {
		return lr.checkProof(ctx)
	}
	return nil
}

// checkPlaces: places are a file name and line numbers or the result is refused, and a step that is asked for them (PAR-298) says them or says it cannot finish. An empty list is an answer:
// no file is known, and the card is then not compared.
func (lr *liveRun) checkPlaces(ctx context.Context, r typedResult) error {
	if _, err := contract.ParsePlaces(r.Places); err != nil {
		return fmt.Errorf("%v. The form is %s", err, contract.PlacesForm)
	}
	if r.Places != nil || r.Verdict == graph.CouldNotFinish {
		return nil
	}
	wanted, err := store.PlacesStep(ctx, lr.b.Pool, lr.grant.RunID)
	if err != nil {
		return unchecked(err)
	}
	var git bool // a run of a project that keeps its work in git was given a commit (ao.runs.head_sha)
	if err := lr.b.Pool.QueryRow(ctx, `SELECT head_sha IS NOT NULL FROM ao.runs WHERE id=$1`, lr.grant.RunID).Scan(&git); err != nil {
		return unchecked(err)
	}
	if wanted && git {
		return fmt.Errorf("this step hands in %s. Submit again with them (an empty list when no file can be named)", contract.PlacesForm)
	}
	return nil
}

// holdGrades: at a step that takes no grades (evidence.GradesHeld) a checker gives its verdict only (real run 3: A1 graded fail at the proposal step). stop says the rest of the criteria check is not owed.
func (lr *liveRun) holdGrades(ctx context.Context, r typedResult, role string) (stop bool, err error) {
	g, node, err := store.RunStep(ctx, lr.b.Pool, lr.grant.RunID)
	if err != nil || g == nil {
		return false, unchecked(err)
	}
	held, err := evidence.GradesHeld(ctx, lr.b.Pool, g, node, lr.grant.CardID)
	if err != nil || held == "" {
		return false, unchecked(err)
	}
	if len(r.Criteria) > 0 {
		return false, fmt.Errorf("%s, so no criteria are graded here: send your verdict and no criteria", held)
	}
	if role == "tester" && passes(r.Verdict) { // no grades are owed here, but a tester's pass still owes its proof
		return true, lr.checkProof(ctx)
	}
	return true, nil
}

// unchecked words a read that failed while a result was checked; nil stays nil.
func unchecked(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("the result could not be checked, so it was not recorded: %v", err)
}

// reworded is a refusal in the words this run's step accepts (proof.Reword).
func (lr *liveRun) reworded(ctx context.Context, refusal error) error {
	g, node, err := store.RunStep(ctx, lr.b.Pool, lr.grant.RunID)
	if err != nil {
		return unchecked(err)
	}
	return errors.New(proof.Reword(refusal.Error(), g != nil && g.ReadByGate(node)))
}

// checkProof: a tester's pass needs the proof its project's declared evidence kind asks for (pkg/proof, the one rule; the kinds are per project, not per outside system). The pages the card
// touched are those its publish returned; before a publish none are known and any page counts. The refusal names what is missing, so the run can do it and submit again. A project that
// declares no kind is refused in words (the owner sets the kind in the project's settings): a pass without a kind of proof is a pass without evidence. Then, when the project has a connector, the target's own `health` is asked
// (Broker.Health): content the record cannot hold (what the console said) is measured by the target, and a target that does not work refuses the pass.
func (lr *liveRun) checkProof(ctx context.Context) error {
	var raw []byte
	if err := lr.b.Pool.QueryRow(ctx, `SELECT coalesce(evidence,'{}'::jsonb) FROM ao.projects WHERE id=$1`, lr.grant.ProjectID).Scan(&raw); err != nil {
		return unchecked(err)
	}
	d := proof.Parse(raw)
	var out []byte
	if err := lr.b.Pool.QueryRow(ctx, `SELECT output FROM ao.effects WHERE kind='publish' AND card_id=NULLIF($1,0) AND status IN ('done','unknown') ORDER BY started_at DESC LIMIT 1`, lr.grant.CardID).Scan(&out); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return unchecked(err) // a read that failed is not "no publish"
	}
	touched := visitor.Touched(out)
	rule, err := proof.Check(ctx, lr.b.Pool, lr.grant.RunID, d, touched)
	if err != nil {
		return unchecked(err)
	}
	if len(rule.Missing) > 0 && rule.Owner != "" { // the project's configuration, not the run's work: said to the agent in its words, and recorded for the engine in the owner's (configRefusal)
		say := fmt.Errorf("a pass on this project needs your own evidence (evidence kind %q), and the broker's record of your run lacks it: %s. Do this, then submit again. If it really does not work, submit bug (or fail) instead", d.Kind, strings.Join(rule.Missing, "; "))
		if d.Kind == "" {
			say = fmt.Errorf("a pass is refused: %s", strings.Join(rule.Missing, "; "))
		}
		say = lr.reworded(ctx, say)
		return &configRefusal{say: say, problem: ready.Problem{Code: graph.CodeEvidenceKind, Class: ready.Configuration, Text: rule.Owner + " Then press Re-run on the card.",
			Fix: &ready.Fix{Href: "/projects/" + lr.grant.Project + "/settings#evidence_kind", Label: "Open the project's settings"}}}
	}
	if len(rule.Missing) > 0 {
		return lr.reworded(ctx, fmt.Errorf("a pass on this project needs your own evidence (evidence kind %q), and the broker's record of your run lacks it: %s. Do this, then submit again. If it really does not work, submit bug (or fail) instead", d.Kind, strings.Join(rule.Missing, "; ")))
	}
	if lr.b.Health != nil && d.Kind != "" {
		words, err := lr.b.Health(ctx, lr.grant.ProjectID, touched)
		if err != nil {
			return unchecked(fmt.Errorf("the target's health could not be asked: %v", err))
		}
		if words != "" {
			return lr.reworded(ctx, fmt.Errorf("the broker asked the target's health itself and it does not work: %s. A pass is refused on a target like this: report bug or fail, and say what is broken", words))
		}
	}
	return nil
}

// noticeEmbedded tells the owner that an agent met instructions inside data. One notice per run; the text is the agent's own words, shown to the owner as data.
func (lr *liveRun) noticeEmbedded(ctx context.Context, summary string) {
	lr.b.Pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body) VALUES ($1,'notice',NULLIF($2,0),$3,$4,$5,$6) ON CONFLICT (idempotency_key) DO NOTHING`,
		"embedded:"+lr.grant.RunKey, lr.grant.CardID, lr.grant.RunID, lr.grant.AgentID, "Instructions found inside data",
		"The agent reported that something it read tried to give it orders (a card, a page, a tool result), and did not follow it. Its summary: "+truncate(summary, 1000))
	lr.history(ctx, "tool.embedded_instructions", "an agent reported instructions embedded in data")
}

// configRefusal is a refusal whose cause is the project's configuration: what the agent is told (say) and the typed problem the owner reads on the card (problem, with the page that fixes it).
// submit_result records the problem on the run (run.refused), and the engine, when the harness ends with exit 13 after it, stops the card with it instead of retrying a crash.
type configRefusal struct {
	say     error
	problem ready.Problem
}

func (e *configRefusal) Error() string { return e.say.Error() }

// recordRefusal writes the typed problem of a configuration refusal on the run: the summary is the owner's sentence, after is the whole problem (code, class, text, fix).
func (lr *liveRun) recordRefusal(ctx context.Context, p ready.Problem) {
	after, _ := json.Marshal(p)
	if _, err := lr.b.Pool.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, card_id, run_id, summary, after) VALUES ($1,'run','run.refused',NULLIF($2,0),NULLIF($3,0),$4,$5,$6)`,
		lr.grant.AgentID, lr.grant.ProjectID, lr.grant.CardID, lr.grant.RunID, p.Text, after); err != nil {
		lr.b.logf("the typed refusal of run %d (%s) was not recorded, the engine falls back to the run's own words: %v", lr.grant.RunID, p.Code, err) // the card then stops by the generic path, not with the owner's link
	}
}
