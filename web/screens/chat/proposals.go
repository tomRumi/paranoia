package chat

import (
	"context"
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/web/core"
)

// ProposalVM is one held write of an attended run, as the thread draws it.
type ProposalVM struct {
	ID    int64
	Line  string
	Where string // the deputy-owner's own tool, or the tool server
}

// StartVM is one waiting "Start X next?" proposed in this chat, as the thread draws it: the same Decision as in the Inbox.
type StartVM struct {
	Item  int64
	Title string
}

func (c *C) startsVM(ctx context.Context, chatID int64) []StartVM {
	if c.DB == nil || chatID == 0 {
		return nil
	}
	rows, err := c.DB.Query(ctx, `SELECT i.id, i.title FROM ao.deputy_wakes w JOIN ao.inbox_items i ON i.decision_id=w.decision_id WHERE w.chat_id=$1 AND w.kind='prepare' AND i.status='open' ORDER BY i.id`, chatID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []StartVM
	for rows.Next() {
		var v StartVM
		if rows.Scan(&v.Item, &v.Title) != nil {
			return nil
		}
		out = append(out, v)
	}
	return out
}

// proposalsVM lists the chat's pending proposals; none when this app has no proposals store.
func (c *C) proposalsVM(ctx context.Context, chatID int64) []ProposalVM {
	if c.Proposals == nil || chatID == 0 {
		return nil
	}
	ps, err := c.Proposals.Pending(ctx, chatID)
	if err != nil {
		return nil
	}
	var out []ProposalVM
	for _, p := range ps {
		w := "the deputy-owner's own tool"
		if p.Source == deputy.SourceToolServer {
			w = "the tool server " + p.Name + " (its stored credential, used by the broker)"
		}
		out = append(out, ProposalVM{ID: p.ID, Line: p.Full(), Where: w})
	}
	return out
}

// proposalDo is Do it: the held write is done as the deputy-owner, confirmed by this owner; the thread comes back with its result as a system line.
func (c *C) proposalDo(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.decide(w, r, u, func(ctx context.Context, id, chat int64) error {
		_, err := c.Proposals.DoIt(ctx, id, chat, u.ID)
		return err
	})
}

// proposalDrop records that the owner dropped the held write; nothing is done.
func (c *C) proposalDrop(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.decide(w, r, u, func(ctx context.Context, id, chat int64) error { return c.Proposals.Drop(ctx, id, chat, u.ID) })
}

func (c *C) decide(w http.ResponseWriter, r *http.Request, u *core.User, do func(ctx context.Context, id, chat int64) error) {
	agent, chatID, ok := c.target(w, r, u)
	if !ok {
		return
	}
	id, perr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if c.Proposals == nil || perr != nil || chatID == 0 {
		http.NotFound(w, r)
		return
	}
	derr := do(r.Context(), id, chatID)
	vm, err := c.threadVM(r.Context(), u, agent, chatID, false, prefix(r))
	if err != nil {
		vm.Error = err.Error()
	}
	if derr != nil && vm.Error == "" {
		vm.Error = derr.Error()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("msgs", vm)))
}

const proposalTplText = `
{{define "starts"}}{{range .Starts}}<div class="sm chat-proposal" data-start="{{.Item}}"><div class="xs mu">Proposed by {{$.Agent}}: {{.Title}}</div><form class="chat-inline" method="post" action="/inbox/{{.Item}}/decide"><input type="hidden" name="cmd" value="start-{{.Item}}"><input type="hidden" name="from" value="card"><input type="hidden" name="pick" value="opt:Start"><button class="btn btn-sm btn-primary" id="{{$.X}}start-{{.Item}}">Start</button></form> <a class="xs link" href="/inbox/{{.Item}}">Open in the Inbox</a></div>{{end}}{{end}}
{{define "proposals"}}{{range .Proposals}}<div class="sm chat-proposal" id="{{$.X}}proposal-{{.ID}}" data-proposal="{{.ID}}"><div class="xs mu">Proposed by {{$.Agent}}, waiting for you: {{.Where}}</div><details class="chat-prop-args" open><summary class="xs mu">What Do it would do, in full</summary><pre class="small mb-1">{{.Line}}</pre></details><form class="chat-inline" hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/proposals/{{.ID}}/do" hx-target="#{{$.X}}msgs" hx-swap="innerHTML"><button class="btn btn-sm btn-primary" id="{{$.X}}proposal-do-{{.ID}}">Do it</button></form> <form class="chat-inline" hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/proposals/{{.ID}}/drop" hx-target="#{{$.X}}msgs" hx-swap="innerHTML"><button class="btn btn-sm btn-outline-secondary" id="{{$.X}}proposal-drop-{{.ID}}">Drop</button></form></div>{{end}}{{end}}
`
