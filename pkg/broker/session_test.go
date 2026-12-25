package broker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store/dbtest"
)

// The owner's side of the acceptance of PAR-110 (A1, A3, A4, A5): the run is a turn of a chat session about the project `demo`, the owner's clicks are chat.Chats, and every
// call goes through the gateway as an agent's does.

// noLauncher starts nothing: the answer Allow asks for is not what these tests look at.
type noLauncher struct{}

func (noLauncher) Prepare(context.Context, contract.WakeSpec) (contract.WakeSpec, error) {
	return contract.WakeSpec{}, errors.New("no container in this test")
}
func (noLauncher) Start(context.Context, contract.WakeSpec) error { return errors.New("no container") }
func (noLauncher) Inspect(context.Context, string) (contract.ContainerState, error) {
	return contract.ContainerState{}, nil
}
func (noLauncher) Stop(context.Context, string, time.Duration) error { return nil }
func (noLauncher) Remove(context.Context, string) error              { return nil }
func (noLauncher) Inventory(context.Context) ([]contract.ContainerInfo, error) {
	return nil, nil
}

// testVault writes a session's login into the fake vault by its secret_refs name, one field at a time.
type testVault struct {
	w    *world
	fail *bool // the next Destroy fails once
}

func (v testVault) entry(ctx context.Context, name string) (mount, path, field string, err error) {
	var full string
	if err = v.w.pool.QueryRow(ctx, `SELECT bao_path, bao_field FROM ao.secret_refs WHERE name=$1 AND removed_at IS NULL`, name).Scan(&full, &field); err != nil {
		return
	}
	mount, path, err = splitPath(full)
	return
}

func (v testVault) Write(ctx context.Context, name, value string, _ int64) error {
	mount, path, field, err := v.entry(ctx, name)
	if err != nil {
		return err
	}
	v.w.bao.mu.Lock()
	defer v.w.bao.mu.Unlock()
	k := mount + "/" + path
	if v.w.bao.data[k] == nil {
		v.w.bao.data[k] = map[string]any{}
	}
	v.w.bao.data[k][field] = value
	v.w.bao.ver[k]++
	return nil
}

func (v testVault) Destroy(ctx context.Context, name string, _ int64) error {
	if *v.fail {
		*v.fail = false
		return errors.New("the vault is away")
	}
	mount, path, _, err := v.entry(ctx, name)
	if err != nil {
		return err
	}
	v.w.bao.mu.Lock()
	defer v.w.bao.mu.Unlock()
	delete(v.w.bao.data, mount+"/"+path)
	return nil
}

type session struct {
	w     *world
	chats *chat.Chats
	id    int64
	owner int64
}

// aboutDemo turns the world's run into a turn of the owner's session about the project demo. Call it before serve.
func aboutDemo(t *testing.T, w *world) *session {
	t.Helper()
	ctx := context.Background()
	s := &session{w: w, owner: dbtest.User(t, ctx, w.pool, "the-owner", "owner", "x")}
	if err := w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, project_id) SELECT a.id, $1, p.id FROM ao.agents a, ao.projects p WHERE a.name='deputy-owner' AND p.slug='demo' RETURNING id`, s.owner).Scan(&s.id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `UPDATE ao.runs SET kind='chat', chat_id=$2, card_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL WHERE id=$1`, w.runID, s.id); err != nil {
		t.Fatal(err)
	}
	s.chats = &chat.Chats{R: &chat.Runner{DB: w.pool, L: noLauncher{}, RunDir: t.TempDir(), Instance: "t", Poll: 10 * time.Millisecond}, Vault: testVault{w: w, fail: new(bool)}}
	s.chats.OnEnd = []chat.Ender{{Name: "session access", Do: s.chats.EndAccess}}
	t.Cleanup(s.chats.Wait)
	return s
}

// ask is the agent's request_access; it returns the request's id.
func (s *session) ask(args map[string]any) int64 {
	s.w.t.Helper()
	res, err := callTool(s.w.t, s.w.session("factory"), "request_access", args)
	if err != nil || res.IsError {
		s.w.t.Fatalf("request_access: %v %s", err, textOf(res))
	}
	var id int64
	if err := s.w.pool.QueryRow(context.Background(), `SELECT max(id) FROM ao.session_access WHERE chat_id=$1 AND state='requested'`, s.id).Scan(&id); err != nil {
		s.w.t.Fatal(err)
	}
	return id
}

func (s *session) allow(req int64, l *chat.Login) {
	s.w.t.Helper()
	if err := s.chats.Allow(context.Background(), s.id, req, s.owner, l); err != nil {
		s.w.t.Fatalf("Allow: %v", err)
	}
	s.chats.Wait()
}

// refused calls a tool and wants it not made, with these words.
func refused(t *testing.T, w *world, cs *mcp.ClientSession, tool string, args map[string]any, words string) {
	t.Helper()
	before := w.up.count(tool)
	res, err := callTool(t, cs, tool, args)
	said := ""
	if err != nil {
		said = err.Error()
	} else if res.IsError {
		said = textOf(res)
	}
	if !strings.Contains(said, words) || w.up.count(tool) != before {
		t.Fatalf("%s: want it refused with %q, got %q (%d calls reached the server)", tool, words, said, w.up.count(tool)-before)
	}
}

func made(t *testing.T, w *world, cs *mcp.ClientSession, tool string, args map[string]any) {
	t.Helper()
	before := w.up.count(tool)
	res, err := callTool(t, cs, tool, args)
	if err != nil || res.IsError || w.up.count(tool) != before+1 {
		t.Fatalf("%s: want it made: %v %s", tool, err, textOf(res))
	}
}

func TestASessionReachesAServerOnlyAfterTheOwnersAllowAndUntilItIsTakenBack(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	s := aboutDemo(t, w)
	w.serve()
	ctx := context.Background()
	cs := w.session("site")
	page := map[string]any{"id": "1"}

	refused(t, w, cs, "get_page", page, "ask for it with request_access")
	req := s.ask(map[string]any{"server": "site", "reason": "read the home page"})
	refused(t, w, cs, "get_page", page, "has not answered")
	if err := s.chats.Refuse(ctx, s.id, req, s.owner); err != nil {
		t.Fatal(err)
	}
	refused(t, w, cs, "update_page", page, "refused access")

	req = s.ask(map[string]any{"server": "site", "reason": "fix the home page"})
	list, err := s.chats.Requests(ctx, s.id)
	if err != nil || len(list) != 2 || list[1].Server != "site" || list[1].Reason != "fix the home page" || list[1].State != "requested" {
		t.Fatalf("the requests: %+v %v", list, err)
	}
	s.allow(req, nil)
	w.restart() // the next answer
	cs = w.session("site")
	made(t, w, cs, "get_page", page)
	made(t, w, cs, "update_page", page)
	if w.calls("update_page", "ok") != "1" || w.calls("update_page", "refused") == "0" {
		t.Fatalf("the run lists one made and at least one refused write: ok %s, refused %s", w.calls("update_page", "ok"), w.calls("update_page", "refused"))
	}

	// no agent can press Allow: its only tool here asks, and another session has no part in this Allow
	if names := toolNames(t, w.session("factory")); slices.ContainsFunc(names, func(n string) bool { return strings.Contains(n, "allow") }) || !slices.Contains(names, "request_access") {
		t.Fatalf("the factory tools of a session: %v", names)
	}
	other, err := BuildGrant(ctx, w.pool, w.key)
	if err != nil {
		t.Fatal(err)
	}
	other.SessionChat = s.id + 1000
	if why, err := accessRefusal(ctx, w.pool, other, *other.Server("site"), "get_page", nil); err != nil || !strings.Contains(why, "no access") {
		t.Fatalf("another session: %q %v", why, err)
	}

	// after research: one more click
	if _, err := w.pool.Exec(ctx, `UPDATE ao.chats SET research_seq=research_seq+1 WHERE id=$1`, s.id); err != nil {
		t.Fatal(err)
	}
	refused(t, w, cs, "get_page", page, "one more click")
	if err := s.chats.Confirm(ctx, s.id, s.owner); err != nil {
		t.Fatal(err)
	}
	made(t, w, cs, "get_page", page)

	// the owner's switch that asks nothing after research
	if _, err := w.pool.Exec(ctx, `UPDATE ao.chats SET research_seq=research_seq+1 WHERE id=$1`, s.id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `INSERT INTO ao.settings(key, value) VALUES ('deputy_after_research_toolservers', 'true') ON CONFLICT (key) DO UPDATE SET value=excluded.value`); err != nil {
		t.Fatal(err)
	}
	if list, err := s.chats.Requests(ctx, s.id); err != nil || slices.ContainsFunc(list, func(a chat.AccessRequest) bool { return a.Confirm }) {
		t.Fatalf("with the switch on no click is asked: %+v %v", list, err)
	}
	made(t, w, cs, "get_page", page)

	// take back stops the next call of the same answer
	if err := s.chats.TakeBack(ctx, s.id, req, s.owner); err != nil {
		t.Fatal(err)
	}
	refused(t, w, cs, "get_page", page, "took back")

	s.allow(s.ask(map[string]any{"server": "site", "reason": "again"}), nil)
	made(t, w, cs, "get_page", page)
	// the answer is over, then the owner ends the session: nothing of it is left, and the rule every call passes says no
	g, err := BuildGrant(ctx, w.pool, w.key)
	if err != nil {
		t.Fatal(err)
	}
	s.over()
	if err := s.chats.End(ctx, s.id, s.owner); err != nil {
		t.Fatal(err)
	}
	s.chats.Wait()
	sg := g.Server("site")
	if why, err := accessRefusal(ctx, w.pool, g, *sg, "get_page", nil); err != nil || !strings.Contains(why, "ended") {
		t.Fatalf("after the end: %q %v", why, err)
	}
	if n := w.q(`(SELECT count(*) FROM ao.session_access WHERE chat_id=$1 AND state IN ('requested','allowed'))`, s.id); n != "0" {
		t.Fatalf("%s accesses or requests are open after the end", n)
	}
}

// over ends the runs of the session, as the engine does when an answer is done: a session is not ended under an answer.
func (s *session) over() {
	s.w.t.Helper()
	ctx := context.Background()
	rows, err := s.w.pool.Query(ctx, `SELECT id FROM ao.runs WHERE chat_id=$1 AND ended_at IS NULL`, s.id)
	if err != nil {
		s.w.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		s.w.t.Fatal(err)
	}
	for _, id := range ids {
		dbtest.EndRun(s.w.t, ctx, s.w.pool, id, "ok", 0, time.Now())
	}
}

func TestAReadOnlyTargetStaysReadOnlyAfterAllow(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	s := aboutDemo(t, w)
	if _, err := w.pool.Exec(context.Background(), `INSERT INTO ao.project_targets(project_id, name, tool_server_id, may_change)
		SELECT p.id, 'live-site', m.id, false FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='site'`); err != nil {
		t.Fatal(err)
	}
	w.serve()
	req := s.ask(map[string]any{"server": "site", "reason": "look"})
	s.allow(req, nil)
	w.restart()
	cs := w.session("site")
	made(t, w, cs, "get_page", map[string]any{"id": "1"})
	refused(t, w, cs, "update_page", map[string]any{"id": "1"}, "")
}

func TestALoginTypedForOneSessionWorksAndIsGoneAfterIt(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	if _, err := w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET rw_secret_ref_id=NULL WHERE name='site'`); err != nil {
		t.Fatal(err)
	}
	s := aboutDemo(t, w)
	s.renders()
	logged := captureLogs(t)
	w.serve()
	req := s.ask(map[string]any{"server": "site", "reason": "look"})
	s.allow(req, &chat.Login{Kind: integrations.SignInToken, Token: upstreamToken})
	w.restart() // the next answer
	made(t, w, w.session("site"), "get_page", map[string]any{"id": "1"})
	s.nowhere(logged, upstreamToken)
	entries := func() (n int) {
		w.bao.mu.Lock()
		defer w.bao.mu.Unlock()
		for k := range w.bao.data {
			if strings.Contains(k, "/session-") {
				n++
			}
		}
		return n
	}
	if entries() != 1 {
		t.Fatalf("%d session entries in the vault, want 1", entries())
	}
	s.over()
	*s.chats.Vault.(testVault).fail = true
	if err := s.chats.End(ctx, s.id, s.owner); err != nil {
		t.Fatal(err)
	}
	s.chats.Wait()
	if entries() != 1 || w.q(`(SELECT ending::text FROM ao.chats WHERE id=$1)`, s.id) != `{"session access"}` {
		t.Fatalf("a failed destroy stays to be tried again: %d entries, ending %s", entries(), w.q(`(SELECT ending::text FROM ao.chats WHERE id=$1)`, s.id))
	}
	if err := s.chats.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	s.chats.Wait()
	if n := w.q(`(SELECT count(*) FROM ao.secret_refs WHERE session_chat=$1 AND removed_at IS NULL)`, s.id); n != "0" || entries() != 0 {
		t.Fatalf("after the end: %s login rows and %d vault entries are left", n, entries())
	}
}

func TestEachSSHUserAndHostIsItsOwnRequest(t *testing.T) {
	w, sshd := sshWorld(t, "rw")
	s := aboutDemo(t, w)
	w.serve()
	w.allowLoopback()
	cs := w.session("hosts")
	run := func(user string) (bool, string) {
		res, err := callTool(t, cs, "run", map[string]any{"host": sshd.addr, "user": user, "command": "echo"})
		if err != nil {
			return false, err.Error()
		}
		return !res.IsError, textOf(res)
	}
	if ok, said := run("deploy"); ok || len(sshd.ran) != 0 {
		t.Fatalf("before Allow: %s", said)
	}
	s.allow(s.ask(map[string]any{"server": "hosts", "reason": "look", "ssh_user": "deploy", "ssh_host": sshd.addr}), nil)
	w.restart()
	w.allowLoopback()
	cs = w.session("hosts")
	if ok, said := run("deploy"); !ok {
		t.Fatalf("after Allow: %s", said)
	}
	if ok, said := run("root"); ok || !strings.Contains(said, "no access") || len(sshd.ran) != 1 {
		t.Fatalf("another user: %s", said)
	}
}
