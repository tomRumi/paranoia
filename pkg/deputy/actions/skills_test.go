package actions_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
)

func TestTheDeputyListsReadsAndSavesLocalSkills(t *testing.T) {
	r := &rec{}
	g, _, _ := gateway(r, "integrations")
	for _, c := range []struct{ action, in, want string }{
		{"skills_list", `{}`, "own-skill"},
		{"skills_get", `{"name":"dsrc/review"}`, "text of review"},
		{"skills_save", `{"name":"shop-rules","text":"---\ndescription: d\n---\n"}`, "shop-rules"},
	} {
		done, err := g.Do(context.Background(), deputy, c.action, json.RawMessage(c.in))
		b, _ := json.Marshal(done)
		if err != nil || !strings.Contains(string(b), c.want) {
			t.Errorf("%s: %s %v", c.action, b, err)
		}
	}
	if !slices.Contains(r.keys, "deputy-owner shop-rules") {
		t.Errorf("the save is not made in the deputy-owner's name: %v", r.keys)
	}
	off, _, _ := gateway(&rec{})
	if _, err := off.Do(context.Background(), deputy, "skills_save", json.RawMessage(`{"name":"x","text":"t"}`)); err == nil || !strings.Contains(err.Error(), "/settings/deputy") {
		t.Errorf("with the class off: %v", err)
	}
}

// The deputy-owner does not change a skill it is given itself: one its own list or the system project's environment names, as "x" or as "local/x", and every local one while local gives all
// its skills to every run. A list that names another source's skill of the same name holds nothing.
func TestTheDeputyDoesNotChangeASkillItIsGiven(t *testing.T) {
	for what, c := range map[string]struct {
		r       *rec
		name    string
		refused bool
	}{
		"own list":                   {&rec{}, "own-skill", true},
		"own list, with local/":      {&rec{agentSkills: []string{"local/own-skill"}}, "own-skill", true},
		"system environment":         {&rec{envSkills: []string{"sys-skill"}}, "sys-skill", true},
		"system environment, local/": {&rec{envSkills: []string{"local/sys-skill"}}, "sys-skill", true},
		"every run gets all":         {&rec{allSkills: true}, "another", true},
		"another source's same name": {&rec{agentSkills: []string{"dsrc/own-skill"}, envSkills: []string{"dsrc/own-skill"}}, "own-skill", false},
		"the source cannot be read":  {&rec{failOn: map[string]error{"skillsources.Get": errors.New("down")}}, "unreadable", true},
	} {
		g, _, _ := gateway(c.r, allClasses()...)
		_, err := g.Do(context.Background(), deputy, "skills_save", json.RawMessage(`{"name":"`+c.name+`","text":"t"}`))
		saved := slices.Contains(c.r.calls, "skills.Save")
		if saved == c.refused || (err != nil) != c.refused {
			t.Errorf("%s: saved %v, %v", what, saved, err)
		}
		var ref contract.Refusal
		if c.refused && c.name != "unreadable" && (!errors.As(err, &ref) || ref.Code != 403) {
			t.Errorf("%s: not a 403: %v", what, err)
		}
	}
}

// A save after web research waits for Do it: it is a write, of a class that is not free after research (the hold itself: pkg/deputy/tools, TestAResearchMarkedTurnHoldsByImpact).
func TestSavingASkillIsHeldAfterResearch(t *testing.T) {
	g, _, _ := gateway(&rec{}, "integrations")
	class, ok := g.ClassOf("skills_save")
	if !ok || g.Reads("skills_save") || config.FreeAfterResearch(class) {
		t.Errorf("skills_save: class %q %v, a read %v", class, ok, g.Reads("skills_save"))
	}
}
