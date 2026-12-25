package broker

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	"agent_orchestrator/pkg/store/dbtest"
)

// More of the acceptance of PAR-110: both ends of a session (A3), the three kinds of typed login and every place their value must not be in (A4), a research answer in time and late
// (A5), the project of a session (A6) and the delete of a project with a live login.

// answering is a launcher whose container writes the run's files as the app renders them and ends at once with answer; while hold is open it stays running.
type answering struct {
	noLauncher
	rd     *render.Renderer
	dir    string
	answer string
	hold   chan struct{}
}

func (a *answering) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	if err := dbtest.WritePlan(ctx, a.rd.Pool, sp.RunKey); err != nil {
		return sp, err
	}
	files, err := a.rd.Render(ctx, sp)
	if err != nil {
		return sp, err
	}
	for name, b := range files {
		p := filepath.Join(a.dir, sp.Name, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return sp, err
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return sp, err
		}
	}
	return sp, os.MkdirAll(filepath.Join(a.dir, sp.Name, "outbox"), 0o755)
}

func (a *answering) Start(_ context.Context, sp contract.WakeSpec) error {
	return os.WriteFile(filepath.Join(a.dir, sp.Name, "outbox", "turn-1.txt"), []byte(a.answer), 0o644)
}

func (a *answering) Inspect(context.Context, string) (contract.ContainerState, error) {
	select {
	case <-a.hold:
		return contract.ContainerState{Exists: true, Status: "exited"}, nil
	default:
		return contract.ContainerState{Exists: true, Status: "running"}, nil
	}
}

// renders makes the session's next answers real enough to leave files: the owner's config, the harness installed, images pinned, and a launcher that writes what the app renders.
func (s *session) renders() *answering {
	t, pool := s.w.t, s.w.pool
	t.Helper()
	ctx := context.Background()
	seedtest.Owner(t, pool)
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(d, "manifest.json"), []byte(`{"name":"claude","version":"1","auth":["anthropic_oauth","anthropic_key"]}`), 0o644)
	if _, _, _, err := seed.InstallHarness(ctx, pool, d, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET image_digest='sha256:test' WHERE image_digest IS NULL`); err != nil {
		t.Fatal(err)
	}
	a := &answering{rd: &render.Renderer{Pool: pool}, dir: s.chats.R.RunDir, answer: "Done. Source: https://example.org/a", hold: make(chan struct{})}
	close(a.hold)
	s.chats.R.L = a
	return a
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// captureLogs keeps every line the process logs during the test.
func captureLogs(t *testing.T) *lockedBuffer {
	l := &lockedBuffer{}
	was := log.Writer()
	log.SetOutput(io.MultiWriter(was, l))
	t.Cleanup(func() { log.SetOutput(was) })
	return l
}

// nowhere fails when a value is in any row of the database (messages, history, log lines, tool_calls, runs and every other table), a logged line or a file of the runs.
func (s *session) nowhere(logged *lockedBuffer, values ...string) {
	t := s.w.t
	t.Helper()
	tables := strings.Split(s.w.q(`(SELECT string_agg(tablename, ',') FROM pg_tables WHERE schemaname='ao')`), ",")
	for _, v := range values {
		for _, table := range tables {
			if n := s.w.q(`(SELECT count(*) FROM ao.`+table+` r WHERE r::text LIKE '%'||$1||'%')`, v); n != "0" {
				t.Errorf("a typed value is in %s rows of ao.%s", n, table)
			}
		}
		if strings.Contains(logged.String(), v) {
			t.Error("a typed value is in a log line")
		}
		files := 0
		for _, dir := range []string{s.w.dir, s.chats.R.RunDir} {
			filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || !d.Type().IsRegular() {
					return nil
				}
				files++
				if b, err := os.ReadFile(p); err != nil {
					t.Error(err)
				} else if bytes.Contains(b, []byte(v)) {
					t.Errorf("a typed value is in the run file %s", p)
				}
				return nil
			})
		}
		if files == 0 {
			t.Error("there is no run file to search")
		}
	}
}

func TestATypedUserAndPasswordWorkAfterAllowAndAreWrittenNowhere(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.mcp_servers SET rw_secret_ref_id=NULL WHERE name='site'`); err != nil {
		t.Fatal(err)
	}
	s := aboutDemo(t, w)
	s.renders()
	logged := captureLogs(t)
	w.serve()
	s.allow(s.ask(map[string]any{"server": "site", "reason": "look"}), &chat.Login{Kind: integrations.SignInBasic, User: basicUser, Password: basicPassword})
	w.restart()
	made(t, w, w.session("site"), "get_page", map[string]any{"id": "1"})
	s.nowhere(logged, basicPassword, base64.StdEncoding.EncodeToString([]byte(basicUser+":"+basicPassword)))
}

func TestATypedSSHKeyWorksAfterAllowAndIsWrittenNowhere(t *testing.T) {
	w, sshd := sshWorld(t, "rw")
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.mcp_servers SET rw_secret_ref_id=NULL WHERE name='hosts'`); err != nil {
		t.Fatal(err)
	}
	s := aboutDemo(t, w)
	s.renders()
	logged := captureLogs(t)
	w.serve()
	w.allowLoopback() // the request reads the host's key
	s.allow(s.ask(map[string]any{"server": "hosts", "reason": "look", "ssh_user": "deploy", "ssh_host": sshd.addr}), &chat.Login{Kind: integrations.SignInSSHKey, Key: string(sshd.clientPK)})
	w.restart()
	w.allowLoopback()
	res, err := callTool(t, w.session("hosts"), "run", map[string]any{"host": sshd.addr, "user": "deploy", "command": "echo"})
	if err != nil || res.IsError || len(sshd.ran) != 1 {
		t.Fatalf("the typed key: %v %s", err, textOf(res))
	}
	s.nowhere(logged, strings.Split(string(sshd.clientPK), "\n")[2]) // a line of the key's own bytes
}

func TestBothEndsOfASessionCloseEveryAccessAndOpenRequest(t *testing.T) {
	for _, how := range []string{"button", "idle"} {
		t.Run(how, func(t *testing.T) {
			ctx := context.Background()
			w, sshd := sshWorld(t, "rw")
			s := aboutDemo(t, w)
			w.serve()
			w.allowLoopback()
			s.allow(s.ask(map[string]any{"server": "site", "reason": "look"}), nil)
			open := s.ask(map[string]any{"server": "hosts", "reason": "look too", "ssh_user": "deploy", "ssh_host": sshd.addr})
			g, err := BuildGrant(ctx, w.pool, w.key)
			if err != nil {
				t.Fatal(err)
			}
			if why, err := accessRefusal(ctx, w.pool, g, *g.Server("site"), "get_page", nil); err != nil || why != "" {
				t.Fatalf("before the end: %q %v", why, err)
			}
			s.over()
			if how == "button" {
				err = s.chats.End(ctx, s.id, s.owner)
			} else {
				for _, q := range []string{`UPDATE ao.chats SET created_at=now()-interval '25 hours' WHERE id=$1`, `UPDATE ao.messages SET created_at=now()-interval '25 hours' WHERE chat_id=$1`} {
					if _, err := w.pool.Exec(ctx, q, s.id); err != nil {
						t.Fatal(err)
					}
				}
				err = s.chats.Tick(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			s.chats.Wait()
			if why, err := accessRefusal(ctx, w.pool, g, *g.Server("site"), "get_page", nil); err != nil || !strings.Contains(why, "ended") {
				t.Fatalf("after the end: %q %v", why, err)
			}
			if got := w.q(`(SELECT ch.ended_why||' '||a.state FROM ao.chats ch JOIN ao.session_access a ON a.chat_id=ch.id WHERE a.id=$1)`, open); got != how+" ended" {
				t.Fatalf("why the session ended and the open request: %q", got)
			}
			if err := s.chats.Allow(ctx, s.id, open, s.owner, nil); err == nil {
				t.Fatal("a closed request was allowed")
			}
		})
	}
}

// noVols: research keeps no workspace in this test.
type noVols struct{}

func (noVols) ScratchBytes(context.Context, string) (int64, error) { return 0, nil }
func (noVols) ScratchVolumes(context.Context) ([]string, error)    { return nil, nil }
func (noVols) RemoveScratchVolume(context.Context, string) error   { return nil }

func TestAResearchAnswerInTheSameAnswerOrALaterOneHoldsTheAccessForOneClick(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	s := aboutDemo(t, w)
	researcher := s.renders()
	w.serve()
	s.allow(s.ask(map[string]any{"server": "site", "reason": "look"}), nil)
	w.restart()
	cs := w.session("site") // one connection, one run, from here to the end
	page := map[string]any{"id": "1"}
	made(t, w, cs, "get_page", page)
	// the answer of Allow has ended; what is held from here is the research call of this run
	if _, err := w.pool.Exec(ctx, `UPDATE ao.settings SET value='1' WHERE key='research_wait_minutes'`); err != nil {
		t.Fatal(err)
	}
	research := &chat.Research{R: s.chats.R, V: noVols{}}
	got, err := research.Ask(ctx, w.runID, "What is new?")
	if err != nil || got.Pending || got.Text == "" {
		t.Fatalf("an answer in time: %+v %v", got, err)
	}
	refused(t, w, cs, "get_page", page, "one more click")
	if err := s.chats.Confirm(ctx, s.id, s.owner); err != nil {
		t.Fatal(err)
	}
	made(t, w, cs, "get_page", page)

	researcher.hold = make(chan struct{})
	research.Unit = 40 * time.Millisecond // research_wait_minutes are this long here
	got, err = research.Ask(ctx, w.runID, "And what else?")
	if err != nil || !got.Pending {
		t.Fatalf("an answer that is late: %+v %v", got, err)
	}
	made(t, w, cs, "get_page", page) // nothing has arrived yet
	close(researcher.hold)
	research.Wait()
	refused(t, w, cs, "get_page", page, "one more click")
	if err := s.chats.Confirm(ctx, s.id, s.owner); err != nil {
		t.Fatal(err)
	}
	made(t, w, cs, "get_page", page)
}

func TestTheProjectOfASessionCannotBeChangedInTheDatabase(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	s := aboutDemo(t, w)
	before := w.q(`(SELECT project_id FROM ao.chats WHERE id=$1)`, s.id)
	for _, q := range []string{
		`UPDATE ao.chats SET project_id=NULL WHERE id=$1`,
		`UPDATE ao.chats SET project_id=(SELECT id FROM ao.projects WHERE id<>ao.chats.project_id ORDER BY id LIMIT 1) WHERE id=$1`,
	} {
		if _, err := w.pool.Exec(context.Background(), q, s.id); err == nil || !strings.Contains(err.Error(), "cannot be changed") {
			t.Errorf("%s: %v", q, err)
		}
	}
	if after := w.q(`(SELECT project_id FROM ao.chats WHERE id=$1)`, s.id); after != before {
		t.Fatalf("the project is %s, was %s", after, before)
	}
}

// The vault step of a project's delete takes flat entries only, so a login typed into a live session must be one.
func TestTheVaultStepOfAProjectsDeleteTakesASessionsLogin(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	if _, err := w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET rw_secret_ref_id=NULL WHERE name='site'`); err != nil {
		t.Fatal(err)
	}
	s := aboutDemo(t, w)
	w.serve()
	s.allow(s.ask(map[string]any{"server": "site", "reason": "look"}), &chat.Login{Kind: integrations.SignInToken, Token: upstreamToken})
	gone, err := (&Admin{B: w.b, Writer: w.bao.client(t, "rid-w", 0)}).purgeVault(ctx, "demo")
	if err != nil || len(gone) != 1 || !strings.HasPrefix(gone[0], "projects/demo/session-") {
		t.Fatalf("the vault step: %v %v", gone, err)
	}
}
