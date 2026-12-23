package integrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

type oneSkillStore map[string]string

func (s oneSkillStore) Text(_ context.Context, name string) (string, bool, error) {
	t, ok := s[name]
	return t, ok, nil
}
func (s oneSkillStore) Save(_ context.Context, name, text, _ string) (string, error) {
	s[name] = text
	return "c0ffee", nil
}
func (s oneSkillStore) VersionCount(context.Context, string) (int, error) { return 1, nil }

type noHistory struct{ integrations.UnitOfWork }

func (noHistory) Do(context.Context, func(context.Context, integrations.Repos) error) error {
	return nil
}

// A new skill says in its front matter what it is for: a run's skill list is that line. A skill that is there already takes a new version as before.
func TestANewSkillNeedsADescription(t *testing.T) {
	store := oneSkillStore{"old": "no front matter\n"}
	s := &svc.LocalSkills{UoW: noHistory{}, Store: store}
	save := func(name, text string, write svc.SkillWrite) error {
		_, err := s.Save(context.Background(), 1, "boss", name, text, write)
		return err
	}
	for what, text := range map[string]string{
		"no front matter":        "body\n",
		"no description":         "---\nname: x\n---\nbody\n",
		"an empty one":           "---\ndescription: \"\"\n---\nbody\n",
		"only in the body":       "---\nname: x\n---\ndescription: d\n",
		"front matter not first": "# X\n---\ndescription: d\n---\n",
		"front matter not ended": "---\ndescription: d\nbody\n",
	} {
		for _, write := range []svc.SkillWrite{svc.SkillNew, svc.SkillNewOrEdit} {
			var ref contract.Refusal
			if err := save("fresh", text, write); !errors.As(err, &ref) || ref.Code != 422 || !strings.Contains(err.Error(), "description:") {
				t.Errorf("%s (%d): %v", what, write, err)
			}
		}
	}
	if _, ok := store["fresh"]; ok {
		t.Error("a refused skill was saved")
	}
	if err := save("fresh", "---\r\ndescription: When to test the shop\r\n---\r\nbody\r\n", svc.SkillNew); err != nil {
		t.Errorf("with a description: %v", err)
	}
	for _, write := range []svc.SkillWrite{svc.SkillEdit, svc.SkillNewOrEdit} {
		store["old"] = "no front matter\n"
		if err := save("old", "still none\n", write); err != nil {
			t.Errorf("a new version of an old skill (%d): %v", write, err)
		}
	}
}
