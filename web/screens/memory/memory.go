// Package memory is the memory review (backlog M4.4, M7.0 D4): what runs learned lands unverified in hms and recall shows it marked. This page lists a project's staged notes and its active
// notes, each with its author (the grant name of the token that wrote it: the agent, or owner), so the owner sees what agents learned without a transcript. The owner can Verify a staged note
// (it becomes an ordinary note and loses the mark) or Retire any note (hms deletes it; its text stays in hms's git history); each is a history row. The deputy-owner's daily curation
// (pkg/deputy/curate) verifies, retires and merges too; who verified a project's note is pkg/memory/record's, which this page writes for the owner: only the owner's word is one an answer
// given for the owner may rest on, also after the note is merged into the wiki, until the owner stops it here. The app holds no memory token: every read
// and change goes through the broker's admin socket, which uses the namespace's admin token. The namespace is the hms project. The full memory screens are Inc 6.
package memory

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/memory/record"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Caller is the broker's memory call (broker.AdminClient).
type Caller interface {
	MemoryCall(ctx context.Context, ns string, kind memory.Kind, tool string, args map[string]any) (string, error)
}

// Deps: Mem is nil on an instance with no broker.
type Deps struct {
	Core *core.Server
	DB   *pgxpool.Pool
	Mem  Caller
}

type S struct {
	Deps
	tpl *template.Template
}

func parseTemplates() *template.Template {
	return template.Must(template.New("").Funcs(core.Funcs()).Funcs(template.FuncMap{"isDefault": func(n memory.Note) bool { return n.Kind == memory.DefaultKind }}).ParseFS(tplFS, "templates/*.html"))
}

func Register(d Deps) *S {
	s := &S{Deps: d, tpl: parseTemplates()}
	m, a := d.Core.Mux, d.Core.Auth
	d.Core.Live("memory", "/memory")
	m.HandleFunc("GET /memory", a(true, s.index))
	m.HandleFunc("GET /projects/{slug}/memory", a(true, s.list))
	m.HandleFunc("POST /projects/{slug}/memory/{action}", a(false, s.act))
	m.HandleFunc("GET /memory/shared", a(true, s.list))
	m.HandleFunc("POST /memory/shared/{action}", a(false, s.act))
	m.HandleFunc("POST /memory/connect", a(false, s.connect))
	return s
}

func (s *S) show(w http.ResponseWriter, r *http.Request, u *core.User, status int, title string, crumbs []core.Crumb, tpl string, data map[string]any) {
	data["Title"], data["CanEdit"] = title, u.CanDecide()
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, tpl, data); err != nil {
		b.Reset()
		b.WriteString("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	s.Core.Render(w, r, u, status, core.Page{Title: title, Crumbs: crumbs, Body: template.HTML(b.String())})
}

type projRow struct{ Slug string }

func (s *S) index(w http.ResponseWriter, r *http.Request, u *core.User) {
	var ps []projRow
	rows, _ := s.DB.Query(r.Context(), `SELECT slug FROM ao.projects p WHERE EXISTS (SELECT 1 FROM ao.secret_refs r WHERE r.removed_at IS NULL AND r.name='memory/ao-p-'||p.slug||'/admin') ORDER BY slug`) // the projects that have memory
	for rows.Next() {
		var x projRow
		rows.Scan(&x.Slug)
		ps = append(ps, x)
	}
	rows.Close()
	s.show(w, r, u, 200, "Memory", []core.Crumb{{Label: "Memory"}}, "index", s.connection(map[string]any{"Projects": ps}))
}

// connection adds what the page says about the memory service: Paranoia works without one (owner, 2026-12-17). Where none is connected the owner may ask the box to connect
// harness-memory (the update request with the kind "memory", pkg/ops Deploy.RequestMemory); a request on the box's desk, and the box's last answer to one, are shown.
func (s *S) connection(data map[string]any) map[string]any {
	d := ops.Deploy{DB: s.DB}
	data["Connected"], data["CanAsk"] = ops.MemoryConnected(), d.CanAsk()
	if d.RequestKind() == "memory" {
		st, seen := d.Status()
		if at := d.Waiting(st, seen); at != "" {
			data["Waiting"] = at
		} else if seen {
			data["Answer"] = st.Text
		}
	}
	return data
}

// connect is Connect harness-memory: the owner's request to the box; the page answers with the request waiting, or with the refusal in words.
func (s *S) connect(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() || !core.SameOrigin(r) {
		http.Error(w, "Only the owner can connect the memory service, from this site.", http.StatusForbidden)
		return
	}
	if err := (ops.Deploy{DB: s.DB}).RequestMemory(r.Context(), u.ID, u.Login); err != nil {
		code, text := 500, err.Error()
		var rf contract.Refusal
		if errors.As(err, &rf) {
			code, text = rf.Code, rf.Text
		}
		s.show(w, r, u, code, "Memory", []core.Crumb{{Label: "Memory"}}, "index", s.connection(map[string]any{"Refusal": text}))
		return
	}
	http.Redirect(w, r, "/memory", http.StatusSeeOther)
}

// target is the notes a page shows: a project's, or (no slug in the path) the shared ones. Base is the page's own path, Name what its title calls it, Project the history row's project
// (nil for the shared notes).
type target struct {
	NS, Base, Name string
	Project        *int64
}

// binding finds the notes of the request's page, when they exist: the owner's token row (memory/<ns>/admin) is what the page reads and writes with. Shared notes exist once a memory service
// is connected and seeded (pkg/provision makes that row for memory.Shared).
func (s *S) binding(ctx context.Context, r *http.Request) (t target, err error) {
	slug := r.PathValue("slug")
	if slug == "" {
		t = target{NS: memory.Shared, Base: "/memory/shared", Name: "shared notes"}
		var one int
		err = s.DB.QueryRow(ctx, `SELECT 1 FROM ao.secret_refs WHERE removed_at IS NULL AND name='memory/'||$1::text||'/admin'`, t.NS).Scan(&one)
		return
	}
	t = target{Base: "/projects/" + slug + "/memory", Name: slug}
	if t.NS, err = memory.ProjectNS(slug); err != nil {
		return
	}
	var id int64
	if err = s.DB.QueryRow(ctx, `SELECT p.id FROM ao.projects p JOIN ao.secret_refs r ON r.removed_at IS NULL AND r.name='memory/'||$2::text||'/admin' WHERE p.slug=$1`, slug, t.NS).Scan(&id); err == nil {
		t.Project = &id
	}
	return
}

func (s *S) notes(ctx context.Context, ns, status string) (memory.Listing, error) {
	out, err := s.Mem.MemoryCall(ctx, ns, memory.Admin, "list_memory", map[string]any{"project": ns, "status": status, "limit": memory.ListMax}) // one page: the page says when a list is cut (template "cut")
	var l memory.Listing
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal([]byte(out), &l)
}

func (s *S) list(w http.ResponseWriter, r *http.Request, u *core.User) {
	slug := r.PathValue("slug")
	t, err := s.binding(r.Context(), r)
	var exists bool
	if err != nil && slug != "" && (s.DB.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM ao.projects WHERE slug=$1)`, slug).Scan(&exists) != nil || !exists) {
		http.NotFound(w, r)
		return
	}
	data := map[string]any{"Slug": slug, "Base": t.Base, "Shared": slug == "", "Done": r.URL.Query().Get("done"), "Refusal": "", "Staged": memory.Listing{}, "Active": memory.Listing{}, "None": err != nil}
	if err == nil { // with no memory for the project (none connected, or not made yet) the page says so and links the Memory page, which connects it ("None")
		s.fill(r.Context(), t.NS, data)
		if t.Project != nil && data["Refusal"] == "" {
			if err := s.records(r.Context(), t, data); err != nil {
				data["Refusal"] = "Who verified each note cannot be read: " + err.Error()
			}
		}
	}
	crumbs := []core.Crumb{{Label: "Memory", Href: "/memory"}, {Label: "Shared notes"}}
	title := "Shared notes"
	if slug != "" {
		crumbs, title = []core.Crumb{{Label: slug, Href: "/projects/" + slug}, {Label: "Memory"}}, slug+" memory"
	}
	s.show(w, r, u, 200, title, crumbs, "list", data)
}

// fill puts the project's staged and active notes into the page's data, or the refusal in words.
func (s *S) fill(ctx context.Context, ns string, data map[string]any) {
	if s.Mem == nil {
		data["Refusal"] = "Memory cannot be read on this instance (no broker)."
		return
	}
	st, err := s.notes(ctx, ns, "unverified")
	if err != nil {
		data["Refusal"] = "The memory service did not answer: " + err.Error()
		return
	}
	act, err := s.notes(ctx, ns, "active")
	if err != nil {
		data["Refusal"] = "The memory service did not answer: " + err.Error()
		return
	}
	data["Staged"], data["Active"] = st, act
}

// mergedNote is a note the owner verified that is now part of a wiki page; its own text stays something an answer may rest on.
type mergedNote struct{ ID, Short, Text string }

func (s *S) baseline(ctx context.Context, t target) error {
	return record.Baseline(ctx, s.DB, *t.Project, func(ctx context.Context) ([]memory.Note, error) {
		l, err := memory.ListAll(func(tool string, args map[string]any) (string, error) {
			return s.Mem.MemoryCall(ctx, t.NS, memory.Admin, tool, args)
		}, t.NS, "")
		return l.Notes, err
	})
}

// records adds what pkg/memory/record knows of a project's notes: who verified each, what the owner decided of the same text before, and the owner's notes now in the wiki.
func (s *S) records(ctx context.Context, t target, data map[string]any) error {
	if err := s.baseline(ctx, t); err != nil {
		return err
	}
	rows, err := record.Of(ctx, s.DB, *t.Project)
	if err != nil {
		return err
	}
	who, before := map[string]string{}, map[string]string{}
	for _, n := range data["Active"].(memory.Listing).Notes {
		switch r := rows[record.Key(n)]; {
		case r.State == record.Verified && r.Who == record.Owner:
			who[n.Short] = "verified by the owner"
		case r.State == record.Verified:
			who[n.Short] = "verified by the deputy-owner"
		default:
			who[n.Short] = "no record of who verified it: answers for the owner do not rest on it"
		}
	}
	for _, n := range data["Staged"].(memory.Listing).Notes {
		if r := rows[record.Key(n)]; r.Who == record.Owner {
			before[n.Short] = "The owner decided the same text before, so the deputy-owner leaves it to the owner."
		}
	}
	var wiki []mergedNote
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		if r := rows[key]; r.State == record.Merged && r.Ground(false) {
			wiki = append(wiki, mergedNote{key, key[:min(8, len(key))], r.Body})
		}
	}
	data["Who"], data["Before"], data["Wiki"] = who, before, wiki
	return nil
}

// stop is Stop using: a merged note of the owner's is no longer something an answer may rest on. The wiki page keeps its text.
func (s *S) stop(w http.ResponseWriter, r *http.Request, u *core.User, t target, key string) {
	ok, err := record.Stop(r.Context(), s.DB, *t.Project, key)
	if err != nil {
		http.Error(w, "That could not be recorded: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "That note is not in use any more.", http.StatusConflict)
		return
	}
	if _, err := s.DB.Exec(r.Context(), `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ($1,'config','memory.stopped',$2,$3)`, u.ID, t.Project, fmt.Sprintf("note %s no longer used as ground in %s", key[:min(8, len(key))], t.Name)); err != nil {
		http.Error(w, "The note is no longer used, but the history row could not be written: "+err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, t.Base+"?done=stopped", http.StatusSeeOther)
}

// act verifies one staged note, or retires a staged or active one, and writes the history row. The note's text is shown in the row so the history says what was confirmed or withdrawn.
func (s *S) act(w http.ResponseWriter, r *http.Request, u *core.User) {
	action := r.PathValue("action")
	if !u.CanDecide() || s.Mem == nil || (action != "verify" && action != "retire" && action != "stop") {
		http.Error(w, "Only the owner can verify or retire a note, on an instance with a broker.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	short := strings.TrimSpace(r.PostForm.Get("id"))
	t, err := s.binding(r.Context(), r)
	ns := t.NS
	if err != nil || short == "" {
		http.NotFound(w, r)
		return
	}
	if action == "stop" {
		if t.Project == nil {
			http.NotFound(w, r)
			return
		}
		s.stop(w, r, u, t, short)
		return
	}
	status := "unverified" // only a staged note can be verified; any note can be retired
	if action == "retire" {
		status = ""
	}
	st, err := s.notes(r.Context(), ns, status)
	var text, author, key string
	for _, n := range st.Notes {
		if n.Short == short {
			text, author, key = n.Text, n.Author, record.Key(n)
		}
	}
	if err != nil || text == "" {
		http.Error(w, "That note is not there to "+action+" any more.", http.StatusConflict)
		return
	}
	verb := map[string]string{"verify": record.Verified, "retire": record.Retired}[action]
	// the owner's word is recorded before the service is called: a record that cannot be written changes nothing, and one without the call is no ground for a note that is not active
	if t.Project != nil {
		err := s.baseline(r.Context(), t)
		if err == nil {
			err = record.ByOwner(r.Context(), s.DB, *t.Project, key, verb, text)
		}
		if err != nil {
			http.Error(w, "Nothing was changed: the decision could not be recorded: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	args := map[string]any{"id": short, "project": ns}
	if action == "retire" {
		args["reason"] = "retired by the owner on the review page"
	}
	if _, err := s.Mem.MemoryCall(r.Context(), ns, memory.Admin, action, args); err != nil {
		http.Error(w, "The memory service refused: "+err.Error(), http.StatusBadGateway)
		return
	}
	if len([]rune(text)) > 160 {
		text = string([]rune(text)[:160]) + "..."
	}
	if _, err := s.DB.Exec(r.Context(), `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ($1,'config',$2,$3,$4)`, u.ID, "memory."+verb, t.Project, fmt.Sprintf("note %s %s in %s (written by %s): %s", short, verb, t.Name, author, text)); err != nil {
		http.Error(w, "The note is "+verb+", but the history row could not be written: "+err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, t.Base+"?done="+verb, http.StatusSeeOther)
}
