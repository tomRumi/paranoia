// Package runs is the Runs area of the app (backlog M3.2): the list of runs and the run page, which says exactly what ran (the provenance pair, every version, the hashes of what the
// agent was given), shows the log live by SSE, the tool calls and the transcript, and offers Cancel and Re-run. It only reads; Cancel and Re-run are the card's own commands (the engine
// decides), posted to the card's routes.
package runs

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/runlimit"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Deps are what the screens need.
type Deps struct {
	Core   *core.Server
	DB     *pgxpool.Pool
	RunDir string // <RunDir>/<container name>/outbox holds a run's transcript
	// Redact takes the secret values a run was given out of text before it is shown (the broker knows them; the app does not). nil: the instance has no broker and no run holds a secret.
	Redact Redactor
	// SkillsExport is the directory with one export per skills commit (<dir>/<commit>/<skill>/...), for the sizes of the skills a run mounted; "": this instance's own (skills.FromEnv).
	SkillsExport string
}

// Redactor is the broker's side of showing a run: the text back without the run's own secrets, or an error, in which case nothing of the text is shown.
type Redactor interface {
	Redact(ctx context.Context, runKey string, text []byte) ([]byte, error)
}

// R holds the screens.
type R struct {
	Deps
	tpl *template.Template
}

// Register adds the routes of the Runs area to the shell's mux.
func Register(d Deps) *R {
	if st := skills.FromEnv(); d.SkillsExport == "" && st != nil {
		d.SkillsExport = st.Export
	}
	r := &R{Deps: d, tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))}
	m, a := d.Core.Mux, d.Core.Auth
	d.Core.Live("runs", "/runs")
	m.HandleFunc("GET /runs", a(true, r.list))
	m.HandleFunc("GET /runs/report", a(true, r.report))
	m.HandleFunc("GET /runs/{id}", a(true, r.page))
	m.HandleFunc("GET /runs/{id}/log/stream", a(false, r.stream))
	m.HandleFunc("GET /runs/{id}/waiting", a(false, r.waiting))
	m.HandleFunc("GET /runs/{id}/transcript", a(false, r.transcript))
	return r
}

func (r *R) render(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := r.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}

func (r *R) clock(t time.Time) string { return core.Stamp(t, true) }

func icon(status string) string {
	switch status {
	case "ok":
		return "ok"
	case "running", "starting":
		return "running"
	case "cancelled":
		return "cancelled"
	case "stopped", "parked":
		return "parked"
	}
	return "failed"
}

type listRow struct {
	ID                                       int64
	Agent, Card, Node, Status, Model, Reason string
	Icon, Started, Harness                   string
	At                                       time.Time
}

// unbroken keeps "Dec 23," and "04:12:01 UTC" whole, so the Started column takes two lines at most.
func unbroken(clock string) string {
	s := strings.Replace(clock, " ", "\u00a0", 1)
	if i := strings.LastIndex(s, " UTC"); i >= 0 {
		s = s[:i] + "\u00a0" + s[i+1:]
	}
	return s
}

// modelCell keeps a model on one line: a long name ends in an ellipsis and is whole in the title.
func modelCell(m string) core.Cell {
	return core.Cell{HTML: template.HTML(`<span class="model" title="` + template.HTMLEscapeString(m) + `">` + template.HTMLEscapeString(m) + `</span>`), Sort: m}
}

// runsTable is the list in the shared table; the whole row opens the run.
func (r *R) runsTable(out []listRow) core.Table {
	t := core.Table{Key: "runs", RowKey: "run", Empty: "No runs yet.", Columns: []core.Column{{Key: "run", Label: "Run", Sortable: true, Class: "nw"}, {Key: "status", Label: "Status", Sortable: true, Class: "nw"},
		{Key: "agent", Label: "Agent", Sortable: true, Class: "nw"}, {Key: "card", Label: "Card", Sortable: true, Class: "nw"}, {Key: "step", Label: "Step", Sortable: true, Class: "nw"}, {Key: "harness", Label: "Harness", Sortable: true, Class: "nw"},
		{Key: "model", Label: "Model", Sortable: true, Class: "nw"}, {Key: "started", Label: "Started", Sortable: true}, {Key: "reason", Label: "Reason", Class: "brk"}}}
	for _, l := range out {
		id := strconv.FormatInt(l.ID, 10)
		started := core.Text(unbroken(l.Started))
		started.Sort = strconv.FormatInt(l.At.Unix(), 10)
		t.Rows = append(t.Rows, core.Row{ID: id, Go: "/runs/" + id, Cells: []core.Cell{{HTML: r.render("run_link", l), Sort: id}, {HTML: r.render("run_status", l), Sort: l.Status},
			core.Text(l.Agent), core.Text(l.Card), core.Text(l.Node), core.Text(l.Harness), modelCell(l.Model), started, core.Text(l.Reason)}})
	}
	return t
}

func (r *R) list(w http.ResponseWriter, q *http.Request, u *core.User) {
	filter := q.URL.Query().Get("f")
	where := "true"
	switch filter {
	case "live":
		where = "r.status IN ('starting','running')"
	case "failed":
		where = "r.status IN ('failed','timeout','lost','stopped','cancelled')"
	default:
		filter = "all"
	}
	rows, err := r.DB.Query(q.Context(), `SELECT r.id, a.name, coalesce(p.prefix||'-'||c.no,''), coalesce(r.node_id,''), r.status, r.model, coalesce(r.reason,''), r.created_at, h.name||' '||h.version
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.harness_versions h ON h.id=r.harness_version_id LEFT JOIN ao.cards c ON c.id=r.card_id LEFT JOIN ao.projects p ON p.id=c.project_id
		WHERE `+where+` ORDER BY r.id DESC LIMIT 100`)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	defer rows.Close()
	var out []listRow
	for rows.Next() {
		var l listRow
		if rows.Scan(&l.ID, &l.Agent, &l.Card, &l.Node, &l.Status, &l.Model, &l.Reason, &l.At, &l.Harness) == nil {
			l.Icon, l.Started = icon(l.Status), r.clock(l.At)
			out = append(out, l)
		}
	}
	body := r.render("runs_list", map[string]any{"Table": r.runsTable(out), "Filter": filter})
	r.Core.Render(w, q, u, 200, core.Page{Title: "Runs", Crumbs: []core.Crumb{{Label: "Runs"}}, Count: len(out), Body: body})
}

type runPage struct {
	ID                                                            int64
	Status, Icon, Agent, Card, Node, Stage, Mode                  string
	Provider, Wire, Model, Subagent, Effort, Harness, HarnessTree string
	Answered                                                      string // the model the harness's report names as the one that answered; "" when it named none
	Image, Digest, Env, Workflow                                  string
	AgentVer, CommonVer, ProjectVer, GoalsVer                     string
	Hashes                                                        []kv
	Reason, FailTag, StopReason                                   string
	Slug                                                          string // the run's project
	Why                                                           why    // how it ended in words, with the page that fixes it (why.go)
	Limit                                                         *runlimit.Hit
	TagWord                                                       string // its failure tag in words
	ExitCode                                                      string
	Created, Started, Ended                                       string
	Turns, ModelCalls                                             int
	In, Out, Cache                                                int64
	Result                                                        string
	Tools                                                         []toolRow
	Lines                                                         []Line
	LastSeq                                                       int64
	Live, CanCancel, CanRerun, HasTranscript                      bool
	Attempt                                                       int
	LogDeleted                                                    string // when what it said was deleted with its session; "" while it is kept
	Grant                                                         []string
	Sources                                                       []sourceRow   // what the agent had in its context, in load order (context.go)
	Sections                                                      template.HTML // other screens' sections (core.SlotRun)
	Waiting                                                       waitView      // waiting.go
}

type kv struct{ K, V string }
type toolRow struct{ Server, Tool, Class, Status, Detail, Millis string }

func (r *R) page(w http.ResponseWriter, q *http.Request, u *core.User) {
	id, err := strconv.ParseInt(q.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, q)
		return
	}
	ctx := q.Context()
	x, container, err := r.loadRun(ctx, id)
	if err == pgx.ErrNoRows {
		http.NotFound(w, q)
		return
	} else if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	// Cancel and Re-run are the card's commands; the engine refuses what does not apply
	if u.MoveRole() != "" && x.Card != "" {
		x.CanCancel = x.Live
		var latest int64
		r.DB.QueryRow(ctx, `SELECT max(id) FROM ao.runs WHERE card_id=(SELECT card_id FROM ao.runs WHERE id=$1)`, id).Scan(&latest)
		x.CanRerun = !x.Live && latest == id && x.Status != "ok"
	}
	var fixHref, fixLabel string // the fix the card's block recorded, while the card is blocked on this run (the same source as the card and its tile)
	r.DB.QueryRow(ctx, `SELECT coalesce(c.blocked_fix->>'href',''), coalesce(c.blocked_fix->>'label','') FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id
		WHERE r.id=$1 AND c.state='blocked' AND r.id=(SELECT max(id) FROM ao.runs WHERE card_id=c.id)`, id).Scan(&fixHref, &fixLabel)
	x.Why = explain(whyIn{Limit: x.Limit, Status: x.Status, Tag: x.FailTag, Reason: x.Reason, Project: x.Slug, Agent: x.Agent, Card: x.Card, Provider: x.Provider, FixHref: fixHref, FixLabel: fixLabel, ImageChanged: store.ImageChangedSinceRun(ctx, r.DB, id)})
	if x.LogDeleted == "" { // the run's folder waits for the clean-up: nothing of it is read back
		r.loadTools(q, x)
		x.Sources, _ = r.contextSources(ctx, id)
		r.loadLines(q, x, 0)
		x.HasTranscript = hasTranscript(filepath.Join(r.RunDir, container, "outbox"))
	}
	x.Waiting = r.waitOf(ctx, id, x.Live)
	x.Sections = r.Core.Sections(ctx, core.SlotRun, u, strconv.FormatInt(id, 10))
	body := r.render("run_page", x)
	r.Core.Render(w, q, u, 200, core.Page{Title: fmt.Sprintf("R-%d", id), Crumbs: []core.Crumb{{Label: "Runs", Href: "/runs"}, {Label: fmt.Sprintf("R-%d", id)}}, Body: body})
}

func hasTranscript(outbox string) bool {
	tree, err := agentfs.Open(outbox)
	if err != nil {
		return false
	}
	defer tree.Close()
	_, err = tree.ReadFile("export/transcript.md", 1)
	return err == nil || strings.Contains(err.Error(), "too big")
}

func short(s *string) string {
	if s == nil {
		return ""
	}
	if len(*s) > 12 {
		return (*s)[:12]
	}
	return *s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (r *R) loadTools(q *http.Request, x *runPage) {
	rows, err := r.DB.Query(q.Context(), `SELECT server, tool, class, status, coalesce(refusal,''), coalesce(millis::text,'') FROM ao.tool_calls WHERE run_id=$1 AND `+contract.NotProbeSQL+` ORDER BY id LIMIT 200`, x.ID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var t toolRow
		if rows.Scan(&t.Server, &t.Tool, &t.Class, &t.Status, &t.Detail, &t.Millis) == nil {
			x.Tools = append(x.Tools, t)
		}
	}
}

// loadLines reads the log after seq `since`, the last 300 lines at most (a long log opens at its end; the stream carries on from there).
func (r *R) loadLines(q *http.Request, x *runPage, since int64) {
	lines, err := r.logs().Tail(q.Context(), x.ID, since, 300)
	if err != nil {
		return
	}
	x.Lines = lines
	if n := len(lines); n > 0 {
		x.LastSeq = lines[n-1].Seq
	}
}

// stream is the live log: one event per new line, the line's seq as the event id, so a reconnect with Last-Event-ID resumes after it and never repeats one.
func (r *R) stream(w http.ResponseWriter, q *http.Request, u *core.User) {
	id, err := strconv.ParseInt(q.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, q)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming", 500)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, "retry: 2000\n\n")
	fl.Flush()
	var last int64
	if v := q.Header.Get("Last-Event-ID"); v != "" {
		last, _ = strconv.ParseInt(v, 10, 64)
	}
	if s := q.URL.Query().Get("since"); s != "" {
		if n, _ := strconv.ParseInt(s, 10, 64); n > last {
			last = n
		}
	}
	ctx := q.Context()
	tick, ping := time.NewTicker(time.Second), time.NewTicker(15*time.Second)
	defer tick.Stop()
	defer ping.Stop()
	for {
		rows, err := r.DB.Query(ctx, `SELECT seq, kind, text, at FROM ao.log_lines WHERE run_id=$1 AND seq>$2 ORDER BY seq LIMIT 200`, id, last)
		if err != nil {
			return
		}
		var batch []Line
		for rows.Next() {
			var l Line
			var at time.Time
			if rows.Scan(&l.Seq, &l.Kind, &l.Text, &at) == nil {
				l.At = at.UTC().Format("15:04:05 UTC")
				batch = append(batch, l)
			}
		}
		rows.Close()
		r.logs().CleanLines(ctx, id, batch)
		for _, l := range batch {
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", l.Seq, strings.NewReplacer("\r", "", "\n", " ").Replace(string(r.render("log_line", l))))
			last = l.Seq
		}
		fl.Flush()
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case <-tick.C:
		}
	}
}

// transcript serves the transcript the harness exported at the end of the run, as plain text. The outbox is the agent's: it is read through agentfs, and never rendered as HTML.
func (r *R) transcript(w http.ResponseWriter, q *http.Request, u *core.User) {
	id, err := strconv.ParseInt(q.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, q)
		return
	}
	var name string
	var deleted *time.Time
	if r.DB.QueryRow(q.Context(), `SELECT container_name, log_deleted_at FROM ao.runs WHERE id=$1`, id).Scan(&name, &deleted) != nil {
		http.NotFound(w, q)
		return
	}
	if deleted != nil {
		http.Error(w, "The log of this run was deleted with its session on "+deleted.UTC().Format("2006-01-02")+".", http.StatusGone)
		return
	}
	tree, err := agentfs.Open(filepath.Join(r.RunDir, name, "outbox"))
	if err != nil {
		http.NotFound(w, q)
		return
	}
	defer tree.Close()
	b, err := tree.ReadFile("export/transcript.md", 8<<20)
	if err != nil {
		http.Error(w, "this run has no transcript (yet)", http.StatusNotFound)
		return
	}
	b, err = r.logs().Clean(q.Context(), id, b)
	if err != nil {
		http.Error(w, withheld, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// loadRun reads one run with everything its page says about it: who and what ran (the provenance pair and every version), how it ended, what it was given (the hashes), what the broker granted.
// It also returns the container's name, which is where the run's directory is.
func (r *R) loadRun(ctx context.Context, id int64) (*runPage, string, error) {
	var x runPage
	var ag, prov, wire, model, effort, harness, tree, image, digest, env, wf string
	var agv, cv, pv, gv *int
	var cvs, pvs, avs, gvs *string
	var created time.Time
	var started, ended, deleted *time.Time
	var exit *int
	var result, hashes, grant, limit []byte
	var reason, tag, stop *string
	var container, mode, stage, node string
	err := r.DB.QueryRow(ctx, `SELECT r.id, r.status, a.name, coalesce(p.prefix||'-'||c.no,''), coalesce(r.node_id,''), coalesce(r.stage_key,''), r.mode, pr.name, pr.wire, r.model, coalesce(r.resolved_models->>'subagent',''), coalesce(r.resolved_models->>'answered',''), r.effort, h.name||' '||h.version, h.tree_sha256,
			ev.image_ref, r.image_digest, e.name||' v'||ev.version, coalesce(w.slug||' v'||wv.version,''), av.version, av.instructions_sha, cvv.version, cvv.sha, pvv.version, pvv.sha, gvv.version, gvv.sha,
			r.reason, r.fail_tag, r.stop_reason, r.exit_code, r.created_at, r.started_at, r.ended_at, r.turns, r.model_calls, r.input_tokens, r.output_tokens, r.cache_tokens,
			r.result, r.role_hashes, r.grant_json, r.container_name, r.attempt, coalesce(p.slug,''), r.log_deleted_at, r.limit_hit
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.agent_versions av ON av.id=r.agent_version_id JOIN ao.providers pr ON pr.id=r.provider_id
		JOIN ao.harness_versions h ON h.id=r.harness_version_id JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.envs e ON e.id=ev.env_id
		LEFT JOIN ao.workflow_versions wv ON wv.id=r.workflow_version_id LEFT JOIN ao.workflows w ON w.id=wv.workflow_id
		LEFT JOIN ao.goals_versions gvv ON gvv.id=r.goals_version_id LEFT JOIN ao.instruction_versions cvv ON cvv.id=r.common_version_id LEFT JOIN ao.instruction_versions pvv ON pvv.id=r.project_instr_ver_id
		LEFT JOIN ao.cards c ON c.id=r.card_id LEFT JOIN ao.projects p ON p.id=r.project_id WHERE r.id=$1`, id).
		Scan(&x.ID, &x.Status, &ag, &x.Card, &node, &stage, &mode, &prov, &wire, &model, &x.Subagent, &x.Answered, &effort, &harness, &tree, &image, &digest, &env, &wf, &agv, &avs, &cv, &cvs, &pv, &pvs, &gv, &gvs,
			&reason, &tag, &stop, &exit, &created, &started, &ended, &x.Turns, &x.ModelCalls, &x.In, &x.Out, &x.Cache, &result, &hashes, &grant, &container, &x.Attempt, &x.Slug, &deleted, &limit)
	if err != nil {
		return nil, "", err
	}
	x.Agent, x.Node, x.Stage, x.Mode, x.Provider, x.Wire, x.Model, x.Effort, x.Harness, x.HarnessTree = ag, node, stage, mode, prov, wire, model, effort, harness, tree
	x.Image, x.Digest, x.Env, x.Workflow = image, digest, env, wf
	x.Icon = icon(x.Status)
	x.Live = x.Status == "starting" || x.Status == "running"
	x.AgentVer = fmt.Sprintf("v%d  %s", *agv, short(avs))
	if cvs != nil && cv != nil {
		x.CommonVer = fmt.Sprintf("v%d  %s", *cv, short(cvs))
	}
	if pvs != nil && pv != nil {
		x.ProjectVer = fmt.Sprintf("v%d  %s", *pv, short(pvs))
	}
	if gvs != nil && gv != nil {
		x.GoalsVer = fmt.Sprintf("v%d  %s", *gv, short(gvs))
	}
	x.Reason, x.FailTag, x.StopReason = deref(reason), deref(tag), deref(stop)
	x.Image = store.ShownImage(image, digest)
	x.TagWord = tagWords(x.FailTag)
	if exit != nil {
		x.ExitCode = strconv.Itoa(*exit)
	}
	x.Created = r.clock(created)
	if deleted != nil {
		x.LogDeleted = deleted.UTC().Format("2006-01-02")
	}
	if started != nil {
		x.Started = r.clock(*started)
	}
	if ended != nil {
		x.Ended = r.clock(*ended)
	}
	if len(result) > 0 {
		var pretty bytes.Buffer
		if json.Indent(&pretty, result, "", "  ") == nil {
			x.Result = pretty.String()
		}
	}
	var h map[string]string
	json.Unmarshal(hashes, &h)
	for _, k := range []string{"goals", "common", "agent", "project", "role_md"} {
		if h[k] != "" {
			x.Hashes = append(x.Hashes, kv{map[string]string{"goals": "Project goals", "common": "Common rules", "agent": "Agent instructions", "project": "Project instructions", "role_md": "role.md as given"}[k], h[k][:12]})
		}
	}
	x.Grant = grantWords(grant)
	x.Limit = runlimit.Parse(limit)
	return &x, container, nil
}

// grantWords names what the run's grant held.
func grantWords(grant []byte) (out []string) {
	var g struct {
		Servers      []struct{ Name string } `json:"servers"`
		FactoryTools []string                `json:"factory_tools"`
	}
	json.Unmarshal(grant, &g)
	for _, s := range g.Servers {
		out = append(out, "server "+s.Name)
	}
	if len(g.FactoryTools) > 0 {
		out = append(out, "factory tools: "+strings.Join(g.FactoryTools, ", "))
	}
	return out
}
