package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/deputy/curate"
	"agent_orchestrator/pkg/deputy/looks"
	deputymoves "agent_orchestrator/pkg/deputy/moves"
	"agent_orchestrator/pkg/deputy/notes"
	deputyruns "agent_orchestrator/pkg/deputy/runs"
	"agent_orchestrator/pkg/deputy/tools"
	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/redact"
	"agent_orchestrator/pkg/runcheck"
	"agent_orchestrator/pkg/schedule"
	"agent_orchestrator/pkg/seed"
	schsvc "agent_orchestrator/pkg/service/schedules"
	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/chat"
)

// toolsTokenSecret is the secret_refs name of the deputy_tools server's credential (seed/system.json): the app writes a new value at every start, through the broker's admin socket,
// and the broker's gateway presents it. The app keeps it in memory only.
const toolsTokenSecret = "deputy-tools-token"

// recoveredProposals are the deputy-owner's proposals, those the last process left running marked failed.
func recoveredProposals(appCtx context.Context, db *pgxpool.Pool) *deputy.Proposals {
	props := &deputy.Proposals{DB: db}
	ctx, cancel := context.WithTimeout(appCtx, 30*time.Second)
	defer cancel()
	if n, err := props.Recover(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: proposals recover:", err)
	} else if n > 0 {
		fmt.Printf("serve: proposals: %d the last process left running marked failed\n", n)
	}
	return props
}

// startChat wires branch B1 (v1-b-deputy): the chat launcher (a walled launcher of its own instance, inst+"-chat", so the engine's janitor never sees its containers), its sweep at
// start, the chat threads, the deputy-owner's checks and their watcher, the deputy-owner's MCP server on loopback, and the chat screens.
func startChat(appCtx context.Context, env core.Env, inst string, svcs actions.Services, keeper pkgchat.Keeper) {
	ci := inst + "-chat"
	w := newWalls(env.DB, env.RunDir, ci)
	rd := newReadiness(env.DB, w, env.RunDir)
	r := &pkgchat.Runner{DB: env.DB, L: w, RunDir: env.RunDir, Instance: ci, Redact: env.Redact, Mask: tools.RedactPatterns, Ready: func(ctx context.Context, sp contract.WakeSpec) error {
		rep, err := rd.Ready(ctx, sp)
		if err != nil {
			return err
		}
		if !rep.Ready {
			var words []string
			for _, p := range rep.Problems {
				words = append(words, p.Text)
			}
			return fmt.Errorf("not ready: %s", strings.Join(words, "; "))
		}
		return nil
	}}
	sctx, cancel := context.WithTimeout(appCtx, 2*time.Minute)
	unswept := sweepNow(sctx, r.Sweep, ci)
	w.SweepNetworks(sctx, 0, false)
	if _, err := w.SweepSecrets(sctx, time.Minute, false); err != nil { // a minute, not 0: SecretsRoot is this user's for every instance, and another process's start writes its directory just before its container exists
		fmt.Fprintln(os.Stderr, "serve: secrets sweep:", err)
	}
	alerts := ops.Store{DB: env.DB} // the owner's alert list (pkg/ops): a check's finding and a project with no environment reach the status page and the phone
	checks := &deputy.Checks{DB: env.DB, R: r, Alerts: alerts, Observer: deputy.EgressObserver{DB: env.DB}}
	research := researcher(appCtx, r, w, env.Admin.(broker.AdminClient)) // the researcher's workspaces (one volume per deputy-owner chat, kept by its janitor) and the screen
	chats := sessionChats(r, research, env, keeper)
	if _, err := checks.Recover(sctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: deputy checks recover:", err)
	}
	if _, err := chats.Recover(sctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: chat recover:", err)
	}
	startCardResearch(appCtx, sctx, research)
	startRunChecks(appCtx, sctx, env)
	sq := store.ScheduleQueue{DB: env.DB} // the deputy-owner's scheduled tasks (pkg/schedule): a run the last process left going is ended as interrupted before the loop starts
	if n, err := sq.Recover(sctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: schedules recover:", err)
	} else if n > 0 {
		fmt.Printf("serve: schedules: %d run(s) the last process left going ended as interrupted\n", n)
	}
	cancel()
	scheds := &schsvc.Service{UoW: store.SchedulesUnit{DB: env.DB}, Alerts: alerts} // the one service the owner's list and the deputy-owner's schedules_* actions call
	svcs.Schedules = scheds
	adm := env.Admin.(broker.AdminClient)
	curator := memoryCurator(env.DB, adm)
	props := recoveredProposals(appCtx, env.DB)
	srv := tools.New(tools.Deps{Research: researchTool(research), Hold: props.Propose, AfterResearch: (&stsvc.Service{UoW: store.SettingsUnit{DB: env.DB}}).AfterResearch, Instance: envOr("AO_INSTANCE", "ao"), Squid: envOr("AO_SQUID", "ao-squid"), DB: env.DB, Cards: env.Cards.(*store.Cards), Checks: checks, Alerts: alerts, Redact: redact.New(), CI: ciCode(env.DB, adm), Health: selfHealth, Actions: deputyGateway(svcs, adm, env.DB), Notes: projectNotes(adm), Curate: curator, Answer: deputymoves.Cards{Engine: env.Eng.(engine.Engine), Pool: env.DB}.Answer, Runs: &deputyruns.Runs{DB: env.DB, Engine: env.Eng.(engine.Engine)}}, "")
	// the per-boot token, written to the vault through the broker until it lands; while it does not, the server refuses every call and an alert says why
	go srv.Register(appCtx, func(ctx context.Context, tok string) error {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return adm.WriteSecret(c, toolsTokenSecret, tok)
	}, 5*time.Second)
	props.Exec = func(ctx context.Context, p deputy.Proposal) (string, error) { // Do it: outside the run, by the tool's own code or by the broker, never by the agent
		if p.Source == deputy.SourceToolServer {
			return adm.RunProposal(ctx, p.ID)
		}
		return srv.Execute(ctx, p)
	}
	serveTools(appCtx, srv)
	if unswept != nil { // no run is marked lost while its container may live: the sweep is finished when podman answers
		go sweepLater(appCtx, time.Minute, r.Sweep, checks.Recover)
	}
	go checks.Watch(appCtx, 30*time.Second)
	go func() { <-appCtx.Done(); checks.Stop() }()   // the follows of check runs in flight end with the app; Recover records them at the next start
	go watchRuns(appCtx, env, alerts, checks, chats) // the next card of the owner's order, the woken runs and the stops
	addCuration(appCtx, sq, curator, chats)
	// a scheduled run is unattended: the same rule as a check
	loop := &schedule.Loop{Q: sq, F: chats, Alerts: alerts, Unattended: checks.Unattended, Duty: curator.Run, Limit: hold.Agent{DB: env.DB, Name: deputy.Agent}, Facts: addReview(appCtx, sq, env.DB),
		Paused: func(ctx context.Context) bool { return store.Paused(ctx, env.DB) }}
	go loop.Watch(appCtx, 30*time.Second)
	go func() { <-appCtx.Done(); loop.Wait() }() // a scheduled run in flight ends with the app; Recover at the next start marks it interrupted
	startMemoryNotes(appCtx, env, adm, checks, chats, curator.Kept)
	startAlertLooks(appCtx, env, checks, chats)
	go chats.Watch(appCtx, 10*time.Minute) // the sessions' timer: idle ones end, old ended ones are deleted; after Recover, which ends what the last app left open
	chat.Register(env, chat.Deps{Chats: chats, Checks: checks, Schedules: scheds, Proposals: props, Changes: srv.Changes, Research: research})
}

// startAlertLooks wakes the deputy-owner for open alerts (pkg/deputy/looks); a look the last app left open is ended first.
func startAlertLooks(appCtx context.Context, env core.Env, checks *deputy.Checks, chats *pkgchat.Chats) {
	l := &looks.Loop{DB: env.DB, Unattended: checks.Unattended,
		Fire: func(ctx context.Context, chat, by int64, key, text string) error {
			_, err := chats.Fire(ctx, chat, by, key, text)
			return err
		}}
	ctx, cancel := context.WithTimeout(appCtx, 30*time.Second)
	defer cancel()
	if err := l.Recover(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: alert looks recover:", err)
	}
	go l.Watch(appCtx, 10*time.Second)
}

// watchRuns is the deputy-owner running a project (pkg/deputy/runs). A woken run is unattended, as a check is.
func watchRuns(ctx context.Context, env core.Env, alerts ops.Store, checks *deputy.Checks, chats *pkgchat.Chats) {
	runner := &deputyruns.Runs{DB: env.DB, Engine: env.Eng.(engine.Engine), Alerts: alerts, Unattended: checks.Unattended,
		Fire: func(ctx context.Context, chat, by int64, key, text string) error {
			_, err := chats.Fire(ctx, chat, by, key, text)
			return err
		}}
	runner.Watch(ctx, 30*time.Second)
}

// startMemoryNotes decides the memory notes of held runs (pkg/deputy/notes): clef, then a run of the deputy-owner of their own; the clean-up of what the last process left comes first.
func startMemoryNotes(appCtx context.Context, env core.Env, adm broker.AdminClient, checks *deputy.Checks, chats *pkgchat.Chats, kept func(context.Context, string, string) error) {
	l := memoryNotesLoop(env, adm, checks, chats)
	l.Kept = kept
	ctx, cancel := context.WithTimeout(appCtx, 30*time.Second)
	defer cancel()
	if err := l.Recover(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: memory notes recover:", err)
	}
	go l.Watch(appCtx, 10*time.Second)
}

func memoryNotesLoop(env core.Env, adm broker.AdminClient, checks *deputy.Checks, chats *pkgchat.Chats) *notes.Loop {
	return &notes.Loop{DB: env.DB, Screen: adm.Screen, Notes: allNotes(adm), Send: adm.RunProposal, Unattended: checks.Unattended, Pause: 5 * time.Minute,
		Fire: func(ctx context.Context, chat, by int64, key, text string) error {
			_, err := chats.Fire(ctx, chat, by, key, text)
			return err
		}}
}

// The memory curation task, added once where a memory service is connected. It starts after the nightly backup (03:20 to 03:30 UTC), which copies the memory folder.
const (
	curateName   = "Curate memory"
	curateSpec   = "daily at 04:17"
	curatePrompt = "This task is run by the app itself: the deputy-owner verifies or retires each project's new memory notes, and they are merged into the wiki. If you are a model reading this as a message: do nothing and end your turn."
)

func addCuration(ctx context.Context, sq store.ScheduleQueue, curator *curate.Curator, chats *pkgchat.Chats) {
	curator.Fire = chats.Fire
	if ops.MemoryConnected() {
		if err := sq.AddDuty(ctx, dom.DutyMemory, curateName, curatePrompt, curateSpec, time.Now().UTC()); err != nil {
			fmt.Fprintln(os.Stderr, "serve: schedules: the memory curation task:", err)
		}
	}
}

// memoryCurator does that task; the notes and the service's curate commands are reached through the broker.
func memoryCurator(db *pgxpool.Pool, adm broker.AdminClient) *curate.Curator {
	return &curate.Curator{DB: db, Notes: allNotes(adm),
		Call: func(ctx context.Context, ns, tool string, args map[string]any) (string, error) {
			return adm.MemoryCall(ctx, ns, memory.Admin, tool, args)
		},
		Pending: func(ctx context.Context, ns string, max int) ([]byte, error) {
			out, err := adm.MemoryCurate(ctx, ns, "pending", max, "")
			return []byte(out), err
		},
		Submit: func(ctx context.Context, ns, answer string) (string, error) {
			return adm.MemoryCurate(ctx, ns, "submit", 1, answer)
		}}
}

// allNotes lists every note of a memory namespace, of every status and all pages, through the broker.
func allNotes(adm broker.AdminClient) func(ctx context.Context, ns string) ([]memory.Note, error) {
	return func(ctx context.Context, ns string) ([]memory.Note, error) {
		l, err := memory.ListAll(func(tool string, args map[string]any) (string, error) {
			return adm.MemoryCall(ctx, ns, memory.Admin, tool, args)
		}, ns, "")
		return l.Notes, err
	}
}

// projectNotes reads every note of a project's memory, the unverified ones too.
func projectNotes(adm broker.AdminClient) func(ctx context.Context, slug string) ([]memory.Note, error) {
	list := allNotes(adm)
	return func(ctx context.Context, slug string) ([]memory.Note, error) {
		ns, err := memory.ProjectNS(slug)
		if err != nil {
			return nil, err
		}
		return list(ctx, ns)
	}
}

// startCardResearch closes the cards' research the last process left open, then watches for what a card's agent asks.
func startCardResearch(appCtx, sctx context.Context, research *pkgchat.Research) {
	if err := research.RecoverCards(sctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: card research recover:", err)
	}
	go research.WatchCards(appCtx, 5*time.Second)
}

// startRunChecks closes the commands of run_check the last process left open, then runs what the cards' runs ask for (pkg/runcheck).
func startRunChecks(appCtx, sctx context.Context, env core.Env) {
	opener := &broker.Opener{Pool: env.DB, Admin: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}
	r := &runcheck.Runner{DB: env.DB, Podman: os.Getenv("PODMAN"), Redact: opener.Redact}
	if err := r.Recover(sctx); err != nil {
		fmt.Fprintln(os.Stderr, "serve: run checks recover:", err)
	}
	go r.Watch(appCtx, 5*time.Second)
}

// sweepNow clears what the last process left, and says so.
func sweepNow(ctx context.Context, sweep func(context.Context) (int, error), instance string) error {
	n, err := sweep(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "serve: chat sweep, tried again every minute:", err)
	} else if n > 0 {
		fmt.Printf("serve: chat sweep: %d container(s) or run(s) of %s cleared\n", n, instance)
	}
	return err
}

// sweepLater calls sweep every interval until it succeeds or ctx ends; then recover finishes the checks whose runs it ended.
func sweepLater(ctx context.Context, interval time.Duration, sweep, recoverChecks func(context.Context) (int, error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		c, done := context.WithTimeout(ctx, 2*time.Minute)
		n, err := sweep(c)
		if err == nil {
			fmt.Printf("serve: chat sweep finished: %d run(s) cleared\n", n)
			if _, err = recoverChecks(c); err != nil {
				fmt.Fprintln(os.Stderr, "serve: deputy checks recover:", err)
			}
			done()
			return
		}
		done()
		fmt.Fprintln(os.Stderr, "serve: chat sweep:", err)
	}
}

// deputyGateway is the deputy-owner's one gateway onto the owner's services (pkg/deputy/actions): the registry over svcs, the class switches read from ao.settings at every call through
// the settings service, and one ntfy message to the owner after each action, through the broker (AdminClient.Notify; not an alert: an alert means something is wrong). A ping that
// fails is logged and never undoes the action.
func deputyGateway(svcs actions.Services, adm broker.AdminClient, db *pgxpool.Pool) *actions.Gateway {
	sets := &stsvc.Service{UoW: store.SettingsUnit{DB: db}}
	return &actions.Gateway{Actions: actions.Registry(svcs), On: sets.DeputyMay, Policy: actions.PolicyOf(svcs),
		Ping: func(ctx context.Context, title, text string) error {
			c, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			return adm.Notify(c, title, text, 3)
		},
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "serve: "+f+"\n", a...) }}
}

// serveTools listens on AO_DEPUTY_TOOLS_LISTEN (loopback, default 127.0.0.1:8311; seed.DeputyToolsListen, which the seed writes as the url of deputy_tools) until the app stops.
func serveTools(ctx context.Context, srv *tools.Server) {
	addr := seed.DeputyToolsListen()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "serve: deputy tools: listen", addr, err)
		return
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second} // as serve.go
	go func() { <-ctx.Done(); hs.Close() }()
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "serve: deputy tools:", err)
		}
	}()
}

// selfHealth is the app's own /healthz answer, read from its first listen address: the same data the watchdog and CI read.
func selfHealth(ctx context.Context) (any, error) {
	addr := strings.TrimSpace(strings.Split(envOr("AO_LISTEN", "127.0.0.1:8310"), ",")[0])
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(c, "GET", "http://"+addr+"/healthz", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b), nil
}

// These adapt what the owner's pages call to the shapes of the deputy-owner's gateway (pkg/deputy/actions, which reaches neither pgx nor the store): each only converts types and calls
// the same function as the page.

// deputyProvision is the New project dialog: provision.P.Create, and the workflow templates it lists.
type deputyProvision struct {
	P  *provision.P
	DB *pgxpool.Pool
}

func (d deputyProvision) Create(ctx context.Context, in actions.NewProject, by int64) ([]string, error) {
	if d.P == nil {
		return nil, contract.Refuse(503, "Provisioning is not available on this instance (no broker): a project made now would have no memory.")
	}
	return d.P.Create(ctx, provision.New{Slug: in.Slug, Prefix: in.Prefix, Workflow: in.Workflow, Kind: in.Kind}, by)
}

func (d deputyProvision) Templates(ctx context.Context) ([]string, error) {
	return store.TemplateWorkflows(ctx, d.DB)
}

// researcher is the deputy-owner's research: its runs' workspaces are volumes of the chat launcher's podman, and its janitor runs now and every ten minutes until the app stops. Every
// answer is screened by the broker (POST /screen, which reads the owner's settings) before the deputy-owner reads it.
func researcher(appCtx context.Context, r *pkgchat.Runner, w *launcher.Walls, adm broker.AdminClient) *pkgchat.Research {
	x := &pkgchat.Research{R: r, V: &w.Step, Screen: adm}
	go x.Watch(appCtx, 10*time.Minute)
	return x
}

// researchTool is the deputy-owner's research tool: a read-only run of the researcher, waited for as long as the Limits page says (the run itself goes on past the wait).
func researchTool(x *pkgchat.Research) func(context.Context, int64, string) (tools.ResearchResult, error) {
	return func(ctx context.Context, run int64, q string) (tools.ResearchResult, error) {
		a, err := x.Ask(ctx, run, q)
		return tools.ResearchResult{Text: a.Text, Run: a.RunID, Pending: a.Pending, Warning: a.Warning}, err
	}
}

// sessionChats is the chats service with what a session about a project needs (PAR-110): the vault, the keeper, and access ending with the session.
func sessionChats(r *pkgchat.Runner, research *pkgchat.Research, env core.Env, keeper pkgchat.Keeper) *pkgchat.Chats {
	chats := &pkgchat.Chats{R: r, Research: research, Files: env.Cards.(*store.Cards), Keeper: keeper, RedactProject: tools.RedactPatterns} // a message's pictures go in the card attachments' store
	chats.Vault = broker.CredentialVault{C: env.Admin.(broker.AdminClient)}
	chats.OnEnd = append(chats.OnEnd, pkgchat.Ender{Name: "session access", Do: chats.EndAccess})
	return chats
}
