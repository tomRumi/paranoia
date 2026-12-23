package deputy_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
)

type muteAgent struct{ *agent }

func (muteAgent) Inspect(context.Context, string) (contract.ContainerState, error) {
	return contract.ContainerState{}, errors.New("podman inspect: cannot connect to Podman")
}

func TestACheckEndsAndFreesItsSlotWhilePodmanGivesErrors(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.checks.R.L, f.checks.R.Unit = muteAgent{f.agent}, 10*time.Millisecond
	if n, err := f.checks.Tick(ctx); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	done := make(chan struct{})
	go func() { f.checks.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the check never ended")
	}
	v, summary, _ := f.latest(f.key())
	var live int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE kind='check' AND status IN ('starting','running')`).Scan(&live)
	if v != "cannot_check" || !strings.Contains(summary, "podman does not answer") || live != 0 {
		t.Fatalf("verdict %q (%s), %d live check runs", v, summary, live)
	}
}

// The run and its link are one write: when the link fails (an error, or no row), no run is left, the check stays queued, and it starts once the write works again.
func TestACheckRunIsNotLeftWithoutItsLink(t *testing.T) {
	for name, body := range map[string]string{"error": `RAISE EXCEPTION 'the link is refused';`, "no row": `RETURN NULL;`} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t)
			key := f.key()
			f.agent.onStart = func(sp contract.WakeSpec) {
				f.read(t, sp, key)
				f.submit(sp, "pass")
			}
			f.exec(t, `CREATE FUNCTION ao.t_link() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN `+body+` END $$`)
			f.exec(t, `CREATE TRIGGER t_link BEFORE UPDATE OF run_id ON ao.deputy_checks FOR EACH ROW EXECUTE FUNCTION ao.t_link()`)
			n, err := f.checks.Tick(ctx)
			f.checks.Wait()
			var runs int
			f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE kind='check'`).Scan(&runs)
			if v, _, _ := f.latest(key); n != 0 || err != nil || runs != 0 || v != "" {
				t.Fatalf("started %d (%v), %d run rows left, verdict %q; want none and the check still queued", n, err, runs, v)
			}
			f.exec(t, `DROP TRIGGER t_link ON ao.deputy_checks`)
			if n, err := f.checks.Tick(ctx); n != 1 || err != nil {
				t.Fatal(n, err)
			}
			f.checks.Wait()
			if v, summary, _ := f.latest(key); v != "pass" {
				t.Fatalf("verdict %q: %s", v, summary)
			}
		})
	}
}

// A run left without its link by the two writes of before: the check is linked to it and ends with what the run ended as, instead of staying queued for ever.
func TestAnUnlinkedCheckRunOfBeforeEndsItsCheck(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	if _, err := f.checks.Queue(ctx, key, f.owner()); err != nil {
		t.Fatal(err)
	}
	var uid string
	var placement int
	f.pool.QueryRow(ctx, `SELECT uid, placement_seq FROM ao.cards WHERE no=41`).Scan(&uid, &placement)
	var demo int64
	f.pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&demo)
	run, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "check", RunKey: deputy.RunKey(uid, placement, 1), Agent: deputy.Agent, Project: demo, Mode: "ro"})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE ao.runs SET status='lost', reason='the app restarted while this turn ran', ended_at=now() WHERE kind='check'`)
	f.checks.Tick(ctx)
	f.checks.Wait()
	var linked int64
	f.pool.QueryRow(ctx, `SELECT coalesce(max(run_id),0) FROM ao.deputy_checks`).Scan(&linked)
	v, summary, _ := f.latest(key)
	if linked != run || v != "cannot_check" || !strings.Contains(summary, "the app restarted") {
		t.Fatalf("linked R-%d (want R-%d), verdict %q: %s", linked, run, v, summary)
	}
}
