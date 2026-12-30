package work

// The one pane of a request that waits on the owner (a gate, an agent's question or decision, a question of the engine): what, why now, the options and the recommended one, and the form
// that answers it. The Inbox and the top of the card page draw the same template from the same data.

import (
	"html/template"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/richtext"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

type paneOpt struct {
	Label                                   string
	Consequence, Pros, Cons, CostRisk, Undo template.HTML
	Goes                                    string // where the workflow really leads, at a gate
	Recommended                             bool
	Button                                  *paneButton // this option's own button, in its box
}

type paneButton struct {
	ID, Value, Label string
	Primary, InBox   bool // InBox: drawn in its option's box, not under the note
}

type paneField struct{ Name, Value string }

type paneVM struct {
	Owner                     string
	Kind, Heading, GateName   string // Kind: approval, decision, question
	What, Why, Reason, Detail template.HTML
	Recommended               string
	Warnings                  []string // Paranoia's own lines at a gate (gateWarnings)
	Options                   []paneOpt
	Who                       *whoVM // at a gate of a card that runs without steps
	CanDecide                 bool
	Action, FormID, NoteID    string
	NoteLabel                 string
	Hidden                    []paneField
	Buttons                   []paneButton
}

// rich is the formatted text, nothing for an empty one (a part that is not there is not drawn).
func rich(s string) template.HTML {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return richtext.HTML(s)
}

// funcs are the templates' functions: the core's and rich, the one formatter of agent text.
func funcs() template.FuncMap {
	f := core.Funcs()
	f["rich"] = rich
	return f
}

// paneRequest is an open Inbox item with what its pane is drawn from.
type paneRequest struct {
	id                                     int64
	kind, title, body, node, card, project string
	cardTitle, decisionKind, owner, asker  string // asker: who asks, as a sentence starts; "" is Paranoia itself
	wfv                                    int64
	raw, choice                            []byte
}

func (w *W) paneRequest(r *http.Request, id int64) (q paneRequest, err error) {
	q.id, q.owner = id, store.OwnerName(r.Context(), w.DB)
	err = w.DB.QueryRow(r.Context(), `SELECT i.kind, i.title, coalesce(i.body,''), coalesce(i.gate_node_id,''), i.options, coalesce(p.prefix||'-'||c.no,''), coalesce(p.slug,''), coalesce(c.title,''), coalesce(c.workflow_version_id,0), coalesce(d.kind,''), coalesce(c.step_choice::text,''),
		CASE a.kind WHEN 'agent' THEN 'The '||a.name WHEN 'user' THEN a.name ELSE '' END
		FROM ao.inbox_items i LEFT JOIN ao.cards c ON c.id=i.card_id LEFT JOIN ao.projects p ON p.id=c.project_id LEFT JOIN ao.decisions d ON d.id=i.decision_id JOIN ao.actors a ON a.id=i.from_actor WHERE i.id=$1`, id).
		Scan(&q.kind, &q.title, &q.body, &q.node, &q.raw, &q.card, &q.project, &q.cardTitle, &q.wfv, &q.decisionKind, &q.choice, &q.asker)
	return q, err
}

// pane builds the pane of a request.
func (w *W) pane(r *http.Request, u *core.User, id int64) (*paneVM, error) {
	q, err := w.paneRequest(r, id)
	if err != nil {
		return nil, err
	}
	var g *graph.Graph
	if q.kind == "approval" && q.wfv != 0 {
		if g, err = w.graphByID(r, q.wfv); err != nil {
			return nil, err
		}
	}
	var who *whoVM
	if g != nil {
		if who = w.whoOf(r.Context(), q.wfv, g, q.choice); who != nil {
			if g, err = w.reduced.For(q.wfv, g, q.choice); err != nil {
				return nil, err
			}
		}
	}
	pv := paneOf(q, g, u.CanDecide())
	if pv != nil && who != nil && len(who.LeftOut) > 0 {
		pv.Who = who
	}
	if pv != nil && q.kind == "approval" {
		pv.Warnings, err = w.gateWarnings(r, "", id)
	}
	return pv, err
}

// paneOf draws a request: g is the card's workflow (a gate only, nil when the card has none). The buttons' values name the option and, at a gate, the way it goes; paneAnswer reads them back.
func paneOf(q paneRequest, g *graph.Graph, canDecide bool) *paneVM {
	id := q.id
	if q.owner == "" {
		q.owner = "the owner"
	}
	if q.asker == "" {
		q.asker = "Paranoia"
	}
	asks := q.asker + " asks " + q.owner
	p := &paneVM{Owner: q.owner, Kind: q.kind, CanDecide: canDecide, Action: "/inbox/" + itoa(int(id)), NoteID: "pane-note", Hidden: []paneField{{"cmd", randID()}}}
	d := decision.Parse(q.raw)
	var goOn, sendBack string
	switch q.kind {
	case "approval":
		p.Heading, p.GateName, p.FormID, p.Action = asks, q.title, "gate-box", p.Action+"/gate"
		undecided := decision.Decision{What: q.title + ": may “" + q.cardTitle + "” pass?", Why: "The card waits at this gate.",
			Options: []decision.Option{{Label: "Approve", LeadsTo: decision.GoOn}, {Label: "Send back", LeadsTo: decision.SendBack}}}
		if g != nil {
			if n := g.Node(q.node); n != nil {
				p.GateName = n.Cfg.Name
				goOn, sendBack = engine.GateLeads(g, n, q.owner)
				undecided = undecidedAt(g, n, q, d.Why)
			}
		}
		if len(d.Missing(true)) > 0 {
			d = undecided
			p.gateButtons(d, false)
		} else {
			p.gateButtons(d, true)
		}
	case "question", "decision":
		p.Heading, p.FormID, p.Action = asks+": a decision", "decide-box", p.Action+"/decide"
		verb, words := "decide", q.decisionKind != "engine"
		if q.kind == "question" {
			p.Heading, p.FormID, p.Action, verb = asks+": a question", "answer-box", "/inbox/"+itoa(int(id))+"/answer", "answer"
		}
		if d.What == "" && d.Why == "" { // plain words: the engine's own question, or one asked before the parts were required
			if q.decisionKind == "engine" {
				d = engine.EngineDecision(q.title, q.body, d.Labels(), q.owner)
			} else {
				d.What, d.Why = q.title, q.body
			}
		} else if d.What == "" {
			d.What = q.title
		}
		if body := strings.TrimSpace(q.body); body != strings.TrimSpace(d.What) && body != strings.TrimSpace(d.Why) {
			p.Detail = rich(q.body)
		}
		for i, o := range d.Options {
			p.Buttons = append(p.Buttons, paneButton{ID: verb + "-" + o.Label, Value: "opt:" + o.Label, Label: o.Label, Primary: o.Label == d.Recommended || (d.Recommended == "" && i == 0)})
		}
		p.NoteLabel = "A note with the choice (optional)"
		if words {
			label := "Answer in own words"
			p.Buttons = append(p.Buttons, paneButton{ID: verb, Value: "words", Label: label, Primary: len(d.Options) == 0})
			p.NoteLabel = "An answer from " + q.owner + ", or a note with the choice"
			if len(d.Options) == 0 {
				p.NoteLabel = "The answer from " + q.owner + ", the agent reads it"
			}
		}
	default:
		return nil
	}
	p.What, p.Why, p.Reason, p.Recommended = rich(d.What), rich(d.Why), rich(d.Reason), d.Recommended
	for _, o := range d.Options {
		po := paneOpt{Label: o.Label, Consequence: rich(o.Consequence), Pros: rich(o.Pros), Cons: rich(o.Cons), CostRisk: rich(o.CostRisk), Undo: rich(o.Undo), Recommended: o.Label == d.Recommended && d.Recommended != ""}
		switch o.LeadsTo {
		case decision.GoOn:
			po.Goes = goOn
		case decision.SendBack:
			po.Goes = sendBack
		}
		p.Options = append(p.Options, po)
	}
	for i := range p.Options { // the buttons of the options come first, in the options' order (gateButtons, the loop above)
		p.Buttons[i].InBox, p.Options[i].Button = true, &p.Buttons[i]
	}
	return p
}

// undecidedAt is what a gate shows when the request holds no whole decision. A Checks step's request is the engine's own: it recommends nothing, and its why holds what each check said.
func undecidedAt(g *graph.Graph, n *graph.Node, q paneRequest, why string) decision.Decision {
	d := engine.UndecidedGate(g, n, q.cardTitle, q.owner)
	if n.Type == graph.Checks && why != "" {
		d.Why = why
	}
	return d
}

// gateButtons: one button per option, and one that sends the card back with the owner's own words. whole: the options are the agent's, so the label is sent with the way.
func (p *paneVM) gateButtons(d decision.Decision, whole bool) {
	first := map[string]string{decision.GoOn: "approve", decision.SendBack: "send-back"}
	for i, o := range d.Options {
		b := paneButton{ID: "pick-" + itoa(i+1), Value: o.LeadsTo + ":", Label: o.Label, Primary: o.Label == d.Recommended || (d.Recommended == "" && i == 0)}
		if whole {
			b.Value += o.Label
		}
		if first[o.LeadsTo] != "" {
			b.ID, first[o.LeadsTo] = first[o.LeadsTo], ""
		}
		p.Buttons = append(p.Buttons, b)
	}
	p.NoteLabel = "A note with the choice. Sending back needs one"
	if whole {
		id := "send-back-words"
		if first[decision.SendBack] != "" {
			id = "send-back"
		}
		p.Buttons = append(p.Buttons, paneButton{ID: id, Value: decision.SendBack + ":", Label: "Send back with own words"})
		p.NoteLabel = "A note with the choice, or words from " + p.Owner + " that send the work back"
	}
}

// onCard turns the pane's form and ids to the card page's: a gate posts to the card's own gate action with the placement and visit it was drawn for, the rest comes back to the card.
// It returns the request's key, which every id of the pane ends with: the live redraw morphs by id and keeps a node wherever its id turns up, so a bare id
// would carry the typed note, or the focused button and the next Enter, to the request that just arrived.
func (p *paneVM) onCard(cp *cardPage, gv gateVM, item int64) (key string) {
	key = itoa(int(item))
	if item == 0 { // a gate with no request behind it: its visit is what is answered
		key += "-" + gv.Node + "-" + itoa(gv.Visit)
	}
	if p.Kind == "approval" {
		p.Action = "/cards/" + cp.Key + "/gate"
		p.Hidden = append(p.Hidden, paneField{"node", gv.Node}, paneField{"placement", itoa(cp.Placement)}, paneField{"round", itoa(gv.Round)}, paneField{"visit", itoa(gv.Visit)})
		if item != 0 {
			p.Hidden = append(p.Hidden, paneField{"item", itoa(int(item))})
		}
		for i := range p.Buttons {
			switch p.Buttons[i].ID {
			case "approve":
				p.Buttons[i].ID = "gate-approve"
			case "send-back":
				p.Buttons[i].ID = "gate-back"
			}
		}
	} else {
		p.Hidden = append(p.Hidden, paneField{"from", "card"})
	}
	p.FormID, p.NoteID = p.FormID+"-"+key, p.NoteID+"-"+key
	for i := range p.Buttons {
		p.Buttons[i].ID += "-" + key
	}
	return key
}

// cardPanes are the waits of a card as the card page shows them: a pane for each that can be answered now, a line for the rest.
func (w *W) cardPanes(r *http.Request, u *core.User, cp *cardPage) []waitVM {
	var out []waitVM
	_, _, held := w.doneHold(r, cp.cardID)
	gateDrawn := false
	owner := store.OwnerName(r.Context(), w.DB)
	for _, o := range w.cardWaits(r, cp.cardID) {
		wv := waitVM{Key: itoa(int(o.ID)), Title: o.Title, Body: o.Body, Lead: "Asked, still working: "}
		if o.Ready {
			wv.Lead = "Waiting on " + owner + ": "
			if u.CanDecide() {
				wv.Href, wv.Verb = o.href(), o.verb()
			}
		}
		if o.Ready && !(o.Kind == "approval" && held) { // the wait in front of Done for the grades is answered on the criteria, not by a choice
			var gv gateVM
			var node string
			if o.Kind == "approval" {
				w.DB.QueryRow(r.Context(), `SELECT coalesce(gate_node_id,'') FROM ao.inbox_items WHERE id=$1`, o.ID).Scan(&node)
				for _, g := range cp.Gates {
					if g.Node == node && g.State == "waiting" {
						gv = g
					}
				}
			}
			if o.Kind != "approval" || gv.Node != "" {
				if p, err := w.pane(r, u, o.ID); err == nil && p != nil {
					p.onCard(cp, gv, o.ID)
					gateDrawn = gateDrawn || p.Kind == "approval"
					wv.Pane, wv.Href = p, o.href()
				}
			}
		}
		out = append(out, wv)
	}
	for _, g := range cp.Gates { // a gate that waits on the owner with no Inbox item behind it is still answered here
		if g.Waiting && g.Item == 0 && !gateDrawn {
			p := paneOf(paneRequest{kind: "approval", title: g.Name, node: g.Node, cardTitle: cp.Title, owner: owner}, nil, true)
			p.Warnings, _ = w.gateWarnings(r, cp.Key, 0)
			id := p.onCard(cp, g, 0)
			gateDrawn = true
			out = append(out, waitVM{Key: id, Title: g.Name, Lead: "Waiting on " + owner + ": ", Pane: p})
		}
	}
	return out
}

// paneAnswer reads what a pane's button and note say into the command: "go_on:<option>", "send_back:<option>", "opt:<option>" or "words". A form without "pick" is read as posted.
func paneAnswer(r *http.Request, cmd *contract.Command) (id string) {
	id = r.PostForm.Get("cmd")
	cmd.Option, cmd.Reason = strings.TrimSpace(r.PostForm.Get("option")), strings.TrimSpace(r.PostForm.Get("reason"))
	pick := r.PostForm.Get("pick")
	if pick == "" {
		return id
	}
	way, label, _ := strings.Cut(pick, ":")
	switch way {
	case decision.GoOn:
		cmd.Kind = "approve"
	case decision.SendBack:
		cmd.Kind = "send_back"
	}
	cmd.Option = label
	return id + "-" + pick
}

// answered ends an answer given from a pane: back to the card page when it was given there, else on to the next item of the Inbox.
func (w *W) answered(wr http.ResponseWriter, r *http.Request, u *core.User, id, key string, err error) {
	switch {
	case r.PostForm.Get("from") == "card" && key != "":
		w.afterAction(wr, r, u, key, err, "")
	case err != nil:
		w.inboxFail(wr, r, u, id, err)
	default:
		w.nextInbox(wr, r)
	}
}
