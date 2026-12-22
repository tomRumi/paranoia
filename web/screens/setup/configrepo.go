package setup

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/web/core"
)

// cfgRepoSave sets config_repo, or clears it (empty): the service holds the rules (an absolute path of a git working copy that is there).
func (s *S) cfgRepoSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		repo, by := r.PostForm.Get("repo"), contract.ActorID(u.ID)
		var err error
		if repo == "" {
			err = s.Settings.ClearConfigRepo(r.Context(), by)
		} else {
			err = s.Settings.SetConfigRepo(r.Context(), by, repo)
		}
		var ref contract.Refusal
		switch {
		case errors.As(err, &ref):
			s.showCfg(w, r, u, ref.Code, map[string]any{"Refusal": ref.Text})
		case err != nil:
			http.Error(w, err.Error(), 500)
		default:
			http.Redirect(w, r, "/settings/config?saved=0", http.StatusSeeOther)
		}
	})(w, r, u)
}

// isGitDir is the disk side of the config repository's rule: path holds a .git directory this app can read.
func isGitDir(path string) bool {
	st, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil && st.IsDir()
}
