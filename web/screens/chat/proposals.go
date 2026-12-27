package chat

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/deputy"
	deputyscreen "agent_orchestrator/pkg/screen"
	"agent_orchestrator/web/core"
)

// ProposalVM is one held write of an attended run, as the thread draws it.
type ProposalVM struct {
	ID    int64
	Line  string
	Where string // the deputy-owner's own tool, or the tool server
	Since string // confirmed and being done since then; "" while it waits for the owner
	// Changes is what a workflow save or an image recipe would change, in words; then the whole call is folded away
	Changes []string
}

// NoteVM is one memory note of a held run that is not settled yet (pkg/deputy/notes).
type NoteVM struct {
	ID          int64
	Line, State string
	Owners      bool // the wait ends only when the owner acts
}

// notesVM lists them, and says whether something is under way that the thread should poll for.
func (c *C) notesVM(ctx context.Context, chatID int64) (out []NoteVM, moving bool) {
	if c.DB == nil || chatID == 0 {
		return nil, false
	}
	rows, err := c.DB.Query(ctx, `SELECT id, name, tool, args, status, screen, CASE WHEN deciding_chat IS NULL THEN waiting ELSE '' END FROM ao.proposals WHERE chat_id=$1 AND kind='note' AND status IN ('queued','kept','sending') ORDER BY id`, chatID)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	for rows.Next() {
		p := deputy.Proposal{Source: deputy.SourceToolServer}
		var status, screen, waiting string
		if rows.Scan(&p.ID, &p.Name, &p.Tool, &p.Args, &status, &screen, &waiting) != nil {
			return nil, false
		}
		state := "clef and the deputy-owner decide"
		switch {
		case status != "queued":
			state = "kept by the deputy-owner, being written"
		case screen == "" && waiting != "":
			state = "waiting for the screen: " + waiting
		case waiting != "":
			state = "waiting to be decided: " + waiting
		case screen == "off":
			state = "the deputy-owner decides (the screen is switched off)"
		}
		moving = moving || waiting == "" || screen == "" // the screen is asked again within seconds, a decision may be hours away
		out = append(out, NoteVM{ID: p.ID, Line: noteText(p), State: state, Owners: strings.Contains(state, deputyscreen.OwnerActs)})
	}
	return out, moving
}

// noteText is the note to read: every argument whole, its text with its own line breaks rather than as JSON.
func noteText(p deputy.Proposal) string {
	var args map[string]any
	if json.Unmarshal(p.Args, &args) != nil {
		return p.Full()
	}
	out := p.Name + " / " + p.Tool
	for _, k := range slices.Sorted(maps.Keys(args)) {
		v, ok := args[k].(string)
		if !ok {
			j, _ := json.Marshal(args[k])
			v = string(j)
		}
		out += "\n" + k + ": " + v
	}
	return out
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

// proposalsVM lists the chat's proposals that are being done and those that wait; none when this app has no proposals store.
func (c *C) proposalsVM(ctx context.Context, chatID int64) (out []ProposalVM, running bool) {
	if c.Proposals == nil || chatID == 0 {
		return nil, false
	}
	doing, err := c.Proposals.Running(ctx, chatID)
	if err != nil {
		return nil, false
	}
	waiting, err := c.Proposals.Pending(ctx, chatID)
	if err != nil {
		return nil, false
	}
	for _, p := range append(doing, waiting...) {
		v := ProposalVM{ID: p.ID, Line: p.Full(), Where: "the deputy-owner's own tool"}
		if p.Source == deputy.SourceToolServer {
			v.Where = "the tool server " + p.Name + " (its stored credential, used by the broker)"
		}
		if p.Status == "running" {
			v.Since = core.Stamp(p.At, false)
		} else if c.Changes != nil { // a save being done is no longer compared: it may be the version in force by now
			v.Changes = c.Changes(ctx, p)
		}
		out = append(out, v)
	}
	return out, len(doing) > 0
}

// proposalDo is Do it: the held write is begun as the deputy-owner, confirmed by this owner; the thread says it is being done, and has its result as a system line when it ends.
func (c *C) proposalDo(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.decide(w, r, u, func(ctx context.Context, id, chat int64) error {
		return c.Proposals.Start(ctx, id, chat, u.ID)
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
	c.writeMsgs(w, vm, "why_oob")
}

const proposalTplText = `
{{define "starts"}}{{range .Starts}}<div class="sm chat-proposal" data-start="{{.Item}}"><div class="xs mu">Proposed by {{$.Agent}}: {{.Title}}</div><form class="chat-inline" method="post" action="/inbox/{{.Item}}/decide"><input type="hidden" name="cmd" value="start-{{.Item}}"><input type="hidden" name="from" value="card"><input type="hidden" name="pick" value="opt:Start"><button class="btn btn-sm btn-primary" id="{{$.X}}start-{{.Item}}">Start</button></form> <a class="xs link" href="/inbox/{{.Item}}">Open in the Inbox</a></div>{{end}}{{end}}
{{define "notes"}}{{range .Notes}}<div class="sm chat-proposal" id="{{$.X}}note-{{.ID}}" data-note="{{.ID}}"><div class="xs mu">Memory note set aside{{if not .Owners}}, nothing for you to do{{end}}: {{.State}}.</div><details class="chat-prop-args" id="{{$.X}}note-args-{{.ID}}" hx-preserve="true" open><summary class="xs mu">The note, in full</summary><pre class="small mb-1">{{.Line}}</pre></details></div>{{end}}{{end}}
{{define "proposals"}}{{range .Proposals}}<div class="sm chat-proposal" id="{{$.X}}proposal-{{.ID}}" data-proposal="{{.ID}}"{{if .Since}} data-running{{end}}>{{if .Since}}<div class="xs mu chat-wait" role="status">{{st "running" 12}} Being done since {{.Since}}: {{.Where}}. You can close this page; the result will be in the thread.</div>{{else}}<div class="xs mu">Proposed by {{$.Agent}}, waiting for you: {{.Where}}</div>{{end}}{{with .Changes}}<ul class="chat-prop-changes">{{range .}}<li>{{.}}</li>{{end}}</ul>{{end}}<details class="chat-prop-args" id="{{$.X}}proposal-args-{{.ID}}" hx-preserve="true"{{if not .Changes}} open{{end}}><summary class="xs mu">{{if .Changes}}The whole call{{else}}What Do it would do, in full{{end}}</summary><pre class="small mb-1">{{.Line}}</pre></details>{{if not .Since}}<form class="chat-inline" hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/proposals/{{.ID}}/do" hx-target="#{{$.X}}msgs" hx-swap="innerHTML" hx-disabled-elt="find button"><button class="btn btn-sm btn-primary" id="{{$.X}}proposal-do-{{.ID}}">Do it</button></form> <form class="chat-inline" hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/proposals/{{.ID}}/drop" hx-target="#{{$.X}}msgs" hx-swap="innerHTML"><button class="btn btn-sm btn-outline-secondary" id="{{$.X}}proposal-drop-{{.ID}}">Drop</button></form>{{end}}</div>{{end}}{{end}}
`

// markStop puts Stop beside the last message still waiting; with none waiting, a research still running gets its own line. A schedule's session has no Stop.
func (c *C) markStop(ctx context.Context, vm *ThreadVM) error {
	s := vm.List.Shown()
	if s == nil || s.Schedule {
		return nil
	}
	for i := len(vm.Msgs) - 1; i >= 0 && !s.Look; i-- {
		if vm.Msgs[i].Pending {
			vm.Msgs[i].Stop = true
			return nil
		}
	}
	busy, err := c.Chats.Busy(ctx, vm.ChatID)
	if busy && err == nil && slices.ContainsFunc(vm.Proposals, func(p ProposalVM) bool { return p.Since != "" }) {
		// a confirmed call says itself that it is being done: the line with Stop is for a run or a research only
		err = c.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.runs WHERE status IN ('starting','running') AND (chat_id=$1 OR run_key LIKE ANY (SELECT 'research:' || id || ':%' FROM ao.runs WHERE chat_id=$1)))`, vm.ChatID).Scan(&busy)
	}
	vm.Busy, vm.Pending = busy, vm.Pending || busy
	if busy && err == nil {
		vm.Researching, err = c.Chats.Researching(ctx, vm.ChatID)
	}
	return err
}
