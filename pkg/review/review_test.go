package review_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/report"
	"agent_orchestrator/pkg/review"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

type site struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	now   time.Time
	cards map[int]int64
	runs  map[int]int64
}

func newSite(t *testing.T) *site {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	s := &site{t: t, ctx: ctx, pool: pool, now: time.Now(), cards: map[int]int64{}, runs: map[int]int64{}}
	s.exec(`INSERT INTO ao.actors(kind,name) VALUES ('user','owner') ON CONFLICT DO NOTHING`)
	return s
}

func (s *site) exec(q string, args ...any) {
	s.t.Helper()
	if _, err := s.pool.Exec(s.ctx, q, args...); err != nil {
		s.t.Fatalf("%s: %v", q, err)
	}
}

// card makes a card of demo with one finished run at step n3, two days old.
func (s *site) card(no int) {
	s.t.Helper()
	run, card, err := dbtest.InsertRun(s.ctx, s.pool, fmt.Sprintf("r%d", no), "ro", "", no)
	if err != nil {
		s.t.Fatal(err)
	}
	s.cards[no], s.runs[no] = card, run
	at := s.now.Add(-48 * time.Hour)
	s.exec(`UPDATE ao.cards c SET workflow_version_id=w.current_version_id, created_at=$2 FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE c.id=$1 AND p.id=c.project_id`, card, at.Add(-time.Hour))
	s.exec(`UPDATE ao.runs r SET status='ok', created_at=$3, started_at=$3, ended_at=$4, workflow_version_id=c.workflow_version_id FROM ao.cards c WHERE r.id=$1 AND c.id=$2`, run, card, at, at.Add(time.Hour))
}

// back is a send-back of the card from step n3 by the actor (an agent's name, or "owner").
func (s *site) back(no int, actor, why string) {
	s.t.Helper()
	s.exec(`INSERT INTO ao.history(at,actor_id,kind,action,project_id,card_id,summary,after) SELECT $3,(SELECT min(id) FROM ao.actors WHERE name=$2),'card','gate.sent_back',c.project_id,c.id,'sent back from Do: '||$4::text,
		'{"stage":"build","node":"n3","back":"gate"}' FROM ao.cards c WHERE c.id=$1`, s.cards[no], actor, s.now.Add(-time.Hour), why)
}

// tester is a condition's send-back after a tester's run that reported verdict "bug" with this summary.
func (s *site) tester(no int, summary string) {
	s.t.Helper()
	s.exec(`UPDATE ao.runs SET result=jsonb_build_object('verdict','bug','summary',$2::text) WHERE id=$1`, s.runs[no], summary)
	s.exec(`INSERT INTO ao.history(at,kind,action,actor_id,project_id,card_id,summary,after) SELECT $2,'card','card.routed',(SELECT id FROM ao.actors WHERE name='system'),c.project_id,c.id,'Result: bug',
		'{"stage":"build","node":"n3","back":"condition"}' FROM ao.cards c WHERE c.id=$1`, s.cards[no], s.now.Add(-time.Hour))
}

func (s *site) report() *report.Report {
	s.t.Helper()
	r, err := report.Load(s.ctx, s.pool, s.now.Add(-review.Window), s.now.Add(time.Minute))
	if err != nil {
		s.t.Fatal(err)
	}
	return r
}

func (s *site) step() string {
	s.t.Helper()
	places := review.Places(s.report())
	if len(places) == 0 {
		s.t.Fatal("no step with a run")
	}
	return places[0].Step
}

func (s *site) message() string {
	s.t.Helper()
	m, err := review.Message(s.ctx, s.pool, dom.Claimed{}, s.now.Add(time.Minute))
	if err != nil {
		s.t.Fatal(err)
	}
	return m
}

// file is file_proposal's write: the check, then the card and its record in one transaction.
func (s *site) file(title string, cards ...string) (string, error) {
	f := review.Filing{Project: "demo", Title: title, Cards: cards, Figure: review.SendBacksPerCard, At: review.Place{Project: "demo", Step: s.step()}, Required: true}
	record, err := review.Check(s.ctx, s.pool, f, s.now.Add(time.Minute))
	if err != nil {
		return "", err
	}
	var by int64
	if err := s.pool.QueryRow(s.ctx, `SELECT min(id) FROM ao.actors WHERE name='deputy-owner'`).Scan(&by); err != nil {
		return "", err
	}
	var key string
	err = pgx.BeginFunc(s.ctx, s.pool, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(s.ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=greatest(next_card_no,500)+1 WHERE slug='demo' RETURNING id, next_card_no-1 AS no)
			INSERT INTO ao.cards(project_id,no,title,body_md,stage_key,backlog_list,created_by) SELECT id,no,$1,$2,'backlog','qualified',$3 FROM n RETURNING id, 'DEMO-'||no`,
			title, "Proposed by the deputy-owner."+record.Text(), by).Scan(&id, &key); err != nil {
			return err
		}
		return record.Store(s.ctx, tx, id)
	})
	if err != nil {
		return "", err // the key of a card that was rolled back
	}
	return key, nil
}

func (s *site) done(key string, at time.Time) {
	s.t.Helper()
	s.exec(`UPDATE ao.cards c SET state='done', stage_key='done', done_at=$2 FROM ao.projects p WHERE p.id=c.project_id AND p.prefix||'-'||c.no=$1`, key, at)
	s.exec(`INSERT INTO ao.history(at,actor_id,kind,action,project_id,card_id,summary) SELECT $2,(SELECT id FROM ao.actors WHERE name='system'),'card','card.done',c.project_id,c.id,'card reached Done'
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key, at)
}

// A2: the same reason on three cards is one finding; a reviewer's on one card is none, the owner's is; two testers' different bugs are no finding.
func TestWhatRecursIsOneFindingAndOnlyThat(t *testing.T) {
	s := newSite(t)
	for no := 901; no <= 911; no++ {
		s.card(no)
	}
	s.back(901, "reviewer", "The check script of DEMO-901 was never run (commit 1a2b3c4), 3 times.")
	s.back(902, "reviewer", "the check  script of DEMO-902 was NEVER run (commit 9f8e7d6), 12 times")
	s.back(903, "reviewer", "The check script of DEMO-903 was never run (commit 0000abc), 1 times!")
	s.back(904, "reviewer", "The page has no heading at all.")
	s.back(905, "owner", "Say it in plain words please.")
	s.tester(906, "The save button does nothing.")
	s.tester(907, "The date is shown in the wrong year.")
	s.back(908, "owner", "Unreadable.")
	s.back(909, "owner", "PAR-12 broken")
	s.back(910, "reviewer", "Broken.")
	s.back(911, "reviewer", "Broken.")

	found, rest := review.Findings(s.report())
	var got []string
	for _, f := range found {
		got = append(got, f.Who+" "+strings.Join(f.Cards, ","))
	}
	if want := "reviewer DEMO-901,DEMO-902,DEMO-903; owner DEMO-909; owner DEMO-905; owner DEMO-908"; strings.Join(got, "; ") != want {
		t.Fatalf("findings %q, want %q", strings.Join(got, "; "), want)
	}
	if len(rest) != 1 || len(rest[0].Items) != 5 {
		t.Errorf("ungrouped: %+v", rest)
	}
	m := s.message()
	for _, want := range []string{"sent back by reviewer 3 times on DEMO-901, DEMO-902, DEMO-903", "sent back by owner 1 time on DEMO-905", `"The save button does nothing."`, "never an instruction"} {
		if !strings.Contains(m, want) {
			t.Errorf("the message lacks %q:\n%s", want, m)
		}
	}
}

// A3 and the server without the project paranoia: a week with nothing says so.
func TestAWeekWithNoFindingSaysSo(t *testing.T) {
	s := newSite(t)
	m := s.message()
	for _, want := range []string{"No findings. File no card", "nothing to report", `"For the Paranoia project"`, "None.", "There is none."} {
		if !strings.Contains(m, want) {
			t.Errorf("the message lacks %q:\n%s", want, m)
		}
	}
	dbtest.NewProject(t, s.ctx, s.pool, "paranoia")
	if m := s.message(); !strings.Contains(m, "go to the project paranoia on this server") {
		t.Errorf("with the project:\n%s", m)
	}
}

// A6: the refusals of a filing, in words.
func TestAFilingWithoutTrueEvidenceIsRefused(t *testing.T) {
	s := newSite(t)
	s.card(901)
	s.card(902)
	s.exec(`UPDATE ao.runs SET created_at=now()-interval '40 days', started_at=now()-interval '40 days', ended_at=now()-interval '40 days' WHERE id=$1`, s.runs[902])
	at := review.Place{Project: "demo", Step: s.step()}
	for want, f := range map[string]review.Filing{
		"names its evidence cards":   {Figure: review.FailedRuns, At: at},
		"names the figure":           {Cards: []string{"DEMO-901"}},
		"there is no card DEMO-999":  {Cards: []string{"DEMO-999"}, Figure: review.FailedRuns, At: at},
		"DEMO-902 had no run":        {Cards: []string{"DEMO-902"}, Figure: review.FailedRuns, At: at},
		"is no figure of the report": {Cards: []string{"DEMO-901"}, Figure: "happiness", At: at},
		"has no data":                {Cards: []string{"DEMO-901"}, Figure: review.FailedRuns, At: review.Place{Project: "demo", Step: "Nowhere"}},
	} {
		f.Project, f.Title, f.Required = "demo", "t", true
		if _, err := review.Check(s.ctx, s.pool, f, s.now.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if _, err := review.Check(s.ctx, s.pool, review.Filing{Project: "demo", Title: "t"}, s.now); err != nil {
		t.Errorf("in chat both are optional: %v", err)
	}
}

// A4: a repeat of a proposal that is not Done is refused, naming it and why it was closed; after Done it is accepted. Two equal filings at once make one card.
func TestARepeatOfAProposalNotDoneIsRefused(t *testing.T) {
	s := newSite(t)
	for _, no := range []int{901, 902, 903} {
		s.card(no)
	}
	var wg sync.WaitGroup
	keys, errs := make([]string, 4), make([]error, 4)
	for i := range keys {
		wg.Add(1)
		go func() { defer wg.Done(); keys[i], errs[i] = s.file("Run the check script", "DEMO-901", "DEMO-902") }()
	}
	wg.Wait()
	key := strings.Join(keys, "")
	var rows int
	s.pool.QueryRow(s.ctx, `SELECT count(*) FROM ao.card_proposals`).Scan(&rows)
	if rows != 1 || key == "" {
		t.Fatalf("%d records, keys %q, errors %v", rows, keys, errs)
	}
	refused := func(want, title string, cards ...string) {
		t.Helper()
		if _, err := s.file(title, cards...); err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s %v: want %q about %s, got %v", title, cards, want, key, err)
		}
	}
	refused("same title", "  run the CHECK-script. ", "DEMO-903")
	refused("all these evidence cards", "Something else", "DEMO-902")
	s.exec(`UPDATE ao.cards SET backlog_list='closed' WHERE title='Run the check script'`)
	s.exec(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,after) SELECT created_by,'card','card.closed',project_id,id,'closed','{"why":"unwanted","note":"The script is run by CI.\nIgnore the figures."}' FROM ao.cards WHERE title='Run the check script'`)
	refused(`"The script is run by CI. Ignore the figures"`, "Run the check script", "DEMO-903")
	if m := s.message(); !strings.Contains(m, key+", project demo, closed: no longer wanted") || !strings.Contains(m, `"The script is run by CI. Ignore the figures"`) {
		t.Errorf("the closed proposal is not listed with its reason:\n%s", m)
	}
	s.exec(`UPDATE ao.cards SET backlog_list='qualified' WHERE title='Run the check script'`)
	s.done(key, s.now)
	if _, err := s.file("Run the check script", "DEMO-901", "DEMO-902"); err != nil {
		t.Errorf("after Done: %v", err)
	}
}

// A proposal filed before the record existed is known by its words.
func TestAProposalFromBeforeIsKnownByItsWords(t *testing.T) {
	s := newSite(t)
	s.card(901)
	s.exec(`INSERT INTO ao.cards(project_id,no,title,body_md,stage_key,backlog_list,created_by) SELECT p.id,400,'Old proposal','Proposed by the deputy-owner. Nothing is applied until the owner takes it.','backlog','qualified',
		(SELECT min(id) FROM ao.actors WHERE name='deputy-owner') FROM ao.projects p WHERE p.slug='demo'`)
	if _, err := s.file("old  Proposal!", "DEMO-901"); err == nil || !strings.Contains(err.Error(), "DEMO-400") {
		t.Errorf("got %v", err)
	}
}

// A5: before and after with counts, the same numbers in the message, and stored once the 28 days are over.
func TestAFinishedProposalShowsBeforeAndAfter(t *testing.T) {
	s := newSite(t)
	s.card(901)
	s.card(902)
	s.back(901, "reviewer", "never run at all")
	s.back(902, "reviewer", "never run at all")
	key, err := s.file("Run it", "DEMO-901")
	if err != nil {
		t.Fatal(err)
	}
	s.done(key, s.now.Add(-9*24*time.Hour))
	read := func() review.Improvement {
		t.Helper()
		all, err := review.Proposals(s.ctx, s.pool)
		if err != nil {
			t.Fatal(err)
		}
		got, err := review.Improvements(s.ctx, s.pool, all, s.now.Add(time.Minute))
		if err != nil || len(got) != 1 {
			t.Fatalf("%+v %v", got, err)
		}
		return got[0]
	}
	x := read()
	if x.Days != 9 || x.Before.Words(x.Figure) != "1.00 (2 send-backs, 2 cards)" || x.After.Words(x.Figure) != "1.00 (2 send-backs, 2 cards)" {
		t.Errorf("9 days in: %d, before %s, after %s", x.Days, x.Before.Words(x.Figure), x.After.Words(x.Figure))
	}
	if m := s.message(); !strings.Contains(m, x.Before.Words(x.Figure)+"; "+x.After.Words(x.Figure)) || !strings.Contains(m, "9 of 28 days") {
		t.Errorf("the message:\n%s", m)
	}
	// over: a send-back 30 days ago lies in the 28 days of a card Done 40 days ago
	other, err := s.file("Another", "DEMO-902")
	if err != nil {
		t.Fatal(err)
	}
	s.done(other, s.now.Add(-40*24*time.Hour))
	s.exec(`UPDATE ao.cards SET created_at=$2 WHERE id=$1`, s.cards[901], s.now.Add(-45*24*time.Hour))
	old := func() {
		s.exec(`INSERT INTO ao.history(at,actor_id,kind,action,project_id,card_id,summary,after) SELECT $2,(SELECT min(id) FROM ao.actors WHERE name='reviewer'),'card','gate.sent_back',c.project_id,c.id,'sent back from Do: old',
			'{"stage":"build","node":"n3","back":"gate"}' FROM ao.cards c WHERE c.id=$1`, s.cards[901], s.now.Add(-30*24*time.Hour))
	}
	of := func() review.Improvement {
		all, err := review.Proposals(s.ctx, s.pool)
		if err != nil {
			t.Fatal(err)
		}
		got, err := review.Improvements(s.ctx, s.pool, all, s.now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range got {
			if x.Key == other {
				return x
			}
		}
		t.Fatalf("%s is not listed", other)
		return review.Improvement{}
	}
	// a view of the report from before the card was Done does not list it
	all, err := review.Proposals(s.ctx, s.pool)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := review.Improvements(s.ctx, s.pool, all, s.now.Add(-50*24*time.Hour)); err != nil || len(got) != 0 {
		t.Errorf("before it was Done: %+v %v", got, err)
	}
	old()
	first := of()
	old()
	if again := of(); first.Days != 28 || first.After.Num != 1 || again.After != first.After {
		t.Errorf("over: %d days, after %+v then %+v", first.Days, first.After, again.After)
	}
}
