package work

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/web/core"
)

// The Decisions screen (mockup "Decisions"): what was put to the owner, open or decided: the Decisions of the engine and the agents, the gates a person answered and the answered
// questions, each with what was offered. An open one is answered in its Inbox item (or at the top of its card page).
type decisionRow struct {
	ID, Item                                   int64
	Title, Why, Card, By, Status, Chosen, When string
	Project, DecidedBy                         string   // DecidedBy: "owner <login>" or "DO <agent>", "" for a row decided before the column was filled (shown as a dash)
	Options                                    []string // the labels offered
	Answer                                     string   // the owner's words: a note with the option, or an answer of their own
	Gate                                       bool     // a gate's outcome: Chosen is approve or send_back and Why holds the person's words
	At                                         time.Time
}

// offer reads what a row offered and what was picked: a gate's pick is named in its reason, a question's in the first line of its answer.
func (d *decisionRow) offer(raw []byte) {
	o := decision.Parse(raw)
	d.Options = o.Labels()
	if o.Why != "" && d.Why == "" {
		d.Why = o.Why
	}
	said := d.Answer
	if d.Gate {
		said = strings.TrimPrefix(d.Why, "Chose: ")
		d.Answer, d.Why = d.Why, o.Why
		d.Chosen = map[string]string{"approve": "Approve", "send_back": "Send back"}[d.Chosen]
	}
	first, _, _ := strings.Cut(said, "\n")
	if _, ok := o.Option(first); ok {
		d.Chosen = first
	}
	if d.Answer == d.Chosen {
		d.Answer = ""
	}
}

type decisionsVM struct {
	Open  bool
	Table core.Table
}

// dash is what a list shows for an empty value.
func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// decisionsTable is the list in the shared table: the same columns on both tabs, Decided by only on Decided.
func (w *W) decisionsTable(open bool, rows []decisionRow) core.Table {
	t := core.Table{Key: "decisions", RowKey: "dec", Empty: "No decision taken yet.", Columns: []core.Column{{Key: "decision", Label: "Decision", Sortable: true}, {Key: "options", Label: "Options"}, {Key: "by", Label: "Raised by", Sortable: true}}}
	if open {
		t.Empty = "Nothing waits for you."
	} else {
		t.Columns = append(t.Columns, core.Column{Key: "decided", Label: "Decided by", Sortable: true})
	}
	t.Columns = append(t.Columns, core.Column{Key: "project", Label: "Project", Sortable: true}, core.Column{Key: "card", Label: "Card", Sortable: true}, core.Column{Key: "when", Label: "When", Sortable: true})
	for _, d := range rows {
		c := []core.Cell{{HTML: w.render("dec_title", d), Sort: d.Title}, {HTML: w.render("dec_options", d)}, core.Text(dash(d.By))}
		if !open {
			c = append(c, core.Text(dash(d.DecidedBy)))
		}
		when := core.Text(d.When)
		when.Sort = strconv.FormatInt(d.At.Unix(), 10)
		c = append(c, core.Text(dash(d.Project)), core.Cell{HTML: w.render("dec_card", d), Sort: d.Card}, when)
		t.Rows = append(t.Rows, core.Row{ID: strconv.FormatInt(d.ID, 10), Cells: c})
	}
	return t
}

// deciderWords tells the owner from the deputy (DO) by the kind of the actor in decided_by; a Decision decided before the column was filled has none (the list shows a dash). The engine is shown as "system" in Raised by.
const deciderWords = `CASE db.kind WHEN 'user' THEN 'owner '||db.name WHEN 'agent' THEN 'DO '||db.name ELSE db.name END`

// decisionsSQL are the two lists. Waiting for you is the Inbox items that wait on the owner (ownerOpen, the one predicate the sidebar's "decide" count, the board pill and the strip read), with
// the Decision row when the item has one: an approval or a question has none. Decided is the Decision rows already answered.
const (
	waitingSQL = `SELECT coalesce(i.decision_id,0), i.id, coalesce(d.title,i.title), coalesce(nullif(d.why,''), split_part(i.body, E'\n', 1)), coalesce((SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),''),
		CASE WHEN a.kind='system' THEN 'system' ELSE a.name END, i.status, '', coalesce(d.options,i.options), i.created_at,
		coalesce((SELECT p.slug FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),''), '', '', false FROM ao.inbox_items i LEFT JOIN ao.decisions d ON d.id=i.decision_id JOIN ao.actors a ON a.id=i.from_actor WHERE ` + ownerOpen + ` ORDER BY i.id DESC LIMIT 200`
	decidedSQL = `SELECT * FROM (
		SELECT d.id, 0::bigint, d.title, d.why, coalesce((SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=d.card_id),''),
			CASE WHEN a.kind='system' THEN 'system' ELSE a.name END, d.status, coalesce(d.chosen,''), d.options, coalesce(d.decided_at, d.created_at) AS at,
			coalesce((SELECT p.slug FROM ao.projects p WHERE p.id=d.project_id),''), coalesce(` + deciderWords + `,''),
			coalesce((SELECT i.answer FROM ao.inbox_items i WHERE i.decision_id=d.id AND d.kind<>'gate' ORDER BY i.id DESC LIMIT 1),''), d.kind='gate'
			FROM ao.decisions d JOIN ao.actors a ON a.id=d.raised_by LEFT JOIN ao.actors db ON db.id=d.decided_by
			WHERE d.status<>'waiting' AND (d.kind IN ('engine','choice') OR (d.kind='gate' AND db.kind='user'))
		UNION ALL
		SELECT 0, 0, i.title, i.body, coalesce((SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),''),
			a.name, 'decided', '', i.options, coalesce(i.resolved_at, i.created_at),
			coalesce((SELECT p.slug FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),''), '', i.answer, false
			FROM ao.inbox_items i JOIN ao.actors a ON a.id=i.from_actor WHERE i.kind='question' AND i.status='resolved' AND coalesce(i.answer,'')<>''
		) x ORDER BY at DESC LIMIT 200`
)

func (w *W) decisionsPage(wr http.ResponseWriter, r *http.Request, u *core.User) {
	vm := &decisionsVM{Open: r.URL.Query().Get("f") != "decided"}
	q := decidedSQL
	if vm.Open {
		q = waitingSQL
	}
	rows, err := w.DB.Query(r.Context(), q)
	if err != nil {
		http.Error(wr, err.Error(), 500)
		return
	}
	defer rows.Close()
	var list []decisionRow
	for rows.Next() {
		if vm.Open && !u.CanDecide() { // what waits on the owner is not a member's to see: the sidebar says 0 to them too
			break
		}
		var d decisionRow
		var opts []byte
		if err := rows.Scan(&d.ID, &d.Item, &d.Title, &d.Why, &d.Card, &d.By, &d.Status, &d.Chosen, &opts, &d.At, &d.Project, &d.DecidedBy, &d.Answer, &d.Gate); err != nil {
			http.Error(wr, err.Error(), 500)
			return
		}
		d.offer(opts)
		d.When = agoWords(d.At)
		list = append(list, d)
	}
	vm.Table = w.decisionsTable(vm.Open, list)
	w.Core.Render(wr, r, u, 200, core.Page{Title: "Decisions", Crumbs: []core.Crumb{{Label: "Decisions"}}, Body: w.render("decisions_page", vm)})
}
