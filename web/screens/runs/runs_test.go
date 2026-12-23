package runs_test

import (
	"agent_orchestrator/web/webtest"
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/runs"
)

const canary = "ZZ-CANARY-key-0123456789abcdef"

// cleaner stands in for the broker: it knows the one value, removes it, and can be told to fail.
type cleaner struct {
	fail bool
	keys []string
}

func (c *cleaner) Redact(_ context.Context, runKey string, text []byte) ([]byte, error) {
	c.keys = append(c.keys, runKey)
	if c.fail {
		return nil, errors.New("the broker does not answer")
	}
	return []byte(strings.ReplaceAll(string(text), canary, "[redacted]")), nil
}

type site struct {
	srv    *httptest.Server
	run    int64
	runDir string
	cl     *cleaner
	c      *http.Client
	pool   *pgxpool.Pool
}

func newSite(t *testing.T) *site {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	hash, _ := core.HashPassword("a long enough password")
	var id int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&id)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'boss','boss','owner',$2)`, id, hash); err != nil {
		t.Fatal(err)
	}
	s := &site{runDir: t.TempDir(), cl: &cleaner{}, pool: pool}
	if s.run, _, err = dbtest.InsertRun(ctx, pool, "run-redact-1", "rw", "", 900); err != nil {
		t.Fatal(err)
	}
	// a log written before the fix, and a transcript exported before the fix: both hold the key
	pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'tool','result ok PROVIDER_API_KEY=`+canary+`'), ($1,2,'a','done')`, s.run)
	ob := filepath.Join(s.runDir, "run-redact-1", "outbox", "export")
	os.MkdirAll(ob, 0o755)
	os.WriteFile(filepath.Join(ob, "transcript.md"), []byte("## user\nenv\n## assistant\nPROVIDER_API_KEY="+canary+"\n"), 0o644)
	srv := core.New(pool, 1)
	runs.Register(runs.Deps{Core: srv, DB: pool, RunDir: s.runDir, Redact: s.cl})
	s.srv = httptest.NewServer(srv.Handler())
	t.Cleanup(s.srv.Close)
	jar, _ := cookiejar.New(nil)
	s.c = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(s.c, s.srv.URL+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	return s
}

func (s *site) get(t *testing.T, path string) (int, string) {
	resp, err := s.c.Get(s.srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func idPath(s *site, tail string) string { return "/runs/" + strconv.FormatInt(s.run, 10) + tail }

// Finding 2 of the slice-3 review: a transcript written before the fix holds the run's key; it is served with the key taken out, by the broker's answer for THIS run.
func TestATranscriptWrittenBeforeTheFixIsServedRedacted(t *testing.T) {
	s := newSite(t)
	code, body := s.get(t, idPath(s, "/transcript"))
	if code != 200 || strings.Contains(body, "CANARY") || !strings.Contains(body, "PROVIDER_API_KEY=[redacted]") {
		t.Fatalf("transcript: %d %q", code, body)
	}
	if len(s.cl.keys) != 1 || s.cl.keys[0] != "run-redact-1" {
		t.Errorf("the run key was not what the broker was asked about: %v", s.cl.keys)
	}
}

// A run whose session was deleted keeps its page and says so; the transcript that may still lie on disk is not served.
func TestARunWhoseSessionWasDeletedSaysItsLogIsGone(t *testing.T) {
	s := newSite(t)
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.runs SET log_deleted_at='2026-12-23T10:00:00Z' WHERE id=$1`, s.run); err != nil {
		t.Fatal(err)
	}
	code, body := s.get(t, idPath(s, ""))
	if code != 200 || !strings.Contains(body, "deleted with its session on 2026-12-23") || strings.Contains(body, `id="run-log"`) || strings.Contains(body, `id="run-transcript"`) || strings.Contains(body, `id="tool-calls"`) {
		t.Errorf("run page: %d\n%s", code, body)
	}
	if code, body := s.get(t, idPath(s, "/transcript")); code != 410 || strings.Contains(body, "CANARY") || !strings.Contains(body, "deleted with its session") {
		t.Errorf("transcript: %d %q", code, body)
	}
}

// A broker that cannot say what to hide means nothing is served: the text is withheld, with words.
func TestTheTranscriptIsWithheldWhenSecretsCannotBeChecked(t *testing.T) {
	s := newSite(t)
	s.cl.fail = true
	code, body := s.get(t, idPath(s, "/transcript"))
	if code != 503 || strings.Contains(body, "CANARY") || !strings.Contains(body, "withheld") {
		t.Fatalf("transcript with a dead broker: %d %q", code, body)
	}
}

// The log on the run page and the live stream come from the same rows; neither shows the key.
func TestTheLogOfOldRowsIsRedactedOnThePageAndInTheStream(t *testing.T) {
	s := newSite(t)
	code, page := s.get(t, idPath(s, ""))
	if code != 200 || strings.Contains(page, "CANARY") || !strings.Contains(page, "[redacted]") {
		t.Fatalf("page: %d, key shown: %v", code, strings.Contains(page, "CANARY"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", s.srv.URL+idPath(s, "/log/stream"), nil)
	resp, err := s.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	var got strings.Builder
	for sc.Scan() {
		got.WriteString(sc.Text() + "\n")
		if strings.Contains(sc.Text(), "done") {
			break
		}
	}
	if strings.Contains(got.String(), "CANARY") || !strings.Contains(got.String(), "[redacted]") {
		t.Fatalf("stream: %q", got.String())
	}
}

func TestTheLogIsWithheldWhenSecretsCannotBeChecked(t *testing.T) {
	s := newSite(t)
	s.cl.fail = true
	code, page := s.get(t, idPath(s, ""))
	if code != 200 || strings.Contains(page, "CANARY") || !strings.Contains(page, "withheld") {
		t.Fatalf("page with a dead broker: %d, key shown: %v", code, strings.Contains(page, "CANARY"))
	}
}

// The Runs list is the shared table: a header row, the run as a row that opens it, every cell labelled for the phone layout.
func TestTheRunsListIsTheSharedTable(t *testing.T) {
	s := newSite(t)
	code, page := s.get(t, "/runs")
	id := strconv.FormatInt(s.run, 10)
	for _, want := range []string{`<table class="table table-hover align-middle dt" data-table="runs">`, `<th data-col="started" data-sort`, `<tr data-run="` + id + `" data-go="/runs/` + id + `">`, `href="/runs/` + id + `">R-` + id + `</a>`, `data-label="Agent">`} {
		if code != 200 || !strings.Contains(page, want) {
			t.Errorf("the Runs list lacks %s (%d)", want, code)
		}
	}
}

// c15 (real run 3): one way to say a time on the run page: UTC, labeled (it said the server's zone, unlabeled, while the provider page said UTC).
func TestTheRunPageSaysItsTimesInUTCLabeled(t *testing.T) {
	s := newSite(t)
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.runs SET created_at='2026-11-22 11:18:00+00', started_at='2026-11-22 11:18:00+00', ended_at='2026-11-22 11:19:00+00', status='ok' WHERE id=$1`, s.run); err != nil {
		t.Fatal(err)
	}
	code, body := s.get(t, idPath(s, ""))
	if code != 200 || !strings.Contains(body, "Nov 22, 11:18:00 UTC") {
		t.Fatalf("the run page does not give the start in UTC, labeled: %d\n%s", code, body)
	}
	if strings.Contains(body, "12:18") {
		t.Error("the run page still shows a local time")
	}
}

// c16 (real run 3): the count line does not say "0 model calls" next to 201,810 input tokens. The broker counts a model call only when it carries it; a run that reached the provider on its own
// token (the Claude subscription) has none counted, and the page then says what it knows: the turns and the tokens the harness reported.
func TestTheCountLineHasNoZeroModelCallsNextToTokens(t *testing.T) {
	s := newSite(t)
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.runs SET turns=4, model_calls=0, input_tokens=201810, output_tokens=967, cache_tokens=199950 WHERE id=$1`, s.run); err != nil {
		t.Fatal(err)
	}
	_, body := s.get(t, idPath(s, ""))
	if !strings.Contains(body, "4 turns") || !strings.Contains(body, "201810 in") && !strings.Contains(body, "201,810 in") {
		t.Fatalf("the count line is gone:\n%s", body)
	}
	if strings.Contains(body, "0 model calls") {
		t.Error("the count line says 0 model calls next to the tokens")
	}
	s.pool.Exec(context.Background(), `UPDATE ao.runs SET model_calls=7 WHERE id=$1`, s.run)
	if _, body := s.get(t, idPath(s, "")); !strings.Contains(body, "7 model calls") {
		t.Error("a count the broker made is dropped")
	}
}

// Bundle U item 3: a run whose report was never recorded shows no "0 turns, 0 in / 0 out": it says the counts are not reported, never a false zero.
func TestTheCountLineSaysNotReportedNotAFalseZero(t *testing.T) {
	s := newSite(t)
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.runs SET turns=0, model_calls=0, input_tokens=0, output_tokens=0, cache_tokens=0 WHERE id=$1`, s.run); err != nil {
		t.Fatal(err)
	}
	_, body := s.get(t, idPath(s, ""))
	if strings.Contains(body, "0 turns") || strings.Contains(body, "0 in /") || !strings.Contains(body, "not reported") {
		t.Fatalf("the count line of a run with no report:\n%s", body)
	}
}

// real run 4: the client of every run asks each server `server/discover` at its start and the broker does not serve it (7 rows "refused, method is not served" on every run). Those are
// protocol negotiation, not tool calls: the Tool calls list shows the refusal of a real call and leaves them out.
func TestTheToolCallsListLeavesOutTheClientsDiscoverProbes(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	for _, srv := range []string{"agent_memory", "factory"} {
		s.pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) VALUES ($1,$2,'server/discover','-',false,'refused','method is not served')`, s.run, srv)
	}
	s.pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) VALUES ($1,'site','delete_post','write',false,'refused','tool is not in this run''s set')`, s.run)
	// another unserved method is the same refusal text but no probe: it is something the run did, so it stays listed and counted
	s.pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal) VALUES ($1,'site','resources/read','-',false,'refused','method is not served')`, s.run)
	_, body := s.get(t, idPath(s, ""))
	if strings.Contains(body, "server/discover") {
		t.Errorf("the Tool calls list shows the client's discover probes as refused calls:\n%s", body)
	}
	if !strings.Contains(body, "delete_post") || !strings.Contains(body, "resources/read") || !strings.Contains(body, `Tool calls <span class="badge text-bg-secondary">2</span>`) {
		t.Errorf("the refusal of a real call is gone or the count is wrong:\n%s", body)
	}
}

// Cancel stops a live run, so it is a destructive action: it sits in the page's ⋯ menu and asks in a confirm dialog before it posts (the ids the browser tests press: the menu, the item, the dialog's button).
func TestCancelTheRunIsInAMenuAndAsksFirst(t *testing.T) {
	s := newSite(t)
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.runs SET status='running', ended_at=NULL WHERE id=$1`, s.run); err != nil {
		t.Fatal(err)
	}
	code, page := s.get(t, idPath(s, ""))
	if code != 200 {
		t.Fatalf("page: %d", code)
	}
	menu := regexp.MustCompile(`(?s)id="run-menu".*?data-bs-target="#run-cancel-modal"`)
	if !menu.MatchString(page) {
		t.Errorf("the run page has no menu item that opens the Cancel dialog:\n%s", page)
	}
	modal := page[strings.Index(page, `id="run-cancel-modal"`):]
	if strings.Count(page, `id="run-cancel"`) != 1 || !strings.Contains(modal, `action="/cards/`) || strings.Index(modal, `id="run-cancel"`) < strings.Index(modal, `modal-body`) {
		t.Errorf("the Cancel button is not the dialog's own, after its question:\n%s", modal)
	}
	if strings.Contains(page[:strings.Index(page, `id="run-cancel-modal"`)], `id="run-cancel"`) {
		t.Errorf("Cancel is a button on the page itself, not behind the dialog")
	}
}

// Log.Tail is the reader any screen uses for a run's lines: the last n after a seq, oldest first, only the kinds asked for, with the run's secrets taken out (and withheld when the broker fails).
func TestTailGivesTheLastLinesOfTheKindsAskedForCleaned(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	s.pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,3,'step_start','turn'), ($1,4,'a','one'), ($1,5,'tool','bash ls'), ($1,6,'a','two'), ($1,7,'tool','bash pwd')`, s.run)
	l := runs.Log{DB: s.pool, Redact: s.cl}
	got, err := l.Tail(ctx, s.run, 0, 3, "a", "tool")
	if err != nil || len(got) != 3 || got[0].Seq != 5 || got[1].Text != "two" || got[2].Text != "bash pwd" {
		t.Fatalf("last three a/tool lines: %+v %v", got, err)
	}
	if all, _ := l.Tail(ctx, s.run, 5, 50); len(all) != 2 || all[0].Seq != 6 {
		t.Errorf("after seq 5 with every kind: %+v", all)
	}
	if first, _ := l.Tail(ctx, s.run, 0, 1, "tool"); len(first) != 1 || strings.Contains(first[0].Text, "CANARY") {
		t.Errorf("secret in %+v", first)
	}
	if lines, _ := l.Tail(ctx, s.run, 0, 50, "tool"); !strings.Contains(lines[0].Text, "[redacted]") || strings.Contains(lines[0].Text, "CANARY") {
		t.Errorf("not cleaned: %+v", lines)
	}
	s.cl.fail = true
	if w, _ := l.Tail(ctx, s.run, 0, 2, "a"); len(w) != 2 || !strings.Contains(w[0].Text, "withheld") {
		t.Errorf("not withheld: %+v", w)
	}
}
