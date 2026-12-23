package broker

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/connector/forgejo"
)

// WebhookPath is where the code host delivers (the hook's URL is http://<AO_WEBHOOK_ADDR><WebhookPath>).
const WebhookPath = "/forgejo"

// Webhook receives the code host's deliveries (LLD 4.2) on the broker's own listener (cmd/ao-broker, AO_WEBHOOK_ADDR): the broker holds the hook's secret, the vault's
// <mount>/services/forgejo-webhook, field secret (ops/openbao/PATHS.md), read for each delivery so a rotated secret holds at once. A delivery is verified before it is read
// (pkg/connector/forgejo Handler).
//
// An event only wakes: the card whose branch it names (card/<key>) and that waits at its merge (its publish effect is started) is looked at now instead of at its next recheck. The engine
// then asks the project's code connector, which reads the host itself, so a replayed or forged-but-verified delivery causes one more look and never a merge.
func (a *Admin) Webhook(mount string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST "+WebhookPath, forgejo.Handler(func(ctx context.Context) ([]byte, error) {
		if a.B.Vault == nil {
			return nil, errors.New("the broker has no vault")
		}
		v, err := a.B.Vault.Read(ctx, mount, "services/forgejo-webhook", "secret")
		return []byte(v), err
	}, func(ctx context.Context, ev forgejo.Event) error { return wakeCard(ctx, a.B.Pool, ev.Branch) }))
	return mux
}

// wakeCard makes the card of a card branch due now, when it waits for its CI or its merge, and nudges the engine. Any other branch, or a card doing anything else, is left as it is.
func wakeCard(ctx context.Context, q Querier, branch string) error {
	key, ok := strings.CutPrefix(branch, "card/")
	if !ok || key == "" {
		return nil
	}
	_, err := q.Exec(ctx, `WITH w AS (UPDATE ao.cards c SET due_at=now() FROM ao.projects p WHERE p.id=c.project_id AND p.prefix||'-'||c.no=$1 AND c.state='ready' AND c.due_at > now()
		AND EXISTS (SELECT 1 FROM ao.effects e WHERE e.card_id=c.id AND e.kind IN ('publish','ci_checks') AND e.status='started') RETURNING c.id)
		SELECT pg_notify('ao','') FROM w`, key)
	return err
}
