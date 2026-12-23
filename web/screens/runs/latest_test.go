package runs_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/store"
)

// The run page says the model asked for and the one that answered, as the harness reported it; a harness that reports none shows "not reported".
func TestTheRunPageShowsTheModelAskedAndTheOneThatAnswered(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	path := "/runs/" + strconv.FormatInt(s.run, 10)
	if _, err := s.pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`, s.run); err != nil {
		t.Fatal(err)
	}
	if _, page := s.get(t, path); !strings.Contains(page, `asked <b>fake-model</b>`) || !strings.Contains(page, `<span id="prov-answered">not reported</span>`) {
		t.Fatalf("no answer reported:\n%s", page)
	}
	if err := store.RecordReport(ctx, s.pool, s.run, []byte(`{"answered_model":"fake-model-2"}`)); err != nil {
		t.Fatal(err)
	}
	if _, page := s.get(t, path); !strings.Contains(page, `asked <b>fake-model</b>`) || !strings.Contains(page, `<b id="prov-answered">fake-model-2</b>`) {
		t.Fatalf("another model answered:\n%s", page)
	}
}
