package looks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/deputy/looks"
	"agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store/dbtest"
)

var alertLine = regexp.MustCompile(`(?m)^\{.*\}$`)

type given struct {
	ID    int64  `json:"id"`
	Key   string `json:"key"`
	Since string `json:"open_since"`
}

// rig is a loop on a seeded database with a set clock; fire stands for the model's turn.
type rig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	loop   *looks.Loop
	server *tools.Server
	alerts ops.Store
	now    time.Time
	turns  [][]string // the keys each turn was given
	runs   int
	// how the next turns go
	mode    string
	fail    error  // the turn cannot start: no run is made
	status  string // the run's end; "" ok
	reason  string
	exit    int
	silent  []string // keys the model writes no finding on
	during  func(run int64, given []given)
	message string
}

func (r *rig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), q, args...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *rig) str(q string, args ...any) (s string) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(), "SELECT coalesce(("+q+")::text,'')", args...).Scan(&s); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
	return s
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: pool, server: tools.New(tools.Deps{DB: pool, Alerts: ops.Store{DB: pool}}, "tok"), alerts: ops.Store{DB: pool}, now: time.Now().UTC().Truncate(time.Second), mode: "rw"}
	r.loop = &looks.Loop{DB: pool, Fire: r.fire, Now: func() time.Time { return r.now },
		Unattended: func(context.Context) (bool, error) { return true, nil }}
	return r
}

func (r *rig) fire(ctx context.Context, chat, _ int64, key, text string) error {
	r.t.Helper()
	r.message = text
	var list []given
	var keys []string
	for _, line := range alertLine.FindAllString(text, -1) {
		var g given
		if err := json.Unmarshal([]byte(line), &g); err != nil {
			return err
		}
		list, keys = append(list, g), append(keys, g.Key)
	}
	slices.Sort(keys)
	r.turns = append(r.turns, keys)
	if r.fail != nil {
		return r.fail
	}
	r.runs++
	var run int64
	if err := r.pool.QueryRow(ctx, `INSERT INTO ao.runs(run_key, kind, chat_id, agent_id, status, phase, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT $2, 'chat', $1, a.id, 'running', 'work', $3, a.current_version_id, (SELECT id FROM ao.env_versions LIMIT 1), 'sha256:x', (SELECT id FROM ao.harness_versions LIMIT 1),
		(SELECT id FROM ao.providers ORDER BY id LIMIT 1), 'fake-model', 'low', $2 FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`, chat, key, r.mode).Scan(&run); err != nil {
		return err
	}
	if r.during != nil {
		r.during(run, list)
	}
	for _, g := range list {
		if slices.Contains(r.silent, g.Key) {
			continue
		}
		if _, err := r.server.Call(ctx, run, "record_look", fmt.Sprintf(`{"id":%d,"found":"found %s","did":"nothing: it is a test"}`, g.ID, g.Key)); err != nil {
			return err
		}
	}
	status := r.status
	if status == "" {
		status = "ok"
	}
	r.exec(`UPDATE ao.runs SET status=$2, reason=$3, exit_code=$4 WHERE id=$1`, run, status, r.reason, r.exit)
	return nil
}

// raise opens an alert at the rig's time.
func (r *rig) raise(key, cause string) int64 {
	r.t.Helper()
	if err := r.alerts.Raise(context.Background(), 0, key, "the text of "+key, cause); err != nil {
		r.t.Fatal(err)
	}
	var id int64
	if err := r.pool.QueryRow(context.Background(), `UPDATE ao.alerts SET opened_at=$2 WHERE key=$1 AND resolved_at IS NULL RETURNING id`, key, r.now).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rig) resolve(key string) {
	r.t.Helper()
	if err := r.alerts.Resolve(context.Background(), key); err != nil {
		r.t.Fatal(err)
	}
}

// later moves the clock and passes once.
func (r *rig) later(d time.Duration) {
	r.t.Helper()
	r.now = r.now.Add(d)
	if err := r.loop.Pass(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) board(ids ...int64) looks.Board {
	r.t.Helper()
	b, err := looks.View(context.Background(), r.pool, r.loop.Unattended, r.now, ids)
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func (r *rig) turnsAre(want ...string) {
	r.t.Helper()
	var got []string
	for _, k := range r.turns {
		got = append(got, strings.Join(k, " "))
	}
	if !slices.Equal(got, want) {
		r.t.Fatalf("turns = %q, want %q", got, want)
	}
}

func TestOneTurnForAllOpenAlerts(t *testing.T) {
	r := newRig(t)
	engine, ci := r.raise("engine", "engine"), r.raise("ci:demo", "ci")
	r.raise("deputy.check:DEMO-1", "deputy_check")
	r.raise("gone", "backup")
	r.resolve("gone")
	r.later(30 * time.Second)
	r.turnsAre()
	var late int64
	r.during = func(_ int64, given []given) {
		r.during = nil
		late = r.raise("host.memory", "host_memory")
		r.resolve("ci:demo") // closes during the turn: its finding is still taken
		r.later(2 * time.Minute)
	}
	r.later(time.Minute)
	r.turnsAre("ci:demo engine") // none beside the running one
	b := r.board(engine, ci)
	for id, key := range map[int64]string{engine: "engine", ci: "ci:demo"} {
		if l := b.Lines[id]; l.State != looks.Found || l.Found != "found "+key || l.Run == 0 || l.Chat == 0 || l.ReadOnly {
			t.Fatalf("%s: %+v", key, l)
		}
	}
	if got := r.str(`SELECT title||'|'||looks_at_alerts FROM ao.chats WHERE id=$1`, b.Lines[engine].Chat); !strings.HasPrefix(got, "Alerts: ") || !strings.HasSuffix(got, "|true") {
		t.Fatalf("session = %q", got)
	}
	r.exec(`UPDATE ao.alerts SET text='changed' WHERE key='engine' AND resolved_at IS NULL`)
	r.later(2 * time.Minute)
	r.turnsAre("ci:demo engine", "host.memory")
	if r.board(late).Lines[late].State != looks.Found {
		t.Fatal("the alert raised during the turn has no finding")
	}
	r.later(24 * time.Hour) // an open alert that was looked at starts nothing, however long it stays
	r.turnsAre("ci:demo engine", "host.memory")
}

func TestAFailedLookIsNotTriedAgain(t *testing.T) {
	for _, c := range []struct {
		name, why string
		set       func(*rig)
	}{
		{"could not start", "its turn could not be started: no container", func(r *rig) { r.fail = errors.New("no container") }},
		{"broke off", "the model went away", func(r *rig) { r.status, r.reason, r.silent = "failed", "the model went away", []string{"engine"} }},
		{"no finding", "the turn ended without writing a finding on it", func(r *rig) { r.silent = []string{"engine"} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.set(r)
			id := r.raise("engine", "engine")
			r.later(2 * time.Minute)
			for range 3 {
				r.later(24 * time.Hour)
			}
			r.turnsAre("engine")
			l := r.board(id).Lines[id]
			if l.State != looks.Failed || l.Why != c.why || (l.Run == 0) != (r.fail != nil) || (l.Chat == 0) != (r.fail != nil) {
				t.Fatalf("%+v", l)
			}
			if n := r.str(`SELECT count(*) FROM ao.alerts`); n != "1" {
				t.Fatalf("a failed look raised an alert: %s", n)
			}
		})
	}
}

func TestAnInterruptedLookIsFailedAtTheNextStart(t *testing.T) {
	r := newRig(t)
	id := r.raise("engine", "engine")
	ctx, stop := context.WithCancel(context.Background())
	r.loop.Fire = func(context.Context, int64, int64, string, string) error { stop(); return ctx.Err() }
	r.now = r.now.Add(2 * time.Minute)
	if err := r.loop.Pass(ctx); err == nil {
		t.Fatal("a stopping app settled the look itself")
	}
	if err := r.loop.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.loop.Fire = r.fire
	r.later(24 * time.Hour)
	r.turnsAre()
	if l := r.board(id).Lines[id]; l.State != looks.Failed || l.Why != "the app restarted while it ran" {
		t.Fatalf("%+v", l)
	}
}

func TestTheTurnAcknowledgesNothingAndThePhoneStillGetsIt(t *testing.T) {
	r := newRig(t)
	id := r.raise("engine", "engine")
	var refusal error
	r.during = func(run int64, _ []given) {
		_, refusal = r.server.Call(context.Background(), run, "ack_alert", fmt.Sprintf(`{"id":%d}`, id))
	}
	r.later(2 * time.Minute)
	if refusal == nil || !strings.Contains(refusal.Error(), "acknowledges none") {
		t.Fatalf("ack_alert = %v", refusal)
	}
	var sent sender
	if err := (&ops.Notifier{DB: r.pool, Send: &sent}).Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !strings.Contains(sent[0], "the text of engine") {
		t.Fatalf("pushed %q", []string(sent))
	}
}

type sender []string

func (s *sender) Notify(_ context.Context, title, text string, _ int) error {
	*s = append(*s, title+" "+text)
	return nil
}

func TestReadOnlyIsSaid(t *testing.T) {
	r := newRig(t)
	r.mode = "ro"
	id := r.raise("engine", "engine")
	r.later(2 * time.Minute)
	if l := r.board(id).Lines[id]; l.State != looks.Found || !l.ReadOnly {
		t.Fatalf("%+v", l)
	}
}

func TestOffSaysSoAndOnLooksAtAllInOneTurn(t *testing.T) {
	r := newRig(t)
	checks := &deputy.Checks{DB: r.pool}
	r.loop.Unattended = checks.Unattended
	r.exec(`UPDATE ao.providers SET auth='anthropic_oauth' WHERE id=(SELECT av.provider_id FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='deputy-owner')`)
	r.exec(`UPDATE ao.settings SET value='false' WHERE key=$1`, deputy.Setting)
	a, b := r.raise("engine", "engine"), r.raise("backup", "backup")
	r.later(2 * time.Minute)
	board := r.board(a, b)
	if !strings.Contains(board.Off, "switched off") || board.Lines[a].State != looks.Waiting || !strings.Contains(board.Lines[b].Why, "switched off") {
		t.Fatalf("%+v", board)
	}
	r.exec(`DELETE FROM ao.settings WHERE key=$1`, deputy.Setting)
	r.later(time.Minute)
	if board = r.board(a); !strings.Contains(board.Off, "cannot be read") {
		t.Fatalf("%+v", board)
	}
	r.turnsAre()
	r.exec(`INSERT INTO ao.settings(key, value) VALUES ($1, 'true')`, deputy.Setting)
	r.later(time.Minute)
	r.turnsAre("backup engine")
	if board = r.board(a); board.Off != "" {
		t.Fatalf("still off: %q", board.Off)
	}
}

// An alert that opens and closes every ten minutes for a day wakes once per the owner's hours, a failed look included.
func TestAReopeningAlertWakesOncePerHours(t *testing.T) {
	for hours, want := range map[string]int{"": 4, "1": 24, "168": 1} {
		r := newRig(t)
		if hours != "" {
			r.exec(`INSERT INTO ao.settings(key, value) VALUES ('alert_look_hours', $1::jsonb)`, hours)
		}
		r.fail = errors.New("no container")
		for i := range 24 * 6 {
			if i%2 == 0 {
				r.raise("ci:demo", "ci")
			} else {
				r.resolve("ci:demo")
			}
			// the loop passes often; the alert is a minute old at the second pass
			r.later(2 * time.Minute)
			r.later(8 * time.Minute)
		}
		if len(r.turns) != want {
			t.Errorf("hours %q: %d turns, want %d", hours, len(r.turns), want)
		}
	}
}

func TestAnotherAlertTakesTheWaitingOneAlong(t *testing.T) {
	r := newRig(t)
	r.raise("ci:demo", "ci")
	r.later(2 * time.Minute)
	r.resolve("ci:demo")
	id := r.raise("ci:demo", "ci")
	r.later(time.Hour)
	r.turnsAre("ci:demo")
	if why := r.board(id).Lines[id].Why; !strings.Contains(why, "is looked at again after") {
		t.Fatalf("why = %q", why)
	}
	r.raise("engine", "engine")
	r.later(2 * time.Minute)
	r.turnsAre("ci:demo", "ci:demo engine")
	if !strings.Contains(r.message, "found ci:demo") {
		t.Fatalf("the earlier finding is not in the message:\n%s", r.message)
	}
}

func TestTheModelsLimit(t *testing.T) {
	r := newRig(t)
	provider, _, err := hold.OfAgent(context.Background(), r.pool, "deputy-owner")
	if err != nil {
		t.Fatal(err)
	}
	own := r.raise(fmt.Sprintf("provider.limit:%d", provider), ops.ProviderLimitName)
	id := r.raise("engine", "engine")
	r.exit, r.silent = 12, []string{"engine"}
	r.later(2 * time.Minute)
	r.turnsAre("engine") // never about its own limit
	if _, err := hold.Set(context.Background(), r.pool, provider, hold.Limit{}, time.Hour, r.now); err != nil {
		t.Fatal(err)
	}
	r.later(30 * time.Minute)
	r.turnsAre("engine")
	if l := r.board(id).Lines[id]; l.State != looks.Waiting || !strings.Contains(l.Why, "limit") {
		t.Fatalf("held: %+v", l)
	}
	r.exit, r.silent = 0, nil
	r.later(31 * time.Minute) // the hold is over: at once, the limited look counts neither as done nor toward the hours
	r.turnsAre("engine", "engine")
	b := r.board(id, own)
	if b.Lines[id].State != looks.Found {
		t.Fatalf("%+v", b.Lines[id])
	}
	if _, has := b.Lines[own]; has {
		t.Fatal("the deputy-owner's own limit has a line")
	}
}

// An overloaded provider holds nothing (exit 12 without a limit): the look does not count, and the next one waits, longer each time, up to the owner's hours.
func TestAnOverloadedProviderIsNotAskedAtEveryPass(t *testing.T) {
	r := newRig(t)
	id := r.raise("engine", "engine")
	r.exit, r.silent = 12, []string{"engine"}
	r.later(2 * time.Minute)
	for range 12 * 60 * 6 { // twelve hours of passes, ten seconds apart
		r.later(10 * time.Second)
	}
	if n := len(r.turns); n < 6 || n > 10 { // after 0, 5, 15, 35, 75, 155, 315 and 635 minutes
		t.Fatalf("%d turns in twelve hours", n)
	}
	r.exit, r.silent = 0, nil
	r.later(7 * time.Hour)
	if l := r.board(id).Lines[id]; l.State != looks.Found {
		t.Fatalf("the provider answers again: %+v", l)
	}
}

// record_look takes a finding only from a look run that nobody typed into and that read no open web, on an alert of its own look; a secret's shape is masked.
func TestRecordLookRefusals(t *testing.T) {
	r := newRig(t)
	id := r.raise("engine", "engine")
	ctx := context.Background()
	call := func(run int64, args string) error {
		_, err := r.server.Call(ctx, run, "record_look", args)
		return err
	}
	r.during = func(run int64, _ []given) {
		ok := fmt.Sprintf(`{"id":%d,"found":"the key %s is in the log","did":"nothing"}`, id, "sk-"+"ant-api03-abcdefghijklmnopqrstuvwxyz0123456789")
		for name, c := range map[string][2]string{
			"another alert": {`{"id":999,"found":"x","did":"y"}`, "not an alert of this run's look"},
			"no such card":  {fmt.Sprintf(`{"id":%d,"found":"x","did":"y","card":"NO-1"}`, id), "there is no card"},
			"empty":         {fmt.Sprintf(`{"id":%d,"found":" ","did":"y"}`, id), "what you found"},
		} {
			if err := call(run, c[0]); err == nil || !strings.Contains(err.Error(), c[1]) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if err := call(run, ok); err != nil {
			t.Error(err)
		}
		r.exec(`UPDATE ao.chats SET looks_at_alerts=false WHERE id=(SELECT chat_id FROM ao.runs WHERE id=$1)`, run)
		if err := call(run, ok); err == nil || !strings.Contains(err.Error(), "only a run that was started to look") {
			t.Errorf("a plain chat: %v", err)
		}
		r.exec(`UPDATE ao.chats SET looks_at_alerts=true WHERE id=(SELECT chat_id FROM ao.runs WHERE id=$1)`, run)
	}
	r.silent = []string{"engine"}
	r.later(2 * time.Minute)
	if l := r.board(id).Lines[id]; l.State != looks.Found || strings.Contains(l.Found, "abcdefghij") {
		t.Fatalf("%+v", l)
	}
}

// An action whose switch is off is refused in a look with the words of a chat.
func TestASwitchedOffActionIsRefusedInALookAsInAChat(t *testing.T) {
	r := newRig(t)
	r.raise("engine", "engine")
	ctx := context.Background()
	g := &actions.Gateway{Actions: actions.Registry(actions.Services{}), On: func(context.Context, string) (bool, error) { return false, nil }}
	server := tools.New(tools.Deps{DB: r.pool, Actions: g, ActorID: func(context.Context) (contract.ActorID, error) { return 1, nil }}, "tok")
	var checked int
	r.during = func(run int64, _ []given) {
		say := func(name string) string {
			out, err := server.Call(ctx, run, "act", `{"action":"`+name+`","input":{}}`)
			if err == nil {
				return "done: " + out
			}
			return err.Error()
		}
		for _, a := range g.Actions {
			if a.Read || a.Class == actions.ClassMoves { // the moves have no switch
				continue
			}
			look := say(a.Name)
			r.exec(`UPDATE ao.chats SET looks_at_alerts=false WHERE id=(SELECT chat_id FROM ao.runs WHERE id=$1)`, run)
			chat := say(a.Name)
			r.exec(`UPDATE ao.chats SET looks_at_alerts=true WHERE id=(SELECT chat_id FROM ao.runs WHERE id=$1)`, run)
			if look != chat || !strings.Contains(look, "deputy_may_"+a.Class+" is off") {
				t.Errorf("%s: a look says %q, a chat says %q", a.Name, look, chat)
			}
			checked++
		}
	}
	r.later(2 * time.Minute)
	if checked == 0 {
		t.Fatal("no action was tried")
	}
}
