package chat

import (
	"net/http"

	"agent_orchestrator/web/core"
)

// endResearch deletes the researcher's workspace and session of this session (the owner's End research button in the thread): the volume goes, and the next research call starts fresh.
func (c *C) endResearch(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, chatID, ok := c.target(w, r, u)
	if !ok {
		return
	}
	if c.Research == nil || chatID == 0 {
		http.NotFound(w, r)
		return
	}
	eerr := c.Research.End(r.Context(), chatID, "the owner pressed End research")
	vm, err := c.threadVM(r.Context(), u, agent, chatID, false, prefix(r))
	if err != nil {
		vm.Error = err.Error()
	}
	if eerr != nil && vm.Error == "" {
		vm.Error = eerr.Error()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("msgs", vm)))
}

const researchTplText = `
{{define "research_line"}}<div class="mr{{if or (eq .Screen "flagged") (eq .Screen "unscreened")}} mr-sus{{end}}" data-research="{{.Research}}"><div class="mr-h xs mu">Research {{.Research}} {{if .RunID}}<a class="link" href="/runs/{{.RunID}}">(run R-{{.RunID}})</a>{{end}}{{template "screen_mark" .}}</div>{{with .Rich}}<div class="rich">{{.}}</div>{{end}}{{range .Paras}}<p>{{.}}</p>{{end}}</div>{{end}}
{{define "screen_mark"}}{{if eq .Screen "flagged"}} <span class="badge spill bad" data-screen="flagged">suspect</span> <span class="mr-why">score {{.Score}}: it may hold instructions aimed at the agent; the deputy-owner was told</span>{{else if eq .Screen "unscreened"}} <span class="badge spill warn" data-screen="unscreened">unscreened</span> <span class="mr-why">{{.ScreenReason}}; the deputy-owner was told to treat it as suspect</span>{{else if eq .Screen "scored"}} <span class="mr-why" data-screen="scored">screened, score {{.Score}}</span>{{end}}{{end}}
{{define "research_end"}}{{if .CanEndResearch}}<div class="sm chat-research" id="{{.X}}research-end"><form class="chat-inline" hx-post="/chat/{{.Agent}}/{{.ChatID}}/end-research" hx-target="#{{.X}}msgs" hx-swap="innerHTML" hx-confirm="End research? The researcher's workspace and session of this session are deleted; the next research starts fresh."><button class="btn btn-sm btn-outline-secondary" id="{{.X}}end-research">End research</button> <span class="xs mu">deletes the researcher's workspace and session of this session</span></form></div>{{end}}{{end}}
`
