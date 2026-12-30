// Package memfake is an in-memory workflows.UnitOfWork for the service's tests. It follows the Postgres store's rules (a missing workflow is wf.ErrNoWorkflow, a taken slug is not created,
// version numbers count up, a write outside a unit fails with integrations.ErrReadOnly). Test code only: cmd/ao must not import it.
package memfake

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	"agent_orchestrator/pkg/domain/integrations"
	wf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
)

type version struct {
	id       int64
	n        int
	graph    []byte
	sha      string
	note     string
	by, from int64
}

type workflow struct {
	id      int64
	slug    string
	name    string
	kind    string
	owner   string // a project's own workflow: its project's slug
	current int64  // the current version's id; 0: none
	vers    []version
}

type project struct {
	slug      string
	workflow  string // the slug of the workflow it runs
	connector bool
	findings  []string // what the bound-project rules say about any graph
}

type state struct {
	wfs      map[string]*workflow
	projects map[string]*project
	agents   []wf.Agent
	slots    []string
	history  []integrations.HistoryEntry
}

func (s state) clone() state {
	w := map[string]*workflow{}
	for k, v := range s.wfs {
		c := *v
		c.vers = slices.Clone(v.vers)
		w[k] = &c
	}
	s.wfs, s.projects = w, maps.Clone(s.projects)
	s.history = slices.Clone(s.history)
	return s
}

// Store holds the state. Its zero value is not usable; call New.
type Store struct {
	do, mu sync.Mutex
	st     state
	nextID int64
	asked  []string // the slugs Ask was asked about, in order
}

// New is an empty store.
func New() *Store {
	return &Store{st: state{wfs: map[string]*workflow{}, projects: map[string]*project{}}}
}

func (s *Store) id() int64 { s.nextID++; return s.nextID }

// AddAgent adds an unarchived agent with its move role ("" = none); AddSlot a server slot the projects use.
func (s *Store) AddAgent(name, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.agents = append(s.st.agents, wf.Agent{Name: name, MoveRole: role})
}

func (s *Store) AddSlot(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.slots = append(s.st.slots, name)
}

// AddTemplate adds a template whose version 1 is g (nil: no version), saved by actor 1.
func (s *Store) AddTemplate(slug, name string, g *graph.Graph) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := &workflow{id: s.id(), slug: slug, name: name, kind: "template"}
	if g != nil {
		b, g2, _ := wf.Canonical(g)
		w.vers = []version{{id: s.id(), n: 1, graph: b, sha: g2.SHA256, note: "seed", by: 1}}
		w.current = w.vers[0].id
	}
	s.st.wfs[slug] = w
}

// AddProject adds a project with its own workflow (slug project-<slug>) at version 1 = g; connector says the project names a connector; findings are what the bound-project rules answer
// for any graph (each is a finding naming the project).
func (s *Store) AddProject(slug string, g *graph.Graph, connector bool, findings ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws := "project-" + slug
	b, g2, _ := wf.Canonical(g)
	w := &workflow{id: s.id(), slug: ws, name: ws, kind: "project", owner: slug}
	w.vers = []version{{id: s.id(), n: 1, graph: b, sha: g2.SHA256, note: "seed", by: 1}}
	w.current = w.vers[0].id
	s.st.wfs[ws] = w
	s.st.projects[slug] = &project{slug: slug, workflow: ws, connector: connector, findings: findings}
}

// Versions are the graphs saved for a workflow, oldest first, as their canonical text.
func (s *Store) Versions(slug string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if w := s.st.wfs[slug]; w != nil {
		for _, v := range w.vers {
			out = append(out, string(v.graph))
		}
	}
	return out
}

// Note is the note of version n of a workflow; From the template version it was copied from (0: none).
func (s *Store) Note(slug string, n int) (string, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.st.wfs[slug].vers[n-1]
	return v.note, v.from
}

// CurrentID is the id of the workflow's current version.
func (s *Store) CurrentID(slug string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.wfs[slug].current
}

// History is the rows the service recorded, oldest first.
func (s *Store) History() []integrations.HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.history)
}

// Asked is the slugs the service asked connectors about, in order.
func (s *Store) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// Ask answers for each project that names a connector (it offers publish and nothing else); it is the workflows.Asker of the tests.
func (s *Store) Ask(_ context.Context, slugs []string) map[string]wf.Offer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]wf.Offer{}
	for _, sl := range slugs {
		s.asked = append(s.asked, sl)
		if p := s.st.projects[sl]; p != nil && p.connector {
			out[sl] = wf.Offer{Verbs: []string{"publish"}}
		}
	}
	return out
}

// Do runs fn on a copy of the state and keeps the copy only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (s *Store) Do(ctx context.Context, fn func(context.Context, wf.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	s.do.Lock()
	defer s.do.Unlock()
	s.mu.Lock()
	cp := s.st.clone()
	s.mu.Unlock()
	if err := fn(ctx, repos{s: s, st: &cp, write: true}); err != nil {
		return err
	}
	s.mu.Lock()
	s.st = cp
	s.mu.Unlock()
	return nil
}

// Read is the repositories on the committed state; their writes fail with integrations.ErrReadOnly.
func (s *Store) Read() wf.Repos {
	s.mu.Lock()
	cp := s.st.clone()
	s.mu.Unlock()
	return repos{s: s, st: &cp}
}

type repos struct {
	s     *Store
	st    *state
	write bool
}

func (r repos) History() integrations.HistoryRepo { return history(r) }
func (r repos) Workflows() wf.WorkflowRepo        { return wfRepo(r) }
func (r repos) Binding() wf.BindRepo              { return bindRepo(r) }

type history repos

func (h history) Record(_ context.Context, e integrations.HistoryEntry) error {
	if !h.write {
		return integrations.ErrReadOnly
	}
	if err := e.Validate(); err != nil {
		return err
	}
	h.st.history = append(h.st.history, e)
	return nil
}

func (h history) Recent(_ context.Context, n int) ([]integrations.HistoryEntry, error) {
	out := slices.Clone(h.st.history)
	slices.Reverse(out)
	return out[:min(n, len(out))], nil
}

type bindRepo repos

func (b bindRepo) boundTo(wid int64) []*project {
	var out []*project
	for _, p := range b.st.projects {
		if w := b.st.wfs[p.workflow]; w != nil && w.id == wid {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].slug < out[j].slug })
	return out
}

func (b bindRepo) Bound(_ context.Context, wid int64) ([]string, error) {
	var out []string
	for _, p := range b.boundTo(wid) {
		out = append(out, p.slug)
	}
	return out, nil
}

func (b bindRepo) Check(_ context.Context, _ *graph.Graph, wid int64, asked map[string]wf.Offer) ([]graph.Finding, []string, error) {
	var f []graph.Finding
	var slugs []string
	for _, p := range b.boundTo(wid) {
		slugs = append(slugs, p.slug)
		if _, ok := asked[p.slug]; !ok && p.connector {
			f = append(f, graph.Finding{Text: p.slug + ": the project changed while this was checked; try again"})
		}
		for _, t := range p.findings {
			f = append(f, graph.Finding{Text: p.slug + ": " + t})
		}
	}
	return f, slugs, nil
}

type wfRepo repos

func (x wfRepo) byID(id int64) (*workflow, *version) {
	for _, w := range x.st.wfs {
		for i := range w.vers {
			if w.vers[i].id == id {
				return w, &w.vers[i]
			}
		}
	}
	return nil, nil
}

func (x wfRepo) parse(b []byte) *graph.Graph {
	g, _ := graph.Parse(b)
	return g
}

func (x wfRepo) Current(_ context.Context, slug string, _ bool) (wf.Workflow, error) {
	w := x.st.wfs[slug]
	if w == nil {
		return wf.Workflow{}, wf.ErrNoWorkflow
	}
	o := wf.Workflow{ID: w.id, Slug: w.slug, Name: w.name, Kind: w.kind, Owner: w.owner}
	if _, v := x.byID(w.current); v != nil {
		o.VersionID, o.Version, o.Note, o.G = v.id, v.n, v.note, x.parse(v.graph)
	}
	for i := len(w.vers) - 1; i >= 0; i-- {
		if w.vers[i].from != 0 {
			if t, tv := x.byID(w.vers[i].from); t != nil {
				o.FromID, o.FromSlug, o.FromVersion, o.TplCurrentID = tv.id, t.slug, tv.n, t.current
				_, cur := x.byID(t.current)
				if cur != nil {
					o.TplCurrent = cur.n
				}
			}
			break
		}
	}
	return o, nil
}

func (x wfRepo) Create(_ context.Context, slug, name string) (int64, bool, error) {
	if !x.write {
		return 0, false, integrations.ErrReadOnly
	}
	if x.st.wfs[slug] != nil {
		return 0, false, nil
	}
	id := x.s.id()
	x.st.wfs[slug] = &workflow{id: id, slug: slug, name: name, kind: "template"}
	return id, true, nil
}

func (x wfRepo) AddVersion(_ context.Context, wid int64, canonical []byte, sha, note string, by, template int64) (int64, int, error) {
	if !x.write {
		return 0, 0, integrations.ErrReadOnly
	}
	for _, w := range x.st.wfs {
		if w.id == wid {
			v := version{id: x.s.id(), n: len(w.vers) + 1, graph: canonical, sha: sha, note: note, by: by, from: template}
			w.vers, w.current = append(w.vers, v), v.id
			return v.id, v.n, nil
		}
	}
	return 0, 0, fmt.Errorf("no workflow %d", wid)
}

func (x wfRepo) Templates(ctx context.Context) ([]wf.TemplateRow, error) {
	var out []wf.TemplateRow
	for _, w := range x.st.wfs {
		if w.kind != "template" {
			continue
		}
		t := wf.TemplateRow{Slug: w.slug, Name: w.name}
		if _, v := x.byID(w.current); v != nil {
			t.Version, t.G = v.n, x.parse(v.graph)
		}
		for _, p := range x.st.projects {
			if pw := x.st.wfs[p.workflow]; pw != nil {
				for i := len(pw.vers) - 1; i >= 0; i-- {
					if pw.vers[i].from != 0 {
						if tw, _ := x.byID(pw.vers[i].from); tw == w {
							t.Used = append(t.Used, p.slug)
						}
						break
					}
				}
			}
		}
		sort.Strings(t.Used)
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (x wfRepo) Versions(_ context.Context, wid int64) ([]wf.VersionRow, error) {
	var out []wf.VersionRow
	for _, w := range x.st.wfs {
		if w.id != wid {
			continue
		}
		for i := len(w.vers) - 1; i >= 0; i-- {
			v := w.vers[i]
			out = append(out, wf.VersionRow{ID: v.id, Version: v.n, Note: v.note, SHA: v.sha[:12], Current: v.id == w.current, G: x.parse(v.graph)})
		}
	}
	return out, nil
}

func (x wfRepo) VersionGraph(_ context.Context, wid int64, n int) (*graph.Graph, error) {
	for _, w := range x.st.wfs {
		if w.id == wid && n >= 1 && n <= len(w.vers) {
			return x.parse(w.vers[n-1].graph), nil
		}
	}
	return nil, nil
}

func (x wfRepo) GraphByID(_ context.Context, id int64) (*graph.Graph, error) {
	if _, v := x.byID(id); v != nil {
		return x.parse(v.graph), nil
	}
	return nil, nil
}

func (x wfRepo) VersionNo(_ context.Context, id int64) (int, error) {
	if _, v := x.byID(id); v != nil {
		return v.n, nil
	}
	return 0, nil
}

func (x wfRepo) Projects(context.Context) ([]wf.ProjectRow, error) {
	var out []wf.ProjectRow
	for slug, p := range x.st.projects {
		out = append(out, wf.ProjectRow{Project: slug, Slug: p.workflow})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Project < out[j].Project })
	return out, nil
}

func (x wfRepo) OfProject(_ context.Context, slug string) (string, bool, error) {
	if p := x.st.projects[slug]; p != nil {
		return p.workflow, true, nil
	}
	return "", false, nil
}

func (x wfRepo) Agents(context.Context) ([]wf.Agent, error) {
	out := slices.Clone(x.st.agents)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (x wfRepo) Slots(context.Context) ([]string, error) {
	out := slices.Clone(x.st.slots)
	sort.Strings(out)
	return out, nil
}
