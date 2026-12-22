package configexport_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/domain/environment"
)

// The project's skills and slot answers travel with its env (migration 0731, design v3 M4 §8): envs/<n>.json carries skills and slots (a server by name, or "none") and the
// project's settings.json neither. An export from before 0731 has them on the project (mcp_slots by name, 0 for no server); its import puts them into the env all the same.
func TestSkillsAndSlotsTravelWithTheEnvAndAnOlderExportIsMapped(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	a, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	var env, version, settings map[string]json.RawMessage
	if json.Unmarshal(a["envs/demo.json"], &env) != nil || json.Unmarshal(env["version"], &version) != nil || json.Unmarshal(a["projects/demo/settings.json"], &settings) != nil {
		t.Fatalf("the export's files do not read:\n%s\n%s", a["envs/demo.json"], a["projects/demo/settings.json"])
	}
	var slots map[string]string
	var skills []string
	json.Unmarshal(version["slots"], &slots)
	json.Unmarshal(version["skills"], &skills)
	if slots["notes"] != "notes" || slots["browser"] != "none" || !reflect.DeepEqual(skills, []string{"demo-skill"}) {
		t.Fatalf("envs/demo.json: slots %v skills %v", slots, skills)
	}
	if _, ok := settings["mcp_slots"]; ok {
		t.Error("settings.json still carries mcp_slots")
	}
	if _, ok := settings["skills"]; ok {
		t.Error("settings.json still carries skills")
	}
	// the same answers in the shape of an export from before 0731
	delete(version, "slots")
	delete(version, "skills")
	settings["mcp_slots"], settings["skills"] = json.RawMessage(`{"notes": "notes", "browser": 0}`), json.RawMessage(`["demo-skill"]`)
	env["version"], _ = json.Marshal(version)
	a["envs/demo.json"], _ = json.Marshal(env)
	a["projects/demo/settings.json"], _ = json.Marshal(settings)
	fresh := open(t)
	restore(t, fresh, a, "../../seed")
	var raw []byte
	var got []string
	var notes int64
	if err := fresh.QueryRow(ctx, `SELECT ev.slots, ev.skills, (SELECT id FROM ao.mcp_servers WHERE name='notes') FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.name='demo'`).
		Scan(&raw, &got, &notes); err != nil {
		t.Fatal(err)
	}
	answers, err := environment.ParseSlots(raw)
	if err != nil || answers["notes"] != (environment.SlotAnswer{Server: notes}) || !answers["browser"].None || !reflect.DeepEqual(got, []string{"demo-skill"}) {
		t.Fatalf("the older export's answers in the env: %s %v (%v)", raw, got, err)
	}
}
