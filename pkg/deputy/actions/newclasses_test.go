package actions_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// The fakes of the cards, setup and updates classes: each records the method it was called on and as whom, like the others.

type cd struct{ r *rec }

// BacklogProject knows the cards of the tests: SHOP-1 waits in the Backlog of shop, SHOP-9 is in a stage, PARA-1 is a card of the system project.
func (f cd) BacklogProject(_ context.Context, key string) (string, error) {
	err := f.r.hit("cards.BacklogProject", 0)
	if f.r.failOn["cards.BacklogProject"] != nil {
		return "", err
	}
	switch key {
	case "SHOP-1":
		return "shop", nil
	case "SHOP-9":
		return "", errors.New("Only a card waiting in the backlog can be triaged: SHOP-9 is in a stage the workflow owns.")
	case "PARA-1":
		return "paranoia", nil
	}
	return "", errors.New("No such card.")
}
func (f cd) EditBacklog(_ context.Context, _ string, title, body *string, tags *[]string, by contract.ActorID) error {
	f.r.edit = []any{title, body, tags}
	return f.r.hit("cards.EditBacklog", int64(by))
}
func (f cd) SetSteps(_ context.Context, _ string, _ []string, _ map[string]string, _ string, by contract.ActorID) error {
	return f.r.hit("cards.SetSteps", int64(by))
}
func (f cd) SetPriorityBacklog(_ context.Context, _, _ string, by contract.ActorID) error {
	return f.r.hit("cards.SetPriorityBacklog", int64(by))
}
func (f cd) Close(_ context.Context, _, _, _, _ string, by contract.ActorID, role string) error {
	if role != "owner" {
		return errors.New("asked as " + role)
	}
	return f.r.hit("cards.Close", int64(by))
}

func (f cd) Reopen(_ context.Context, _ string, by contract.ActorID, role string) (string, error) {
	if role != "owner" {
		return "", errors.New("asked as " + role)
	}
	return "", f.r.hit("cards.Reopen", int64(by))
}

func (f cd) SetList(_ context.Context, _, _ string, by contract.ActorID, role string) error {
	if role != "owner" {
		return errors.New("the store refuses a login without the owner role: " + role)
	}
	return f.r.hit("cards.SetList", int64(by))
}

func (f cd) AddBacklogCriteria(_ context.Context, _ string, _ []string, by contract.ActorID) ([]string, error) {
	return []string{"A1"}, f.r.hit("cards.AddBacklogCriteria", int64(by))
}
func (f cd) EditBacklogCriterion(_ context.Context, _, _, _ string, by contract.ActorID) error {
	return f.r.hit("cards.EditBacklogCriterion", int64(by))
}
func (f cd) DeleteBacklogCriterion(_ context.Context, _, _ string, by contract.ActorID) error {
	return f.r.hit("cards.DeleteBacklogCriterion", int64(by))
}

type mv struct{ r *rec }

func (f mv) CardProject(_ context.Context, key string) (string, error) {
	switch err := f.r.hit("moves.CardProject", 0); {
	case f.r.failOn["moves.CardProject"] != nil:
		return "", err
	case key == "PARA-1":
		return "paranoia", nil
	case key == "SHOP-77":
		return "", errors.New("No such card.")
	}
	return "shop", nil
}
func (f mv) Move(_ context.Context, by contract.ActorID, _, _, _ string) (string, error) {
	return "moved", f.r.hit("moves.Move", int64(by))
}
func (f mv) Block(_ context.Context, by contract.ActorID, _, _ string) (string, error) {
	return "blocked", f.r.hit("moves.Block", int64(by))
}
func (f mv) Unblock(_ context.Context, by contract.ActorID, _, _ string) (string, error) {
	return "unblocked", f.r.hit("moves.Unblock", int64(by))
}
func (f mv) Rerun(_ context.Context, by contract.ActorID, _, _ string) (string, error) {
	return "re-run", f.r.hit("moves.Rerun", int64(by))
}

type pn struct{ r *rec }

func (f pn) Create(_ context.Context, _ actions.NewProject, by int64) ([]string, error) {
	return []string{"vault"}, f.r.hit("provision.Create", by)
}
func (f pn) Templates(context.Context) ([]string, error) {
	return []string{"software", "website"}, f.r.hit("provision.Templates", 0)
}

type ch struct{ r *rec }

func (f ch) List(context.Context) ([]integrations.CodeHost, error) {
	tok := &integrations.Credential{}
	return []integrations.CodeHost{{Name: "forge", Module: "forgejo", WebURL: "https://f.example", Bot: "bot", Token: tok}}, f.r.hit("codehosts.List", 0)
}
func (f ch) Repos(context.Context, string) (integrations.RepoListAnswer, error) {
	return integrations.RepoListAnswer{Repos: []integrations.RepoChoice{{}}}, f.r.hit("codehosts.Repos", 0)
}
func (f ch) PickForProject(_ context.Context, by int64, _, _, repo, _ string) (svc.Picked, error) {
	return svc.Picked{Repo: repo, Health: "healthy"}, f.r.hit("codehosts.PickForProject", by)
}
func (f ch) CreateRepoForProject(_ context.Context, by int64, _, _, _ string) (svc.Picked, error) {
	return svc.Picked{Repo: "o/new", Made: true}, f.r.hit("codehosts.CreateRepoForProject", by)
}

type im struct{ r *rec }

func (f im) Rebuild(_ context.Context, by int64, _ string) (int64, error) {
	return 7, f.r.hit("images.Rebuild", by)
}
func (f im) Builds(context.Context, string) ([]actions.ImageBuild, error) {
	return []actions.ImageBuild{{ID: 7, Version: 2, Status: "ok", Ref: "img:2"}}, f.r.hit("images.Builds", 0)
}

func (f im) Recipe(context.Context, string) (actions.ImageState, error) {
	return actions.ImageState{Recipe: f.r.recipe}, f.r.hit("images.Recipe", 0)
}
func (f im) SaveAndBuild(_ context.Context, by int64, _ string, _ actions.ImageRecipe) (actions.ImageSaved, error) {
	return actions.ImageSaved{Version: 3, Build: 7, Status: "running"}, f.r.hit("images.SaveAndBuild", by)
}

type dp struct {
	r    *rec
	repo string // "" is an install from Forgejo
}

var deployedAs, deployedRelease string

func (f dp) Source() string { return f.repo }
func (f dp) Request(_ context.Context, by int64, who, release, commit string) error {
	deployedAs, deployedRelease = who, release+" "+commit
	return f.r.hit("deploy.Request", by)
}
func (f dp) RequestMemory(_ context.Context, by int64, who string) error {
	deployedAs = who
	return f.r.hit("deploy.RequestMemory", by)
}
func (f dp) StatusWords(context.Context) (string, error) {
	return "The last update: deployed.", f.r.hit("deploy.StatusWords", 0)
}

var newClasses = []string{"cards", "setup", "updates"}

// The classes are on the owner's page with a title, words and what they except, off by default.
func TestTheNewClassesAreSwitchesOfThePage(t *testing.T) {
	for _, name := range newClasses {
		c, ok := config.DeputyClassByName(name)
		if !ok || c.Title == "" || c.Words == "" || c.Except == "" || c.Key.Name != "deputy_may_"+name || c.Key.Default {
			t.Errorf("class %s: %+v", name, c)
		}
	}
}

// Each action of the three classes is refused while its own switch is off, whatever the other switches say, and calls no service and sends no ping; with only its switch on it runs.
func TestEachNewActionNeedsItsOwnSwitchAndWorksWhenOn(t *testing.T) {
	g, _, _ := gateway(&rec{})
	n := 0
	for _, a := range g.Actions {
		if !slices.Contains(newClasses, a.Class) {
			continue
		}
		n++
		others := slices.DeleteFunc(allClasses(), func(c string) bool { return c == a.Class })
		r := &rec{}
		off, pings, _ := gateway(r, others...)
		_, err := off.Do(context.Background(), deputy, a.Name, json.RawMessage(sample[a.Name]))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 || !strings.Contains(ref.Text, "deputy_may_"+a.Class+" is off") || len(r.calls) != 0 || len(*pings) != 0 {
			t.Errorf("%s with its switch off: %v calls %v pings %v", a.Name, err, r.calls, *pings)
		}
		r = &rec{}
		on, pings, _ := gateway(r, a.Class)
		if _, err := on.Do(context.Background(), deputy, a.Name, json.RawMessage(sample[a.Name])); err != nil || !slices.Contains(r.calls, a.Calls) {
			t.Errorf("%s with its switch on: %v calls %v", a.Name, err, r.calls)
		}
		if want := map[bool]int{true: 0, false: 1}[a.Read]; len(*pings) != want {
			t.Errorf("%s pinged %d times, want %d", a.Name, len(*pings), want)
		}
	}
	if n != 19 {
		t.Errorf("%d actions in the new classes, want 19", n)
	}
}

// A triage reaches only a card waiting in a Backlog of an ordinary project: one in a stage (the workflow's, its gates and moves are the owner's), one of the system project and one that does
// not exist are refused, and nothing is written.
func TestATriageRefusesACardOutsideTheBacklogAndTheSystemProject(t *testing.T) {
	cardActions := []string{"cards_edit", "cards_set_priority", "cards_set_steps", "cards_set_list", "cards_add_criteria", "cards_edit_criterion", "cards_delete_criterion", "cards_close", "cards_reopen"}
	for _, a := range cardActions {
		for _, card := range []string{"SHOP-9", "PARA-1", "SHOP-77"} {
			r := &rec{}
			g, pings, _ := gateway(r, "cards")
			in := strings.Replace(sample[a], "SHOP-1", card, 1)
			_, err := g.Do(context.Background(), deputy, a, json.RawMessage(in))
			wrote := slices.ContainsFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "cards.") && c != "cards.BacklogProject" })
			if err == nil || len(*pings) != 0 || wrote {
				t.Errorf("%s on %s: %v calls %v", a, card, err, r.calls)
			}
		}
	}
	// the policy fails closed when it cannot tell where the card is
	r := &rec{failOn: map[string]error{"cards.BacklogProject": errors.New("the database is down")}}
	g, _, _ := gateway(r, "cards")
	if _, err := g.Do(context.Background(), deputy, "cards_set_list", json.RawMessage(sample["cards_set_list"])); err == nil || slices.Contains(r.calls, "cards.SetList") {
		t.Errorf("a card of unknown place was moved: %v %v", err, r.calls)
	}
	// and the cards class has no action that decides a gate or moves a card into a stage
	for _, act := range g.Actions {
		if act.Class == "cards" && !slices.Contains(cardActions, act.Name) {
			t.Errorf("%s is in the cards class", act.Name)
		}
	}
}

// The setup class never touches the system project, and nothing of the deputy-owner's own setup: its environment and image, the project it works in.
func TestSetupAndUpdatesRefuseTheDeputysOwnSetup(t *testing.T) {
	for name, in := range map[string]string{
		"setup_create_project":  `{"slug":"paranoia","prefix":"NS","workflow":"software","kind":"software"}`,
		"setup_pick_repo":       `{"project":"paranoia","host":"forge","repo":"o/p"}`,
		"setup_create_repo":     `{"project":"paranoia","host":"forge"}`,
		"updates_rebuild_image": `{"project":"paranoia"}`,
		"updates_image_builds":  `{"project":"paranoia"}`,
	} {
		r := &rec{}
		g, pings, _ := gateway(r, allClasses()...)
		_, err := g.Do(context.Background(), deputy, name, json.RawMessage(in))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 || len(*pings) != 0 {
			t.Errorf("%s: %v pings %v", name, err, *pings)
		}
		for _, c := range r.calls {
			if strings.HasPrefix(c, "provision.") || strings.HasPrefix(c, "codehosts.") || strings.HasPrefix(c, "images.") {
				t.Errorf("%s reached %s", name, c)
			}
		}
	}
}

// Update Paranoia is asked for in the deputy-owner's name, once, as it is; the registry has no merge and no deploy of its own beyond the request.
func TestTheDeployRequestNamesTheDeputyOwner(t *testing.T) {
	r := &rec{}
	g, pings, _ := gateway(r, "updates")
	if out, err := g.Do(context.Background(), deputy, "updates_request_deploy", json.RawMessage(`{}`)); err != nil || deployedAs != actions.DeputyAgent || len(*pings) != 1 || !strings.Contains((*pings)[0], "/settings/deploy") || !strings.Contains((*pings)[0], "queued") {
		t.Errorf("out %q err %v as %q pings %v", out, err, deployedAs, *pings)
	}
	for _, a := range g.Actions {
		if strings.Contains(a.Name, "merge") || strings.Contains(a.Calls, "Merge") {
			t.Errorf("%s is a merge", a.Name)
		}
	}
}

// The memory service is attached by the deputy-owner under the integrations switch (owner, 2026-12-17: the deputy-owner suggests harness-memory and connects it once allowed):
// off, it is refused; on, it is the same request as the Memory page's Connect, in the deputy-owner's name, and the owner is told where to watch it.
func TestTheDeputyConnectsMemoryOnlyUnderTheIntegrationsSwitch(t *testing.T) {
	r := &rec{}
	g, _, _ := gateway(r)
	if _, err := g.Do(context.Background(), deputy, "memory_connect", json.RawMessage(`{}`)); err == nil {
		t.Fatal("memory_connect ran with the integrations switch off")
	}
	g, pings, _ := gateway(r, "integrations")
	deployedAs = ""
	if out, err := g.Do(context.Background(), deputy, "memory_connect", json.RawMessage(`{}`)); err != nil || deployedAs != actions.DeputyAgent || len(*pings) != 1 || !strings.Contains((*pings)[0], "/memory") {
		t.Errorf("out %q err %v as %q pings %v", out, err, deployedAs, *pings)
	}
}

// On an install from GitHub the deputy-owner's press names the release and its commit, and whoever confirms it is told what installs and from where; from Forgejo it takes no input.
func TestTheDeployRequestNamesTheRelease(t *testing.T) {
	r := &rec{}
	g, _, _ := gateway(r, "updates")
	in := json.RawMessage(`{"release":"v2.6.0","commit":"0123456789012345678901234567890123456789"}`)
	if lines, err := g.Changes(context.Background(), "updates_request_deploy", in); err != nil || lines != nil {
		t.Errorf("from Forgejo: %v %v", lines, err)
	}
	if _, err := g.Do(context.Background(), deputy, "updates_request_deploy", in); err != nil || deployedRelease != "v2.6.0 0123456789012345678901234567890123456789" {
		t.Errorf("err %v, asked for %q", err, deployedRelease)
	}
	gh := &actions.Gateway{Actions: actions.Registry(actions.Services{Deploy: dp{r, "o/paranoia"}})}
	lines, err := gh.Changes(context.Background(), "updates_request_deploy", in)
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "v2.6.0 (commit 0123456)") || !strings.Contains(lines[0], "github.com/o/paranoia") {
		t.Errorf("from GitHub: %v %v", lines, err)
	}
}
