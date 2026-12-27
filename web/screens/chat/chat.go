// Package chat is direct chat with any agent (/chat, /chat/{agent}, /chat/{agent}/{chat}; mockup routes chat), and the deputy-owner's check on the card: the "Deputy-owner check"
// block of the card's side panel, its badge on the board, Check now and Check all, and the setting allow_unattended_oauth. Owned by branch v1-b-deputy.
package chat

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/looks"
	dagents "agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/richtext"
	schsvc "agent_orchestrator/pkg/service/schedules"
	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/runs"
)

//go:embed chat.css
var css []byte

// Deps are the chat threads and the checks, built by cmd/ao (chat.go) with the chat launcher.
type Deps struct {
	Chats  *chat.Chats
	Checks *deputy.Checks
	// Settings is the Deputy-owner switch's save (pkg/service/settings). nil: the service on this database.
	Settings *stsvc.Service
	// Schedules is the deputy-owner's scheduled tasks (pkg/service/schedules), the service its own gateway class calls. nil: the service on this database.
	Schedules *schsvc.Service
	// Proposals holds the writes of an attended run for the owner's Do it or Drop (pkg/deputy). nil: no proposals are drawn or decided.
	Proposals *deputy.Proposals
	// Changes says in words what a held workflow save would change (pkg/deputy/tools); nil or no lines: the proposal is shown as its call.
	Changes func(ctx context.Context, p deputy.Proposal) []string
	// Research is the researcher's workspace of a deputy-owner chat, which the thread's End research button deletes (pkg/chat). nil: no button.
	Research *chat.Research
}

// C holds the screens.
type C struct {
	core.Env
	Deps
	tpl *template.Template
}

// Register adds the chat screens, the card section, the board badge and the setting page to the shell.
func Register(e core.Env, d Deps) *C {
	if d.Settings == nil {
		d.Settings = &stsvc.Service{UoW: store.SettingsUnit{DB: e.DB}}
	}
	if d.Schedules == nil {
		d.Schedules = &schsvc.Service{UoW: store.SchedulesUnit{DB: e.DB}}
	}
	c := &C{Env: e, Deps: d, tpl: Templates()}
	m, a := e.Core.Mux, e.Core.Auth
	m.HandleFunc("GET /chat", a(true, c.index))
	m.HandleFunc("GET /chat/{agent}", a(true, c.page))
	m.HandleFunc("GET /chat/{agent}/{chat}", a(true, c.page))
	m.HandleFunc("GET /chat/{agent}/{chat}/thread", a(false, c.thread))
	c.registerSessions(m, a)
	m.HandleFunc("POST /chat/{agent}/{chat}", a(false, c.send))
	m.HandleFunc("POST /chat/{agent}/{chat}/end-research", a(false, c.endResearch))
	m.HandleFunc("POST /chat/{agent}/{chat}/proposals/{id}/do", a(false, c.proposalDo))
	m.HandleFunc("POST /chat/{agent}/{chat}/proposals/{id}/drop", a(false, c.proposalDrop))
	m.HandleFunc("POST /chat/{agent}/{chat}/access/{id}/allow", a(false, c.accessAllow))
	m.HandleFunc("POST /chat/{agent}/{chat}/access/{id}/refuse", a(false, c.accessRefuse))
	m.HandleFunc("POST /chat/{agent}/{chat}/access/{id}/take-back", a(false, c.accessTakeBack))
	m.HandleFunc("POST /chat/{agent}/{chat}/access-confirm", a(false, c.accessConfirm))
	m.HandleFunc("GET /chat-pane", a(false, c.pane))
	m.HandleFunc("POST /deputy/check/{key}", a(false, c.checkNow))
	m.HandleFunc("POST /deputy/check-all", a(false, c.checkAll))
	m.HandleFunc("GET /settings/deputy", a(true, c.settings))
	m.HandleFunc("POST /settings/deputy", a(false, c.settingsSave))
	m.HandleFunc("POST /settings/deputy/delegation", a(false, c.delegationSave))
	m.HandleFunc("POST /settings/deputy/alert-hours", a(false, c.alertHoursSave))
	m.HandleFunc("POST /settings/deputy/after-research", a(false, c.afterResearchSave))
	m.HandleFunc("POST /settings/deputy/screen", a(false, c.screenSave))
	m.HandleFunc("POST /settings/deputy/schedules", a(false, c.scheduleCreate))
	m.HandleFunc("POST /settings/deputy/schedules/{id}", a(false, c.scheduleUpdate))
	m.HandleFunc("POST /settings/deputy/schedules/{id}/switch", a(false, c.scheduleSwitch))
	m.HandleFunc("POST /settings/deputy/schedules/{id}/remove", a(false, c.scheduleRemove))
	e.Core.Live("chat", "/chat")
	e.Core.AddPane(core.PaneDef{Label: "Deputy-owner", Path: "/chat/" + deputy.Agent, Allowed: (*core.User).CanDecide, Draw: c.drawPane})
	e.Core.Stylesheet("chat", css)
	e.Core.AddSection(core.SectionDef{Slot: core.SlotCardSide, Order: 30, Name: "Deputy-owner check", Draw: c.drawCheck, Fingerprint: c.checkPrint})
	e.Core.AddBadges("deputy-check", c.badges)
	return c
}

// Templates are the screen's templates (tests render them without a database).
func Templates() *template.Template {
	t := template.New("").Funcs(core.Funcs()).Funcs(template.FuncMap{"sformRow": sformRow, "sformNew": sformNew, "row": row})
	for _, text := range []string{tplText, threadTplText, schedTplText, screenTplText, afterTplText, proposalTplText, researchTplText, sessionTplText, accessTplText, runs.LineTpl} { // the last: the run page's own line template
		t = template.Must(t.Parse(text))
	}
	return t
}

func (c *C) render(name string, v any) template.HTML {
	var b strings.Builder
	if err := c.tpl.ExecuteTemplate(&b, name, v); err != nil {
		return template.HTML(`<div class="sm"><span class="badge spill warn">could not draw this; logged</span></div>`)
	}
	return template.HTML(b.String())
}

// writeMsgs answers with the messages alone. What went wrong is said above the field, where the person is looking, in the place why names: "why_oob" for a button that was pressed,
// "polled_oob" for the poll. The place is always sent, empty when all went well, so a reason goes with its cause and the poll never takes away why something pressed was refused.
func (c *C) writeMsgs(w http.ResponseWriter, vm ThreadVM, why string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("msgs", vm)))
	w.Write([]byte(c.render(why, vm)))
}

func ownerOnly(w http.ResponseWriter, u *core.User) bool {
	if !u.CanDecide() {
		http.Error(w, "Only the owner chats with agents and runs the deputy-owner's checks.", http.StatusForbidden)
		return false
	}
	return true
}

// known is true when the agent is one to chat with (the database's list: not archived, with a current version).
func (c *C) known(ctx context.Context, agent string) bool {
	as, err := c.Chats.Agents(ctx)
	return err == nil && slices.Contains(as, agent)
}

// target is the agent and the chat a request names: chat 0 is a new session, not stored yet. It writes the refusal itself and returns false when the request has no such agent, or the chat is
// not the user's with this agent.
func (c *C) target(w http.ResponseWriter, r *http.Request, u *core.User) (agent string, chatID int64, ok bool) {
	agent = r.PathValue("agent")
	if !c.known(r.Context(), agent) {
		http.NotFound(w, r)
		return "", 0, false
	}
	if !u.CanDecide() {
		ownerOnly(w, u)
		return "", 0, false
	}
	if raw := r.PathValue("chat"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || c.Chats.Owns(r.Context(), id, agent, u.ID, u.MoveRole()) != nil {
			http.NotFound(w, r)
			return "", 0, false
		}
		chatID = id
	}
	return agent, chatID, true
}

func newKey() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// PickVM is the /chat page.
type PickVM struct {
	Agents []PickAgent
}

// PickAgent is one agent of the picker.
type PickAgent struct{ Name, Recent string }

// liveMax bounds what a turn at work draws; liveKinds are the lines worth a thread: the agent's words, its tool calls and its errors (the run page has the rest).
const liveMax = 50

var liveKinds = []string{"a", "tool", "err"}

// WithLines gives each pending message that has a run the live lines of that run; tail reads them (the run page's reader). An answered or lost turn keeps none.
func WithLines(ms []MsgVM, tail func(run int64) []runs.Line) {
	for i := range ms {
		if ms[i].Pending && ms[i].RunID != 0 {
			ms[i].Lines = tail(ms[i].RunID)
		}
	}
}

func (c *C) index(w http.ResponseWriter, r *http.Request, u *core.User) {
	vm := PickVM{}
	agents, err := c.Chats.Agents(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, a := range agents {
		var recent string
		c.DB.QueryRow(r.Context(), `SELECT left(m.body,$3) FROM ao.messages m JOIN ao.chats ch ON ch.id=m.chat_id JOIN ao.agents a ON a.id=ch.agent_id WHERE a.name=$1 AND ch.created_by=$2 ORDER BY m.id DESC LIMIT 1`, a, u.ID, richtext.LineMax+1).Scan(&recent) // one more, so Line knows there is more
		if recent = richtext.Line(recent); recent == "" {
			recent = "Idle"
		}
		vm.Agents = append(vm.Agents, PickAgent{a, recent})
	}
	c.Core.Render(w, r, u, 200, core.Page{Title: "Chat", Crumbs: []core.Crumb{{Label: "Chat"}}, Body: c.render("pick", vm)})
}

// threadVM is the thread of one session of the agent, with the list of sessions. chatID 0 is a new session, or with newest the newest one still open, if there is one. x starts the ids: "" on
// the Chat page, "pane-" beside a page.
func (c *C) threadVM(ctx context.Context, u *core.User, agent string, chatID int64, newest bool, x string) (ThreadVM, error) {
	vm := ThreadVM{Agent: agent, Key: newKey(), CanCheckAll: u.CanDecide(), ChatID: chatID, X: x}
	var model, family string
	var offered []string
	c.DB.QueryRow(ctx, `SELECT av.model, coalesce(av.model_family,''), `+store.OfferedModelsSQL+`
		FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.name=$1`, agent).Scan(&model, &family, &offered)
	if model != "" {
		vm.Model = dagents.ModelLabel(model, family, offered)
	}
	if keys, err := c.Checks.Awaiting(ctx, false); err == nil {
		vm.Awaiting = len(keys)
	}
	if vm.ChatID == 0 && newest {
		id, err := c.Chats.Newest(ctx, agent, u.ID)
		if err != nil {
			return vm, err
		}
		vm.ChatID = id
	}
	if err := c.sidebar(ctx, u, &vm); err != nil {
		return vm, err
	}
	if vm.ChatID == 0 {
		var err error
		vm.Projects, err = c.Chats.Projects(ctx)
		return vm, err
	}
	about, err := c.aboutVM(ctx, vm.ChatID)
	if err != nil {
		return vm, err
	}
	vm.About = about
	// the pane is drawn with every page, so it draws the end of the thread only; the Chat page draws all of it
	last := 0
	if x != "" {
		last = paneMessages
	}
	ms, earlier, err := c.Chats.Last(ctx, vm.ChatID, last)
	vm.Earlier = earlier
	if err != nil {
		return vm, err
	}
	vm.Msgs = Msgs(ms)
	WithLines(vm.Msgs, func(run int64) []runs.Line {
		ls, _ := runs.Log{DB: c.DB, Redact: c.Redact}.Tail(ctx, run, 0, liveMax, liveKinds...)
		return ls
	})
	for _, m := range vm.Msgs {
		vm.Pending = vm.Pending || m.Pending
	}
	var running bool
	vm.Proposals, running = c.proposalsVM(ctx, vm.ChatID)
	vm.Starts = c.startsVM(ctx, vm.ChatID)
	vm.CanEndResearch = c.Research != nil && u.CanDecide() && c.Research.Live(ctx, vm.ChatID)
	if err := c.markStop(ctx, &vm); err != nil {
		return vm, err
	}
	var moving bool
	vm.Notes, moving = c.notesVM(ctx, vm.ChatID)
	// a confirmed call has its own line and is polled for in every session, a schedule's too
	vm.Pending = vm.Pending || moving || running
	return vm, nil
}

// sidebar fills the left column: the agents, and the open agent's sessions.
func (c *C) sidebar(ctx context.Context, u *core.User, vm *ThreadVM) error {
	agents, err := c.Chats.Agents(ctx)
	if err != nil {
		return err
	}
	for _, a := range agents {
		vm.Agents = append(vm.Agents, AgentVM{a, a == vm.Agent})
	}
	l, err := c.sessions(ctx, u, vm.Agent, vm.ChatID)
	vm.List = l
	return err
}

func (c *C) page(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, chatID, ok := c.target(w, r, u)
	if !ok {
		return
	}
	vm, err := c.threadVM(r.Context(), u, agent, chatID, true, "")
	if err != nil {
		vm.Error = err.Error()
	}
	if agent == deputy.Agent && vm.ChatID != 0 && !vm.List.Look() {
		remember(w, r, vm.ChatID) // the pane shows the session opened last, here or there; a look at alerts takes no message, so reading one is not opening it
	}
	c.Core.Render(w, r, u, 200, Page(c.tpl, vm))
}

// Page is the thread page for vm (tests draw it without a database).
func Page(tpl *template.Template, vm ThreadVM) core.Page {
	var act, body strings.Builder
	tpl.ExecuteTemplate(&act, "actions", vm)
	tpl.ExecuteTemplate(&body, "thread_page", vm)
	return core.Page{Title: "Chat with " + vm.Agent, BodyClass: "chat-page", Crumbs: []core.Crumb{{Label: "Chat", Href: "/chat"}, {Label: vm.Agent}},
		Actions: template.HTML(act.String()), Body: template.HTML(body.String())}
}

func (c *C) thread(w http.ResponseWriter, r *http.Request, u *core.User) {
	if c.gone(w, r, u) {
		return
	}
	agent, chatID, ok := c.target(w, r, u)
	if !ok {
		return
	}
	vm, err := c.threadVM(r.Context(), u, agent, chatID, false, prefix(r))
	if err != nil {
		vm.Error = err.Error()
	}
	c.writeMsgs(w, vm, "polled_oob")
}

// send stores the message once per send key and answers with the thread (and a fresh key for the next message).
func (c *C) send(w http.ResponseWriter, r *http.Request, u *core.User) {
	if c.gone(w, r, u) {
		return
	}
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
		return
	}
	c.writeThread(w, r, u, agent, chatID, c.post(w, r, u, chatID), threadDid{send: true})
}

// CheckVM is the card's "Deputy-owner check" block.
type CheckVM struct {
	Key                string
	Done               bool
	Verdict            string // pass, fail, cannot_check; "" while none is recorded
	Summary, Evidence  string
	RunID              int64
	RunStatus          string
	Recorded           string
	Started            bool // a check row exists for this placement
	Attempt            int
	FromChat           bool
	Claim              string // a check run's claimed pass, pending until the product's reading settles it
	Off                string // the project has no environment: deputy.OffLine
	Wait               string // a queued check that waits for the model, and until when (deputy LimitWait)
	Unattended, CanAct bool
	EvidenceLines      []string
	VerdictText, Pill  string
}

func (c *C) checkVM(ctx context.Context, key string) (CheckVM, error) {
	vm := CheckVM{Key: key}
	var state string
	var verdict, runStatus *string
	var run *int64
	var rec *time.Time
	var started bool
	var attempt *int
	var fromChat *bool
	var slug string
	var off bool
	err := c.DB.QueryRow(ctx, `SELECT c.state, d.id IS NOT NULL, d.verdict, coalesce(d.summary,''), coalesce(d.evidence,''), d.run_id, r.status, d.recorded_at, d.attempt, d.from_chat,
		coalesce(d.claim,''), p.slug, `+deputy.NoEnv+`
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id LEFT JOIN ao.deputy_check_latest d ON d.card_id=c.id AND d.placement=c.placement_seq LEFT JOIN ao.runs r ON r.id=d.run_id
		WHERE p.prefix||'-'||c.no=$1`, key).Scan(&state, &started, &verdict, &vm.Summary, &vm.Evidence, &run, &runStatus, &rec, &attempt, &fromChat, &vm.Claim, &slug, &off)
	if err != nil {
		return vm, err
	}
	if off {
		vm.Off = deputy.OffLine(slug)
	}
	vm.Done, vm.Started = state == "done", started
	if attempt != nil {
		vm.Attempt, vm.FromChat = *attempt, *fromChat
	}
	if verdict != nil {
		vm.Verdict = *verdict
	}
	if run != nil {
		vm.RunID = *run
	}
	if runStatus != nil {
		vm.RunStatus = *runStatus
	}
	if rec != nil {
		vm.Recorded = rec.UTC().Format("2006-01-02 15:04 UTC")
	}
	if vm.Done && vm.Started && vm.Verdict == "" && vm.RunID == 0 && vm.Off == "" {
		if vm.Wait, err = c.Checks.LimitWait(ctx, key); err != nil {
			return vm, err
		}
	}
	if vm.Done && (!vm.Started || vm.Verdict == "") {
		vm.Unattended, err = c.Checks.Unattended(ctx)
	}
	return Decorate(vm), err
}

// Decorate fills the words and the pill of a check (tests draw it without a database).
func Decorate(vm CheckVM) CheckVM {
	switch vm.Verdict {
	case "pass":
		vm.VerdictText, vm.Pill = "Pass", "ok"
	case "fail":
		vm.VerdictText, vm.Pill = "Fail", "bad"
	case "cannot_check":
		vm.VerdictText, vm.Pill = "Could not check", "warn"
	}
	for _, l := range strings.Split(strings.TrimSpace(vm.Evidence), "\n") {
		if strings.TrimSpace(l) != "" {
			vm.EvidenceLines = append(vm.EvidenceLines, l)
		}
	}
	return vm
}

func (c *C) drawCheck(ctx context.Context, u *core.User, key string) (template.HTML, error) {
	vm, err := c.checkVM(ctx, key)
	if err != nil {
		return "", err
	}
	if !vm.Done && !vm.Started {
		return "", nil
	}
	vm.CanAct = u.CanDecide()
	return c.render("check", vm), nil
}

func (c *C) checkPrint(ctx context.Context, key string) (string, error) {
	var s string
	err := c.DB.QueryRow(ctx, `SELECT c.state||'|'||coalesce(d.verdict,'-')||'|'||coalesce(d.claim,'-')||'|'||coalesce(d.recorded_at::text,'-')||'|'||coalesce(r.status,'-')||'|'||coalesce((SELECT value::text FROM ao.settings WHERE key=$2),'-')
		||'|'||coalesce((SELECT e.id::text FROM ao.envs e WHERE e.project_id=p.id),'-')
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id LEFT JOIN ao.deputy_check_latest d ON d.card_id=c.id AND d.placement=c.placement_seq LEFT JOIN ao.runs r ON r.id=d.run_id
		WHERE p.prefix||'-'||c.no=$1`, key, deputy.Setting).Scan(&s)
	if err == nil {
		var wait string // a hold begins, moves and ends without any of the rows above changing
		wait, err = c.Checks.LimitWait(ctx, key)
		s += "|" + wait
	}
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:6]), err
}

// Badge is the board chip of a check: its verdict, "DO checking" while none is recorded (a claimed pass included: a claim is not a verdict), and "from chat" on a verdict a chat
// turn recorded.
func Badge(verdict string, fromChat bool) core.Badge {
	var b core.Badge
	switch verdict {
	case "pass":
		b = core.Badge{Text: "DO pass", Class: "chat-pass", Title: "Deputy-owner check: pass"}
	case "fail":
		b = core.Badge{Text: "DO fail", Class: "bad", Title: "Deputy-owner check: fail"}
	case "cannot_check":
		b = core.Badge{Text: "DO could not check", Class: "high", Title: "Deputy-owner check: could not check"}
	default:
		return core.Badge{Text: "DO checking", Class: "", Title: "Deputy-owner check: running, or its pass is pending until the product has read the proxy log"}
	}
	if fromChat {
		b.Text += " · from chat"
		b.Title += ", recorded from chat"
	}
	return b
}

func (c *C) badges(ctx context.Context, project string) (map[string][]core.Badge, error) {
	rows, err := c.DB.Query(ctx, `SELECT p.prefix||'-'||c.no, coalesce(d.verdict,''), d.from_chat FROM ao.deputy_check_latest d JOIN ao.cards c ON c.id=d.card_id AND d.placement=c.placement_seq JOIN ao.projects p ON p.id=c.project_id
		WHERE p.slug=$1 AND c.state='done'`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]core.Badge{}
	for rows.Next() {
		var k, v string
		var fromChat bool
		if err := rows.Scan(&k, &v, &fromChat); err != nil {
			return nil, err
		}
		out[k] = []core.Badge{Badge(v, fromChat)}
	}
	return out, rows.Err()
}

func (c *C) checkNow(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !ownerOnly(w, u) {
		return
	}
	key := r.PathValue("key")
	if _, err := c.Checks.Queue(r.Context(), key, u.ID); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	c.Checks.Tick(r.Context())
	http.Redirect(w, r, "/card/"+key, http.StatusSeeOther)
}

func (c *C) checkAll(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !ownerOnly(w, u) {
		return
	}
	keys, err := c.Checks.Awaiting(r.Context(), false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, k := range keys {
		if _, err := c.Checks.Queue(r.Context(), k, u.ID); err != nil {
			http.Error(w, k+": "+err.Error(), http.StatusConflict)
			return
		}
	}
	c.Checks.Tick(r.Context()) // starts the first of them; the watcher starts the rest as checks end (at most Cap at once)
	http.Redirect(w, r, "/chat/"+deputy.Agent, http.StatusSeeOther)
}

// SettingVM is the setting page.
type SettingVM struct {
	On, CanEdit   bool
	Hours         int    // between looks at one open problem
	Err           string // why a save was refused
	Saved         bool
	Since         string // the watcher checks cards done since then; older ones wait for Check all
	Off           []OffVM
	Delegation    []ClassVM // what the owner has delegated to the deputy-owner, one switch per class of its actions
	AfterResearch []AfterVM // which held actions a research-marked turn may take without Do it
	Schedules     SchedulesVM
	Screen        ScreenVM // how research answers are scored before the deputy-owner reads them
}

// ClassVM is one class of the deputy-owner's actions and its switch.
type ClassVM struct {
	Name, Title, Words, Except string
	On                         bool
}

// OffVM is one project with no environment.
type OffVM struct{ Slug, Line string }

// Offs are the lines of the projects with no environment.
func Offs(slugs []string) []OffVM {
	var out []OffVM
	for _, p := range slugs {
		out = append(out, OffVM{p, deputy.OffLine(p)})
	}
	return out
}

func (c *C) settings(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.showSettings(w, r, u, http.StatusOK, "")
}

func (c *C) showSettings(w http.ResponseWriter, r *http.Request, u *core.User, status int, refused string) {
	vm := SettingVM{CanEdit: u.CanDecide(), Saved: r.URL.Query().Get("saved") == "1", Err: refused, Hours: looks.Hours(r.Context(), c.DB)}
	var raw []byte
	c.DB.QueryRow(r.Context(), `SELECT value FROM ao.settings WHERE key=$1`, deputy.Setting).Scan(&raw)
	json.Unmarshal(raw, &vm.On)
	c.DB.QueryRow(r.Context(), `SELECT to_char((value#>>'{}')::timestamptz AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI "UTC"') FROM ao.settings WHERE key=$1`, deputy.Since).Scan(&vm.Since)
	if off, err := c.Checks.SlotsOff(r.Context()); err == nil {
		vm.Off = Offs(off)
	}
	vm.Delegation = c.delegation(r.Context())
	vm.AfterResearch = c.afterResearch(r.Context())
	vm.Schedules = c.schedulesVM(r.Context(), u.CanDecide())
	vm.Screen = c.screenVM(r.Context())
	c.Core.Render(w, r, u, status, core.Page{Title: "Deputy-owner", Crumbs: []core.Crumb{{Label: "Settings"}, {Label: "Deputy-owner"}}, Body: c.render("settings", vm)})
}

const tplText = `
{{define "pick"}}<div class="p-3 p-md-4 mx-auto w-100" style="max-width:40rem"><div class="d-flex align-items-center gap-2 mb-3"><h1 class="h4 m-0">Who would you like to talk to?</h1>{{help "Pick an agent to chat with. Each agent keeps its own sessions; start a new one any time."}}</div><div class="list-group" id="agent-grid">{{range .Agents}}<a class="list-group-item list-group-item-action d-flex align-items-center gap-3" href="/chat/{{.Name}}" data-agent="{{.Name}}">{{av .Name "l"}}<div class="min-w-0"><div class="fw-semibold">{{.Name}}</div><div class="small text-body-secondary text-truncate">{{.Recent}}</div></div></a>{{end}}</div></div>{{end}}

{{define "actions"}}<button type="button" class="btn btn-sm btn-outline-secondary d-md-none" id="sessions-open" data-bs-toggle="offcanvas" data-bs-target="#chat-side" aria-controls="chat-side">Sessions</button>{{if .Awaiting}}<span class="badge rounded-pill bg-body-secondary text-body border fw-normal chip" id="await-n" title="Cards that reached Done and have no deputy-owner check yet">{{.Awaiting}} card{{if ne .Awaiting 1}}s{{end}} await deputy check</span>{{if .CanCheckAll}}<form method="post" action="/deputy/check-all" class="chat-inline"><button class="btn btn-sm btn-outline-secondary" id="check-all">Check all</button></form>{{end}}{{end}}<a class="btn btn-sm btn-outline-secondary hm" href="/agents/{{.Agent}}/config">Agent details</a>{{end}}


{{define "check"}}<div class="sec" id="deputy-check"><h3>Deputy-owner check</h3>{{if .Verdict}}<div class="row"><span class="badge spill {{.Pill}}" id="check-verdict" data-verdict="{{.Verdict}}">{{.VerdictText}}</span>{{if .Recorded}}<span class="xs mu">{{.Recorded}}{{if gt .Attempt 1}} · attempt {{.Attempt}}{{end}}{{if .FromChat}} · from chat{{end}}</span>{{end}}</div>{{if .Summary}}<div class="sm chat-sum">{{.Summary}}</div>{{end}}{{if .EvidenceLines}}<div class="xs mu chat-ev">{{range $i, $l := .EvidenceLines}}{{if $i}}<br>{{end}}{{$l}}{{end}}</div>{{end}}{{else if .Claim}}<div class="sm" id="check-pending">{{st "running" 12}} The deputy-owner recorded pass: pending, not a verdict yet. It is stored as pass once the proxy log shows the check run's request to the site.</div>{{else if .RunID}}<div class="sm">{{if or (eq .RunStatus "starting") (eq .RunStatus "running")}}{{st "running" 12}} The deputy-owner is checking.{{else}}No verdict yet; the check run ended {{.RunStatus}}.{{end}}</div>{{else if .Off}}<div class="sm mu" id="check-env-off">{{.Off}}.</div>{{else if .Wait}}<div class="sm mu" id="check-queued">{{.Wait}}</div>{{else if and .Started .Unattended}}<div class="sm mu" id="check-queued">Queued: it starts when a check slot is free (at most two run at once).</div>{{else if .Started}}<div class="sm mu" id="check-queued">Queued; unattended checks are off (<a class="link" href="/settings/deputy">allow_unattended_oauth</a>), so it waits for Check now.</div>{{else if .Unattended}}<div class="sm mu">The deputy-owner checks this card shortly, or when the owner asks (Check all) if it was done before the checks were installed.</div>{{else}}<div class="sm mu" id="check-off">Unattended checks are off (<a class="link" href="/settings/deputy">allow_unattended_oauth</a>), so this card waits for Check now.</div>{{end}}{{if .RunID}}<a class="xs link" href="/runs/{{.RunID}}">Run R-{{.RunID}}: what it opened and read</a>{{end}}{{if and .CanAct .Done (not .Off) (ne .Verdict "pass") (or (not .Started) .Verdict (and (not .RunID) (not .Unattended)))}}<form method="post" action="/deputy/check/{{.Key}}"><button class="btn btn-sm btn-outline-secondary" id="check-now">{{if .Verdict}}Check again{{else}}Check now{{end}}</button></form>{{end}}</div>{{end}}

{{define "settings"}}<div class="p-3 p-md-4 mx-auto w-100" style="max-width:48rem"><div class="d-flex align-items-center gap-2 mb-3"><h1 class="h4 m-0">Deputy-owner</h1>{{help "What the deputy-owner may do on its own. Each switch is off until you turn it on; the history names the deputy-owner for every action it takes."}}</div>
{{with .Err}}<div class="alert alert-danger py-2 small" role="alert">{{.}}</div>{{end}}<div class="table-responsive"><table class="table align-middle stk" id="deputy-switches"><thead><tr><th scope="col">Switch</th><th scope="col">What it does</th><th scope="col">State</th><th scope="col"><span class="visually-hidden">Action</span></th></tr></thead><tbody>
<tr><td class="fw-semibold text-nowrap">allow_unattended_oauth</td><td class="small text-body-secondary">On: when a card reaches Done, the deputy-owner checks it on its own, and an open alert wakes the deputy-owner to look, on the owner's subscription (OAuth). Off: a card waits for Check now, and an alert wakes nobody.</td><td><span class="badge spill {{if .On}}ok{{else}}mu{{end}}" id="unattended-state">{{if .On}}On{{else}}Off{{end}}</span></td><td class="text-end">{{if .CanEdit}}<form method="post" action="/settings/deputy"><input type="hidden" name="on" value="{{if .On}}0{{else}}1{{end}}"><button class="btn btn-sm btn-outline-secondary" id="unattended-toggle">{{if .On}}Turn off{{else}}Turn on{{end}}</button></form>{{end}}</td></tr>
<tr><td class="fw-semibold text-nowrap">Alert looks</td><td class="small text-body-secondary">An open alert wakes the deputy-owner, who looks, repairs what the switches below allow and says what it found under the alert on Health. The same open problem wakes it at most once in this many hours (1 to 168).</td><td>{{.Hours}} h</td><td class="text-end">{{if .CanEdit}}<form method="post" action="/settings/deputy/alert-hours" class="d-inline-flex gap-2 align-items-center"><input class="form-control form-control-sm" type="number" inputmode="numeric" name="hours" value="{{.Hours}}" required aria-label="Hours between looks at one problem" style="width:5rem"><button class="btn btn-sm btn-outline-secondary" id="alert-hours-save">Save</button></form>{{end}}</td></tr>
{{range .Delegation}}<tr data-class="{{.Name}}"><td class="fw-semibold">May change: {{.Title}}</td><td class="small text-body-secondary">{{if .On}}On: the deputy-owner may {{.Words}}, as itself, in the history under its name, and you are told by phone after each action.{{else}}Off: the deputy-owner may not {{.Words}}.{{end}}{{if .Except}} Whatever the switch, it never touches {{.Except}}.{{end}}</td><td><span class="badge spill {{if .On}}ok{{else}}mu{{end}}" id="delegate-{{.Name}}-state">{{if .On}}On{{else}}Off{{end}}</span></td><td class="text-end">{{if $.CanEdit}}<form method="post" action="/settings/deputy/delegation"><input type="hidden" name="class" value="{{.Name}}"><input type="hidden" name="on" value="{{if .On}}0{{else}}1{{end}}"><button class="btn btn-sm btn-outline-secondary" id="delegate-{{.Name}}">{{if .On}}Turn off{{else}}Turn on{{end}}</button></form>{{end}}</td></tr>{{end}}
{{if .Since}}<tr><td class="fw-semibold">Checked on their own</td><td colspan="3" class="small text-body-secondary">Cards done since {{.Since}}, at most two at once. Cards done before then are checked when you ask (Check all on the chat page).</td></tr>{{end}}
{{range .Off}}<tr data-off="{{.Slug}}"><td class="fw-semibold">{{.Slug}}</td><td class="small text-body-secondary">{{.Line}}.</td><td></td><td class="text-end"><a class="btn btn-sm btn-outline-secondary" href="/projects/{{.Slug}}/settings">Project settings</a></td></tr>{{end}}</tbody></table></div>
{{template "screen" .}}{{template "after_research" .}}
{{template "schedules" .Schedules}}{{if .Saved}}<div class="small text-body-secondary">Saved.</div>{{end}}</div>{{end}}
`
