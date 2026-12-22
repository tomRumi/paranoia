package work

import (
	"fmt"
	"html"
	"html/template"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

type opt struct {
	Key, Name string
	On        bool
}

type stepVM struct {
	Icon, Name, Gate     string
	Cur, Last            bool
	ShieldPath, ChevPath template.HTML
}

// gateEvidence is what the gate asks of this project, as the gates and the briefs ask it (evidence.Asked): a screenshot is not listed for a project that declares a kind with no screen.
func gateEvidence(n *graph.Node, projectKind string) []evVM {
	var out []evVM
	for _, ev := range n.Cfg.Evidence {
		if evidence.Asked(ev.Kind, projectKind) {
			out = append(out, evVM{Label: evidence.LabelFor(ev, projectKind), Opt: !ev.Required})
		}
	}
	return out
}

type evVM struct {
	Label string
	Opt   bool
}

type gateVM struct {
	Node, Name, State, Who, Word string
	Evidence                     []evVM
	Waiting                      bool
	Round, Visit                 int
	Item                         int64 // the open Inbox item that asks the owner at this gate, 0 when none (the Approve answers it, as the Inbox's does)
}

type runVM struct {
	ID                            int64
	Agent, Node, NodeID, Provider string // Node: the node's name; NodeID its id in the graph
	Icon                          string
	Memory                        string // what the run did with memory, from the gateway's own record (memoryLine)
}

// memoryLine says what a run did with memory, in words, from numbers only (D17): the notes it wrote (ao.run_memory.notes_written, counted from the gateway's record of its learn calls, not from
// the agent's words) once it has finished, and what became of the recall made at its start. "" for a run still going with nothing to say.
func memoryLine(finished bool, notes int, recall string) string {
	var parts []string
	switch {
	case !finished:
	case notes == 0:
		parts = append(parts, "learned nothing")
	case notes == 1:
		parts = append(parts, "learned 1 note")
	default:
		parts = append(parts, fmt.Sprintf("learned %d notes", notes))
	}
	switch recall {
	case "ok":
		parts = append(parts, "memory recalled at the start")
	case "empty":
		parts = append(parts, "memory had nothing for it at the start")
	case "unavailable":
		parts = append(parts, "memory was unavailable at the start")
	}
	return strings.Join(parts, " · ")
}

type envVM struct{ Name, Mode, Image, Digest, Container, Harness string }

type fileVM struct {
	SHA, Name string
	Image     bool
}

type actVM struct {
	ID                    int64
	Kind, Who, Text, When string
	Icon                  string
	Scope                 bool     // a scope edit: the row keeps the text it replaced
	PrevLines             []string // that text, a line each (the SSE push turns newlines into spaces, so the row breaks lines itself)
	Head                  string   // a long text (a verdict, a reason) is shown folded: its first line here, the whole text when opened
	System                bool     // written by the system, not a person or an agent: identical neighbours collapse
	N                     int      // how many identical rows this one stands for (1 = just itself)
	Last                  string   // the date and time of the last of them
	OOB                   bool     // the live push replaces the row already on the page (same id) instead of adding one
	at                    time.Time
}

// waitVM is an open Inbox item of the card that waits on the owner, with the agent's whole question or verdict.
type waitVM struct {
	Href, Verb  string // the button, set only for a person who may decide and only once it waits on the owner (else "")
	Lead        string // what the line says before the title: who it waits on, or that the agent is still working
	Title, Body string
}

// longText is the length from which an activity text is folded behind its first line.
const longText = 160

// foldText sets the row's folded form: its first line as the head when the text is long or has several lines.
func (a *actVM) foldText() {
	if len([]rune(a.Text)) > longText || strings.Contains(a.Text, "\n") {
		a.Head = firstLine(a.Text, 110)
	}
}

// activitySQL selects a card's history rows ($1 = the card) for the page and the live push alike; the caller adds the order (and a lower bound on h.id).
const activitySQL = `SELECT h.id, h.kind, a.name, h.summary, h.at, h.action, coalesce(h.before->>'scope_md',''), a.kind='system' FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND h.action NOT IN ('card.enter','run.reattach')`

func scanActivity(rows pgx.Rows) (a actVM, at time.Time, action, prev string) {
	rows.Scan(&a.ID, &a.Kind, &a.Who, &a.Text, &at, &action, &prev, &a.System)
	return
}

// activityRow finishes a scanned history row: the one place the page and the live push give a row its times, its folded head and its scope text.
func (w *W) activityRow(a actVM, at time.Time, action, prev string) actVM {
	a.at, a.Last = at, w.clock(at)
	a.foldText()
	a.When, a.Icon = a.Last, actIcon(action)
	a.Scope, a.PrevLines = scopeRow(action, prev)
	return a
}

// repeats tells whether b is the same system row as a: same writer, same words, neither written by a person.
func (a actVM) repeats(b actVM) bool {
	return a.System && b.System && a.Who == b.Who && a.Text == b.Text && a.Kind == b.Kind
}

// collapseRepeats merges runs of identical system rows (same writer, same words) into the first row of the run, which then says how many it stands for and when the last one was. Nothing is
// deleted: the rows stay in ao.history, only the page folds them.
func collapseRepeats(rows []actVM) []actVM {
	var out []actVM
	for _, r := range rows {
		if n := len(out); n > 0 && out[n-1].repeats(r) {
			out[n-1].N++
			out[n-1].Last = r.Last
			continue
		}
		r.N = 1
		out = append(out, r)
	}
	return out
}

// linkVM is a card linked to this one: the card it was filed from (a run's create_card or ux_ideas, design 4.3), or a card filed from it.
type linkVM struct {
	Key, Title, Stage string
	Subtask           bool
}

// restoreVM is one restore point the owner can put the target back to (design 4.6: "The owner's Restore names both points and what each undoes").
type restoreVM struct {
	Point, Label, What, Taken string
}

// critVM is one row of the criteria table: its words, its grade, who set it and when; a run's grade links to that run (its evidence).
type critVM struct {
	ID, Text, Who, When, RunHref string
	Graded, Pass, First, Last    bool
	Changed                      bool    // not graded because its text was edited after a grade: the page says so, the grade is in the versions
	Versions                     []verVM // earlier versions of this row, newest first
}

// verVM is one earlier version of a criterion: who changed it and when, what it said and its grade then; Restore puts the row back to it.
type verVM struct {
	HistoryID   int64
	By, When    string
	Text, State string
}

// AgentBlocked is true when the card's block is the agent's own words (it could not finish) and there is a run to name: the banner then says it in the owner's.
func (c *cardPage) AgentBlocked() bool {
	return strings.HasPrefix(c.BlockedText, "The agent ") && len(c.Runs) > 0
}

type cardPage struct {
	Key, Title, Body, Scope, Slug, Workflow, Agent, StateDetail, Cmd, StageIcon, BlockedText, SendBack string
	StepHTML                                                                                           template.HTML // StepLine with the pull request address in it as a link (linkPull)
	ImageNote                                                                                          string        // a block on a missing program: the warning that a Re-run on the same image meets the same gap; "" once the image changed
	FailHref, FixHref, FixText                                                                         string        // the open failure item of a Blocked card; the page that fixes the block, when its finding named one
	Criteria                                                                                           []critVM
	Deleted                                                                                            []verVM // criteria deleted from the table, each by its last version
	Placement, Attempts                                                                                int
	Running, Blocked, Editing                                                                          bool
	CanRestore, RestoreOpen                                                                            bool
	Restore                                                                                            []restoreVM
	StageOptions, Prios                                                                                []opt
	Gates                                                                                              []gateVM
	StepLine                                                                                           string
	Waits                                                                                              []waitVM
	Stepper                                                                                            []stepVM
	Runs                                                                                               []runVM
	OKRuns, BadRuns                                                                                    int
	Env                                                                                                *envVM
	Files                                                                                              []fileVM
	From                                                                                               *linkVM
	Links                                                                                              []linkVM
	Activity                                                                                           []actVM
	LastHist                                                                                           int64
	Refusal, Okmsg                                                                                     string
	AskReason                                                                                          bool
	Side, Main                                                                                         template.HTML // other screens' sections (core.SlotCardSide, core.SlotCardMain)
	InStage, Flow                                                                                      string        // time in the current stage, and placed → Done (stagetime.go)
	Stays                                                                                              []stayVM      // time in each stage the card went through, in the order it first got there
	state, stage, node                                                                                 string
	cardID                                                                                             int64
	// Start (journey 4): a card in the Backlog that its viewer may move has a Start button, which moves it to StartTo (named StartName), the first working stage
	CanStart           bool
	StartTo, StartName string
}

func runIcon(status string) string {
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

func actIcon(action string) string {
	switch {
	case strings.HasPrefix(action, "gate."):
		return "shield"
	case strings.HasPrefix(action, "run."):
		return "play"
	case action == "card.blocked":
		return "stop"
	case action == "card.created":
		return "compose"
	case action == "card.attached":
		return "clip"
	case action == "card.edited", action == "card.scope_edited":
		return "pencil"
	}
	return "folder"
}

// scopeRow marks a scope edit and splits the text it replaced into lines.
func scopeRow(action, prev string) (bool, []string) {
	if action != "card.scope_edited" {
		return false, nil
	}
	return true, previousLines(prev)
}

// previousLines is the replaced text a line each; a first write replaced nothing, which the row says.
func previousLines(prev string) []string {
	if prev == "" {
		return []string{"(empty)"}
	}
	return strings.Split(prev, "\n")
}

// scopeToSave is what the edit form asks to save for the scope: nil (leave it) when the textarea still equals what the page loaded, so a save of the title alone never puts back a scope an agent
// has rewritten since; line endings are compared as the browser sends them.
func scopeToSave(posted, loaded string) *string {
	posted, loaded = strings.ReplaceAll(posted, "\r\n", "\n"), strings.ReplaceAll(loaded, "\r\n", "\n")
	if posted == loaded {
		return nil
	}
	return &posted
}

// cardData reads everything the card page and its live panel show.
func (w *W) cardData(r *http.Request, u *core.User, key string) (*cardPage, error) {
	ctx := r.Context()
	cp := &cardPage{Key: key, Cmd: randID()}
	var wfv, curWFV int64
	var rounds []byte
	var prio, stage, node, state string
	var wipHeld bool
	var blockedFrom *string
	var gateSeq int
	var cardID int64
	var projectKind string // the evidence kind the project declares: which entries its gates ask (evidence.Asked)
	err := w.DB.QueryRow(ctx, `SELECT c.id, c.title, c.body_md, coalesce(c.scope_md,''), p.slug, wf.name, c.state, c.state_detail, c.stage_key, coalesce(c.engine_node,''), c.priority, c.placement_seq, c.attempts, c.rounds, coalesce(c.workflow_version_id,0), coalesce(wf.current_version_id,0), c.wip_held, c.blocked_from_stage, c.gate_seq, coalesce(c.blocked_fix->>'href',''), coalesce(c.blocked_fix->>'label',''), coalesce(p.evidence->>'kind','')
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id JOIN ao.workflows wf ON wf.id=p.workflow_id WHERE p.prefix=$1 AND c.no=$2::int`, key[:strings.LastIndexByte(key, '-')], key[strings.LastIndexByte(key, '-')+1:]).
		Scan(&cardID, &cp.Title, &cp.Body, &cp.Scope, &cp.Slug, &cp.Workflow, &state, &cp.StateDetail, &stage, &node, &prio, &cp.Placement, &cp.Attempts, &rounds, &wfv, &curWFV, &wipHeld, &blockedFrom, &gateSeq, &cp.FixHref, &cp.FixText, &projectKind) // FixHref: the page that fixes a block, when its finding named one (0736)
	if err == pgx.ErrNoRows {
		return nil, err
	} else if err != nil {
		return nil, err
	}
	cp.cardID, cp.state, cp.stage, cp.node = cardID, state, stage, node
	crit, err := store.Criteria(ctx, w.DB, cardID)
	if err != nil {
		return nil, err
	}
	for i, c := range crit {
		v := critVM{ID: c.ID, Text: c.Text, First: i == 0, Last: i == len(crit)-1, Who: c.SetBy, Changed: c.Changed}
		if c.Passed != nil {
			v.Graded, v.Pass = true, *c.Passed
		}
		if c.SetAt != nil {
			v.When = w.clock(*c.SetAt)
		}
		if run, ok := store.RunOf(c.SetBy); ok {
			v.RunHref = fmt.Sprintf("/runs/%d", run)
		}
		cp.Criteria = append(cp.Criteria, v)
	}
	vers, err := store.Versions(ctx, w.DB, cardID)
	if err != nil {
		return nil, err
	}
	gone := map[string]bool{}
	for _, v := range vers {
		vm := verVM{HistoryID: v.HistoryID, By: v.By, When: w.clock(v.At), Text: v.Row.Text, State: "not tested"}
		if v.Row.Passed != nil {
			vm.State = map[bool]string{true: "passed", false: "failed"}[*v.Row.Passed]
		}
		placed := false
		for i := range cp.Criteria {
			if cp.Criteria[i].ID == v.Row.ID {
				cp.Criteria[i].Versions, placed = append(cp.Criteria[i].Versions, vm), true
			}
		}
		if !placed && !gone[v.Row.ID] { // a deleted row: listed once, by its last version (the newest comes first)
			gone[v.Row.ID] = true
			vm.Text = v.Row.ID + ": " + vm.Text
			cp.Deleted = append(cp.Deleted, vm)
		}
	}
	vid := wfv
	if vid == 0 || state == "idle" {
		vid = curWFV
	}
	g, err := w.graphByID(r, vid)
	if err != nil {
		return nil, err
	}
	total := 0
	for _, v := range parseRounds(rounds) {
		total += v
	}
	if state != "idle" && state != "done" && state != "blocked" {
		cp.StepLine = stepLine(stepName(g, node), stateText(state, cp.StateDetail))
		cp.StepHTML = linkPull(cp.StepLine)
	}
	if err := w.stageTimes(ctx, cp, g, time.Now()); err != nil {
		return nil, err
	}
	for _, o := range w.cardWaits(r, cardID) {
		wv := waitVM{Title: o.Title, Body: o.Body, Lead: "Asked, still working: "}
		switch {
		case o.Ready && u.CanDecide():
			wv.Href, wv.Verb, wv.Lead = o.href(), o.verb(), "Waiting on you: "
		case o.Ready:
			wv.Lead = "Waiting on the owner: "
		}
		cp.Waits = append(cp.Waits, wv)
	}
	cp.Running, cp.Blocked = state == "running" || (naive.On("plant_card_lie") && state == "blocked"), state == "blocked" // soak plant: the card page shows a blocked card as working
	if cp.Blocked {
		cp.BlockedText = cp.StateDetail
		if wipHeld {
			cp.BlockedText += " This card keeps its WIP place."
		}
		if it, ok := w.cardFailure(r, cardID); ok {
			cp.FailHref = it.href()
		}
		if cp.FixHref == "" { // the page that fixes a setup block when its finding named none (a finding that names its page is recorded with the block, and wins)
			tag, _ := store.BlockedTag(ctx, w.DB, cardID)
			cp.FixHref, cp.FixText = defaultFix(tag, cp.Slug, cp.StateDetail)
		}
		if blockfix.IsImageRecipe(cp.FixHref) {
			cp.ImageNote = blockfix.SameImageNote(store.ImageChangedSinceCardRun(ctx, w.DB, cardID))
		}
	}
	if u.CanDecide() && state != "starting" && state != "running" && state != "waiting_children" { // Restore is the owner's alone (design 13.4) and not while an agent works on the target
		cp.Restore = w.restorePoints(r, cardID)
		cp.CanRestore = len(cp.Restore) > 0
	}
	cp.stageViews(g, state, stage, blockedFrom, u.MoveRole() != "") // the stage select, the stepper and Start (card_stages.go)
	cp.Prios = []opt{{"normal", "Normal", prio == "normal"}, {"high", "High", prio == "high"}, {"low", "Low", prio == "low"}}
	// gates
	for _, n := range g.Nodes {
		if n.Type != graph.Gate || n.Cfg.Gate == "none" {
			continue
		}
		gv := gateVM{Node: n.ID, Name: n.Cfg.Name, Who: "owner", Round: total, Visit: gateSeq}
		if n.Cfg.Gate == "agent" {
			gv.Who = n.Cfg.Approver
		}
		var passed bool
		w.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND gate_node_id=$2 AND placement=$3 AND chosen='approve' AND status='decided')`, cardID, n.ID, cp.Placement).Scan(&passed)
		switch {
		case state == "waiting_gate" && node == n.ID:
			// every gate that waits on the owner has the same Approve here: an owner gate, and an agent's gate that has come to the owner (its open approval item in the Inbox)
			w.DB.QueryRow(ctx, `SELECT i.id FROM ao.inbox_items i WHERE i.card_id=$1 AND i.kind='approval' AND i.gate_node_id=$2 AND `+ownerOpen+` ORDER BY i.id DESC LIMIT 1`, cardID, n.ID).Scan(&gv.Item)
			onOwner := n.Cfg.Gate == "owner" || gv.Item != 0 // the one test of who the card waits for: the gate box names the owner exactly when the card's header says "Waiting for you"
			if onOwner {
				gv.Who = "owner"
			}
			gv.State, gv.Word, gv.Waiting = "waiting", "waiting", onOwner && u.CanDecide()
		case passed:
			gv.State, gv.Word = "ok", "passed"
		case node == n.ID:
			gv.State, gv.Word = "queued", "not requested"
		default:
			gv.State, gv.Word = "queued", "later"
		}
		gv.Evidence = gateEvidence(&n, projectKind)
		cp.Gates = append(cp.Gates, gv)
	}
	// runs and environment
	rows, err := w.DB.Query(ctx, `SELECT r.id, a.name, coalesce(r.node_id,''), pr.name, r.status, coalesce(m.notes_written,0), coalesce(m.recall_status,'') FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.providers pr ON pr.id=r.provider_id LEFT JOIN ao.run_memory m ON m.run_id=r.id WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 12`, cardID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rv runVM
		var status, recall string
		var notes int
		rows.Scan(&rv.ID, &rv.Agent, &rv.Node, &rv.Provider, &status, &notes, &recall)
		rv.Memory = memoryLine(status != "running" && status != "starting", notes, recall)
		if nd := g.Node(rv.Node); nd != nil {
			rv.NodeID, rv.Node = rv.Node, nd.Cfg.Name
		}
		rv.Icon = runIcon(status)
		switch rv.Icon {
		case "ok":
			cp.OKRuns++
		case "failed", "cancelled":
			cp.BadRuns++
		}
		if cp.Agent == "" {
			cp.Agent = rv.Agent
		}
		cp.Runs = append(cp.Runs, rv)
	}
	rows.Close()
	if !cp.Running {
		cp.Agent = ""
		if len(cp.Runs) > 0 {
			cp.Agent = cp.Runs[0].Agent
		}
	}
	var ev envVM
	if err := w.DB.QueryRow(ctx, `SELECT e.name, r.mode, ev.image_ref, ev.image_digest, r.container_name, h.name||' '||h.version FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.envs e ON e.id=ev.env_id JOIN ao.harness_versions h ON h.id=r.harness_version_id WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 1`, cardID).
		Scan(&ev.Name, &ev.Mode, &ev.Image, &ev.Digest, &ev.Container, &ev.Harness); err == nil {
		if i := strings.IndexByte(ev.Image, '@'); i >= 0 {
			ev.Image = ev.Image[:i]
		}
		if i := strings.LastIndexByte(ev.Image, '/'); i >= 0 {
			ev.Image = ev.Image[i+1:]
		}
		if len(ev.Image) > 40 {
			ev.Image = ev.Image[:40] + "…"
		}
		cp.Env = &ev
	}
	// attachments, and the screenshots a tester attached as its visitor evidence (pkg/visitor): shown on the card for the reviewer and the owner
	frows, err := w.DB.Query(ctx, `SELECT a.sha256, a.file_name, a.mime FROM ao.evidence e JOIN ao.artifacts a ON a.id=e.artifact_id WHERE e.card_id=$1 AND e.kind IN ('attachment','screenshot') ORDER BY e.id`, cardID)
	if err != nil {
		return nil, err
	}
	for frows.Next() {
		var f fileVM
		var mime string
		frows.Scan(&f.SHA, &f.Name, &mime)
		f.Image = isImage(mime)
		cp.Files = append(cp.Files, f)
	}
	frows.Close()
	// links, both ways: the card this one was filed from, and the cards filed from it (an idea, a subtask)
	var from linkVM
	if err := w.DB.QueryRow(ctx, `SELECT p.prefix||'-'||f.no, f.title, f.stage_key FROM ao.cards c JOIN ao.cards f ON f.id=c.linked_from_card_id JOIN ao.projects p ON p.id=f.project_id WHERE c.id=$1`, cardID).
		Scan(&from.Key, &from.Title, &from.Stage); err == nil {
		cp.From = &from
	} else if err != pgx.ErrNoRows {
		return nil, err
	}
	lrows, err := w.DB.Query(ctx, `SELECT p.prefix||'-'||l.no, l.title, l.stage_key, l.parent_card_id IS NOT NULL FROM ao.cards l JOIN ao.projects p ON p.id=l.project_id WHERE l.linked_from_card_id=$1 ORDER BY l.id`, cardID)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var l linkVM
		lrows.Scan(&l.Key, &l.Title, &l.Stage, &l.Subtask)
		if si, ok := g.StageByKey(l.Stage); ok { // the linked card's stage by its name in this card's workflow (a linked card is in the same project)
			l.Stage = si.Name
		}
		cp.Links = append(cp.Links, l)
	}
	lrows.Close()
	// activity
	arows, err := w.DB.Query(ctx, activitySQL+` ORDER BY h.id`, cardID)
	if err != nil {
		return nil, err
	}
	for arows.Next() {
		av, at, action, prev := scanActivity(arows)
		cp.Activity = append(cp.Activity, w.activityRow(av, at, action, prev))
		cp.LastHist = av.ID
	}
	arows.Close()
	cp.Activity = collapseRepeats(cp.Activity)
	cp.Side = w.Core.Sections(ctx, core.SlotCardSide, u, key) // the live panel redraws these; SlotCardMain draws in showCard, with the full page only
	return cp, nil
}

func parseRounds(b []byte) map[string]int {
	m := map[string]int{}
	for _, kv := range strings.Split(strings.Trim(string(b), "{} "), ",") {
		if i := strings.IndexByte(kv, ':'); i > 0 {
			var n int
			fmt.Sscanf(strings.TrimSpace(kv[i+1:]), "%d", &n)
			m[strings.Trim(strings.TrimSpace(kv[:i]), `"`)] = n
		}
	}
	return m
}

func iconPath(name string) string { return string(core.IconPath(name)) }

func isImage(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

func (w *W) cardPage(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	cp, err := w.cardData(r, u, key)
	w.showCard(wr, r, u, cp, err, "", "", 200)
}

func (w *W) showCard(wr http.ResponseWriter, r *http.Request, u *core.User, cp *cardPage, err error, refusal, ok string, status int) {
	if err == pgx.ErrNoRows || (err == nil && cp == nil) {
		notFound(wr)
		return
	} else if err != nil {
		http.Error(wr, err.Error(), 500)
		return
	}
	cp.Refusal, cp.Okmsg = refusal, ok
	q := r.URL.Query()
	cp.SendBack = q.Get("sendback")
	cp.RestoreOpen = cp.CanRestore && q.Get("restore") == "1"
	cp.Editing = q.Get("edit") == "1"
	cp.Main = w.Core.Sections(r.Context(), core.SlotCardMain, u, cp.Key)
	crumbs := []core.Crumb{{Label: cp.Slug, Href: "/board/" + cp.Slug}, {Label: cp.Key + " " + cp.Title}}
	if status == 0 {
		status = 200
	}
	w.Core.Render(wr, r, u, status, core.Page{Title: cp.Key, Crumbs: crumbs, Body: w.render("card_page", cp)})
}

// ---- card actions: plain forms, answered by a redirect back to the card (a refusal shows the card page with the words) ----

func (w *W) afterAction(wr http.ResponseWriter, r *http.Request, u *core.User, key string, err error, okmsg string) {
	if err == nil {
		http.Redirect(wr, r, "/card/"+key, http.StatusSeeOther)
		return
	}
	code := 409
	text := err.Error()
	if rf, ok := err.(contract.Refusal); ok {
		code, text = rf.Code, rf.Text
	} else if _, ok := err.(store.ErrInput); ok {
		code = 422
	} else {
		code = 500
	}
	cp, derr := w.cardData(r, u, key)
	w.showCard(wr, r, u, cp, derr, text, "", code)
}

func (w *W) cardMove(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	id, _, ok := w.cardRef(r, key)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	_, err := w.apply(r, u, contract.Command{Kind: "move", Card: id, ToStage: r.PostForm.Get("to"), Reason: strings.TrimSpace(r.PostForm.Get("reason"))}, r.PostForm.Get("cmd"))
	if rf, ok := err.(contract.Refusal); ok && rf == contract.ErrBlockedNeedsReason { // ask for it on the card page, in place
		cp, derr := w.cardData(r, u, key)
		if cp != nil {
			cp.AskReason, cp.Cmd = true, randID()
			if r.PostForm.Has("reason") {
				cp.Refusal = "Write why the card is blocked first."
			}
		}
		w.showCard(wr, r, u, cp, derr, cpRefusal(cp), "", 200)
		return
	}
	w.afterAction(wr, r, u, key, err, "")
}

func (w *W) cardGate(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	id, _, ok := w.cardRef(r, key)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	act := r.PostForm.Get("action")
	if act != "approve" && act != "send_back" {
		http.Error(wr, "bad action", 400)
		return
	}
	round := -1
	if v := r.PostForm.Get("round"); v != "" {
		round = atoi(v)
	}
	_, err := w.apply(r, u, contract.Command{Kind: act, Card: id, Node: r.PostForm.Get("node"), Placement: atoi(r.PostForm.Get("placement")), Round: round, Visit: atoi(r.PostForm.Get("visit")), Item: int64(atoi(r.PostForm.Get("item"))), Reason: strings.TrimSpace(r.PostForm.Get("reason"))}, r.PostForm.Get("cmd"))
	w.afterAction(wr, r, u, key, err, "")
}

func (w *W) cardCmd(kind string) func(http.ResponseWriter, *http.Request, *core.User) {
	return func(wr http.ResponseWriter, r *http.Request, u *core.User) {
		key := r.PathValue("key")
		id, _, ok := w.cardRef(r, key)
		if !ok {
			notFound(wr)
			return
		}
		r.ParseForm()
		_, err := w.apply(r, u, contract.Command{Kind: kind, Card: id}, r.PostForm.Get("cmd"))
		w.afterAction(wr, r, u, key, err, "")
	}
}

// restorePoints lists the done restore points of the card's placement, the newest of each kind, with what restoring each one undoes (design 4.6, the two points).
func (w *W) restorePoints(r *http.Request, cardID int64) []restoreVM {
	words := []restoreVM{
		{Point: "start", Label: "the point before Implement", What: "Undoes everything this card wrote on the target."},
		{Point: "gate", Label: "the point at the publish gate", What: "Undoes only what changed after the gate, such as the publish itself."},
	}
	var out []restoreVM
	for _, v := range words {
		var taken time.Time
		err := w.DB.QueryRow(r.Context(), `SELECT e.ended_at FROM ao.effects e JOIN ao.cards c ON c.id=e.card_id JOIN ao.projects p ON p.id=c.project_id
			WHERE e.card_id=$1 AND e.kind='restore_point' AND e.status='done' AND e.ended_at IS NOT NULL AND starts_with(e.key, 'restore:'||p.slug||':card:'||c.uid||':p'||c.placement_seq||':') AND e.`+engine.RestorePointKinds[v.Point]+`
			ORDER BY e.ended_at DESC LIMIT 1`, cardID).Scan(&taken)
		if err == nil {
			v.Taken = ago(taken)
			out = append(out, v)
		}
	}
	return out
}

func (w *W) cardRestore(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	id, _, ok := w.cardRef(r, key)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	_, err := w.apply(r, u, contract.Command{Kind: "restore", Card: id, Option: r.PostForm.Get("point")}, r.PostForm.Get("cmd"))
	w.afterAction(wr, r, u, key, err, "")
}

func (w *W) cardComment(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	if _, _, ok := w.cardRef(r, key); !ok {
		notFound(wr)
		return
	}
	if u.MoveRole() == "" {
		w.afterAction(wr, r, u, key, contract.Refuse(403, "you may not comment"), "")
		return
	}
	r.Body = http.MaxBytesReader(wr, r.Body, 40<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		http.Error(wr, "bad form", 400)
		return
	}
	var err error
	text := strings.TrimSpace(r.FormValue("text"))
	var files = r.MultipartForm.File["file"]
	if text == "" && len(files) == 0 {
		err = store.ErrInput("Write a comment or attach a file first.")
	}
	if err == nil {
		err = w.checkFiles(files) // limits first: a bad file must not leave the comment half written
	}
	if err == nil && text != "" {
		err = w.Cards.Comment(r.Context(), key, text, contract.ActorID(u.ID))
	}
	for _, fh := range files {
		if err != nil {
			break
		}
		f, ferr := fh.Open()
		if ferr != nil {
			continue
		}
		_, err = w.Cards.Attach(r.Context(), key, fh.Filename, fh.Header.Get("Content-Type"), f, contract.ActorID(u.ID))
		f.Close()
	}
	w.afterAction(wr, r, u, key, err, "")
}

func (w *W) cardEdit(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	r.ParseForm()
	var err error = contract.Refuse(403, "you may not edit cards")
	if u.MoveRole() != "" {
		var scope *string // a form without the field leaves the scope as it is
		if r.PostForm.Has("scope") {
			scope = scopeToSave(r.PostForm.Get("scope"), r.PostForm.Get("scope_loaded"))
		}
		err = w.Cards.Edit(r.Context(), key, r.PostForm.Get("title"), r.PostForm.Get("body"), scope, contract.ActorID(u.ID))
	}
	w.afterAction(wr, r, u, key, err, "")
}

func (w *W) cardPriority(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	r.ParseForm()
	var err error = contract.Refuse(403, "you may not change cards")
	if u.MoveRole() != "" {
		err = w.Cards.SetPriority(r.Context(), key, r.PostForm.Get("priority"), contract.ActorID(u.ID))
	}
	w.afterAction(wr, r, u, key, err, "")
}

// cardCriteria is the owner's criteria table: one POST, the op field says which edit (add, edit, up, down, delete) or grade (pass, fail, clear).
func (w *W) cardCriteria(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	r.ParseForm()
	var err error = contract.Refuse(403, "you may not change cards")
	if u.MoveRole() != "" {
		f, by, ctx := r.PostForm, contract.ActorID(u.ID), r.Context()
		switch op := f.Get("op"); op {
		case "add":
			err = w.Cards.AddCriterion(ctx, key, f.Get("text"), by)
		case "edit":
			err = w.Cards.EditCriterion(ctx, key, f.Get("id"), f.Get("text"), by)
		case "up", "down":
			err = w.Cards.MoveCriterion(ctx, key, f.Get("id"), op, by)
		case "delete":
			err = w.Cards.DeleteCriterion(ctx, key, f.Get("id"), by)
		case "restore":
			v, perr := strconv.ParseInt(f.Get("version"), 10, 64)
			if perr != nil {
				err = store.ErrInput("Choose a version to restore.")
			} else {
				err = w.Cards.RestoreCriterion(ctx, key, v, by)
			}
		case "pass", "fail", "clear":
			err = w.Cards.GradeCriterion(ctx, key, f.Get("id"), op, by)
		default:
			err = store.ErrInput("Choose add, edit, move, delete or a grade.")
		}
		if id, _, ok := w.cardRef(r, key); err == nil && ok && u.CanDecide() {
			if node, place, hold := w.doneHold(r, id); hold { // the card waits for these grades in front of Done (fn-must M2): it looks again now, and is Done when every one has passed
				_, err = w.apply(r, u, contract.Command{Kind: "approve", Card: id, Node: node, Placement: place, Round: -1}, "")
			}
		}
	}
	w.afterAction(wr, r, u, key, err, "")
}

func cpRefusal(cp *cardPage) string {
	if cp == nil {
		return ""
	}
	return cp.Refusal
}

var pullURL = regexp.MustCompile(`https?://[^\s/]+(?:/[^\s/]+)*?/pulls?/(\d+)`)

// plainPull is s as text with each pull request address read as "pull request N" (the board card, where a link has no room); linkPull is the same words as a link.
func plainPull(s string) string { return pullURL.ReplaceAllString(s, "pull request $1") }

// linkPull is s as HTML: escaped, with each pull request address (the engine writes it into the waiting reason: "Waiting for the checks of <address> to pass.") as a link
// that reads "pull request N". The address itself is a fact for the link, not for the owner's eyes.
func linkPull(s string) template.HTML {
	var b strings.Builder
	last := 0
	for _, m := range pullURL.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(html.EscapeString(s[last:m[0]]))
		fmt.Fprintf(&b, `<a class="link" href="%s" rel="noopener">pull request %s</a>`, html.EscapeString(s[m[0]:m[1]]), s[m[2]:m[3]])
		last = m[1]
	}
	b.WriteString(html.EscapeString(s[last:]))
	return template.HTML(b.String())
}
