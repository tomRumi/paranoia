package work

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"agent_orchestrator/web/core"
)

// The Decisions screen (mockup "Decisions"): the questions put to the owner as Decisions, the engine's and the agents' (kinds engine and choice; a gate outcome is a Decision row
// too, and lives on its card). A filtered list, open or decided; an open one is answered in its Inbox item, the one place an answer is given (the decide command).
type decisionRow struct {
	ID, Item                                   int64
	Title, Why, Card, By, Status, Chosen, When string
	Project, DecidedBy                         string // DecidedBy: "owner <login>" or "DO <agent>", "" for a row decided before the column was filled (shown as a dash)
	Options                                    []string
	At                                         time.Time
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
		coalesce((SELECT p.slug FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=i.card_id),''), '' FROM ao.inbox_items i LEFT JOIN ao.decisions d ON d.id=i.decision_id JOIN ao.actors a ON a.id=i.from_actor WHERE ` + ownerOpen + ` ORDER BY i.id DESC LIMIT 200`
	decidedSQL = `SELECT d.id, 0, d.title, d.why, coalesce((SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=d.card_id),''),
		CASE WHEN a.kind='system' THEN 'system' ELSE a.name END, d.status, coalesce(d.chosen,''), d.options, coalesce(d.decided_at, d.created_at),
		coalesce((SELECT p.slug FROM ao.projects p WHERE p.id=d.project_id),''), coalesce(` + deciderWords + `,'') FROM ao.decisions d JOIN ao.actors a ON a.id=d.raised_by LEFT JOIN ao.actors db ON db.id=d.decided_by WHERE d.kind IN ('engine','choice') AND d.status<>'waiting' ORDER BY d.id DESC LIMIT 200`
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
		if err := rows.Scan(&d.ID, &d.Item, &d.Title, &d.Why, &d.Card, &d.By, &d.Status, &d.Chosen, &opts, &d.At, &d.Project, &d.DecidedBy); err != nil {
			http.Error(wr, err.Error(), 500)
			return
		}
		json.Unmarshal(opts, &d.Options)
		d.When = agoWords(d.At)
		list = append(list, d)
	}
	vm.Table = w.decisionsTable(vm.Open, list)
	w.Core.Render(wr, r, u, 200, core.Page{Title: "Decisions", Crumbs: []core.Crumb{{Label: "Decisions"}}, Body: w.render("decisions_page", vm)})
}
