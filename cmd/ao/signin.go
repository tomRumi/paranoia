package main

// Sign in with Claude (pkg/service/integrations SignIns) wired to the walled container (pkg/launcher SignInBox).

import (
	"context"
	"log"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/service/integrations"
)

type signInBox struct{ *launcher.SignInBox }

func (b signInBox) Start(ctx context.Context, name string, by int64, hosts, env, argv []string) (integrations.SignInProcess, error) {
	p, err := b.SignInBox.Start(ctx, name, by, hosts, env, argv)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func newSignIns(appCtx context.Context, pool *pgxpool.Pool, w *launcher.Walls, provs *integrations.Providers) *integrations.SignIns {
	s := &integrations.SignIns{Providers: provs, Base: appCtx, Box: signInBox{&launcher.SignInBox{Walls: w, Image: envOr("AO_GIT_IMAGE", "localhost/ao-tools-build:1"),
		Harness: func(ctx context.Context) (dir string, err error) {
			err = pool.QueryRow(ctx, `SELECT path FROM ao.harness_versions WHERE name='claude' AND is_current`).Scan(&dir)
			return dir, err
		}}}}
	if err := s.Cleanup(appCtx); err != nil {
		log.Printf("sign-in: what an earlier start left is not all removed: %v", err)
	}
	return s
}
