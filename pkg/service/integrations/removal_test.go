package integrations_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

// mover is the agents service as a Remove sees it: it records the versions it was asked to write.
type mover struct {
	s       *memfake.Store // what the agents service would have written is read back from it
	moved   [][3]string    // agent, provider, model
	froms   []integrations.ModelRef
	dropped [][2]string // agent, source
	fail    error
	noop    bool // writes nothing, as a mover that moved the wrong field would
}

func (m *mover) MoveModel(_ context.Context, _ int64, agent string, from, to integrations.ModelRef) error {
	m.moved = append(m.moved, [3]string{agent, to.Provider, to.Model})
	m.froms = append(m.froms, from)
	if m.fail == nil && !m.noop {
		m.s.ReleaseAgent(agent)
	}
	return m.fail
}

func (m *mover) DropSkills(_ context.Context, _ int64, agent, source string) error {
	m.dropped = append(m.dropped, [2]string{agent, source})
	if m.fail == nil {
		m.s.DropSkillsOf(domain.UseAgent, agent, source)
	}
	return m.fail
}

// A provider with agents on it: no model picked refuses and writes nothing; a model picked moves each agent, then the provider, its key and its vault entry go; a run that is going
// refuses; a model of the provider being removed is no replacement.
func TestRemoveProviderMovesItsAgents(t *testing.T) {
	s, v, _, p := newProviders(t)
	mv := &mover{s: s}
	p.Agents = mv
	got, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicKey, "", "sk-an"+"t-api-x")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AddModels(ctx, 1, "claude-api", []domain.ModelSpec{{ID: "opus"}}); err != nil {
		t.Fatal(err)
	}
	keep, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicOAuth, "", "sk-an"+"t-oat01-y")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AddModels(ctx, 1, "claude-max", []domain.ModelSpec{{ID: "sonnet"}}); err != nil {
		t.Fatal(err)
	}
	s.PutAgentVersion(got.Provider.ID, "opus", "engineer")
	s.PutAgentVersion(got.Provider.ID, "opus", "reviewer")
	s.PutLiveRun(got.Provider.ID, "opus", "demo-3")
	pl, err := p.Removal(ctx, "claude-api")
	if err != nil || len(pl.Holders) != 2 || pl.Holders[0].Needs != domain.ObjModel || len(pl.Live) != 1 || !slices.Equal(pl.Choices[domain.ObjModel], []string{"claude-max/sonnet"}) {
		t.Fatalf("the plan: %+v %v", pl, err)
	}
	if err := p.RemoveWith(ctx, 1, "claude-api", domain.Replacements{domain.ObjModel: "claude-max/sonnet"}); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "run demo-3") {
		t.Fatalf("a run is going on it: %v", err)
	}
	if len(mv.moved) != 0 {
		t.Fatalf("a refused Remove moved agents: %v", mv.moved)
	}
	s.ClearProviderLiveRuns(got.Provider.ID)
	if err := p.RemoveWith(ctx, 1, "claude-api", nil); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "needs another model") {
		t.Fatalf("no model picked: %v", err)
	}
	if err := p.RemoveWith(ctx, 1, "claude-api", domain.Replacements{domain.ObjModel: "claude-api/opus"}); integrations.Code(err) != 422 {
		t.Fatalf("a model of the provider being removed: %v", err)
	}
	if err := p.RemoveWith(ctx, 1, "claude-api", domain.Replacements{domain.ObjModel: "claude-max/sonnet"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mv.moved, [][3]string{{"engineer", "claude-max", "sonnet"}, {"reviewer", "claude-max", "sonnet"}}) {
		t.Fatalf("moved %v", mv.moved)
	}
	if _, err := s.Read().Providers().Get(ctx, "claude-api"); integrations.Code(err) != 404 {
		t.Fatalf("the removed provider: %v", err)
	}
	if !slices.Equal(v.destroyed, []string{"providers/claude-api/api_key"}) {
		t.Fatalf("destroyed %v", v.destroyed)
	}
	if _, err := s.Read().Providers().Get(ctx, keep.Provider.Name); err != nil {
		t.Fatal(err)
	}
	// the same name again is a new provider
	if _, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicKey, "", "sk-an"+"t-api-z"); err != nil {
		t.Fatalf("a removed provider's name used again: %v", err)
	}
	if err := p.AddModels(ctx, 1, "claude-api", []domain.ModelSpec{{ID: "opus"}}); err != nil {
		t.Fatal(err)
	}
	// without an agents service nothing can be moved, and it says so
	p.Agents = nil
	s.PutAgentVersion(keep.Provider.ID, "sonnet", "tester")
	if err := p.RemoveWith(ctx, 1, "claude-max", domain.Replacements{domain.ObjModel: "claude-api/opus"}); integrations.Code(err) != 503 {
		t.Fatalf("no agents service: %v", err)
	}
}

// A model: its agents move to the model picked, then the model is a tombstone; the other models of the provider stay.
func TestRemoveModelMovesItsAgents(t *testing.T) {
	s, _, _, p := newProviders(t)
	mv := &mover{s: s}
	p.Agents = mv
	got, _ := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x")
	if err := p.AddModels(ctx, 1, "claude-max", []domain.ModelSpec{{ID: "opus"}, {ID: "sonnet"}}); err != nil {
		t.Fatal(err)
	}
	s.PutAgentVersion(got.Provider.ID, "opus", "engineer")
	if err := p.ChangeModel(ctx, 1, "claude-max", integrations.ModelChange{Action: "remove", Model: "opus"}); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "agent engineer needs another model") {
		t.Fatalf("no model picked: %v", err)
	}
	if err := p.RemoveModel(ctx, 1, "claude-max", "opus", domain.Replacements{domain.ObjModel: "claude-max/opus"}); integrations.Code(err) != 422 {
		t.Fatalf("itself as the replacement: %v", err)
	}
	if err := p.RemoveModel(ctx, 1, "claude-max", "opus", domain.Replacements{domain.ObjModel: "claude-max/sonnet"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mv.moved, [][3]string{{"engineer", "claude-max", "sonnet"}}) {
		t.Fatalf("moved %v", mv.moved)
	}
	if pv, _ := s.Read().Providers().Get(ctx, "claude-max"); len(pv.Models) != 1 || pv.Models[0].ID != "sonnet" {
		t.Fatalf("the models after: %+v", pv.Models)
	}
}

// A source: each agent that lists its skills is written without them, each project's environment loses them, then the source goes.
func TestRemoveSkillSourceReleasesAgentsAndProjects(t *testing.T) {
	s, svc, fs, _, _ := newSources(t)
	mv := &mover{s: s}
	svc.Agents = mv
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	s.PutProject("demo")
	envWith(t, s, "demo", nil)
	s.PutSkillList(domain.UseAgent, "engineer", []string{"sw-dev", "team/review"})
	s.PutSkillList(domain.UseProject, "demo", []string{"team/beta"})
	if err := s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		c, _ := r.Environments().Get(ctx, "demo")
		_, err := r.Environments().Save(ctx, 1, "demo", c.Version, environment.Change{Limits: c.Limits, Skills: []string{"sw-dev", "team/beta"}, Slots: map[string]environment.SlotAnswer{}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, 1, "team"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mv.dropped, [][2]string{{"engineer", "team"}}) {
		t.Fatalf("dropped %v", mv.dropped)
	}
	if c, _ := s.Read().Environments().Get(ctx, "demo"); !slices.Equal(c.Skills, []string{"sw-dev"}) || c.Version != 4 {
		t.Fatalf("the project's environment: %+v", c)
	}
	if _, err := svc.Get(ctx, "team"); code(err) != 404 || len(fs.dropped) != 1 {
		t.Fatalf("after: %v %v", err, fs.dropped)
	}
	mv.fail = errors.New("the agents service is down")
	if _, err := svc.Add(ctx, 1, "again", "https://git.example.test/again.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	s.PutSkillList(domain.UseAgent, "engineer", []string{"again/x"})
	if err := svc.Remove(ctx, 1, "again"); err == nil {
		t.Fatal("a failed agent write removed the source")
	}
	if _, err := svc.Get(ctx, "again"); err != nil {
		t.Fatalf("the source is gone though an agent could not be written: %v", err)
	}
}

// A credential: an environment's file list loses it; a provider that signs in with it moves to the credential picked, which must be of the same class; a connector configured by
// hand names it and so refuses.
func TestRemoveCredentialReleasesAndReplaces(t *testing.T) {
	s, v, c := newCreds(t)
	s.PutProject("demo")
	envWith(t, s, "demo", nil)
	old, _ := c.Declare(ctx, 1, domain.NewCredential{Name: "old", Class: domain.ClassTool, Fields: []string{"value"}}, map[string]string{"value": "x"})
	if err := s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		e, _ := r.Environments().Get(ctx, "demo")
		_, err := r.Environments().Save(ctx, 1, "demo", e.Version, environment.Change{Limits: e.Limits, Files: []environment.FileUse{{Secret: old[0].ID, File: "token"}}, Slots: map[string]environment.SlotAnswer{}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.PutUse(old[0].ID, domain.Use{Kind: domain.UseEnvFile, Name: "demo", Project: "demo", Href: "/projects/demo/environment"})
	if err := c.Remove(ctx, 1, old[0].Name); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.Read().Environments().Get(ctx, "demo"); len(e.Files) != 0 || e.Version != 4 {
		t.Fatalf("the environment after: %+v", e)
	}
	if !slices.Equal(v.destroyed, []string{old[0].Name}) {
		t.Fatalf("destroyed %v", v.destroyed)
	}
	// a skill source's sign-in moves to the credential picked, of its own class
	s2, _, c2 := newCreds(t)
	a, _ := c2.Declare(ctx, 1, domain.NewCredential{Name: "src-a", Class: domain.ClassTool, Fields: []string{"value"}}, nil)
	b, _ := c2.Declare(ctx, 1, domain.NewCredential{Name: "src-b", Class: domain.ClassTool, Fields: []string{"value"}}, nil)
	var src domain.SkillSource
	if err := s2.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		var err error
		src, err = r.SkillSources().Add(ctx, 1, domain.SkillSource{Name: "team", URL: "https://x.test/t.git", Ref: "main", Credential: &a[0]})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pl, err := c2.Removal(ctx, a[0].Name)
	if err != nil || len(pl.Holders) != 1 || pl.Holders[0].Needs != domain.ObjCredential || pl.Choices[domain.ObjCredential] == nil {
		t.Fatalf("the plan: %+v %v", pl, err)
	}
	if err := c2.Remove(ctx, 1, a[0].Name); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "needs another credential") {
		t.Fatalf("no replacement: %v", err)
	}
	if err := c2.RemoveWith(ctx, 1, a[0].Name, domain.Replacements{domain.ObjCredential: a[0].Name}); integrations.Code(err) != 422 {
		t.Fatalf("itself: %v", err)
	}
	if err := c2.RemoveWith(ctx, 1, a[0].Name, domain.Replacements{domain.ObjCredential: b[0].Name}); err != nil {
		t.Fatal(err)
	}
	got, _ := s2.Read().SkillSources().Get(ctx, "team")
	if got.ID != src.ID || got.Credential == nil || got.Credential.Name != b[0].Name {
		t.Fatalf("the source after: %+v", got)
	}
}

// What the moves leave on the object is read again in the unit: an agent that still holds the model (a mover that wrote the wrong field) refuses the Remove, which names what was
// already written; a mover that fails says what it moved before.
func TestRemoveModelRefusesWhatStillHoldsItAfterTheMoves(t *testing.T) {
	s, _, _, p := newProviders(t)
	mv := &mover{s: s, noop: true}
	p.Agents = mv
	got, _ := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x")
	if err := p.AddModels(ctx, 1, "claude-max", []domain.ModelSpec{{ID: "opus"}, {ID: "sonnet"}}); err != nil {
		t.Fatal(err)
	}
	s.PutAgentVersion(got.Provider.ID, "opus", "engineer")
	err := p.RemoveModel(ctx, 1, "claude-max", "opus", domain.Replacements{domain.ObjModel: "claude-max/sonnet"})
	var pd *integrations.PartlyDone
	if !errors.As(err, &pd) || integrations.Code(err) != 409 || !strings.Contains(err.Error(), "agent engineer") || !strings.Contains(err.Error(), "Press Remove again") {
		t.Fatalf("an agent that still holds the model: %v", err)
	}
	if pv, _ := s.Read().Providers().Get(ctx, "claude-max"); len(pv.Models) != 2 {
		t.Fatalf("the model was removed while an agent holds it: %+v", pv.Models)
	}
	if !slices.Equal(mv.froms, []integrations.ModelRef{{Provider: "claude-max", Model: "opus"}}) {
		t.Fatalf("what the mover was asked to move: %+v", mv.froms)
	}
	mv.noop, mv.fail = false, errors.New("the agents service is down")
	if err := p.RemoveModel(ctx, 1, "claude-max", "opus", domain.Replacements{domain.ObjModel: "claude-max/sonnet"}); err == nil || integrations.Code(err) != 500 {
		t.Fatalf("a mover that fails: %v", err)
	}
}

// A tool server that names the credential only as its read-only secret cannot be moved to another credential by this page: it says so up front (no picker), not after a pick.
func TestACredentialARoSecretNamesIsSaidToBeUnreleasableUpFront(t *testing.T) {
	s, _, c := newCreds(t)
	rows, _ := c.Declare(ctx, 1, domain.NewCredential{Name: "ro", Class: domain.ClassTool, Fields: []string{"value"}}, nil)
	s.PutServer(domain.ToolServer{Name: "site", Transport: domain.TransportHTTP, URL: "http://127.0.0.1:1/mcp"})
	s.PutUse(rows[0].ID, domain.Use{Kind: domain.UseToolServer, Name: "site", Href: "/integrations/tools/site"})
	pl, err := c.Removal(ctx, rows[0].Name)
	if err != nil || len(pl.Holders) != 1 || pl.Holders[0].Needs != "" || pl.Holders[0].Releasable || !strings.Contains(pl.Holders[0].Why, "read-only secret") || len(pl.Kinds()) != 0 {
		t.Fatalf("the plan: %+v %v", pl, err)
	}
	if err := c.RemoveWith(ctx, 1, rows[0].Name, domain.Replacements{domain.ObjCredential: "other"}); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "read-only secret") {
		t.Fatalf("remove: %v", err)
	}
}
