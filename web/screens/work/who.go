package work

// "Who works on this card" (PAR-56): the card page's choice of steps and what a gate says about the steps a card runs without.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

type whoStep struct {
	ID, Name, Agent, When, Answer string
	Run                           bool
}

type whoVM struct {
	Steps, LeftOut   []whoStep
	Reason, By, When string
	Stamp            string // names this choice of this workflow: the live panel keeps a half-filled form until one of them changes
	CanEdit          bool
	Stale            bool // a step the stored choice left out, still in the workflow, runs after all: the workflow changed since
}

// whoOf is nil when the workflow has no step decided per card.
func (w *W) whoOf(ctx context.Context, version int64, g *graph.Graph, raw []byte) *whoVM {
	steps := g.PerCardSteps()
	if len(steps) == 0 {
		return nil
	}
	c := graph.ParseChoice(raw)
	off := g.LeftOut(c)
	v := &whoVM{Stamp: fmt.Sprint(version)}
	for _, n := range steps {
		s := whoStep{ID: n.ID, Name: n.Cfg.Name, Agent: n.Cfg.Agent, When: n.Cfg.NeededWhen, Run: !slices.Contains(off, n.ID)}
		if !s.Run {
			s.Answer = c.Answers[n.ID]
			v.LeftOut = append(v.LeftOut, s)
		}
		v.Steps = append(v.Steps, s)
	}
	if c != nil {
		v.Stale = slices.ContainsFunc(c.Off, func(id string) bool { return g.Node(id) != nil && !slices.Contains(off, id) })
		v.Reason, v.Stamp = c.Reason, v.Stamp+"-"+strings.NewReplacer(":", "", "+", "").Replace(c.At)
		w.DB.QueryRow(ctx, `SELECT name FROM ao.actors WHERE id=$1`, c.By).Scan(&v.By)
		if at, err := time.Parse(time.RFC3339, c.At); err == nil {
			v.When = w.clock(at)
		}
	}
	return v
}

// cardWho fills the card page's choice and returns the graph the card really runs.
func (w *W) cardWho(ctx context.Context, cp *cardPage, u *core.User, version int64, g *graph.Graph, choice []byte, state, list string) (*graph.Graph, error) {
	if cp.Who = w.whoOf(ctx, version, g, choice); cp.Who == nil {
		return g, nil
	}
	cp.Who.CanEdit = state == "idle" && u.CanDecide() && list != "closed"
	return w.reduced.For(version, g, choice)
}

// leftOutNames is the label of a board card that runs without steps, "" for none.
func leftOutNames(g *graph.Graph, raw []byte) (n int, names string) {
	var out []string
	for _, id := range g.LeftOut(graph.ParseChoice(raw)) {
		out = append(out, g.Node(id).Cfg.Name)
	}
	return len(out), strings.Join(out, ", ")
}

// labelLeftOut names on a board card the steps it runs without: of the version a started card is on, else of the one it would start on (g).
func (w *W) labelLeftOut(r *http.Request, c *cardVM, g *graph.Graph, choice, state string, version int64) error {
	if choice == "" {
		return nil
	}
	if state != "idle" && version != 0 {
		var err error
		if g, err = w.graphByID(r, version); err != nil {
			return err
		}
	}
	if n, names := leftOutNames(g, []byte(choice)); n > 0 {
		c.Without, c.WithoutTitle = fmt.Sprintf("%d step%s left out", n, map[bool]string{true: "s"}[n > 1]), "Runs without "+names
	}
	return nil
}

func (w *W) cardSteps(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	r.ParseForm()
	var err error = contract.Refuse(403, "only the owner chooses who works on a card")
	if u.CanDecide() {
		var off []string
		answers := map[string]string{}
		for _, id := range r.PostForm["step"] {
			if !slices.Contains(r.PostForm["run"], id) {
				off = append(off, id)
				answers[id] = r.PostForm.Get("answer-" + id)
			}
		}
		err = w.Cards.SetSteps(r.Context(), key, off, answers, r.PostForm.Get("reason"), contract.ActorID(u.ID))
	}
	w.afterAction(wr, r, u, key, err, "")
}
