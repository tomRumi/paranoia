package chat

import "agent_orchestrator/pkg/chat"

// ThreadVM is the /chat/{agent} page and its htmx fragment, and the thread of the pane.
type ThreadVM struct {
	Agent, Model, Key string
	ChatID            int64     // 0: a new session, stored with its first message
	Agents            []AgentVM // the left column: every agent one can chat with
	List              ListVM    // the open agent's sessions, newest first
	ToField           bool      // the field takes the focus
	Busy              bool      // work is under way with no message waiting for it
	Researching       bool      // and it is a research
	Msgs              []MsgVM
	Pending           bool
	Error             string
	Awaiting          int
	CanCheckAll       bool
	Proposals         []ProposalVM // held writes of an attended run, waiting for Do it or Drop
	Starts            []StartVM    // cards the deputy-owner proposed to start
	Notes             []NoteVM     // memory notes set aside and not yet settled: shown, with no buttons
	CanEndResearch    bool         // the chat holds a research workspace the owner may end
	// X starts every id of the thread: "" on the Chat page, "pane-" in the pane beside a page, so the two never meet (pane.go)
	X       string
	At      *chat.PageRef // the page the pane is beside, shown above the field; nil: none
	Draft   string        // text that was not sent, put back in the field
	Sent    bool          // this thread answers a send that stored the message
	Started bool          // and that message started the session
	HeadOOB bool          // the pane's head comes with the thread, out of band
	// Earlier: the thread has older messages than the ones drawn
	Earlier bool
	About   AboutVM
	// Projects are what a new session can be about; Picked is the one a send that failed had chosen
	Projects []chat.ProjectChoice
	Picked   string
}

// AgentVM is one agent of the left column; On is the open one.
type AgentVM struct {
	Name string
	On   bool
}

// The thread of one session, for the Chat page and for the pane beside a page, and the pane's head (pane.go).
const threadTplText = `
{{define "pane"}}{{template "pane_head" .}}{{template "thread" .}}{{end}}

{{define "pane_head"}}<div class="pane-head" id="pane-head"{{if .HeadOOB}} hx-swap-oob="true"{{end}}><select class="form-select form-select-sm" name="chat" aria-label="Session" hx-get="/chat-pane" hx-include="#pane-at" hx-target="#pane-body">{{if not .ChatID}}<option value="new" selected>New session</option>{{end}}{{range .List.Live}}{{template "pane_option" .}}{{end}}{{if .List.Archived}}<optgroup label="Archived">{{range .List.Archived}}{{template "pane_option" .}}{{end}}</optgroup>{{end}}</select><button type="button" class="btn btn-sm btn-outline-secondary" id="pane-new" hx-get="/chat-pane?chat=new" hx-include="#pane-at" hx-target="#pane-body">New session</button><a class="btn btn-sm btn-link px-0" href="/chat/{{.Agent}}/{{if .ChatID}}{{.ChatID}}{{else}}new{{end}}">Chat page</a></div>{{end}}

{{define "pane_option"}}<option value="{{.ID}}"{{if .On}} selected{{end}}>{{.Label}}{{with .Project}} · {{.}}{{end}} · {{if .Archived}}ended{{else}}{{.Date}}{{end}}</option>{{end}}

{{define "thread"}}<div class="thread" id="{{.X}}thread"><div class="msgs" id="{{.X}}msgs">{{template "msgs" .}}</div><div class="rc composer">{{with .List.Shown}}{{if .Archived}}<div class="chat-ended sm" id="{{$.X}}ended" role="status">{{.Why}}. {{if .Deletes}}{{.Deletes}}. {{end}}{{if .Ending}}Not done yet: {{.Ending}}.{{if not .Look}} A message cannot be sent until it is.{{end}}{{else if not .Look}}Writing here opens it again.{{end}}</div>{{end}}{{if .Schedule}}<div class="chat-ended sm">A schedule made this session and owns it.</div>{{end}}{{if .Look}}<div class="chat-ended sm">The deputy-owner opened this session to look at alerts. It can be read, not written to.</div>{{end}}{{end}}<form class="comp{{if .List.Look}} d-none{{end}}" id="{{.X}}chat-form"{{if .Sent}} data-sent{{if .Started}}="new"{{end}}{{end}} hx-post="/chat/{{.Agent}}/{{if .ChatID}}{{.ChatID}}{{else}}new{{end}}" hx-encoding="multipart/form-data" hx-target="#{{.X}}thread"{{if .X}} hx-include="#pane-at"{{end}} hx-swap="outerHTML" hx-status:4xx="swap:none" hx-status:5xx="swap:none" hx-disabled-elt="find button.send"><input type="hidden" name="key" value="{{.Key}}">{{template "about_pick" .}}{{with .At}}<div class="pane-ctx xs mu" id="pane-ctx"><span class="pane-ctx-on">On this page: <b>{{.Title}}</b> ({{.Path}}){{with .Card}}, card {{.}}{{end}}{{with .Project}}, project {{.}}{{end}}</span><span class="pane-ctx-off">This page is not sent.</span> <button type="button" class="btn btn-sm btn-link p-0">Remove</button><input type="hidden" name="with_page" value="1"></div>{{end}}<div class="chat-why" id="{{.X}}chat-why">{{template "why" .}}</div><div class="chat-why" id="{{.X}}chat-polled"></div><textarea name="text" id="{{.X}}chat-input" rows="2" placeholder="Message {{.Agent}}" aria-label="Message" data-enter="1"{{if .ToField}} autofocus{{end}}>{{.Draft}}</textarea><div class="picked" id="{{.X}}chat-picked" aria-live="polite"></div><div class="cf"><span class="xs mu hm">{{.Model}}</span><span class="grow"></span>{{if not .X}}{{with .List.Shown}}{{if not (or .Archived .Schedule .Look)}}<button type="button" class="btn btn-sm btn-outline-secondary" id="end-session" hx-status:4xx="swap:none" hx-status:5xx="swap:none" hx-post="/chat/{{$.Agent}}/{{.ID}}/end" hx-target="#thread" hx-swap="outerHTML" hx-disabled-elt="this" aria-label="End session {{.Label}}">End session</button>{{end}}{{end}}{{end}}<label class="ic" title="Attach pictures: choose files, or paste a screenshot" aria-label="Attach pictures">{{ic "clip"}}<input type="file" name="file" id="{{.X}}attach-file" class="fileinp" multiple accept="image/png,image/jpeg,image/webp,image/gif" data-pick="#{{.X}}chat-picked"></label><button class="send" aria-label="Send">{{ic "up"}}</button></div></form></div></div>{{end}}

{{define "why"}}{{if .Error}}<div class="sm tiny-bad chat-err" role="alert">{{.Error}}</div>{{end}}{{end}}

{{define "why_oob"}}<div class="chat-why" id="{{.X}}chat-why" hx-swap-oob="true">{{template "why" .}}</div>{{end}}

{{define "polled_oob"}}<div class="chat-why" id="{{.X}}chat-polled" hx-swap-oob="true">{{template "why" .}}</div>{{end}}

{{define "gone"}}<div class="rc msgl" id="{{.X}}msgl"><div class="sm" role="alert"><span class="badge spill warn text-wrap">This session was deleted.</span></div><div><button type="button" class="btn btn-sm btn-outline-secondary" id="{{.X}}gone-new" hx-status:4xx="swap:none" hx-status:5xx="swap:none" hx-post="/chat/{{.Agent}}/{{.ChatID}}/stop" hx-include="#{{.X}}chat-input{{if .X}}, #pane-at{{end}}" hx-target="#{{.X}}thread" hx-swap="outerHTML" hx-disabled-elt="this">New session</button></div></div>{{end}}

{{define "stop"}}<button type="button" class="btn btn-sm btn-outline-secondary" id="{{.X}}stop-session" hx-status:4xx="swap:none" hx-status:5xx="swap:none" hx-post="/chat/{{.Agent}}/{{.ChatID}}/stop" hx-include="#{{.X}}chat-input{{if .X}}, #pane-at{{end}}" hx-target="#{{.X}}thread" hx-swap="outerHTML" hx-disabled-elt="this">Stop</button>{{end}}

{{define "msgs"}}<div class="rc msgl" id="{{.X}}msgl"{{if .Pending}} hx-status:4xx="swap:none" hx-status:5xx="swap:none" hx-get="/chat/{{.Agent}}/{{.ChatID}}/thread" hx-trigger="every 2s" hx-target="#{{.X}}msgs" hx-swap="innerHTML"{{end}}>{{template "about_top" .}}{{if .Earlier}}<a class="xs link" href="/chat/{{.Agent}}/{{.ChatID}}">Earlier messages are on the Chat page</a>{{end}}{{if not .Msgs}}<div class="empty">No messages yet. Ask {{.Agent}} anything.</div>{{end}}{{range .Msgs}}{{if eq .Role "user"}}{{if .Body}}<div class="mu-b">{{.Body}}</div>{{end}}{{with .At}}<div class="xs mu mu-at">Sent from <a class="link" href="{{.Path}}">{{or .Title .Path}}</a></div>{{end}}{{if .Pics}}<div class="pics">{{range .Pics}}<a class="pic" href="{{.Href}}" target="_blank" rel="noopener"><img src="{{.Href}}" alt="{{.Name}}" loading="lazy"></a>{{end}}</div>{{end}}{{if .Pending}}<div class="xs mu chat-wait">{{st "running" 12}} {{$.Agent}} is working on it{{if .RunID}} · <a class="link" href="/runs/{{.RunID}}">run R-{{.RunID}}</a>{{end}}{{if .Stop}} {{template "stop" $}}{{end}}</div>{{if .Lines}}<div class="logb chat-live" id="{{$.X}}chat-live">{{range .Lines}}{{template "log_line" .}}{{end}}</div>{{end}}{{end}}{{else if eq .Role "agent"}}<div class="ma">{{with .Rich}}<div class="rich">{{.}}</div>{{end}}{{if .RunID}}<a class="xs link chat-run" href="/runs/{{.RunID}}">Run R-{{.RunID}}: log and tool calls</a>{{end}}</div>{{else if .Research}}{{template "research_line" .}}{{else if .Note}}<div class="sm mu chat-note">{{.Body}}</div>{{else if .Access}}<div class="sm mu chat-access">{{.Body}}</div>{{else if .Stopped}}<div class="sm mu chat-stopped">{{.Body}}{{if .RunID}} <a class="xs link" href="/runs/{{.RunID}}">Run R-{{.RunID}}</a>{{end}}</div>{{else}}<div class="sm"><span class="badge spill warn">{{.Body}}</span>{{if .FixHref}} <a class="xs link" href="{{.FixHref}}">{{.FixLabel}}</a>{{end}}{{if .RunID}}{{if .FixHref}} <span class="xs mu">·</span>{{end}} <a class="xs link" href="/runs/{{.RunID}}">Run R-{{.RunID}}</a>{{end}}</div>{{end}}{{end}}{{if .Busy}}<div class="xs mu chat-wait">{{st "running" 12}} {{if .Researching}}research is still running{{else}}a run of this session is still going{{end}} {{template "stop" .}}</div>{{end}}{{template "about_asks" .}}{{template "proposals" .}}{{template "notes" .}}{{template "starts" .}}{{template "research_end" .}}</div>{{end}}
`
