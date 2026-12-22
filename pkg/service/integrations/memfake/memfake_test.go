package memfake

import (
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

func TestContract(t *testing.T) {
	RunContract(t, func(t *testing.T) Backend {
		s := New(1)
		s.SetSystem(2)
		return Backend{UoW: s, Actor: 1, System: 2,
			PutServer: func(_ *testing.T, ts integrations.ToolServer) integrations.ToolServer { return s.PutServer(ts) },
			UseServer: func(_ *testing.T, ts integrations.ToolServer, k integrations.UseKind, p integrations.Scope) {
				href := map[integrations.UseKind]string{integrations.UseEnvironment: "/projects/" + p.Project + "/environment", integrations.UseSlot: "/projects/" + p.Project + "/environment#env-slots"}[k]
				name := map[integrations.UseKind]string{integrations.UseEnvironment: p.Project, integrations.UseSlot: ts.Name}[k]
				s.PutServerUse(ts.ID, integrations.Use{Kind: k, Name: name, Project: p.Project, Href: href})
			},
			PutEnvTools: func(_ *testing.T, p integrations.Scope, tools []string) { s.PutEnv(p.Project, p.Project, tools) }, PutSetting: func(_ *testing.T, name, raw string) { s.PutSetting(name, raw) },
			PutProject: func(_ *testing.T, slug string) integrations.Scope { return s.PutProject(slug) },
			PutSystem:  func(_ *testing.T, slug string) integrations.Scope { return s.PutSystem(slug) },
			Use: func(_ *testing.T, c integrations.Credential, k integrations.UseKind, p integrations.Scope) {
				s.PutUse(c.ID, integrations.Use{Kind: k, Name: string(k) + "-user", Project: p.Project, Href: "/x"})
			},
			PutAgentVersion: func(_ *testing.T, id int64, model, agent string) { s.PutAgentVersion(id, model, agent) },
			PutHarness:      func(_ *testing.T, h integrations.Harness) { s.PutHarness(h) },
			PutConnector:    func(_ *testing.T, slug, conn string, cfg map[string]any) { s.PutConnector(slug, conn, cfg) },
			PutWorkflow:     func(_ *testing.T, slug string, nodes []environment.WorkflowNode) { s.PutWorkflow(slug, nodes) },
			PutAgentRole:    func(_ *testing.T, a environment.AgentRole) { s.PutAgentRole(a) },
			PutSkillList: func(_ *testing.T, k integrations.UseKind, name string, skills []string) {
				s.PutSkillList(k, name, skills)
			}}
	})
}
