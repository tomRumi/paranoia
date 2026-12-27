package chat_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// stopped is a turn a person stops while its container is looked at.
type stopped struct {
	*fake
	once sync.Once
	stop func()
}

func (s *stopped) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	s.once.Do(s.stop)
	return s.fake.Inspect(ctx, name)
}

// Only a failed run with exit 12 met the model's limit: a run a person stopped can carry the same exit code and is not started again.
func TestOnlyAFailedRunMetTheLimit(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx := context.Background()
		pool := site(t)
		f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, exit: 12}
		l := &stopped{fake: f, stop: func() {}}
		cs := &chat.Chats{R: &chat.Runner{DB: pool, L: l, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
		var system int64
		pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&system)
		id, err := cs.New(ctx, "deputy-owner", system)
		if err != nil {
			t.Fatal(err)
		}
		if stop {
			// the exit code a stopped container leaves on its row
			if _, err := pool.Exec(ctx, `CREATE FUNCTION public.exit12() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN IF NEW.status=''cancelled'' THEN NEW.exit_code:=12; END IF; RETURN NEW; END';
				CREATE TRIGGER exit12 BEFORE UPDATE ON ao.runs FOR EACH ROW EXECUTE FUNCTION public.exit12()`); err != nil {
				t.Fatal(err)
			}
			l.stop = func() {
				if err := cs.Stop(ctx, id, system); err != nil {
					t.Error(err)
				}
			}
		}
		res, err := cs.Fire(ctx, id, system, "k", "Go.")
		if err != nil {
			t.Fatal(err)
		}
		var status string
		var code int
		pool.QueryRow(ctx, `SELECT status, coalesce(exit_code,0) FROM ao.runs WHERE id=$1`, res.RunID).Scan(&status, &code)
		if res.Limited == stop || code != 12 {
			t.Errorf("stopped %v: %+v, the run is %s with exit %d", stop, res, status, code)
		}
	}
}
