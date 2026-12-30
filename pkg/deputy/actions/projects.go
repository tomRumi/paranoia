package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	prdom "agent_orchestrator/pkg/domain/projects"
)

// settingsOf is a project's saved settings in the shape projects_save_settings takes. The connector and its config are not part of it (a save that carries them posts the whole connector
// section); they are shown beside it, and a save that omits them leaves the connector as it is.
func settingsOf(p prdom.Project) prdom.Settings {
	st := prdom.Settings{Goals: p.Goals, MaxAgents: p.MaxAgents, WIPLimit: p.WIPLimit, Active: p.Active, SharedPlaces: &p.SharedPlaces}
	if p.ReviewRounds != nil {
		st.ReviewRounds = strconv.Itoa(*p.ReviewRounds)
	}
	var ev struct {
		Kind, URL string
		Pages     []string
	}
	json.Unmarshal(p.Evidence, &ev)
	st.EvidenceKind, st.EvidenceURL, st.EvidencePages = ev.Kind, ev.URL, strings.Join(ev.Pages, "\n")
	return st
}

func projectActions(s Services) []Action {
	const c = "projects"
	return []Action{
		read("projects_get_settings", c, "projects.Page", "Read a project's settings in the shape projects_save_settings takes (Settings), with its connector and the connector's stored config beside it, read only. The system project is refused.",
			`{"type":"object","properties":{"project":{"type":"string"}},"required":["project"]}`,
			func(in struct{ Project string }) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					p, _, err := s.Projects.Page(ctx, in.Project)
					return Done{Summary: "settings of project " + in.Project, Result: struct {
						Settings        prdom.Settings
						Connector       *string
						ConnectorConfig json.RawMessage
					}{settingsOf(p), p.Connector, p.Config}}, err
				}
			}),
		act("projects_save_settings", c, "projects.SaveSettings", "Save a project's settings (goals are versioned, max agents, WIP limit, review rounds, active, evidence). Settings replaces the form whole: what it leaves out is cleared (goals, evidence, review rounds); only a left-out Connector and Config keep the connector as it is, and a left-out SharedPlaces its list. Read the settings first with projects_get_settings and send them back edited. The system project is refused.",
			`{"type":"object","properties":{"project":{"type":"string"},"settings":{"type":"object","description":"field names as written here","properties":{"Goals":{"type":"string"},"MaxAgents":{"type":"integer"},"WIPLimit":{"type":"integer"},"ReviewRounds":{"type":"string","description":"empty: no limit"},"Active":{"type":"boolean"},"SharedPlaces":{"type":"string","description":"shared lists and documents, one file, pattern or folder/ a line: they make no card wait; left out: kept"},"EvidenceKind":{"type":"string"},"EvidenceURL":{"type":"string"},"EvidencePages":{"type":"string"},"Connector":{"type":"object"},"Config":{"type":"object"}}}},"required":["project","settings"]}`,
			func(in struct {
				Project  string
				Settings prdom.Settings
			}) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Projects.SaveSettings(ctx, by, in.Project, in.Settings, "the deputy-owner")
					return Done{Summary: fmt.Sprintf("saved the settings of project %s", in.Project), Path: "/projects/" + in.Project + "/settings"}, err
				}
			}),
	}
}
