package broker

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/mcpreg"
	"agent_orchestrator/pkg/store"
)

// SaveMCPServer is the one way a person's save of an MCP server is made, for the Setup form and `ao mcp add` alike: mcpreg.Save, then the secrets the saved row names are held to RunSecretRef for
// every project whose slot already holds the server. The two run in one transaction (a savepoint when q is one), so a refusal takes the write back. The rule is here, beside RunSecretRef, because
// mcpreg cannot import this package.
func SaveMCPServer(ctx context.Context, q interface {
	Querier
	Begin(ctx context.Context) (pgx.Tx, error)
}, actor int64, s mcpreg.Server) error {
	tx, err := q.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := mcpreg.Save(ctx, tx, actor, s); err != nil {
		return err
	}
	if err := refuseNeverHost(ctx, tx, s.Name, s.URL); err != nil {
		return err
	}
	if err := checkHolders(ctx, tx, s.Name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CheckServerSecrets refuses a server naming a secret (its credential, its read-only credential, its user secret) that a run of the project may not be given, and returns the server's id.
func CheckServerSecrets(ctx context.Context, q Querier, slug, server string) (int64, error) {
	var sid int64
	var refs [3]*int64
	if err := q.QueryRow(ctx, `SELECT id, rw_secret_ref_id, ro_secret_ref_id, user_secret_ref_id FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, strings.TrimSpace(server)).Scan(&sid, &refs[0], &refs[1], &refs[2]); errors.Is(err, pgx.ErrNoRows) {
		return 0, contract.Refuse(404, "There is no MCP server named %q.", server)
	} else if err != nil {
		return 0, err
	}
	for _, ref := range refs {
		if ref != nil {
			if err := CheckRunSecret(ctx, q, *ref, slug); err != nil {
				return 0, err
			}
		}
	}
	return sid, nil
}

// checkHolders runs that check, on a save, for every project whose slot holds the server today: a server already slotted cannot be edited to name a secret its project may not have. A server slotted nowhere belongs to no project yet and is checked when a slot is filled.
func checkHolders(ctx context.Context, q Querier, server string) error {
	rows, err := q.Query(ctx, `SELECT DISTINCT a.slug FROM `+store.SlotAnswersSQL+` a, ao.mcp_servers m WHERE m.name=$1 AND m.removed_at IS NULL AND a.server=m.id::text`, strings.TrimSpace(server))
	if err != nil {
		return err
	}
	defer rows.Close()
	var slugs []string
	for rows.Next() {
		var sl string
		if err := rows.Scan(&sl); err != nil {
			return err
		}
		slugs = append(slugs, sl)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, sl := range slugs {
		if _, err := CheckServerSecrets(ctx, q, sl, server); err != nil {
			return err
		}
	}
	return nil
}
