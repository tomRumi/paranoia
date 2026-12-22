package environment_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	envsvc "agent_orchestrator/pkg/service/environment"
)

// Journey 3, no false green: the plan page, the project overview and list (ProjectFixes) and the Environment's "At a glance" (Form.Summary) judge the project by the same findings.
// An image never checked, one that lacks what the agents' programs need and a skill no source has are each a problem on all of them; a checked image and resolved skills are none.
func TestEveryPageJudgesTheProjectByThePlansFindings(t *testing.T) {
	f := newFixture(t)
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target"}}}) // the slot is answered: only the image and the skills can be red
	in := f.input()
	in.Slots = map[string]string{}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutImageNeeds("bash", "jq")
	judge := func(label string, red bool) {
		t.Helper()
		fixes, err := f.s.ProjectFixes(bg, "demo")
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		form, err := f.s.Form(bg, demo)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if got := len(fixes) > 0; got != red {
			t.Errorf("%s: ProjectFixes red=%v: %+v", label, got, fixes)
		}
		if got := envsvc.Missing(form.Summary) > 0; got != red {
			t.Errorf("%s: the Environment summary red=%v: %+v", label, got, form.Summary)
		}
		plans, _ := f.s.Plans(bg, "demo")
		planProblems := 0
		for _, np := range plans {
			planProblems += len(np.Fixes)
		}
		if (planProblems > 0) != red {
			t.Errorf("%s: the plan page red=%v", label, planProblems > 0)
		}
	}
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}})
	judge("a checked image", false)
	f.st.PutImageCheck("sha256:test", nil)
	judge("image never checked", true)
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}, Missing: []string{"jq"}})
	judge("image lacks jq", true)
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}})
	f.st.PutAgentRole(environment.AgentRole{Name: "architect", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m", Skills: []string{"no-such-source/no-such-skill"}})
	judge("a skill no source has", true)
	fixes, _ := f.s.ProjectFixes(bg, "demo")
	if !strings.Contains(strings.Join(texts(fixes), " "), "no-such-skill") {
		t.Errorf("the skill is not named: %v", texts(fixes))
	}
	f.st.PutAgentRole(environment.AgentRole{Name: "architect", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m", Skills: []string{"review"}})
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}})
	judge("all well", false)
}

// The Environment's "At a glance" alone (no new API): an unresolved skill or an unchecked image is a missing line, never "nothing is missing".
func TestTheEnvironmentSummaryIsNotGreenWithAnUnresolvedSkillOrAnUncheckedImage(t *testing.T) {
	f := newFixture(t)
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target"}}})
	in := f.input()
	in.Slots = map[string]string{}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutImageNeeds("bash")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash"}})
	f.st.PutAgentRole(environment.AgentRole{Name: "architect", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m", Skills: []string{"no-such-source/no-such-skill"}})
	form, err := f.s.Form(bg, demo)
	if err != nil || envsvc.Missing(form.Summary) == 0 {
		t.Fatalf("an unresolved skill, and the summary says nothing is missing: %v %+v", err, form.Summary)
	}
}

// A project whose memory or vault folder is not made is red on every page that judges it: ProjectFixes (overview and list), the plan page and the Environment's "At a glance".
func TestAnIncompleteFolderIsRedOnEveryPage(t *testing.T) {
	f := newFixture(t)
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target"}}})
	in := f.input()
	in.Slots = map[string]string{}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutImageNeeds("bash")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash"}})
	if fixes, _ := f.s.ProjectFixes(bg, "demo"); len(fixes) != 0 {
		t.Fatalf("a complete folder, and a problem: %v", texts(fixes))
	}
	f.st.PutFolderIncomplete("demo", true)
	fixes, _ := f.s.ProjectFixes(bg, "demo")
	plans, _ := f.s.Plans(bg, "demo")
	form, _ := f.s.Form(bg, demo)
	if len(fixes) != 1 || !strings.Contains(fixes[0].Text, "memory and vault folder") || len(plans) == 0 || len(plans[0].Fixes) != 1 || envsvc.Missing(form.Summary) == 0 {
		t.Errorf("an incomplete folder is not red everywhere: fixes %v, plans %+v, summary %+v", texts(fixes), plans, form.Summary)
	}
}

// Empty goals are red on every page that judges the project, linked to the field (a run needs them; the settings save does not).
func TestEmptyGoalsAreRedOnEveryPage(t *testing.T) {
	f := newFixture(t)
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target"}}})
	in := f.input()
	in.Slots = map[string]string{}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutImageNeeds("bash")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash"}})
	gap := "The project has no goals written, so no run starts."
	f.s.Goals = func(context.Context, string) (string, error) { return gap, nil }
	fixes, _ := f.s.ProjectFixes(bg, "demo")
	plans, _ := f.s.Plans(bg, "demo")
	form, _ := f.s.Form(bg, demo)
	if len(fixes) != 1 || fixes[0].Text != gap || fixes[0].Href != "/projects/demo/settings#goals" || len(plans) == 0 || len(plans[0].Fixes) != 1 || envsvc.Missing(form.Summary) == 0 {
		t.Errorf("empty goals are not red everywhere: fixes %v, plans %+v, summary %+v", texts(fixes), plans, form.Summary)
	}
	f.s.Goals = func(context.Context, string) (string, error) { return "", nil }
	if fixes, _ := f.s.ProjectFixes(bg, "demo"); len(fixes) != 0 {
		t.Errorf("goals written, a problem: %v", texts(fixes))
	}
}

// Goals that cannot be read are red, never green: the project page and the plan page say so, linked to the field.
func TestGoalsThatCannotBeReadAreRed(t *testing.T) {
	f := newFixture(t)
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target"}}})
	in := f.input()
	in.Slots = map[string]string{}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutImageNeeds("bash")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash"}})
	f.s.Goals = func(context.Context, string) (string, error) { return "", errors.New("database down") }
	fixes, _ := f.s.ProjectFixes(bg, "demo")
	if len(fixes) != 1 || !strings.Contains(fixes[0].Text, "could not be read now") || fixes[0].Href != "/projects/demo/settings#goals" {
		t.Errorf("goals that cannot be read: %v", texts(fixes))
	}
}

// A workflow with a tester on a project that declares no evidence kind is red on every page that judges it, in the one sentence (wfbind.EvidenceGap), linked to the field: the plan page
// no longer says "No problems" while the project page lists the gap.
func TestAnEvidenceGapIsRedOnEveryPage(t *testing.T) {
	f := newFixture(t)
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target"}}})
	in := f.input()
	in.Slots = map[string]string{}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutImageNeeds("bash")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash"}})
	gap := "The project declares no evidence kind, so a tester's pass is always refused."
	f.s.Evidence = func(context.Context, string) (string, error) { return gap, nil }
	fixes, _ := f.s.ProjectFixes(bg, "demo")
	plans, _ := f.s.Plans(bg, "demo")
	form, _ := f.s.Form(bg, demo)
	if len(fixes) != 1 || fixes[0].Text != gap || fixes[0].Href != "/projects/demo/settings#evidence_kind" || len(plans) == 0 || len(plans[0].Fixes) != 1 || envsvc.Missing(form.Summary) == 0 {
		t.Errorf("an evidence gap is not red everywhere: fixes %v, plans %+v, summary %+v", texts(fixes), plans, form.Summary)
	}
	f.s.Evidence = func(context.Context, string) (string, error) { return "", nil }
	if fixes, _ := f.s.ProjectFixes(bg, "demo"); len(fixes) != 0 {
		t.Errorf("no gap, a problem: %v", texts(fixes))
	}
}

// A project made in the install's first minutes holds the placeholder image, which lacks the programs, while the template's stack build is still running. Every page says that one
// fact, once: the image is on its way (the build), never "pin or build one" (real run 2026-11-28b). When the build ends the same pages read the new image's check: green. A failed
// build is still its own finding, and a lack with no build at all still says to pin or build one.
func TestAnImageThatLacksProgramsWhileItsBuildRunsSaysItIsBeingBuilt(t *testing.T) {
	f := newFixture(t)
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target"}}})
	in := f.input()
	in.Slots = map[string]string{}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutImageNeeds("bash", "jq")
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}, Missing: []string{"bash", "jq"}})
	words := func() string {
		t.Helper()
		fixes, err := f.s.ProjectFixes(bg, "demo")
		if err != nil {
			t.Fatal(err)
		}
		form, err := f.s.Form(bg, demo)
		if err != nil {
			t.Fatal(err)
		}
		var sum []string
		for _, l := range form.Summary {
			sum = append(sum, l.Text)
		}
		return strings.Join(texts(fixes), " | ") + " || " + strings.Join(sum, " | ")
	}
	if got := words(); !strings.Contains(got, "pin or build an image") {
		t.Errorf("no build at all: the lack says to pin or build one: %s", got)
	}
	f.st.PutImageBuild("demo", &environment.ImageBuild{ID: 7, Status: environment.BuildRunning})
	got := words()
	if !strings.Contains(got, "being built (build 7)") || strings.Contains(got, "pin or build") || strings.Contains(got, "is refused") {
		t.Errorf("a running build: the image is said to be on its way, not to be pinned or built: %s", got)
	}
	f.st.PutImageBuild("demo", &environment.ImageBuild{ID: 7, Status: environment.BuildFailed, Reason: "The image could not be built: no disk"})
	if got := words(); !strings.Contains(got, "no disk") || strings.Contains(got, "being built") {
		t.Errorf("a failed build: its cause is the finding: %s", got)
	}
	f.st.PutImageBuild("demo", nil)
	f.st.PutImageCheck("sha256:test", &environment.ImageCheck{Probed: []string{"bash", "jq"}})
	if fixes, _ := f.s.ProjectFixes(bg, "demo"); len(fixes) > 0 {
		t.Errorf("the build ended and the image has them: %v", texts(fixes))
	}
}
