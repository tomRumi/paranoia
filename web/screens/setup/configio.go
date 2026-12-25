package setup

// Config export and import on the owner's Settings (the GUI of `ao config export` and `ao config import`, LLD 2.3). Export gives the same files as the command, as one download
// (configexport.Files, Pack), and with a config repository set (the setting config_repo) also commits them there. Import shows first what an uploaded export would add and what is
// here already and left as it is (seed.Plan, nothing written), and imports that same upload only when the owner confirms (seed.ImportOnto). Both are the owner's alone.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/web/core"
)

// maxUpload bounds the uploaded export (packed): a real one is tens of kilobytes; Unpack bounds it unpacked.
const maxUpload = 8 << 20

// A previewed upload waits here, by a random token, for its confirm: the confirm imports exactly the files that were previewed, by the owner who previewed them, once.
// It lives in this process only; a restart or half an hour drops it, and the owner uploads again.
type pendingImport struct {
	user  int64
	sum   string
	files map[string][]byte
	at    time.Time
}

type pendingImports struct {
	mu sync.Mutex
	m  map[string]pendingImport
}

const pendingFor, pendingMax = 30 * time.Minute, 8

func (p *pendingImports) put(x pendingImport) string {
	b := make([]byte, 16)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]pendingImport{}
	}
	for k, v := range p.m {
		if time.Since(v.at) > pendingFor || len(p.m) >= pendingMax {
			delete(p.m, k)
		}
	}
	p.m[tok] = x
	return tok
}

// take hands out the upload of tok once, to the user who previewed it.
func (p *pendingImports) take(tok string, user int64) (pendingImport, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	x, ok := p.m[tok]
	if !ok || x.user != user || time.Since(x.at) > pendingFor {
		return pendingImport{}, false
	}
	delete(p.m, tok)
	return x, true
}

// configScript is ops/config/commit.sh as deployed (AO_CONFIG_SCRIPT); "" when this instance has none, and an export with a config repository says so.
func configScript() string { return os.Getenv("AO_CONFIG_SCRIPT") }

// configRepo is the setting config_repo: the path of a git working copy the app's user can write. Unset in production for now: /srv/vps_config is root's, so the export there
// stays ops/config-export-live.sh's, and the page offers the download only.
func (s *S) configRepo(r *http.Request) string {
	var repo string
	s.DB.QueryRow(r.Context(), `SELECT value#>>'{}' FROM ao.settings WHERE key='config_repo'`).Scan(&repo)
	return repo
}

func (s *S) cfgPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showCfg(w, r, u, 200, map[string]any{})
}

// showCfg draws the page with data (the preview or the outcome of an import, a refusal) and the last export.
func (s *S) showCfg(w http.ResponseWriter, r *http.Request, u *core.User, status int, data map[string]any) {
	data["Repo"] = s.configRepo(r)
	var at time.Time
	var after []byte
	if s.DB.QueryRow(r.Context(), `SELECT at, coalesce(after,'{}') FROM ao.history WHERE action='config.exported' ORDER BY id DESC LIMIT 1`).Scan(&at, &after) == nil {
		var last struct {
			Files                 int
			Repo, Commit, Problem string
			Made                  bool
		}
		json.Unmarshal(after, &last)
		last.Commit = short(last.Commit)
		data["Last"], data["LastAt"] = last, at.UTC().Format("2006-01-02 15:04 UTC")
	}
	s.page(w, r, u, status, "Config export and import", []core.Crumb{{Label: "Settings", Href: "/settings/limits"}, {Label: "Config"}}, "config_io", data)
}

// cfgExport sends the export as one .tar.gz and, with config_repo set, commits the same files there first. A failed commit does not stop the download: it is said on the
// page (the last export) and in the history.
func (s *S) cfgExport(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		ctx := r.Context()
		files, err := s.exportFiles(r)
		var bundle []byte
		if err == nil {
			bundle, err = configexport.Pack(files)
		}
		if err != nil {
			s.showCfg(w, r, u, 422, map[string]any{"Refusal": "Nothing was exported: " + err.Error()})
			return
		}
		after := map[string]any{"files": len(files)}
		summary := fmt.Sprintf("exported the configuration (%d files)", len(files))
		if repo := s.configRepo(r); repo != "" {
			after["repo"] = repo
			commit, made, err := "", false, error(nil)
			if script := configScript(); script == "" {
				err = errors.New("this instance has no commit script (AO_CONFIG_SCRIPT)")
			} else {
				commit, made, err = configexport.Commit(ctx, script, repo, files, "config export from Paranoia "+s.revision())
			}
			if err != nil {
				after["problem"] = err.Error()
				summary += "; NOT committed to " + repo + ": " + err.Error()
			} else {
				after["commit"], after["made"] = commit, made
				summary += map[bool]string{true: "; committed " + short(commit) + " to " + repo, false: "; nothing had changed in " + repo + " (at " + short(commit) + ")"}[made]
			}
		}
		aj, _ := json.Marshal(after)
		if _, err := s.DB.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary,after) VALUES ($1,'config','config.exported',$2,$3)`, u.ID, summary, aj); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="paranoia-config-`+time.Now().UTC().Format("20060102-150405")+`.tar.gz"`)
		w.Write(bundle)
	})(w, r, u)
}

// exportFiles are the files `ao config export` writes: Export (one READ ONLY transaction) and skills.json when this box has a skills store.
func (s *S) exportFiles(r *http.Request) (map[string][]byte, error) {
	if s.Skills == nil {
		return configexport.Files(r.Context(), s.DB, "", nil)
	}
	return configexport.Files(r.Context(), s.DB, s.Skills.Repo, s.Skills.Head)
}

func (s *S) revision() string {
	if s.Core.Version != "" {
		return s.Core.Version + " (commit " + short(s.Core.Revision) + ")"
	}
	return "commit " + short(s.Core.Revision)
}

func short(c string) string { return c[:min(12, len(c))] }

// cfgImportPreview reads an uploaded export and shows what importing it would add and what is here already (seed.Plan, rolled back). The upload waits for the confirm.
func (s *S) cfgImportPreview(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		r.Body = http.MaxBytesReader(w, r.Body, maxUpload+64<<10)
		if err := r.ParseMultipartForm(maxUpload); err != nil {
			s.showCfg(w, r, u, 413, map[string]any{"Refusal": fmt.Sprintf("Nothing was imported: the upload could not be read (an export is at most %d MiB).", maxUpload>>20)})
			return
		}
		f, _, err := r.FormFile("bundle")
		if err != nil {
			s.showCfg(w, r, u, 422, map[string]any{"Refusal": "Nothing was imported: choose an export file (.tar.gz) first."})
			return
		}
		defer f.Close()
		var raw bytes.Buffer
		raw.ReadFrom(f)
		h := sha256.Sum256(raw.Bytes())
		sum := hex.EncodeToString(h[:])
		files, err := configexport.Unpack(bytes.NewReader(raw.Bytes()))
		var plan seed.Outcome
		if err == nil {
			plan, err = seed.Plan(r.Context(), s.DB, files)
		}
		if err != nil {
			s.showCfg(w, r, u, 422, map[string]any{"Refusal": "Nothing was imported: " + err.Error()})
			return
		}
		data := map[string]any{"Plan": plan, "Sum": short(sum), "Count": len(files)}
		if ref, ok := files["skills.json"]; ok {
			data["Skills"] = string(bytes.TrimSpace(ref))
		}
		data["Token"] = s.imports.put(pendingImport{user: u.ID, sum: sum, files: files, at: time.Now()})
		s.showCfg(w, r, u, 200, data)
	})(w, r, u)
}

// cfgImportConfirm imports the previewed upload (by its token) and says what it added. What is here already stays as it is.
func (s *S) cfgImportConfirm(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		x, ok := s.imports.take(r.PostForm.Get("token"), u.ID)
		if !ok {
			s.showCfg(w, r, u, 409, map[string]any{"Refusal": "Nothing was imported: this preview is no longer open (it was imported already, is older than half an hour, or the app restarted). Upload the export again."})
			return
		}
		out, err := seed.ImportOnto(r.Context(), s.DB, x.files)
		if err != nil {
			s.showCfg(w, r, u, 422, map[string]any{"Refusal": "Nothing was imported: " + err.Error()})
			return
		}
		if s.Memory != nil {
			s.Memory.AfterSave(r.Context()) // imported agents and workflows
		}
		data := map[string]any{"Done": out, "Sum": short(x.sum)}
		summary := fmt.Sprintf("imported the config export %s: %d added, %d already there and left as they are", short(x.sum), len(out.Added), len(out.Left))
		if len(out.Retired) > 0 {
			summary += "; with an evidence kind retired since (its gate cannot pass until Update from template): " + strings.Join(out.Retired, ", ")
		}
		if ref, ok := x.files["skills.json"]; ok {
			msg, err := skills.RestoreRef(r.Context(), s.Skills, ref)
			if err != nil {
				msg = err.Error()
			}
			data["SkillsDone"] = msg
			summary += "; " + msg
		}
		if _, err := s.DB.Exec(r.Context(), `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'config','config.imported',$2)`, u.ID, summary); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		s.showCfg(w, r, u, 200, data)
	})(w, r, u)
}
