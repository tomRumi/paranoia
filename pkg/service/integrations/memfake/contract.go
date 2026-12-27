package memfake

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// Backend is one implementation of the ports under RunContract.
type Backend struct {
	UoW        integrations.UnitOfWork
	Actor      int64                                              // an actor that exists
	PutSetting func(t *testing.T, name, rawJSON string)           // writes a row of ao.settings
	PutProject func(t *testing.T, slug string) integrations.Scope // adds a project
	// PutSystem adds the system project (kind system) with its environment, as the seed does; the one that is there already when there is one.
	PutSystem func(t *testing.T, slug string) integrations.Scope
	// Use makes u.Kind (provider, tool_server, connector of project p, env_file of project p's environment) use the credential c, as those tables do.
	Use    func(t *testing.T, c integrations.Credential, kind integrations.UseKind, p integrations.Scope)
	System int64 // the seed's actor (named system): what it writes counts as the seed's
	// PutServer adds a server as the seed's mcp.json does (written by no person), with what only the seed sets (OwnerAgent, AllRuns); it returns the row with its id.
	PutServer func(t *testing.T, s integrations.ToolServer) integrations.ToolServer
	// UseServer makes project p hold the server: its environment's current version lists it (UseEnvironment), or its slot of the server's name names it (UseSlot).
	UseServer func(t *testing.T, s integrations.ToolServer, kind integrations.UseKind, p integrations.Scope)
	// PutEnvTools sets the tools the image of project p's environment carries (env_versions.tools).
	PutEnvTools func(t *testing.T, p integrations.Scope, tools []string)
	// PutAgentVersion gives the agent a version on the provider's model, as ao.agent_versions does (the agent is made when it does not exist).
	PutAgentVersion func(t *testing.T, providerID int64, model, agent string)
	// PutHarness installs a current harness version with that manifest auth, proven or not, as ao.harness_versions does.
	PutHarness func(t *testing.T, h integrations.Harness)
	// PutSkillList sets the skill list of the agent's current version (UseAgent; the agent is made when it does not exist) or of the project (UseProject; made likewise).
	PutSkillList func(t *testing.T, kind integrations.UseKind, name string, skills []string)
	// PutWorkflow sets the agent nodes of project slug's current workflow (the project is made when it does not exist).
	PutWorkflow func(t *testing.T, slug string, nodes []environment.WorkflowNode)
	// PutAgentRole gives the agent a current version on that harness (a current version, proven or not), provider, model and skills; what is missing is made.
	PutAgentRole func(t *testing.T, a environment.AgentRole)
	// PutConnector sets project slug's connector configured by hand (projects.connector, connector_config); the project exists (PutProject).
	PutConnector func(t *testing.T, slug, connector string, cfg map[string]any)
}

// RunContract holds an implementation to the cases the Postgres store and this fake must both pass, so the fake cannot drift from the store.
// open gives each case a fresh backend.
func RunContract(t *testing.T, open func(t *testing.T) Backend) {
	for _, c := range []struct {
		name string
		run  func(*testing.T, Backend)
	}{
		{"RecordAndRecent", recordAndRecent},
		{"AFailedUnitKeepsNothing", failedUnitKeepsNothing},
		{"RefusedRows", refusedRows},
		{"Settings", settingsRule},
		{"NestedDoIsRefused", nestedDoIsRefused},
		{"CredentialsDeclareListRemove", credentialsDeclareListRemove},
		{"CredentialsManagedByPath", credentialsManagedByPath},
		{"CredentialsUsedBy", credentialsUsedBy},
		{"ToolServersSaveGetList", toolServersSaveGetList},
		{"ToolServersSeedLeavesAPersonsRow", toolServersSeedLeavesAPersonsRow},
		{"ToolServersCommands", toolServersCommands},
		{"ToolServersScope", toolServersScope},
		{"ToolServersChoices", toolServersChoices},
		{"ToolServersUsedByCheckDrop", toolServersUsedByCheckDrop},
		{"ToolServersCarriers", toolServersCarriers},
		{"ProvidersCreateGetList", providersCreateGetList},
		{"ProvidersKeyAndCheck", providersKeyAndCheck},
		{"ProvidersModelsAndRemove", providersModelsAndRemove},
		{"ProvidersEgressAndHarnesses", providersEgressAndHarnesses},
		{"SkillSourcesLocalAndAdd", skillSourcesLocalAndAdd},
		{"SkillSourcesFetchAndRemove", skillSourcesFetchAndRemove},
		{"SkillSourcesListers", skillSourcesListers},
		{"CodeHostsRegisterGetList", codeHostsRegisterGetList},
		{"CodeHostsTokenCheckWebhook", codeHostsTokenCheckWebhook},
		{"CodeHostsAssignKeepUnassignRemove", codeHostsAssignKeepUnassignRemove},
		{"CodeHostsConnectorFollowsTheHost", codeHostsConnectorFollowsTheHost},
		{"EnvironmentsGetSaveVersions", environmentsGetSaveVersions},
		{"EnvironmentsConcurrentSave", environmentsConcurrentSave},
		{"EnvironmentsOfSystem", environmentsOfSystem},
		{"EnvironmentsWorkflow", environmentsWorkflow},
		{"EnvironmentsPlanInputs", environmentsPlanInputs},
		{"EnvironmentsCardLessPlanInputs", environmentsCardLessPlanInputs},
		{"TargetsAddListUpdateDrop", targetsAddListUpdateDrop},
		{"TargetsPlanInputsAndUses", targetsPlanInputsAndUses},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(t, open(t)) })
	}
}

var bg = context.Background() // the cases need no deadline

func entry(b Backend, action string) integrations.HistoryEntry {
	return integrations.HistoryEntry{Actor: b.Actor, Kind: "config", Action: action, Summary: "summary of " + action}
}

func recent(t *testing.T, r integrations.Repos, n int) []integrations.HistoryEntry {
	t.Helper()
	got, err := r.History().Recent(bg, n)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func hasAction(es []integrations.HistoryEntry, action string) bool {
	for _, e := range es {
		if e.Action == action {
			return true
		}
	}
	return false
}

func recordAndRecent(t *testing.T, b Backend) {
	pid := int64(7)
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		if err := r.History().Record(ctx, entry(b, "a.first")); err != nil {
			return err
		}
		e := entry(b, "a.second")
		e.ProjectID = &pid
		e.Link, e.Before, e.After = "/integrations/credentials", []byte(`{"version": 1}`), []byte(`{"version": 2}`)
		return r.History().Record(ctx, e)
	})
	if err != nil {
		t.Fatal(err)
	}
	got := recent(t, b.UoW.Read(), 10)
	if len(got) < 2 || got[0].Action != "a.second" || got[1].Action != "a.first" {
		t.Fatalf("newest first: %+v", got)
	}
	if g := got[0]; g.ID <= got[1].ID || g.Actor != b.Actor || g.Kind != "config" || g.Summary != "summary of a.second" || g.ProjectID == nil || *g.ProjectID != 7 || got[1].ProjectID != nil {
		t.Fatalf("read back %+v / %+v", got[0], got[1])
	}
	if g := got[0]; g.Link != "/integrations/credentials" || !sameJSON(g.Before, `{"version":1}`) || !sameJSON(g.After, `{"version":2}`) || got[1].Link != "" || got[1].Before != nil || got[1].After != nil {
		t.Fatalf("link, before, after read back %q %s %s / %q %s %s", g.Link, g.Before, g.After, got[1].Link, got[1].Before, got[1].After)
	}
	if one := recent(t, b.UoW.Read(), 1); len(one) != 1 || one[0].Action != "a.second" {
		t.Fatalf("Recent(1): %+v", one)
	}
}

func failedUnitKeepsNothing(t *testing.T, b Backend) {
	boom := errors.New("boom")
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		if err := r.History().Record(ctx, entry(b, "b.lost")); err != nil {
			return err
		}
		if !hasAction(recent(t, r, 1), "b.lost") {
			t.Error("a unit must read its own writes")
		}
		if hasAction(recent(t, b.UoW.Read(), 1), "b.lost") {
			t.Error("Read sees a write that is not committed")
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Do must return fn's error, got %v", err)
	}
	if hasAction(recent(t, b.UoW.Read(), 10), "b.lost") {
		t.Fatal("a failed unit's write was kept")
	}
}

func refusedRows(t *testing.T, b Backend) {
	bad := entry(b, "c.bad")
	bad.Kind = "integration"
	var refusal contract.Refusal
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { return r.History().Record(ctx, bad) }); !errors.As(err, &refusal) || refusal.Code != 400 {
		t.Errorf("an unknown kind: want a 400 refusal, got %v", err)
	}
	ghost := entry(b, "c.ghost")
	ghost.Actor = b.Actor + 1000000
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { return r.History().Record(ctx, ghost) }); err == nil {
		t.Error("an actor that does not exist was accepted")
	}
	if err := b.UoW.Read().History().Record(bg, entry(b, "c.outside")); !errors.Is(err, integrations.ErrReadOnly) {
		t.Errorf("a write through Read: want ErrReadOnly, got %v", err)
	}
	kept := recent(t, b.UoW.Read(), 10)
	for _, a := range []string{"c.bad", "c.ghost", "c.outside"} {
		if hasAction(kept, a) {
			t.Errorf("a refused row was kept: %s", a)
		}
	}
}

func settingsRule(t *testing.T, b Backend) {
	b.PutSetting(t, "contract_on", "true")
	b.PutSetting(t, "contract_url", `"http://example.test/x"`)
	b.PutSetting(t, "contract_null", "null")
	b.PutSetting(t, "contract_obj", `{"a": 1}`)
	check := func(where string, r integrations.Repos) {
		s := r.Settings()
		if v, err := config.Get(bg, s, config.Key[bool]{Name: "contract_on"}); err != nil || !v {
			t.Errorf("%s: a set bool: %v %v", where, v, err)
		}
		if v, err := config.Get(bg, s, config.Key[bool]{Name: "contract_missing", Default: true}); err != nil || !v {
			t.Errorf("%s: a missing row must be the default: %v %v", where, v, err)
		}
		if v, err := config.Get(bg, s, config.Key[string]{Name: "contract_url", Default: "d"}); err != nil || v != "http://example.test/x" {
			t.Errorf("%s: a set string: %q %v", where, v, err)
		}
		for _, k := range []string{"contract_url", "contract_null", "contract_obj"} {
			if _, err := config.Get(bg, s, config.Key[bool]{Name: k}); err == nil {
				t.Errorf("%s: %s read as a bool", where, k)
			}
		}
	}
	check("Read", b.UoW.Read())
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { check("Do", r); return nil }); err != nil {
		t.Fatal(err)
	}
}

func nestedDoIsRefused(t *testing.T, b Backend) {
	innerRan := false
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		if err := r.History().Record(ctx, entry(b, "d.outer")); err != nil {
			return err
		}
		err := b.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
			innerRan = true
			return r.History().Record(ctx, entry(b, "d.inner"))
		})
		if !errors.Is(err, integrations.ErrNestedUnit) {
			t.Errorf("a Do inside a Do: want ErrNestedUnit, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	kept := recent(t, b.UoW.Read(), 10)
	if innerRan || hasAction(kept, "d.inner") || !hasAction(kept, "d.outer") {
		t.Fatalf("the inner unit ran (%v) or the outer one lost its write: %+v", innerRan, kept)
	}
}

func sameJSON(got []byte, want string) bool {
	var a, b any
	return json.Unmarshal(got, &a) == nil && json.Unmarshal([]byte(want), &b) == nil && reflect.DeepEqual(a, b)
}
