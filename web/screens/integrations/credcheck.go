package integrations

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/web/core"
)

// The Check of a credential: a credential has no check of its own (the vault holds a value; only the thing that uses it can say whether it works), so Check asks each user of
// the credential its own check (the tool server's, the code host's, the model provider's, the skill source's fetch) and shows each one's answer under the credential, in the same
// words as on the user's own page. A credential nothing uses says so plainly: there is nothing to try it against.

// credCheckRow is one user of the credential and what its last check said.
type credCheckRow struct {
	Words, Href string
	Check       checkVM
	Note        string // set when the user has no check to run (a secret file)
}

type credCheckVM struct {
	Rows    []credCheckRow
	Nothing bool // nothing uses the credential
}

// runUse runs the check of one user of a credential, recording its outcome as the user's own page does. It returns what stopped the check from running at all (no broker, no such
// thing): then nothing new was recorded, and the page must not show the user's older result as the answer to this press (it says the check did not run).
// A skill source is only probed (a read-only look at the git address with the token), never fetched: the probe's answer is shown at once, by lastOf, and is not stored, because
// a fetch moves the source's head and the Check of a credential must not.
func (s *S) runUse(ctx context.Context, by int64, u domain.Use) error {
	var err error
	switch u.Kind {
	case domain.UseToolServer:
		_, err = s.ToolServers.Check(ctx, u.Name)
	case domain.UseCodeHost:
		if s.CodeHosts != nil {
			_, err = s.CodeHosts.Check(ctx, u.Name)
		}
	case domain.UseProvider:
		if s.Providers != nil {
			_, err = s.Providers.Check(ctx, by, u.Name)
		}
	}
	return err
}

// useKey names a use in the page's address (the ones whose check did not run).
func useKey(u domain.Use) string { return string(u.Kind) + "/" + u.Name }

// lastOf is the last check of one user, from what its own page keeps.
func (s *S) lastOf(ctx context.Context, u domain.Use, notRun map[string]bool) credCheckRow {
	row := credCheckRow{Words: useWordsVM(u).Words, Href: u.Href}
	if notRun[useKey(u)] { // this press's answer is that the check did not run; an older result is not it
		row.Note = "The check did not run. Open its page to see why, then press Check again."
		return row
	}
	switch u.Kind {
	case domain.UseToolServer:
		if t, err := s.ToolServers.Get(ctx, u.Name); err == nil {
			row.Check = checkOf(domain.KindToolServer, u.Name, t.LastCheck)
		}
	case domain.UseCodeHost:
		if s.CodeHosts != nil {
			if h, err := s.CodeHosts.Get(ctx, u.Name); err == nil {
				row.Check = checkOf(domain.KindCodeHost, u.Name, h.LastCheck)
			}
		}
	case domain.UseProvider:
		if s.Providers != nil {
			if p, err := s.Providers.Get(ctx, u.Name); err == nil {
				row.Check = checkOf(domain.KindProvider, u.Name, p.LastCheck)
			}
		}
	case domain.UseSkillSource:
		if s.SkillSources != nil { // a read-only probe, now: not the last fetch, which a Check does not move
			if c, err := s.SkillSources.Probe(ctx, u.Name); err != nil {
				row.Note = "The check did not run. Open its page to see why, then press Check again."
			} else {
				row.Check = checkOf(domain.KindSkillSource, u.Name, c)
			}
		}
	default:
		row.Note = "A file in a run's container: nothing here can try it. A run that reads it shows whether it works."
	}
	if row.Note == "" && !row.Check.Checked {
		row.Note = "Not checked yet."
	}
	return row
}

// credCheckOf is the Check answer shown under a credential: each user's last check, or the plain words that nothing uses it.
func (s *S) credCheckOf(ctx context.Context, uses []domain.Use, notRun map[string]bool) credCheckVM {
	vm := credCheckVM{Nothing: len(uses) == 0}
	for _, u := range uses {
		vm.Rows = append(vm.Rows, s.lastOf(ctx, u, notRun))
	}
	return vm
}

// credentialCheck runs the check of every user of the credential, then redirects to the page that shows their answers (post/redirect/get).
func (s *S) credentialCheck(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "check a credential") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	l, err := s.Credentials.List(r.Context(), domain.CredentialFilter{IncludeManaged: true})
	if err != nil {
		http.Error(w, "The credentials cannot be listed: the database did not answer.", http.StatusServiceUnavailable)
		return
	}
	for _, e := range l.Entries {
		if e.Name != name {
			continue
		}
		q := url.Values{"checked": {name}}
		for _, use := range e.UsedBy {
			if err := s.runUse(r.Context(), u.ID, use); err != nil {
				q.Add("notrun", useKey(use))
			}
		}
		for _, k := range []string{"scope", "class", "managed"} {
			if v := r.PostForm.Get("in_" + k); v != "" && v != "all" {
				q.Set(k, v)
			}
		}
		http.Redirect(w, r, credentialsPath+"?"+q.Encode()+"#cred-"+url.PathEscape(name), http.StatusSeeOther)
		return
	}
	http.NotFound(w, r)
}
