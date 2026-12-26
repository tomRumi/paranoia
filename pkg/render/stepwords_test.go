package render_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// atStep puts both runs of resumedCard on the software workflow at `node` as `agent`, with the grant of a checker.
func atStep(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key, agent, node string) {
	t.Helper()
	must(t, ctx, pool, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name=$2), node_id=$3, grant_json='{"factory_tools":["submit_result"],"perms":{"fields":{"criteria_grades":"rw"}}}',
		workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE run_key IN ($1||'-prev',$1||'-now')`, key, agent, node)
}

func lineOf(s, start string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, start) {
			return l
		}
	}
	return ""
}

// The words a brief lists are the words submit_result accepts, with what each does, in ready.md and in the delta of a resumed wake alike. Where a gate reads the verdict only escalate asks the owner and
// so needs a decision; where a condition routes on it (QA, Live check) and at an owner's gate (Write scope) the lines read as they always did.
func TestTheBriefListsTheStepsWordsInReadyAndDelta(t *testing.T) {
	ctx, pool := resumedCard(t, "sw", 340)
	const verdicts, duty = "Verdict words for submit_result at this step: ", "Decision for the owner:"
	const routed = ". The workflow routes on these and a result with any other word is refused; if you cannot finish, submit could_not_finish."
	gate := verdicts + "approve, send_back, escalate. approve: the card goes on. send_back: it goes back to the step that did the work, with your words. escalate: the owner is asked, and your result carries the decision. Any other word is refused; if you cannot finish, submit could_not_finish."
	for _, c := range []struct{ node, agent, words, owes string }{
		{"n7", "reviewer", gate, "with the verdict escalate needs decision"},
		{"n10", "reviewer", gate, "with the verdict escalate needs decision"},
		{"n13", "tester", verdicts + "pass, bug" + routed, "with the verdict pass needs decision"},
		{"n20", "tester", verdicts + "pass, fail" + routed, ""},
		{"n3", "architect", "", "with any verdict but could_not_finish needs decision"},
	} {
		atStep(t, ctx, pool, "sw", c.agent, c.node)
		files := wake(t, ctx, pool, "sw-now", "deliver")
		for _, name := range []string{"inbox/ready.md", "inbox/delta.md"} {
			s := string(files[name])
			if got := lineOf(s, verdicts); got != c.words {
				t.Errorf("%s %s: verdict line\n got %q\nwant %q", c.node, name, got, c.words)
			}
			if got := lineOf(s, duty); (c.owes == "") != (got == "") || !strings.Contains(got, c.owes) {
				t.Errorf("%s %s: decision line %q, want %q", c.node, name, got, c.owes)
			}
			if c.node == "n7" && !strings.Contains(s, "Grade no criteria on a proposal") {
				t.Errorf("%s %s does not say to grade no criteria", c.node, name)
			}
		}
	}
}

// Runs that crashed before doing anything leave no conversation behind that holds the instructions: the next wake is a first one. A run that ended well, that worked before it died or that was nudged had them.
func TestOnlyARunThatGotItsInstructionsMakesTheNextWakeResumed(t *testing.T) {
	for i, c := range []struct {
		name, sql string
		resumed   bool
	}{
		{"all crashed", "", false},
		{"ended well", `UPDATE ao.runs SET status='ok', reason=NULL WHERE run_key='cr-prev'`, true},
		{"worked, then died", `INSERT INTO ao.log_lines(run_id, seq, kind, text) SELECT id, 1, 'tool', 'read /inbox/ready.md' FROM ao.runs WHERE run_key='cr-prev'`, true},
		{"nudged", `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary) SELECT (SELECT id FROM ao.actors WHERE name='system'),'run','run.nudge',project_id,card_id,id,'no result' FROM ao.runs WHERE run_key='cr-prev'`, true},
	} {
		ctx, pool := resumedCard(t, "cr", 350+i)
		must(t, ctx, pool, `UPDATE ao.runs SET status='failed', reason='the model did not answer', result=NULL WHERE run_key='cr-prev'`)
		insertRunLike(t, ctx, pool, "cr-prev", "cr-crash2", "failed", true, "", "20 minutes")
		insertRunLike(t, ctx, pool, "cr-prev", "cr-crash3", "failed", true, "", "10 minutes")
		if c.sql != "" {
			must(t, ctx, pool, c.sql)
		}
		files := wake(t, ctx, pool, "cr-now", "deliver")
		ready, msg := string(files["inbox/ready.md"]), string(files["inbox/msg.json"])
		_, delta := files["inbox/delta.md"]
		if got := strings.HasPrefix(ready, "Wake: resumed."); got != c.resumed || delta != c.resumed || strings.Contains(msg, "woken again") != c.resumed {
			t.Errorf("%s: resumed=%v delta=%v, want %v:\n%s\n%s", c.name, got, delta, c.resumed, strings.SplitN(ready, "\n", 2)[0], msg)
		}
	}
}
