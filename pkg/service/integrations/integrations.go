// Package integrations holds the services behind the Integrations pages. A service gets its repositories through a domain UnitOfWork, so it
// runs on the Postgres store in production and on memfake in tests. It imports only the domain and pkg/contract.
package integrations

import (
	"context"

	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
)

// Change runs fn and records e in one unit of work: the change and its history row are kept together or not at all. fn gets the unit's ctx.
func Change(ctx context.Context, uow integrations.UnitOfWork, e integrations.HistoryEntry, fn func(context.Context, integrations.Repos) error) error {
	if err := e.Validate(); err != nil {
		return err
	}
	return uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		if err := fn(ctx, r); err != nil {
			return err
		}
		return r.History().Record(ctx, e)
	})
}

// Setting reads k outside a unit of work.
func Setting[T any](ctx context.Context, uow integrations.UnitOfWork, k config.Key[T]) (T, error) {
	return config.Get(ctx, uow.Read().Settings(), k)
}
