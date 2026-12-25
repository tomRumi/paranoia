package store_test

import (
	"context"
	"testing"
	"time"

	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The owner lifts a provider's hold with a passed Test or a new key; a failed Test leaves it.
func TestAPassedTestOrANewKeyLiftsTheProvidersHold(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var actor int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','hold') RETURNING id`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	uow := store.UnitOfWork{DB: pool}
	var p integrations.Provider
	var key integrations.Credential
	do := func(f func(context.Context, integrations.Repos) error) {
		t.Helper()
		if err := uow.Do(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	do(func(ctx context.Context, r integrations.Repos) error {
		if p, err = r.Providers().Create(ctx, integrations.Provider{Name: "openrouter", Module: "openrouter", Wire: "openai", BaseURL: "https://openrouter.ai/api/v1", Auth: integrations.AuthBearer, Enabled: true}); err != nil {
			return err
		}
		rows, err := r.Credentials().Declare(ctx, actor, []integrations.Credential{integrations.ProviderKey("agent_orchestrator", "openrouter", "api_key")})
		if err == nil {
			key = rows[0]
		}
		return err
	})
	held := func() bool {
		t.Helper()
		s, err := hold.Get(ctx, pool, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s.Holds(time.Now())
	}
	set := func() {
		t.Helper()
		if _, err := hold.Set(ctx, pool, p.ID, hold.Limit{Kind: "weekly limit", ResetsAt: time.Now().Add(time.Hour).Unix()}, time.Minute, time.Now()); err != nil {
			t.Fatal(err)
		}
		if !held() {
			t.Fatal("the provider is not held")
		}
	}
	check := func(ok bool) {
		do(func(ctx context.Context, r integrations.Repos) error {
			return r.Providers().RecordCheck(ctx, p.ID, integrations.Check{At: time.Now(), OK: ok, Text: "checked"})
		})
	}
	set()
	check(false)
	if !held() {
		t.Error("a failed Test lifted the hold")
	}
	check(true)
	if held() {
		t.Error("a passed Test left the hold")
	}
	set()
	do(func(ctx context.Context, r integrations.Repos) error { return r.Providers().SetKey(ctx, p.ID, key.ID) })
	if held() {
		t.Error("a new key left the hold")
	}
}
