package integrations_test

import (
	"context"
	"errors"
	"testing"

	"agent_orchestrator/pkg/domain/config"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

func TestChangeKeepsTheChangeAndItsRowTogether(t *testing.T) {
	ctx := context.Background()
	s := memfake.New(1)
	e := domain.HistoryEntry{Actor: 1, Kind: "config", Action: "x.saved", Summary: "saved x"}
	ran := 0
	if err := integrations.Change(ctx, s, e, func(context.Context, domain.Repos) error { ran++; return nil }); err != nil || ran != 1 {
		t.Fatalf("Change: %v, fn ran %d times", err, ran)
	}
	if got, _ := s.Read().History().Recent(ctx, 5); len(got) != 1 || got[0].Action != "x.saved" {
		t.Fatalf("the history row: %+v", got)
	}

	boom := errors.New("boom")
	failed := e
	failed.Action = "x.failed"
	if err := integrations.Change(ctx, s, failed, func(context.Context, domain.Repos) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("want fn's error, got %v", err)
	}
	inner := e
	inner.Action = "x.inner"
	ghost := e
	ghost.Actor = 99
	err := integrations.Change(ctx, s, ghost, func(ctx context.Context, r domain.Repos) error { return r.History().Record(ctx, inner) })
	if err == nil {
		t.Fatal("a history row for an unknown actor was accepted")
	}
	if got, _ := s.Read().History().Recent(ctx, 5); len(got) != 1 {
		t.Fatalf("a failed change left rows behind: %+v", got)
	}

	bad := e
	bad.Kind = ""
	ran = 0
	if err := integrations.Change(ctx, s, bad, func(context.Context, domain.Repos) error { ran++; return nil }); err == nil || ran != 0 {
		t.Fatalf("an invalid history row must refuse the change before it runs: %v, ran %d", err, ran)
	}
}

func TestSetting(t *testing.T) {
	ctx := context.Background()
	s := memfake.New()
	if v, err := integrations.Setting(ctx, s, config.ForgejoURL); err != nil || v != "" {
		t.Fatalf("missing forgejo_url: %q %v", v, err)
	}
	s.PutSetting(config.ForgejoURL.Name, `"http://127.0.0.1:3030"`)
	if v, err := integrations.Setting(ctx, s, config.ForgejoURL); err != nil || v != "http://127.0.0.1:3030" {
		t.Fatalf("forgejo_url: %q %v", v, err)
	}
	s.PutSetting(config.AllowUnattendedOAuth.Name, `"on"`)
	if _, err := integrations.Setting(ctx, s, config.AllowUnattendedOAuth); err == nil {
		t.Fatal("a string read as a bool")
	}
}
