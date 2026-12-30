package work

import (
	"errors"
	"html/template"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/richtext"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
)

type chip struct {
	Icon        template.HTML
	Text, Class string
	Title       string
}

type cardVM struct {
	Without, WithoutTitle                  string // the label of a card that runs without steps (PAR-56)
	Key, Title, Desc, Agent, Presence, Upd string
	After                                  string // a card of the Backlog that comes after others (PAR-225): "after PAR-N"
	ActHref, ActText                       string // the open Inbox item that waits on the owner: where to click to decide or answer it
	FixHref, FixText, Cmd                  string // a blocked card: where its reason is fixed, and the id of the tile's Re-run command
	StartTo                                string // a Qualified or kept card its viewer may move: the first working stage, where the tile's Start takes it (Cmd is that command's id)
	Live, Blocked, Answered, High          bool   // High: drawn beside the key; Answered: a Blocked card whose agent question the owner has answered since it blocked; only Re-run continues it
	Chips                                  []chip
	Tags                                   []tagChip
	id                                     int64
	col                                    string
	list                                   string
	state                                  string
}

type colVM struct {
	Key, Name, Icon, Slug, Gate, GateTitle string
	Owners                                 []string
	Cards, Qualified, Later                []cardVM
	Backlog, Done, Rail                    bool
	BoardEmpty                             bool // the project has no card in any column: the Backlog offers a first one
	Closed                                 int  // the Backlog's closed cards, which have no tile
}

type pill struct {
	Key, Label string
	Href       string
	N          int
	On         bool
}

type boardVM struct {
	Slug           string
	Pills          []pill
	Working        int
	Cols           []colVM
	Refusal, Okmsg string
	Scope, Tag     string // Tag is the address's tag filter as given
	Here           string // this board's own address, scope and tag kept
	Tags           tagRow
	Elsewhere      []elsewhere // owner items this board shows no tile for: other projects' cards, and items with no card
	More           int         // how many more there are than Elsewhere names (a link to the Inbox)
	OOB            bool        // set for the live push: the pills and the strip are sent as out-of-band swaps
	AskReason      *reasonVM   // set when a card was dropped on Blocked with no reason: the board comes back with the question
}

type reasonVM struct{ Key, To, Cmd, Slug, Scope, Tag string }

func (w *W) boardIndex(wr http.ResponseWriter, r *http.Request, u *core.User) {
	slug := ""
	if c, err := r.Cookie("aolast"); err == nil {
		slug = c.Value
	}
	if _, ok := w.project(r, slug); !ok {
		ps := w.projects(r)
		if u.CanDecide() { // setting Paranoia up is the owner's: until it is done the owner's landing page says what to do next
			var need store.SetupNeeds
			if listed, err := store.ListedProjects(r.Context(), w.DB); err != nil {
				need.Tools = true // cannot tell: needed, as ToolServersNeeded says of a workflow it cannot read
			} else {
				for _, p := range listed {
					need.Tools = need.Tools || wfbind.ToolServersNeeded(r.Context(), w.DB, p.Slug)
				}
			}
			items, err := store.SetupStateFor(r.Context(), w.DB, need)
			if err != nil {
				http.Error(wr, err.Error(), 500)
				return
			}
			if len(ps) == 0 || !store.SetupDone(items) {
				w.Core.Render(wr, r, u, 200, core.Page{Title: "Set up Paranoia", Crumbs: []core.Crumb{{Label: "Set up"}}, Body: w.render("setup_next", map[string]any{"Items": items, "First": store.FirstOpen(items), "Projects": ps})})
				return
			}
		}
		if len(ps) == 0 {
			w.Core.Render(wr, r, u, 200, core.Page{Title: "Board", Crumbs: []core.Crumb{{Label: "Board"}}, Body: template.HTML(`<div class="center-empty">` + string(core.Icon("board")) + `<div>No projects yet.</div></div>`)})
			return
		}
		slug = ps[0].Slug
	}
	http.Redirect(wr, r, "/board/"+slug, http.StatusSeeOther)
}

// blockedFix is where a blocked card's tile sends the owner: the page its finding named (cards.blocked_fix, 0736); else the card's own default (defaultFix, the same function the card
// page uses); else a person's or an agent's block is dealt with on the card.
func blockedFix(key, slug, tag, href, label, reason string) (string, string) {
	if href != "" {
		return href, label
	}
	if h, l := defaultFix(tag, slug, reason); h != "" {
		return h, l
	}
	return "/card/" + key, "Open card"
}

// tileStart is where a Qualified or kept card's Start takes it, and the id of that command: the same move as Start on the card page, for a person who may move cards. Nothing when the
// workflow has no working stage.
func tileStart(u *core.User, g *graph.Graph) (to, cmd string) {
	if to, _ = firstWorking(g); to == "" || u.MoveRole() == "" {
		return "", ""
	}
	return to, randID()
}

// after is a card's waits in words, "" when it has none.
func after(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	return "after " + strings.Join(keys, " and ")
}

// boardOrder: the Backlog (the idle cards) by priority; every column newest first.
const boardOrder = `ORDER BY CASE WHEN c.state='idle' THEN ` + engine.PriorityRank + ` END DESC, c.id DESC`

// cardsOf reads the cards of a project for the board.
func (w *W) boardData(r *http.Request, u *core.User, p *projectRow, scope string) (*boardVM, error) {
	g, err := w.graphByID(r, p.WFV)
	if err != nil {
		return nil, err
	}
	rows, err := w.DB.Query(r.Context(), `SELECT p.prefix||'-'||c.no, c.title, c.body_md, c.stage_key, c.state, c.state_detail, c.priority, c.backlog_list, c.updated_at, c.blocked_tag, coalesce(c.engine_node,''), coalesce(c.blocked_fix->>'href',''), coalesce(c.blocked_fix->>'label',''), coalesce(c.step_choice::text,''), coalesce(c.workflow_version_id,0),
		coalesce((SELECT a.name FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id WHERE r.card_id=c.id ORDER BY r.id DESC LIMIT 1),''),
		EXISTS (SELECT 1 FROM ao.decisions d WHERE d.card_id=c.id AND d.kind='choice' AND d.status='decided' AND d.decided_at > coalesce((SELECT max(h.at) FROM ao.history h WHERE h.card_id=c.id AND h.action='card.blocked'), '-infinity')),
		c.id
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.backlog_list<>'closed' AND c.project_id=$1 `+boardOrder, p.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stageName := map[string]string{}
	for _, s := range g.Stages() {
		stageName[s.Key] = s.Name
	}
	bl, bk := g.Implicit["backlog"].Key, g.Implicit["blocked"].Key
	vm := &boardVM{Slug: p.Slug, Scope: scope, Tag: r.URL.Query().Get("tag")} // boardFilter reads them
	waits := map[string]ownerWait{}
	if u.CanDecide() { // what waits on the owner, and where to click, is for the person who may decide it; a member sees the board without it
		if waits, err = w.ownerWaits(r, p.ID); err != nil {
			return nil, err
		}
		vm.Elsewhere, vm.More = w.otherWaits(r, p.ID)
	} else if scope == "waiting" {
		vm.Scope = "all"
	}
	comesAfter, err := store.Waits(r.Context(), w.DB, p.ID, 0)
	if err != nil {
		return nil, err
	}
	var all []cardVM
	nWorking, nBlocked := 0, 0
	for rows.Next() {
		var id int64
		var key, title, body, stage, state, detail, prio, list, tag, node, agent, fixHref, fixText string
		var answered bool
		var choice string
		var wfv int64
		var t time.Time
		var tg *string
		if err := rows.Scan(&key, &title, &body, &stage, &state, &detail, &prio, &list, &t, &tg, &node, &fixHref, &fixText, &choice, &wfv, &agent, &answered, &id); err != nil {
			return nil, err
		}
		if tg != nil {
			tag = *tg
		}
		c := cardVM{id: id, Key: key, Title: title, Upd: ago(t), state: state, list: list, Agent: agent}
		if err := w.labelLeftOut(r, &c, g, choice, state, wfv); err != nil {
			return nil, err
		}
		switch state {
		case "idle":
			c.col, c.Desc, c.Agent = bl, firstLine(richtext.Line(firstLine(body, richtext.LineMax)), 110), ""
			c.StartTo, c.Cmd = tileStart(u, g)
			c.After = after(comesAfter[id])
		case "blocked":
			c.col = bk
			c.Blocked, c.Cmd, c.Answered = true, randID(), answered // answered: the owner's reply to the agent's question is on record, and the card stays Blocked until Re-run
			c.FixHref, c.FixText = blockedFix(key, p.Slug, tag, fixHref, fixText, detail)
			why := detail
			if naive.On("plant_chip_lie") { // soak plant: the reason on the card names no cause
				why = "blocked"
			}
			c.Chips = append(c.Chips, chip{Icon: core.Status("blocked", 12), Text: why, Class: "bad", Title: tag + ": " + detail})
			nBlocked++
		case "done":
			c.col = stage
			c.Desc = "Done"
		default:
			c.col = stage
			switch state {
			case "running":
				c.Live = true
				c.Presence = "working"
				c.Desc = stepLine(stepName(g, node), plainPull(detail))
				nWorking++
			case "waiting_gate":
				c.Live = naive.On("plant_board_lie") // soak plant: a card that waits for the owner is drawn as running
				c.Desc = stepLine(stepName(g, node), plainPull(stateText(state, detail)))
			default:
				c.Live = naive.On("plant_board_lie") && state == "waiting_slot" // soak plant (see waiting_gate): the same lie for the most common waiting state
				c.Desc = stepLine(stepName(g, node), plainPull(stateText(state, detail)))
			}
		}
		c.High = prio == "high"
		if wt, ok := waits[key]; ok {
			c.ActHref, c.ActText = wt.href(), wt.verb()
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	badges := w.Core.Badges(r.Context(), p.Slug) // other screens' chips (core.AddBadges)
	for i := range all {
		for _, b := range badges[all[i].Key] {
			all[i].Chips = append(all[i].Chips, chip{Text: b.Text, Class: b.Class, Title: b.Title})
		}
	}
	tagged, keep, err := w.boardFilter(r, u, p, vm, all, boardCounts{len(all), nWorking, len(waits), nBlocked})
	if err != nil {
		return nil, err
	}
	for _, s := range g.Stages() {
		col := colVM{Key: s.Key, Name: s.Name, Slug: p.Slug, Icon: s.Icon, Owners: s.Owners, Backlog: s.Kind == "backlog", Done: s.Kind == "done"}
		col.BoardEmpty = col.Backlog && len(all) == 0
		switch s.Kind {
		case "backlog":
			col.Icon = "backlog"
		case "blocked":
			col.Icon = "blocked"
		}
		col.Gate, col.GateTitle = g.StageGate(s)
		for _, c := range tagged {
			if c.col != s.Key || !keep(c) {
				continue
			}
			col.Cards = append(col.Cards, c)
			if col.Backlog {
				if c.list == "later" {
					col.Later = append(col.Later, c)
				} else {
					col.Qualified = append(col.Qualified, c)
				}
			}
		}
		// Done is sent twice, as a narrow rail and as a full column; the CSS shows one of them (body.done-open, set by the page's own script, and the phone width),
		// so opening and closing Done is the page's own state: no reload, and a refresh of the board by the server can never make the column disappear.
		if s.Kind == "done" {
			rail := col
			rail.Rail = true
			vm.Cols = append(vm.Cols, rail)
		}
		vm.Cols = append(vm.Cols, col)
	}
	return vm, w.countClosed(r.Context(), p.ID, vm)
}

// stepName is the name of the workflow step a card stands at (its engine node), "" when it stands at none.
func stepName(g *graph.Graph, node string) string {
	if n := g.Node(node); n != nil {
		return n.Cfg.Name
	}
	return ""
}

// stepLine is the one line a card shows for where it is: the step, then why it waits and on whom (the card's state detail, which names the party: "Waiting for you: ...").
func stepLine(step, why string) string {
	switch {
	case step == "":
		return why
	case why == "":
		return step
	}
	return step + " · " + why
}

func stateText(state, detail string) string {
	if detail != "" {
		return detail
	}
	return strings.ReplaceAll(strings.TrimPrefix(state, "waiting_"), "_", " ")
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len([]rune(s)) > n {
		s = string([]rune(s)[:n]) + "..."
	}
	return s
}

func (w *W) boardArea(r *http.Request, u *core.User, p *projectRow, refusal, ok string) (template.HTML, int, error) {
	a, err := w.boardAreaAsk(r, u, p, refusal, ok, nil)
	if err != nil {
		return "", 500, err
	}
	return a, 200, nil
}

func (w *W) boardAreaAsk(r *http.Request, u *core.User, p *projectRow, refusal, ok string, ask *reasonVM) (template.HTML, error) {
	scope := r.URL.Query().Get("scope")
	vm, err := w.boardData(r, u, p, scope)
	if err != nil {
		return "", err
	}
	vm.Refusal, vm.Okmsg, vm.AskReason = refusal, ok, ask
	return w.render("board_area", vm), nil
}

func (w *W) boardPage(wr http.ResponseWriter, r *http.Request, u *core.User) {
	p, ok := w.project(r, r.PathValue("slug"))
	if !ok {
		notFound(wr)
		return
	}
	http.SetCookie(wr, &http.Cookie{Name: "aolast", Value: p.Slug, Path: "/", MaxAge: 86400 * 365, SameSite: http.SameSiteLaxMode, HttpOnly: true})
	ok2 := ""
	if k := r.URL.Query().Get("added"); k != "" {
		ok2 = k + " added to Backlog."
	}
	area, _, err := w.boardArea(r, u, p, "", ok2)
	if err != nil {
		http.Error(wr, err.Error(), 500)
		return
	}
	crumbs := []core.Crumb{{Label: "Board", Href: "/board"}, {HTML: template.HTML(`<button class="row b" id="proj-pick" style="gap:4px" hx-get="/menu/projects" hx-target="#ov-root" hx-swap="innerHTML">` + template.HTMLEscapeString(p.Slug) + string(core.Icon("chevd")) + `</button>`)}}
	actions, err := w.workflowLink(r, p.Slug)
	if err != nil {
		http.Error(wr, err.Error(), 500)
		return
	}
	w.Core.Render(wr, r, u, 200, core.Page{Title: "Board " + p.Slug, Crumbs: crumbs, Actions: actions, BodyClass: "", Body: template.HTML(`<div class="withp board-p">`) + area + template.HTML(`</div>`)})
}

// workflowLink is the board's way to the workflow its cards run: the project's own copy, which carries the same name as its template.
func (w *W) workflowLink(r *http.Request, slug string) (template.HTML, error) {
	h, err := store.ProjectHeadOf(r.Context(), w.DB, slug)
	if err != nil {
		return "", err
	}
	label := slug + "'s own workflow"
	if from, _, _ := strings.Cut(h.From, " "); from != "" {
		label += ", copied from " + from
	}
	return template.HTML(`<a class="btn btn-sm btn-outline-secondary" id="board-workflow" href="/workflows/`+template.HTMLEscapeString(url.PathEscape(h.Workflow))+`">`) + core.Icon("flow") + template.HTML(`<span>`+template.HTMLEscapeString(label)+`</span></a>`), nil
}

// boardMove is the drag: a move command through the engine. The answer is the whole board area, so a refused card jumps back (409 carries the same page with the message).
func (w *W) boardMove(wr http.ResponseWriter, r *http.Request, u *core.User) {
	p, ok := w.project(r, r.PathValue("slug"))
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	key, to, list := r.PostForm.Get("card"), r.PostForm.Get("to"), r.PostForm.Get("list")
	id, project, ok := w.cardRef(r, key)
	if !ok || project != p.ID {
		http.Error(wr, "no such card in this project", 404)
		return
	}
	var msg, refusal string
	var ask *reasonVM
	status := 200
	if list != "" && to == "" { // between Qualified and Keep for later
		if err := w.Cards.SetList(r.Context(), key, list, contract.ActorID(u.ID), u.MoveRole()); err != nil {
			refusal, status = err.Error(), 409
			if rf, isRf := err.(contract.Refusal); isRf {
				refusal, status = rf.Text, rf.Code
			}
		}
	} else {
		res, err := w.apply(r, u, contract.Command{Kind: "move", Card: id, ToStage: to, Reason: strings.TrimSpace(r.PostForm.Get("reason"))}, r.PostForm.Get("cmd"))
		if rf, isRf := err.(contract.Refusal); isRf && rf == contract.ErrBlockedNeedsReason {
			ask = &reasonVM{Key: key, To: to, Cmd: randID(), Slug: p.Slug, Scope: r.PostForm.Get("scope"), Tag: r.PostForm.Get("tag")}
			if r.PostForm.Has("reason") {
				refusal = "Write why the card is blocked first."
			}
			status = 200
		} else if isRf {
			refusal, status = rf.Text, rf.Code
		} else if err != nil {
			refusal, status = err.Error(), 500
		} else {
			msg = key + " " + res.Message + "."
			if list != "" {
				w.Cards.SetList(r.Context(), key, list, contract.ActorID(u.ID), u.MoveRole())
			}
		}
	}
	q := r.URL.Query()
	q.Set("scope", r.PostForm.Get("scope"))
	q.Set("tag", r.PostForm.Get("tag"))
	r.URL.RawQuery = q.Encode()
	area, err := w.boardAreaAsk(r, u, p, refusal, msg, ask)
	if err != nil {
		http.Error(wr, err.Error(), 500)
		return
	}
	if status == 0 {
		status = 409
	}
	w.Core.Plain(wr, status, area)
}

// ---- new card ----

type dlgVM struct {
	Error, Title, Body, Scope, Project, List string
	Criteria                                 string // the criteria typed in the dialog, one per line
	Projects                                 []projectRow
	Tags                                     []string  // the tags typed in the dialog
	Names                                    []tagList // the tag names each project has, offered while typing
}

type tagList struct {
	Slug  string
	Names []string
}

// newCardForm draws the dialog, with a project chosen and the tag names to offer.
func (w *W) newCardForm(r *http.Request, d dlgVM) template.HTML {
	if !slices.ContainsFunc(d.Projects, func(p projectRow) bool { return p.Slug == d.Project }) && len(d.Projects) > 0 {
		d.Project = d.Projects[0].Slug
	}
	for _, p := range d.Projects {
		names, err := store.ProjectTags(r.Context(), w.DB, p.ID)
		if err != nil {
			names = nil // nothing is offered; a name can still be typed
		}
		d.Names = append(d.Names, tagList{p.Slug, store.TagNames(names)})
	}
	return w.render("newcard", d)
}

func (w *W) newCardDialog(wr http.ResponseWriter, r *http.Request, u *core.User) {
	d := dlgVM{Project: r.URL.Query().Get("project"), Projects: w.projects(r)}
	if d.Project == "" {
		if c, err := r.Cookie("aolast"); err == nil {
			d.Project = c.Value
		}
	}
	w.Core.Plain(wr, 200, w.newCardForm(r, d))
}

func (w *W) newCard(wr http.ResponseWriter, r *http.Request, u *core.User) {
	if u.MoveRole() == "" {
		http.Error(wr, "you may not add cards", 403)
		return
	}
	r.Body = http.MaxBytesReader(wr, r.Body, 40<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) { // a form without files may be sent plain
		http.Error(wr, "bad form", 400)
		return
	}
	d := dlgVM{Title: r.FormValue("title"), Body: r.FormValue("body"), Scope: strings.ReplaceAll(r.FormValue("scope"), "\r\n", "\n"), Project: r.FormValue("project"), List: r.FormValue("list"), Projects: w.projects(r)}
	d.Criteria = strings.ReplaceAll(r.FormValue("criteria"), "\r\n", "\n")
	d.Tags = typedTags(r.Form["tag"])
	if r.MultipartForm != nil { // limits first: a bad file must not leave a card behind
		if cerr := w.checkFiles(r.MultipartForm.File["file"]); cerr != nil {
			d.Error = cerr.Error()
			w.Core.Plain(wr, 422, w.newCardForm(r, d))
			return
		}
	}
	if d.List != "later" && strings.TrimSpace(d.Criteria) == "" { // the form's required, said by the server too; only Keep for later takes a card with none
		d.Error = "Add at least one acceptance criterion, or keep the card for later."
		w.Core.Plain(wr, 422, w.newCardForm(r, d))
		return
	}
	key, err := w.Cards.CreateCard(r.Context(), store.NewCard{Project: d.Project, Title: d.Title, Body: d.Body, Scope: d.Scope, Criteria: strings.Split(d.Criteria, "\n"), List: d.List, Tags: d.Tags, By: contract.ActorID(u.ID)})
	if err == nil && r.MultipartForm != nil {
		for _, fh := range r.MultipartForm.File["file"] {
			f, ferr := fh.Open()
			if ferr != nil {
				continue
			}
			_, err = w.Cards.Attach(r.Context(), key, fh.Filename, fh.Header.Get("Content-Type"), f, contract.ActorID(u.ID))
			f.Close()
			if err != nil {
				break
			}
		}
	}
	if err != nil {
		if _, isInput := err.(store.ErrInput); isInput {
			d.Error = err.Error()
			w.Core.Plain(wr, 422, w.newCardForm(r, d))
			return
		}
		http.Error(wr, err.Error(), 500)
		return
	}
	dest := "/board/" + d.Project + "?added=" + key
	if r.Header.Get("HX-Request") != "" {
		wr.Header().Set("HX-Redirect", dest)
		wr.WriteHeader(200)
		return
	}
	http.Redirect(wr, r, dest, http.StatusSeeOther)
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func (w *W) projMenu(wr http.ResponseWriter, r *http.Request, u *core.User) {
	w.Core.Plain(wr, 200, w.render("projmenu", w.projects(r)))
}

// checkFiles applies the server's size and type limits to every uploaded file before anything is written.
func (w *W) checkFiles(files []*multipart.FileHeader) error {
	for _, fh := range files {
		head := make([]byte, 512)
		n := 0
		if f, err := fh.Open(); err == nil {
			n, _ = io.ReadFull(f, head)
			f.Close()
		}
		if err := w.Cards.CheckUpload(fh.Filename, fh.Size, head[:n]); err != nil {
			return err
		}
	}
	return nil
}
