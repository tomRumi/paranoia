package setup

// Update Paranoia on the owner's Settings: the owner presses a button and the box deploys Forgejo's protected main, or, on an install from GitHub, the newest release there. The app deploys nothing and holds no root: it writes a request
// file (one line, the time and the owner), and a root systemd path unit on the box sees the file change, runs the deploy and writes a status file, which this page shows.

import (
	"errors"
	"net/http"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/web/core"
)

func (s *S) deployPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can update Paranoia.", http.StatusForbidden)
		return
	}
	s.showDeploy(w, r, u, 200, map[string]any{})
}

// deploy is the request and the status of an update, with what runs.
func (s *S) deploy() ops.Deploy {
	return ops.Deploy{DB: s.DB, Version: s.Core.Version, Revision: s.Core.Revision}
}

// showDeploy draws the page: the running version, the last outcome from the status file, and whether a request is waiting for the box to start it.
func (s *S) showDeploy(w http.ResponseWriter, r *http.Request, u *core.User, status int, data map[string]any) {
	d := s.deploy()
	data["SetUp"], data["Version"], data["Repo"] = d.SetUp(), s.Core.VersionLine(), d.Source()
	if data["Repo"] != "" {
		data["Release"] = d.Newest(r.Context())
	}
	st, seen := d.Status()
	if seen {
		data["Status"], data["StatusAt"] = st, st.When.UTC().Format("2006-01-02 15:04 UTC")
		data["Active"] = st.State == "running" || st.State == "waiting" // a queued request ends by itself: keep the page fresh
	}
	if at := d.Waiting(st, seen); at != "" {
		data["Waiting"], data["Active"], data["WaitingMemory"] = at, true, d.RequestKind() == "memory"
	}
	s.page(w, r, u, status, "Update Paranoia", []core.Crumb{{Label: "Settings", Href: "/settings/limits"}, {Label: "Update"}}, "deploy", data)
}

// deployRequest asks the box to deploy (ops.Deploy.Request) and answers with the page.
func (s *S) deployRequest(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		if !core.SameOrigin(r) {
			http.Error(w, "Nothing was requested: the request does not say it comes from this site.", http.StatusForbidden)
			return
		}
		if err := s.deploy().Request(r.Context(), u.ID, u.Login, r.PostFormValue("release"), r.PostFormValue("commit")); err != nil {
			code, text := 500, err.Error()
			var rf contract.Refusal
			if errors.As(err, &rf) {
				code, text = rf.Code, rf.Text
			}
			s.showDeploy(w, r, u, code, map[string]any{"Refusal": text})
			return
		}
		http.Redirect(w, r, "/settings/deploy", http.StatusSeeOther)
	})(w, r, u)
}
