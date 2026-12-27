package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/cmd/internal/start"
	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/deputy/actions"
	deputymoves "agent_orchestrator/pkg/deputy/moves"
	deputyruns "agent_orchestrator/pkg/deputy/runs"
	deputytools "agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/runlog"
	agsvc "agent_orchestrator/pkg/service/agents"
	envsvc "agent_orchestrator/pkg/service/environment"
	"agent_orchestrator/pkg/service/integrations"
	prsvc "agent_orchestrator/pkg/service/projects"
	stsvc "agent_orchestrator/pkg/service/settings"
	wfsvc "agent_orchestrator/pkg/service/workflows"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
	envscreen "agent_orchestrator/web/screens/environment"
	"agent_orchestrator/web/screens/health"
	imagescreen "agent_orchestrator/web/screens/image"
	integrationsscreen "agent_orchestrator/web/screens/integrations"
	memoryscreen "agent_orchestrator/web/screens/memory"
	"agent_orchestrator/web/screens/projects"
	"agent_orchestrator/web/screens/runs"
	"agent_orchestrator/web/screens/setup"
	"agent_orchestrator/web/screens/work"
	"agent_orchestrator/web/screens/workflows"
)

// serve: AO_LISTEN is a comma list of host:port (default 127.0.0.1:8310). Each is bound with IP_FREEBIND.
func serveCmd(ctx context.Context) int {
	if err := refuseUnwalled(); err != nil {
		fmt.Fprintln(os.Stderr, "serve:", err)
		return 1
	}
	listen := os.Getenv("AO_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:8310"
	}
	// wait for Postgres up to 60 s: a restart of Postgres must not turn into a crash loop
	var pool = openWithRetry(ctx, os.Getenv("AO_DSN"), 60*time.Second)
	if pool == nil {
		fmt.Fprintln(os.Stderr, "serve: database not reachable")
		return 1
	}
	defer pool.Close()
	if err := store.CheckCompatible(ctx, pool, migrations.FS); err != nil {
		fmt.Fprintln(os.Stderr, "serve:", err)
		return 1
	}
	_, top, _ := store.Known(migrations.FS)
	srv := core.New(pool, top)
	srv.Revision = revision
	srv.Version, srv.Released = version, released
	srv.SchemaAhead = func(c context.Context) (int, error) { return store.SchemaAhead(c, pool, top) }
	appCtx, stopApp := context.WithCancel(ctx)
	lookLife = appCtx
	defer stopApp()
	var engDone chan struct{}
	if os.Getenv("AO_ENGINE") != "0" {
		var err error
		if engDone, err = startEngine(appCtx, pool, srv); err != nil {
			fmt.Fprintln(os.Stderr, "serve: engine:", err)
			return 1
		}
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	var wg sync.WaitGroup
	for _, a := range strings.Split(listen, ",") {
		ln, err := core.Listen(strings.TrimSpace(a))
		if err != nil {
			fmt.Fprintln(os.Stderr, "serve: listen", a, err)
			return 1
		}
		fmt.Printf("serve: listening on %s (schema %d)\n", ln.Addr(), top)
		wg.Add(1)
		go func(ln net.Listener) {
			defer wg.Done()
			if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintln(os.Stderr, "serve:", err)
			}
		}(ln)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stopApp()         // the tick stops claiming; transitions in flight finish or roll back; containers keep running (design 4.5)
	hs.Shutdown(sctx) // long-lived SSE streams are cut at the timeout; clients reconnect with Last-Event-ID
	hs.Close()
	wg.Wait()
	if engDone != nil {
		select {
		case <-engDone:
		case <-time.After(10 * time.Second):
		}
	}
	return 0
}

var envOr, openWithRetry = start.EnvOr, start.OpenWithRetry

// instance is the one set of pieces the engine and every screen are built from. Each is made once, in startEngine, and the screens are handed them from here (registerScreens):
// a second read of a path or a socket address, or a piece made again for one screen, is how a screen came up with missing or wrong wiring.
type instance struct {
	srv                 *core.Server
	pool                *pgxpool.Pool
	name, runDir, files string
	walls               *launcher.Walls
	ready               ready.Readiness
	adm                 broker.AdminClient // the broker's admin socket: tokens, the project's connector (design 4.6), memory, server checks, model info
	catalog             *wfbind.Cached     // one listing of the installed connectors for the settings page, a save and the project page
	eng                 engine.Engine
	cards               *store.Cards
	mem                 memoryscreen.Caller
	redact              runs.Redactor // the broker takes a run's own secrets out of what the screens show (it alone knows them)
	squid               string        // the egress proxy whose log is collected; "": none (proxyLogOf)
}

// env is the instance as the v1 screens take it: all of it in one core.Env (web/README.md), so a branch that needs more reads a field and does not edit this file.
func (in *instance) env() core.Env {
	return core.Env{Core: in.srv, DB: in.pool, Eng: in.eng, Admin: in.adm, Mem: in.mem, Cards: in.cards, RunDir: in.runDir, Files: in.files, Redact: in.redact,
		Probes: statusProbes(in.ready), Squid: in.squid}
}

// startEngine starts the engine on the walled launcher, with the broker's sockets and a readiness check for every run (M2.5; there is no other launcher in the product, engine
// review F2), and the workers beside it: the evidence importer and the collectors of the runs' logs and of the egress proxy's log. Then it registers the screens on the same
// instance. It returns the channel that closes when the engine's loop has ended.
func startEngine(appCtx context.Context, pool *pgxpool.Pool, srv *core.Server) (chan struct{}, error) {
	in := &instance{srv: srv, pool: pool, name: envOr("AO_INSTANCE", "ao"), runDir: envOr("AO_RUNDIR", "/srv/ao_app/runs"), files: artifactsDir(),
		adm: broker.AdminClient{Sock: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}}
	os.MkdirAll(in.runDir, 0o755)
	os.MkdirAll(in.files, 0o755)
	in.walls = newWalls(pool, in.runDir, in.name)
	in.ready = newReadiness(pool, in.walls, in.runDir)
	in.redact = runs.Redactor(in.walls.Broker.(*broker.Opener))
	go (&agentfs.Importer{DB: pool, RunDir: in.runDir, Files: in.files}).Run(appCtx)                  // the evidence importer turns attach_evidence files into artifacts through agentfs
	go (&runlog.Collector{DB: pool, RunDir: in.runDir, Mask: deputytools.RedactPatterns}).Run(appCtx) // what the harness writes to /outbox/events.jsonl becomes the run page's live log
	squid, col := proxyLogOf(pool, in.walls)
	in.squid = squid
	if col != nil {
		go col.Run(appCtx) // the egress proxy's log becomes each run's hosts and refusals (pkg/egress)
	}
	deps := engineDeps(in)
	if gs := gitStore(); gs != nil { // the card's branch is brought up to date before its CI is read (pkg/engine checks.go)
		gs.Remote = gitRemote(pool)
		deps.Branches = gs
	}
	deps.Sweep = (&cleaner{pool: pool, w: in.walls, runDir: in.runDir, git: gitStore(), files: in.files, builds: envOr("AO_BUILD_DIR", "/srv/ao_app/builds"), chat: newWalls(pool, in.runDir, in.name+"-chat")}).sweep // the app's own cleanup: on a cadence and when a card is Done (cleanup.go)
	eng, err := engine.New(pool, deps, engine.Config{Instance: in.name})
	if err != nil {
		return nil, err
	}
	go buildCaches(pool, in.walls, in.runDir, in.name, in.adm).Run(appCtx)
	done := make(chan struct{})
	go func() { eng.Run(appCtx); close(done) }()
	srv.Engine = func(c context.Context) any { return eng.Health(c) }
	in.eng, in.cards, in.mem = eng, &store.Cards{DB: pool, Files: in.files}, memoryscreen.Caller(in.adm)
	in.catalog = &wfbind.Cached{From: in.adm, TTL: 30 * time.Second}
	registerScreens(appCtx, in)
	return done, nil
}

// engineDeps is what the engine is given of the instance, apart from the git store and the sweep.
func engineDeps(in *instance) engine.Deps {
	return engine.Deps{Launcher: in.walls, Ready: in.ready, Evidence: evidence.Checker{}, Notify: store.Notifier{}, Connector: in.adm, // the project's connector is run by the broker
		Redact: in.redact, Mask: deputytools.RedactPatterns} // what an agent's text is cleaned with before it is stored
}

// registerScreens registers the screens, in the order of the nav, and starts the workers that belong to one of them. Each takes what it needs from the one instance.
func registerScreens(appCtx context.Context, in *instance) {
	srv, pool, adm := in.srv, in.pool, in.adm
	work.Register(work.Deps{Core: srv, DB: pool, Eng: in.eng, Cards: in.cards})
	runs.Register(runs.Deps{Core: srv, DB: pool, RunDir: in.runDir, Redact: in.redact})
	creds := &integrations.Credentials{UoW: store.UnitOfWork{DB: pool}, Vault: broker.CredentialVault{C: adm}, GlobalMount: envOr("AO_BAO_MOUNT", "agent_orchestrator")}
	prov := &provision.P{DB: pool, Admin: adm, Mount: envOr("AO_BAO_MOUNT", "agent_orchestrator")} // makes the memory tokens a saved agent or workflow lacks
	agents := &agsvc.Service{UoW: store.AgentUnit{DB: pool}, Memory: prov}
	provs := &integrations.Providers{UoW: store.UnitOfWork{DB: pool}, Broker: broker.ProviderBroker{C: adm}, Vault: broker.CredentialVault{C: adm}, GlobalMount: creds.GlobalMount,
		NeverHit: ready.NeverHit, Agents: agentMover{agents}} // the never list's one rule, which the wall holds every run's list to (launcher.CheckHosts)
	tools := &integrations.ToolServers{UoW: store.UnitOfWork{DB: pool}, Checker: broker.ToolChecker{C: adm}, OAuth: broker.OAuthConnect{C: adm}, Never: neverList{pool}}
	hosts := &integrations.CodeHosts{UoW: store.UnitOfWork{DB: pool}, Broker: broker.CodeHostBroker{C: adm}, Vault: broker.CredentialVault{C: adm}, GlobalMount: creds.GlobalMount}
	srcs := skillSourceService(store.UnitOfWork{DB: pool}, skillStore(), broker.SkillSourceBroker{C: adm}, creds)
	srcs.Agents = agentMover{agents}
	local := localSkillService(store.UnitOfWork{DB: pool}, skillStore())
	targets := &integrations.Targets{UoW: store.UnitOfWork{DB: pool}, Servers: tools}
	signins := newSignIns(appCtx, pool, in.walls, provs)
	integrationsscreen.Register(integrationsscreen.Deps{Core: srv, SignIns: signins, Credentials: creds, Providers: provs, ToolServers: tools, SkillSources: srcs, LocalSkills: local, CodeHosts: hosts, Targets: targets})
	setup.Register(setup.Deps{Core: srv, DB: pool, Credentials: creds, ToolServers: tools, CodeHosts: hosts, Catalog: in.catalog, Agents: agents, Memory: prov})
	envService := &envsvc.Service{UoW: store.UnitOfWork{DB: pool}, Credentials: creds, ToolServers: tools, SkillSources: srcs, Pin: pinImage(pool),
		Evidence: func(ctx context.Context, project string) (string, error) {
			return wfbind.EvidenceGap(ctx, pool, project)
		},
		Goals: func(ctx context.Context, project string) (string, error) {
			return wfbind.GoalsGap(ctx, pool, project)
		},
		Deputy: func(ctx context.Context) (string, error) {
			return wfbind.DeputyGap(ctx, pool)
		},
		MemoryLacks: memoryLacks(prov)}
	envscreen.Register(envscreen.Deps{Core: srv, Env: envService})
	projectsDeps := projects.LiveDeps(srv, pool, adm, envOr("AO_BAO_MOUNT", "agent_orchestrator"), in.catalog)
	projectsDeps.Env = envService
	if gs := gitStore(); gs != nil {
		projectsDeps.Git = gs
	}
	projectsDeps.Targets = targets
	projectsDeps.Runs = &deputyruns.Runs{DB: pool, Engine: in.eng}
	projects.Register(projectsDeps)
	ib := imagescreen.Deps{Core: srv, DB: pool, Checker: imageChecker(pool), Never: func(c context.Context) ([]string, error) { return neverHosts(c, pool) }, Redact: deputytools.RedactPatterns}
	imgRun := imageRunner(pool, in.walls)
	if imgRun != nil {
		ib.Builds = imgRun
		go runImageBuilds(appCtx, imgRun)
	}
	imagescreen.Register(ib)
	memoryscreen.Register(memoryscreen.Deps{Core: srv, DB: pool, Mem: in.mem})
	env := in.env()
	health.Register(env).Boxes = newBoxImages(pool, in.name) // v1-a-visibility; the box images and their Build button
	wfConn, _ := env.Admin.(wfbind.Connector)
	wfb := wfbind.Binder{DB: pool, Conn: wfConn}
	wfService := &wfsvc.Service{UoW: wfb.Unit(), Ask: wfb, Saved: prov.AfterSave}
	pb := wfbind.ProjectBinder{DB: pool, Catalog: in.catalog}
	startChat(appCtx, env, in.name, actions.Services{ // v1-b-deputy (cmd/ao/chat.go): the deputy-owner's gateway calls the same services the pages above do
		Workflows: wfService, Agents: agents, Environments: envService, Projects: &prsvc.Service{UoW: pb.Unit(), Connectors: pb},
		Settings: &stsvc.Service{UoW: store.SettingsUnit{DB: pool}}, Providers: provs, ToolServers: tools, SkillSources: srcs, Skills: local,
		Cards: env.Cards.(*store.Cards), Provision: deputyProvision{projectsDeps.Prov, pool}, CodeHosts: hosts, Images: newDeputyImages(pool, imgRun), Deploy: ops.Deploy{DB: pool, Version: version, Revision: revision},
		Moves: deputymoves.Cards{Engine: in.eng, Pool: pool}, Orders: &deputyruns.Runs{DB: pool}}, chatKeeper{DB: pool, Creds: creds, Tools: tools})
	workflows.Register(workflows.Deps{Core: srv, Svc: wfService}) // v1-c-workflows
	startOps(appCtx, env, in.walls)                               // v1-b-alerts (cmd/ao/ops.go)
}

// memoryLacks is provisioning's finding as the pages' problem list says it.
func memoryLacks(p *provision.P) func(context.Context, string) ([]envsvc.Fix, error) {
	return func(ctx context.Context, project string) ([]envsvc.Fix, error) {
		lacks, err := p.ProjectLacks(ctx, project)
		if err != nil {
			return nil, err
		}
		var out []envsvc.Fix
		for _, l := range lacks {
			field := "Project → Make memory tokens"
			if !l.Button {
				field = "Agents → New agent"
			}
			out = append(out, envsvc.Fix{Text: l.Text, Field: field, Href: l.Href})
		}
		return out, nil
	}
}

// artifactsDir is the store of evidence and attachment files: the importer writes it, a run's render reads reports from it.
func artifactsDir() string { return envOr("AO_ARTIFACTS", "/srv/ao_app/artifacts") }
