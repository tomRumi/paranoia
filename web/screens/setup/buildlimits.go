package setup

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/settings"
	"agent_orchestrator/web/core"
)

// The Limits page and its saves (design v3 §5). The rules, the rows and the history live in pkg/service/settings; each handler parses the form, calls one method with the signed-in
// owner and shows the answer.

func (s *S) limitsPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showLimits(w, r, u, 200, "", "")
}

func (s *S) showLimits(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, ok string) {
	p, err := s.Settings.Limits(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.page(w, r, u, status, "Limits", []core.Crumb{{Label: "Settings", Href: "/settings/limits"}, {Label: "Limits"}}, "limits", map[string]any{"Paused": p.Paused, "NoProgress": p.NoProgress, "NoProgressUnreadable": p.NoProgressUnreadable, "Horizon": p.Horizon,
		"Build": p.Build, "BuildProblem": p.BuildProblem, "Never": p.Never, "NeverUnreadable": p.NeverUnreadable, "Rows": p.Rows, "Refusal": refusal, "Ok": ok})
}

// saved answers a save of the Limits page: a refusal is the page again with its words (a 400 is a bad request, said plainly), anything else is the database's.
func (s *S) saved(w http.ResponseWriter, r *http.Request, u *core.User, err error, ok string) {
	var ref contract.Refusal
	switch {
	case errors.As(err, &ref) && ref.Code == 400:
		http.Error(w, ref.Text, 400)
	case errors.As(err, &ref):
		s.showLimits(w, r, u, ref.Code, ref.Text, "")
	case err != nil:
		http.Error(w, "could not save: "+err.Error(), 500)
	default:
		s.showLimits(w, r, u, 200, "", ok)
	}
}

func (s *S) limitsSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		a := r.PostForm.Get("action")
		if a != "pause" && a != "resume" {
			http.Error(w, "bad action", 400)
			return
		}
		err := s.Settings.SetPaused(r.Context(), contract.ActorID(u.ID), a == "pause")
		next := r.PostForm.Get("next") // the redirect stays local: a path of this site (the web edge's check)
		if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
			next = "/settings/limits"
		}
		if err != nil {
			http.Error(w, "could not save: "+err.Error(), 500)
			return
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
	})(w, r, u)
}

// buildLimitsSave sets the limits every project image build runs under.
func (s *S) buildLimitsSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		f := r.PostForm
		min, e1 := strconv.Atoi(strings.TrimSpace(f.Get("image_build_minutes")))
		cpus, e2 := strconv.ParseFloat(strings.TrimSpace(f.Get("image_build_cpus")), 64)
		pids, e3 := strconv.Atoi(strings.TrimSpace(f.Get("image_build_pids")))
		disk, e4 := strconv.Atoi(strings.TrimSpace(f.Get("image_build_disk_gib")))
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
			s.showLimits(w, r, u, 422, "Not saved: minutes, cpus, processes and disk are numbers.", "")
			return
		}
		err := s.Settings.SaveBuildLimits(r.Context(), contract.ActorID(u.ID), dom.BuildLimits{Minutes: min, Memory: f.Get("image_build_memory"), CPUs: cpus, Pids: pids, DiskGiB: disk})
		s.saved(w, r, u, err, "Build limits saved; the next build runs under them.")
	})(w, r, u)
}

// noProgressSave sets the two limits an agent run has: minutes without a log line or tool call, and the horizon in hours.
func (s *S) noProgressSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		n, e1 := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("no_progress_minutes")))
		h, e2 := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("run_horizon_hours")))
		if e1 != nil || e2 != nil { // not numbers: out of range for the service's own words
			n, h = 0, 0
		}
		s.saved(w, r, u, s.Settings.SaveRunLimits(r.Context(), contract.ActorID(u.ID), n, h), "Saved: the next look at each run uses these limits.")
	})(w, r, u)
}

// limitSave sets one row of the page's one-by-one limits: the posted key and value.
func (s *S) limitSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		key := r.PostForm.Get("key")
		err := s.Settings.SaveLimit(r.Context(), contract.ActorID(u.ID), key, r.PostForm.Get("value"))
		label := key
		for _, row := range dom.LimitRows {
			if row.Key == key {
				label = row.Label
			}
		}
		s.saved(w, r, u, err, "Saved: "+label+".")
	})(w, r, u)
}
