package work

import (
	"html/template"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

type inboxRow struct {
	ID                    int64
	Title, Sub, Who, When string
	Icon, Href            string
	Unread, On            bool
	At                    time.Time
}

type inboxItem struct {
	ID                                          int64
	Title, Who, When, Body, Card, Project, Kind string
	Done, CanRerun, CanDecide, Grade            bool // Grade: the approval is the wait in front of Done for the acceptance criteria (graded on the card page)
	Cmd, Refusal                                string
	ImageNote                                   string  // a failure on a missing program: a Re-run on the same image meets the same gap ("" once the image changed)
	FixHref, FixText                            string  // a failure notice: the page that fixes what it reports (the card's recorded fix, else the default every stop shares)
	Pane                                        *paneVM // an open gate, question or decision
}

type inboxPills struct {
	Key, Label string
	N          int
	On, Show   bool
}

type inboxVM struct {
	Table   core.Table // the list, in the shared table
	Pills   []inboxPills
	Filter  string
	Item    *inboxItem
	AnyOpen bool
}

func shortAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return strconvI(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconvI(int(d.Hours())) + "h"
	}
	return strconvI(int(d.Hours()/24)) + "d"
}

// agoWords is how long ago a thing happened, as a sentence part: "just now", "3m ago", "5h ago", "2d ago" (the list uses the short form alone).
func agoWords(t time.Time) string {
	if s := shortAgo(t); s != "now" {
		return s + " ago"
	}
	return "just now"
}

func strconvI(n int) string { return template.HTMLEscapeString(strings.TrimSpace(itoa(n))) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func kindOf(f string) string {
	switch f {
	case "approval", "question", "failure":
		return f
	}
	return ""
}

// inboxTableRow is one Inbox item as a row of the shared table: the whole row opens the item.
func (w *W) inboxTableRow(ir inboxRow) core.Row {
	cls := "ili"
	if ir.On {
		cls += " on"
	}
	when := core.Text(ir.When)
	when.Sort = strconv.FormatInt(ir.At.Unix(), 10)
	return core.Row{ID: itoa(int(ir.ID)), Class: cls, Go: ir.Href, Cells: []core.Cell{{HTML: w.render("inbox_item", ir), Sort: ir.Title}, {HTML: core.Avatar(ir.Who, "m", ""), Sort: ir.Who}, when}}
}

// waitingCalls are the sessions with a held call that waits for this owner's Do it, newest first: each row opens the session, where it is decided. They are not inbox items: nothing
// archives or reads them, the next-item jump does not count them, and their row id is no number.
func (w *W) waitingCalls(r *http.Request, u *core.User) ([]core.Row, error) {
	if !u.CanDecide() {
		return nil, nil
	}
	rows, err := w.DB.Query(r.Context(), `SELECT w.chat_id, a.name, ch.title, w.n, w.at FROM (SELECT p.chat_id, count(*) n, max(p.created_at) at FROM `+core.WaitingCallSQL+` GROUP BY p.chat_id) w
		JOIN ao.chats ch ON ch.id=w.chat_id JOIN ao.agents a ON a.id=ch.agent_id ORDER BY w.at DESC, w.chat_id DESC`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Row
	for rows.Next() {
		var chat int64
		var n int
		var title string
		var ir inboxRow
		if err := rows.Scan(&chat, &ir.Who, &title, &n, &ir.At); err != nil {
			return nil, err
		}
		ir.Title, ir.Sub = "A call waits for your Do it", title
		if n > 1 {
			ir.Title = itoa(n) + " calls wait for your Do it"
		}
		ir.Href, ir.Icon, ir.When = "/chat/"+ir.Who+"/"+strconv.FormatInt(chat, 10), "waiting", shortAgo(ir.At)
		row := w.inboxTableRow(ir)
		row.ID = "call-" + strconv.FormatInt(chat, 10)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (w *W) inboxData(r *http.Request, u *core.User, f string, selected string) (*inboxVM, error) {
	vm := &inboxVM{Filter: kindOf(f)}
	vm.Table = core.Table{Key: "inbox", RowKey: "item", Empty: "Nothing here.", Columns: []core.Column{{Key: "item", Label: "Item", Sortable: true}, {Key: "from", Label: "From", Sortable: true}, {Key: "when", Label: "When", Sortable: true, Class: "r"}}}
	rows, err := w.DB.Query(r.Context(), `SELECT i.id, i.kind, i.title, i.sub, i.unread, i.created_at, a.name FROM ao.inbox_items i JOIN ao.actors a ON a.id=i.from_actor WHERE `+core.InboxListSQL+` ORDER BY i.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	calls, err := w.waitingCalls(r, u)
	if err != nil {
		return nil, err
	}
	counts["approval"], vm.AnyOpen = len(calls), len(calls) > 0
	if vm.Filter == "" || vm.Filter == "approval" {
		vm.Table.Rows = calls
	}
	for rows.Next() {
		var ir inboxRow
		var kind string
		if err := rows.Scan(&ir.ID, &kind, &ir.Title, &ir.Sub, &ir.Unread, &ir.At, &ir.Who); err != nil {
			return nil, err
		}
		group := kind
		if kind == "decision" { // a question of the engine is a question for the owner: it lives under Ask, like the agents' questions
			group = "question"
		}
		counts[group]++
		vm.AnyOpen = true
		if naive.On("plant_inbox_lie") && ir.ID%3 == 0 { // soak plant: some open items are not shown
			continue
		}
		if vm.Filter != "" && group != vm.Filter {
			continue
		}
		ir.When = shortAgo(ir.At)
		ir.On = selected == itoa(int(ir.ID))
		switch kind {
		case "approval":
			ir.Icon = "waiting"
		case "question", "decision":
			ir.Icon = "todo"
		default:
			ir.Icon = "failed"
		}
		ir.Href = "/inbox/" + itoa(int(ir.ID)) + "?f=" + vm.Filter
		vm.Table.Rows = append(vm.Table.Rows, w.inboxTableRow(ir))
	}
	tot := counts["approval"] + counts["question"] + counts["failure"]
	vm.Pills = []inboxPills{{"", "All", tot, vm.Filter == "", false}, {"approval", "Approve", counts["approval"], vm.Filter == "approval", true}, {"question", "Ask", counts["question"], vm.Filter == "question", true}, {"failure", "Failed", counts["failure"], vm.Filter == "failure", true}}
	return vm, nil
}

func (w *W) inboxItemData(r *http.Request, u *core.User, id string) (*inboxItem, error) {
	var it inboxItem
	var status string
	var at time.Time
	var cardID *int64
	err := w.DB.QueryRow(r.Context(), `SELECT i.id, i.kind, i.title, i.body, i.status, i.created_at, a.name, i.card_id,
		coalesce((SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),''),
		coalesce((SELECT p.slug FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),'')
		FROM ao.inbox_items i JOIN ao.actors a ON a.id=i.from_actor WHERE i.id=$1::bigint`, id).Scan(&it.ID, &it.Kind, &it.Title, &it.Body, &status, &at, &it.Who, &cardID, &it.Card, &it.Project)
	if err != nil {
		return nil, err
	}
	it.When = agoWords(at)
	it.CanDecide = u.CanDecide()
	it.Done = status != "open"
	it.Cmd = "inbox" + id
	if cardID != nil && it.Kind == "approval" && !it.Done {
		_, _, it.Grade = w.doneHold(r, *cardID)
	}
	if cardID != nil && it.Kind == "failure" && !it.Done {
		var st string
		w.DB.QueryRow(r.Context(), `SELECT state FROM ao.cards WHERE id=$1`, *cardID).Scan(&st)
		if it.CanRerun = st == "blocked"; it.CanRerun { // a card that moved on has no stop left to fix
			it.FixHref, it.FixText = w.noticeFix(r, *cardID, it.Body)
			if blockfix.IsImageRecipe(it.FixHref) {
				it.ImageNote = blockfix.SameImageNote(store.ImageChangedSinceCardRun(r.Context(), w.DB, *cardID))
			}
		}
	}
	if !it.Done && !it.Grade {
		if it.Pane, err = w.pane(r, u, it.ID); err != nil {
			return nil, err
		}
	}
	return &it, nil
}

// noticeFix is where a failure notice sends the owner: the page the card's block recorded, else the default fix of a stop (defaultFix), the same two the card page and its tile use.
func (w *W) noticeFix(r *http.Request, cardID int64, body string) (href, label string) {
	var detail, slug string
	var tag *string
	if w.DB.QueryRow(r.Context(), `SELECT coalesce(c.blocked_fix->>'href',''), coalesce(c.blocked_fix->>'label',''), c.state_detail, p.slug, c.blocked_tag FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, cardID).Scan(&href, &label, &detail, &slug, &tag) != nil {
		return "", ""
	}
	if href != "" {
		return href, label
	}
	t := ""
	if tag != nil {
		t = *tag
	}
	return defaultFix(t, slug, detail+" "+body)
}

func (w *W) inboxPage(wr http.ResponseWriter, r *http.Request, u *core.User) {
	id := r.PathValue("id")
	vm, err := w.inboxData(r, u, r.URL.Query().Get("f"), id)
	if err != nil {
		http.Error(wr, err.Error(), 500)
		return
	}
	status := 200
	if id != "" {
		it, err := w.inboxItemData(r, u, id)
		if err == pgx.ErrNoRows {
			notFound(wr)
			return
		} else if err != nil {
			http.Error(wr, err.Error(), 500)
			return
		}
		vm.Item = it
		w.DB.Exec(r.Context(), `UPDATE ao.inbox_items SET unread=false WHERE id=$1::bigint AND unread`, id)
	}
	w.Core.Render(wr, r, u, status, core.Page{Title: "Inbox", Crumbs: []core.Crumb{{Label: "Inbox"}}, Count: countRows(vm), Body: w.render("inbox_page", vm)})
}

func countRows(vm *inboxVM) int {
	if len(vm.Pills) > 0 {
		return vm.Pills[0].N
	}
	return 0
}

// item loads what an action on an inbox item needs: the card key, its id and the gate node.
func (w *W) inboxTarget(r *http.Request, id string) (cardID int64, key, node string, placement int, ok bool) {
	var cid *int64
	var n *string
	err := w.DB.QueryRow(r.Context(), `SELECT i.card_id, i.gate_node_id, coalesce((SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),''), coalesce((SELECT c.placement_seq FROM ao.cards c WHERE c.id=i.card_id),0) FROM ao.inbox_items i WHERE i.id=$1::bigint`, id).Scan(&cid, &n, &key, &placement)
	if err != nil || cid == nil {
		return
	}
	if n != nil {
		node = *n
	}
	return *cid, key, node, placement, true
}

func (w *W) inboxFail(wr http.ResponseWriter, r *http.Request, u *core.User, id string, err error) {
	code, text := 500, err.Error()
	if rf, ok := err.(contract.Refusal); ok {
		code, text = rf.Code, rf.Text
	}
	vm, derr := w.inboxData(r, u, "", id)
	it, ierr := w.inboxItemData(r, u, id)
	if derr != nil || ierr != nil {
		http.Error(wr, text, code)
		return
	}
	it.Refusal = text
	vm.Item = it
	w.Core.Render(wr, r, u, code, core.Page{Title: "Inbox", Crumbs: []core.Crumb{{Label: "Inbox"}}, Count: countRows(vm), Body: w.render("inbox_page", vm)})
}

func (w *W) nextInbox(wr http.ResponseWriter, r *http.Request) {
	var id int64
	if err := w.DB.QueryRow(r.Context(), `SELECT i.id FROM ao.inbox_items i WHERE `+core.InboxListSQL+` ORDER BY i.id DESC LIMIT 1`).Scan(&id); err == nil {
		http.Redirect(wr, r, "/inbox/"+itoa(int(id)), http.StatusSeeOther)
		return
	}
	http.Redirect(wr, r, "/inbox", http.StatusSeeOther)
}

func (w *W) inboxGate(wr http.ResponseWriter, r *http.Request, u *core.User) {
	id := r.PathValue("id")
	cardID, key, node, place, ok := w.inboxTarget(r, id)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	cmd := contract.Command{Kind: r.PostForm.Get("action"), Card: cardID, Node: node, Placement: place, Round: -1, Item: int64(atoi(id))}
	cmdID := paneAnswer(r, &cmd)
	if cmd.Kind != "approve" && cmd.Kind != "send_back" {
		http.Error(wr, "bad action", 400)
		return
	}
	_, err := w.apply(r, u, cmd, cmdID)
	w.answered(wr, r, u, id, key, err)
}

// inboxDecide answers a waiting Decision, the engine's or an agent's: one of its options with a note, or words of the owner's own where that is allowed.
func (w *W) inboxDecide(wr http.ResponseWriter, r *http.Request, u *core.User) {
	w.inboxReply(wr, r, u, "decide")
}

// inboxAnswer answers an agent's question (ask_owner): one of its options with a note, or words.
func (w *W) inboxAnswer(wr http.ResponseWriter, r *http.Request, u *core.User) {
	w.inboxReply(wr, r, u, "answer")
}

func (w *W) inboxReply(wr http.ResponseWriter, r *http.Request, u *core.User, kind string) {
	id := r.PathValue("id")
	cardID, key, _, _, ok := w.inboxTarget(r, id)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	cmd := contract.Command{Kind: kind, Card: cardID, Item: int64(atoi(id))}
	cmdID := paneAnswer(r, &cmd)
	_, err := w.apply(r, u, cmd, cmdID)
	w.answered(wr, r, u, id, key, err)
}

func (w *W) inboxRerun(wr http.ResponseWriter, r *http.Request, u *core.User) {
	id := r.PathValue("id")
	cardID, _, _, _, ok := w.inboxTarget(r, id)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	if _, err := w.apply(r, u, contract.Command{Kind: "rerun", Card: cardID, Item: int64(atoi(id))}, r.PostForm.Get("cmd")); err != nil {
		w.inboxFail(wr, r, u, id, err)
		return
	}
	w.nextInbox(wr, r)
}

func (w *W) inboxArchive(wr http.ResponseWriter, r *http.Request, u *core.User) {
	id := r.PathValue("id")
	if u.MoveRole() == "" { // a read-only login is told, not sent on as if it had archived
		http.Error(wr, "you may not archive items", 403)
		return
	}
	w.DB.Exec(r.Context(), `UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false WHERE id=$1::bigint AND status='open' AND (kind IN ('failure','notice') OR (kind='decision' AND decision_id IN (SELECT d.id FROM ao.decisions d WHERE d.kind='engine'))))`, id)
	w.nextInbox(wr, r)
}

// ---- attachments ----

func (w *W) artifact(wr http.ResponseWriter, r *http.Request, u *core.User) {
	sha := r.PathValue("sha")
	if len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
		notFound(wr)
		return
	}
	var name string
	if err := w.DB.QueryRow(r.Context(), `SELECT file_name FROM ao.artifacts WHERE sha256=$1`, sha).Scan(&name); err != nil {
		notFound(wr)
		return
	}
	path := w.Cards.Files + "/" + sha[:2] + "/" + sha
	f, err := os.Open(path)
	if err != nil {
		notFound(wr)
		return
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	f.Close()
	// the type is found from the bytes now, whatever was stored or claimed (design 20): png, jpeg, webp, gif and plain text are shown inline; everything else is a download
	mime, ok := store.Sniff(head[:n], name)
	h := wr.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self'; style-src 'unsafe-inline'")
	if ok && (isImage(mime) || strings.HasPrefix(mime, "text/plain")) {
		h.Set("Content-Type", mime)
	} else {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", `attachment; filename="`+strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(name)+`"`)
	}
	http.ServeFile(wr, r, path)
}

// doneHold says whether the card waits for the owner in front of Done for its acceptance criteria (pkg/engine holdForGrades: waiting_gate at a stage node of kind done), and where:
// an Approve there makes the card look at its criteria again.
func (w *W) doneHold(r *http.Request, cardID int64) (node string, placement int, ok bool) {
	var state string
	var wfv int64
	if w.DB.QueryRow(r.Context(), `SELECT state, coalesce(engine_node,''), placement_seq, coalesce(workflow_version_id,0) FROM ao.cards WHERE id=$1`, cardID).Scan(&state, &node, &placement, &wfv) != nil || state != "waiting_gate" || wfv == 0 {
		return "", 0, false
	}
	g, err := w.graphByID(r, wfv)
	if err != nil {
		return "", 0, false
	}
	n := g.Node(node)
	return node, placement, n != nil && n.Type == graph.Stage && n.Cfg.Kind == "done"
}

// ownerWait is an open Inbox item that belongs to a card (or to none: Card is "").
type ownerWait struct {
	ID                      int64
	Kind, Card, Title, Body string
	Ready                   bool // it waits on the owner now (core.OwnerOpenSQL); false = an agent's question whose card has not yet ended its turn
}

func (o ownerWait) href() string { return "/inbox/" + itoa(int(o.ID)) }

// verb is what the owner does with it: answer an agent's question, decide a gate or a question of the engine.
func (o ownerWait) verb() string {
	if o.Kind == "question" {
		return "Answer"
	}
	return "Decide"
}

// ownerOpen is core.OwnerOpenSQL: the one predicate behind every "waits on the owner" count and link.
const ownerOpen = core.OwnerOpenSQL

// ownerWaits reads the open owner items of a project's cards, the newest per card, by card key.
func (w *W) ownerWaits(r *http.Request, project int64) (map[string]ownerWait, error) {
	rows, err := w.DB.Query(r.Context(), `SELECT i.id, i.kind, p.prefix||'-'||c.no FROM ao.inbox_items i JOIN ao.cards c ON c.id=i.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE c.project_id=$1 AND `+ownerOpen+` ORDER BY i.id`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ownerWait{}
	for rows.Next() {
		var o ownerWait
		if err := rows.Scan(&o.ID, &o.Kind, &o.Card); err != nil {
			return nil, err
		}
		out[o.Card] = o // ascending ids: the newest wins
	}
	return out, rows.Err()
}

// cardWaits lists every open Inbox item of one card that is a gate, a decision or a question, newest first, for the card page: Ready says whether it waits on the owner yet.
func (w *W) cardWaits(r *http.Request, cardID int64) []ownerWait {
	rows, err := w.DB.Query(r.Context(), `SELECT i.id, i.kind, i.title, i.body, (`+ownerOpen+`) FROM ao.inbox_items i WHERE i.card_id=$1 AND i.status='open' AND i.kind IN ('approval','decision','question') ORDER BY i.id DESC`, cardID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []ownerWait
	for rows.Next() {
		var o ownerWait
		var body *string
		if rows.Scan(&o.ID, &o.Kind, &o.Title, &body, &o.Ready) == nil {
			if body != nil {
				o.Body = *body
			}
			out = append(out, o)
		}
	}
	return out
}

// cardFailure is the open failure item of a Blocked card (the engine's notice of why it stopped), the newest: the card page links to it and it links back.
func (w *W) cardFailure(r *http.Request, cardID int64) (o ownerWait, ok bool) {
	o.Kind = "failure"
	return o, w.DB.QueryRow(r.Context(), `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='failure' AND status='open' ORDER BY id DESC LIMIT 1`, cardID).Scan(&o.ID) == nil
}

// stripMax is how many items the board's strip names; the rest is a "+N more" link to the Inbox.
const stripMax = 5

// otherWaits lists the open owner items the board of this project does not show on a tile: those on other projects' cards, and those with no card (an item with no card belongs to no board).
// Newest first, at most stripMax; more is how many were left out.
func (w *W) otherWaits(r *http.Request, project int64) (out []elsewhere, more int) {
	rows, err := w.DB.Query(r.Context(), `SELECT i.id, i.kind, i.title, coalesce(p.prefix||'-'||c.no,'') FROM ao.inbox_items i LEFT JOIN ao.cards c ON c.id=i.card_id LEFT JOIN ao.projects p ON p.id=c.project_id
		WHERE (c.id IS NULL AND i.status='open' AND i.kind='question') OR (c.project_id<>$1 AND p.archived_at IS NULL AND `+ownerOpen+`) ORDER BY i.id DESC`, project)
	if err != nil {
		return nil, 0
	}
	defer rows.Close()
	for rows.Next() {
		var o ownerWait
		if rows.Scan(&o.ID, &o.Kind, &o.Title, &o.Card) != nil {
			continue
		}
		if len(out) == stripMax {
			more++
			continue
		}
		if o.Card == "" { // no card, no answer path yet: named, not linked (a link would lead to a 404)
			out = append(out, elsewhere{Text: "Question with no card (cannot be answered in the app yet): " + o.Title})
			continue
		}
		out = append(out, elsewhere{Href: o.href(), Text: o.verb() + " " + o.Card})
	}
	return out, more
}

type elsewhere struct{ Href, Text string }
