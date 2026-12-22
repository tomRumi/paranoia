package setup

// Common rules and project instructions: versions of instruction_versions. The page parses the form and renders; every rule is the service's (pkg/service/agents).

import (
	"errors"
	"net/http"

	"agent_orchestrator/pkg/contract"
	agsvc "agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/web/core"
)

// instructionData is what the instructions template draws.
func instructionData(in agsvc.Instructions, what, action, help string, refusal, ok string, typed string) map[string]any {
	text := in.Text
	if refusal != "" {
		text = typed
	}
	return map[string]any{"What": what, "Action": action, "Text": text, "Version": in.Version, "Versions": versionRows(in.Versions), "Refusal": refusal, "Ok": ok, "Help": help}
}

// notFound says whether err is the service's 404 (a missing agent or project): the page answers it as a missing page.
func notFound(err error) bool {
	var rf contract.Refusal
	return errors.As(err, &rf) && rf.Code == 404
}

func (s *S) commonPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showCommon(w, r, u, 200, "", "")
}

func (s *S) showCommon(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, ok string) {
	in, err := s.Agents.Common(r.Context())
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	d := instructionData(in, "Common rules", "/agents/common", "Read by every agent in every run, before its own instructions.", refusal, ok, r.PostForm.Get("instructions"))
	d["Default"], d["Common"] = isDefaultText(in.Versions, in.Version), true
	s.page(w, r, u, status, "Common rules", []core.Crumb{{Label: "Common rules"}}, "instructions", d)
}

func (s *S) commonSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		n, err := s.Agents.SaveCommon(r.Context(), contract.ActorID(u.ID), r.PostForm.Get("instructions"))
		s.after(w, r, u, err, n, "/agents/common", s.showCommon)
	})(w, r, u)
}

func (s *S) projInstrPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showProjInstr(w, r, u, 200, "", "")
}

func (s *S) showProjInstr(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, ok string) {
	slug := r.PathValue("slug")
	in, err := s.Agents.Project(r.Context(), slug)
	if notFound(err) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	s.page(w, r, u, status, slug+" instructions", []core.Crumb{{Label: slug}, {Label: "Instructions"}}, "instructions",
		instructionData(in, "Project instructions of "+slug, "/projects/"+slug+"/instructions", "Read by every agent working on a card of this project, after its own instructions.", refusal, ok, r.PostForm.Get("instructions")))
}

func (s *S) projInstrSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		slug := r.PathValue("slug")
		n, err := s.Agents.SaveProject(r.Context(), contract.ActorID(u.ID), slug, r.PostForm.Get("instructions"))
		if notFound(err) {
			http.NotFound(w, r)
			return
		}
		s.after(w, r, u, err, n, "/projects/"+slug+"/instructions", s.showProjInstr)
	})(w, r, u)
}
