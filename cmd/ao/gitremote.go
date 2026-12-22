package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/gitsync"
)

// gitRemote is gitsync's Remote (LLD 4.2, R35): a project whose connector is a code one keeps its repository on the code host, and the broker says where and hands the token for
// this one git call (POST /git/<project>, recorded in history). A project with no connector is not asked about: its bare repository on this box is its only one.
func gitRemote(pool *pgxpool.Pool) func(context.Context, string) (gitsync.Remote, bool, error) {
	adm := broker.AdminClient{Sock: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}
	return func(ctx context.Context, project string) (gitsync.Remote, bool, error) {
		var has bool
		err := pool.QueryRow(ctx, `SELECT connector IS NOT NULL FROM ao.projects WHERE slug=$1`, project).Scan(&has)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !has {
			return gitsync.Remote{}, false, nil // no such project, or no connector: nothing on a code host
		} else if err != nil {
			return gitsync.Remote{}, false, err
		}
		g, err := adm.GitRemote(ctx, project)
		if err != nil {
			return gitsync.Remote{}, false, err
		}
		return gitsync.Remote{URL: g.URL, Base: g.Base, Token: g.Token, User: g.User}, g.OK, nil
	}
}
