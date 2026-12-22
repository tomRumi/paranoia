# ADR 0001: the integrations' repository ports live in the domain

Date: 2026-11-18. Milestone: design v3 M3, PR 1a (the spine). Status: accepted.

## Context

M3's design (§2.2) declares `UnitOfWork`, `Repos` and the per-integration repositories in `pkg/service/integrations`, the consumer side, with `pkg/store` and `memfake` implementing them. `UnitOfWork.Do` takes `func(Repos) error`. In Go a method matches an interface only when its signature is identical, so the store's `Do` must name the very `Repos` type the service declares. The store would then have to import the service, which the fence (§2.3) forbids and which turns the layering upside down.

## Decision

- The ports (`UnitOfWork`, `Repos`, `HistoryRepo`, `SettingsRepo`, `ErrReadOnly`) and the value types they carry (`HistoryEntry`) are in `pkg/domain/integrations`. The domain stays pure: interfaces, types and rules, standard library and `pkg/contract` only.
- `pkg/store` (Postgres) and `pkg/service/integrations/memfake` (memory) both implement them; neither imports the service.
- A unit of work is never nested. `Do` hands `fn` the ctx to use inside the unit, marked by `integrations.BeginUnit`; a `Do` called with it fails with `ErrNestedUnit` in both implementations (Postgres would otherwise open a second, independent transaction, and the fake would wait for itself). A contract case holds both to it.
- Writes go through one gate per implementation (`repos.writer()`), which refuses the repositories of `Read` with `ErrReadOnly`; no repository checks it on its own.
- `Repos` grows one accessor per integration, in the PR that brings that integration's repository. PR 1a ships `History()` and `Settings()` only, so no interface method exists without an implementation.
- `config.Get[T]` (in `pkg/domain/config`) is the one rule for a typed setting: a missing row is the key's default, a wrong type or `null` is an error. `store.Get` is the same rule on a pool or transaction, for callers that have no unit of work yet.
- `memfake.RunContract` is the one table of cases that both implementations pass (`pkg/store/integrations_test.go`, `memfake_test.go`), so the fake cannot drift from Postgres. It covers: newest-first read-back (link, before and after included), a refused nested unit, rollback on a failed unit, read-your-writes inside a unit and none outside it, refused rows (unknown kind, unknown actor, a write through `Read`), and the settings rule.

- **A setting moves to `Get[T]` only with a migration that casts its stored rows.** `Get[T]` decodes the row's JSON strictly, while today's readers are lenient: the Alerts page stores numbers as JSON strings (`web/screens/alerts/alerts.go:321`, `to_jsonb($2::text)`), and the engine's `settingBool` (`pkg/engine/run.go:58`) casts with `::boolean`, which accepts `"on"` and `"yes"`. Moving such a key without first rewriting its rows to the typed JSON would turn a working setting into an error. So each key's PR carries a migration that casts its existing values (and refuses ones it cannot cast), and a test on a production-shaped row.

## Consequences

- Services depend on the domain only, as designed; `memfake` needs no import of the service.
- `memfake` may import `pkg/contract` (its table checks that a refusal is a `contract.Refusal`); the fence says so.
- `cmd/ao` is refused an import of `memfake` by `ci/imports.sh`, next to the existing `fakes` rule.
