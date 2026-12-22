package environment_test

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	envsvc "agent_orchestrator/pkg/service/environment"
)

// Journey 3, step 3.7 (red list 2026-11-20): the plan page said "No problems" while the image was never checked and every run would fail. A plan counts the image: an image that
// was never checked, one that lacks what the agents' programs need and one with no digest are each a problem with a link to the Image page; a checked image with all of it is none.
func TestAPlanCountsTheImageCheck(t *testing.T) {
	f := newFixture(t)
	f.st.PutAgentRole(environment.AgentRole{Name: "engineer", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m"})
	f.st.PutImageNeeds("bash", "jq")
	want := func(label, text string) {
		t.Helper()
		plans, err := f.s.Plans(bg, "demo")
		if err != nil || len(plans) == 0 {
			t.Fatalf("%s: %v %v", label, err, plans)
		}
		for _, np := range plans {
			var got *envsvc.Fix
			for i := range np.Fixes {
				if strings.Contains(np.Fixes[i].Href, "/environment/image") {
					got = &np.Fixes[i]
				}
			}
			switch {
			case text == "" && got != nil:
				t.Fatalf("%s: step %s has an image problem: %+v", label, np.Node.ID, got)
			case text != "" && got == nil:
				t.Fatalf("%s: step %s has no image problem: %+v", label, np.Node.ID, np.Fixes)
			case text != "" && !strings.Contains(got.Text, text):
				t.Fatalf("%s: step %s says %q, want %q", label, np.Node.ID, got.Text, text)
			}
		}
	}
	f.st.PutImageCheck("sha256:test", nil)
	want("never checked", "has not been checked")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}, Missing: []string{"jq"}})
	want("lacks jq", "lacks jq")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash"}})
	want("a need that was never asked", "has not been checked for jq")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}})
	want("checked, has it all", "")
	plans, _ := f.s.Plans(bg, "demo")
	for _, np := range plans {
		if strings.Contains(strings.Join(texts(np.Fixes), " "), "n3") || strings.Contains(strings.Join(texts(np.Fixes), " "), "n8") {
			t.Errorf("a problem names a node id: %v", texts(np.Fixes))
		}
	}
}

func texts(fx []envsvc.Fix) []string {
	var out []string
	for _, x := range fx {
		out = append(out, x.Text)
	}
	return out
}

// A skill that no source has (an agent's role skill or the environment's) is a problem of the plan, with a link to the field that holds it: the agent's Config for a role skill, the
// Environment's Skills for a project skill. A skill the sources hold is none.
func TestAPlanCountsASkillNoSourceHas(t *testing.T) {
	f := newFixture(t)
	f.st.PutAgentRole(environment.AgentRole{Name: "architect", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m", Skills: []string{"review", "no-such-source/no-such-skill"}})
	plans, err := f.s.Plans(bg, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var fix string
	for _, x := range plans[0].Fixes {
		if strings.Contains(x.Text, "no-such-source") {
			fix = x.Href + " | " + x.Text
		}
	}
	if !strings.HasPrefix(fix, "/agents/architect/config#skills | ") || !strings.Contains(fix, "no-such-skill") {
		t.Fatalf("a role skill nobody has is not a problem linked to the agent's Config: %q", fix)
	}
	f.st.PutAgentRole(environment.AgentRole{Name: "architect", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m", Skills: []string{"review"}})
	plans, _ = f.s.Plans(bg, "demo")
	for _, x := range plans[0].Fixes {
		if strings.Contains(x.Text, "skill") {
			t.Fatalf("a skill the sources hold is a problem: %+v", x)
		}
	}
}

// Real run 4 (problem 5): a project's overview and the Projects list read ProjectFixes. The deputy-owner's missing real provider is one of them, with the agent's own Config page as its fix.
func TestTheDeputyOwnersMissingProviderIsAProjectProblemWithAFixLink(t *testing.T) {
	f := newFixture(t)
	has := func() *envsvc.Fix {
		fixes, err := f.s.ProjectFixes(bg, "demo")
		if err != nil {
			t.Fatal(err)
		}
		for i := range fixes {
			if strings.Contains(fixes[i].Text, "deputy-owner") {
				return &fixes[i]
			}
		}
		return nil
	}
	if has() != nil {
		t.Fatal("an instance that cannot check says nothing")
	}
	f.s.Deputy = func(context.Context) (string, error) { return "", nil }
	if has() != nil {
		t.Fatal("no gap, no problem")
	}
	f.s.Deputy = func(context.Context) (string, error) { return "The deputy-owner has no real provider.", nil }
	fix := has()
	if fix == nil || fix.Href != "/agents/deputy-owner/config" || !fix.Shared {
		t.Fatalf("the problem and its fix link: %+v", fix)
	}
}
