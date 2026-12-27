package actions

import (
	"context"

	"agent_orchestrator/pkg/contract"
	dagents "agent_orchestrator/pkg/domain/agents"
	denv "agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	prdom "agent_orchestrator/pkg/domain/projects"
	dsch "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/domain/settings"
	dwf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	svcset "agent_orchestrator/pkg/service/settings"
)

// WorkflowsAPI is the part of the Workflows service the registry may call.
type WorkflowsAPI interface {
	Workflow(ctx context.Context, slug string) (dwf.Workflow, error)
	ProjectWorkflow(ctx context.Context, project string) (string, error)
	Save(ctx context.Context, by contract.ActorID, slug string, base int64, note string, g *graph.Graph) (int, error)
	SaveMoves(ctx context.Context, by contract.ActorID, slug string, base int64, role string, ticked []string) (int, *graph.Graph, error)
	Restore(ctx context.Context, by contract.ActorID, slug string, base int64, n int) (int, error)
	UpdateFromTemplate(ctx context.Context, by contract.ActorID, project, pick string, base, tbase int64) (int, string, error)
	New(ctx context.Context, by contract.ActorID, slug, name, from string) (string, error)
	VersionGraph(ctx context.Context, slug string, n int) (*graph.Graph, error)
}

// AgentsAPI is the part of the Agents service the registry may call.
type AgentsAPI interface {
	Project(ctx context.Context, slug string) (agents.Instructions, error)
	Common(ctx context.Context) (agents.Instructions, error)
	Agent(ctx context.Context, name string) (dagents.Version, []dagents.VersionRow, error)
	Create(ctx context.Context, by contract.ActorID, in agents.NewAgent) (int, error)
	SaveInstructions(ctx context.Context, by contract.ActorID, name, text string) (int, error)
	SaveConfig(ctx context.Context, by contract.ActorID, name string, in agents.Config) (int, error)
	SaveCommon(ctx context.Context, by contract.ActorID, text string) (int, error)
	SaveProject(ctx context.Context, by contract.ActorID, slug, text string) (int, error)
}

// EnvironmentsAPI is the part of the Environments service the registry may call.
type EnvironmentsAPI interface {
	Find(ctx context.Context, ref environment.Ref) (denv.Current, error)
	// CardLessTools is read by the policy only (PolicyOf): what a run with no card of the agent is given in the project's environment now (an empty project: the system project's).
	CardLessTools(ctx context.Context, project, agent string) ([]denv.ToolUse, error)
	Save(ctx context.Context, by int64, ref environment.Ref, in environment.Input) (int, error)
	PinImage(ctx context.Context, by int64, project, ref string) (int, error)
}

// ProjectsAPI is the part of the Projects service the registry may call.
type ProjectsAPI interface {
	Page(ctx context.Context, slug string) (prdom.Project, []prdom.VersionRow, error)
	SaveSettings(ctx context.Context, by contract.ActorID, slug string, in prdom.Settings, from string) error
}

// SettingsAPI is the part of the Settings service the registry may call.
type SettingsAPI interface {
	Limits(ctx context.Context) (svcset.LimitsPage, error)
	SaveRunLimits(ctx context.Context, by contract.ActorID, minutes, hours int) error
	SaveBuildLimits(ctx context.Context, by contract.ActorID, l settings.BuildLimits) error
	SaveLimit(ctx context.Context, by contract.ActorID, key, value string) error
	SetPaused(ctx context.Context, by contract.ActorID, paused bool) error
}

// ProvidersAPI is the part of the Providers service the registry may call.
type ProvidersAPI interface {
	Add(ctx context.Context, by int64, module string, auth integrations.AuthKind, name, key string) (svc.Added, error)
	Check(ctx context.Context, by int64, name string) (integrations.Check, error)
	SetEnabled(ctx context.Context, by int64, name string, on bool) error
	Remove(ctx context.Context, by int64, name string) error
	AddModels(ctx context.Context, by int64, name string, ms []integrations.ModelSpec) error
	ChangeModel(ctx context.Context, by int64, name string, c svc.ModelChange) error
}

// ToolServersAPI is the part of the ToolServers service the registry may call.
type ToolServersAPI interface {
	List(ctx context.Context) ([]integrations.ToolServer, error)
	Get(ctx context.Context, name string) (integrations.ToolServer, error)
	Save(ctx context.Context, by int64, ts integrations.ToolServer, isNew bool) error
	Remove(ctx context.Context, by int64, name string) error
	Check(ctx context.Context, name string) (svc.Checked, error)
}

// SkillSourcesAPI is the part of the SkillSources service the registry may call.
type SkillSourcesAPI interface {
	List(ctx context.Context) ([]svc.SourceListing, error)
	Get(ctx context.Context, name string) (svc.SourceListing, error) // the policy reads local's switch
	Skill(ctx context.Context, source, name string) (integrations.Skill, string, error)
	Add(ctx context.Context, by int64, name, url, ref, cred string) (svc.SourceAdded, error)
	Fetch(ctx context.Context, name string) (integrations.Check, error)
	Probe(ctx context.Context, name string) (integrations.Check, error)
	Remove(ctx context.Context, by int64, name string) error
}

// LocalSkillsAPI is the part of the LocalSkills service the registry may call: the save of the Skills page.
type LocalSkillsAPI interface {
	Save(ctx context.Context, by int64, who, name, text string, write svc.SkillWrite) (svc.SavedSkill, error)
}

// CardsAPI is the part of the board's card writes the triage actions may call (store.Cards): the same writes the card page and the board make. BacklogProject is read by the policy only
// (PolicyOf): it names the card's project and refuses a card that is not waiting in the Backlog.
type CardsAPI interface {
	BacklogProject(ctx context.Context, key string) (string, error)
	EditBacklog(ctx context.Context, key string, title, body *string, tags *[]string, by contract.ActorID) error
	SetPriorityBacklog(ctx context.Context, key, prio string, by contract.ActorID) error
	SetSteps(ctx context.Context, key string, off []string, answers map[string]string, reason string, by contract.ActorID) error
	SetList(ctx context.Context, key, list string, by contract.ActorID, role string) error
	Close(ctx context.Context, key, why, into, note string, by contract.ActorID, role string) error
	Reopen(ctx context.Context, key string, by contract.ActorID, role string) (string, error)
	AddBacklogCriteria(ctx context.Context, key string, texts []string, by contract.ActorID) ([]string, error)
	EditBacklogCriterion(ctx context.Context, key, id, text string, by contract.ActorID) error
	DeleteBacklogCriterion(ctx context.Context, key, id string, by contract.ActorID) error
}

// MovesAPI is the engine's move and re-run as the deputy-owner sends them (pkg/deputy/moves): the engine holds each to the workflow's "Who may move what" table. CardProject is read by
// the policy only.
type MovesAPI interface {
	CardProject(ctx context.Context, key string) (string, error)
	Move(ctx context.Context, by contract.ActorID, key, stage, reason string) (string, error)
	Block(ctx context.Context, by contract.ActorID, key, reason string) (string, error)
	Unblock(ctx context.Context, by contract.ActorID, key, reason string) (string, error)
	Rerun(ctx context.Context, by contract.ActorID, key, reason string) (string, error)
}

// OrdersAPI is the order of a project's cards, in which the deputy-owner starts them (pkg/deputy/runs).
type OrdersAPI interface {
	SaveOrderOf(ctx context.Context, project string, keys []string, by contract.ActorID) error
	// SetWaitOf makes a card come after another one, or takes that away (PAR-225).
	SetWaitOf(ctx context.Context, project, card, after string, remove bool, by contract.ActorID) error
}

// NewProject is the New project dialog's input.
type NewProject struct{ Slug, Prefix, Workflow, Kind string }

// ProvisionAPI is what the New project dialog does (pkg/provision): make the project with its environment and workflow, and provision it. Templates lists the workflow templates the dialog offers.
type ProvisionAPI interface {
	Create(ctx context.Context, in NewProject, by int64) (failed []string, err error)
	Templates(ctx context.Context) ([]string, error)
}

// CodeHostsAPI is the part of the CodeHosts service the project's code-host page calls: the hosts and their repositories, and a project's pick of a repository or a new one.
type CodeHostsAPI interface {
	List(ctx context.Context) ([]integrations.CodeHost, error)
	Repos(ctx context.Context, name string) (integrations.RepoListAnswer, error)
	PickForProject(ctx context.Context, by int64, slug, host, repo, base string) (svc.Picked, error)
	CreateRepoForProject(ctx context.Context, by int64, slug, host, name string) (svc.Picked, error)
}

// ImageBuild is one build of a project's image as the Image page lists it.
type ImageBuild struct {
	ID                  int64
	Version             int
	Status, Reason, Ref string
}

// ImageRecipe is a project's image recipe as the Image page holds it: a stack and the project's own part on it, or (no stack) a whole Containerfile as that part. Base is the version it
// was read at, 0 while none is saved.
type ImageRecipe struct {
	Base       int
	Stack      string
	OwnPart    string
	BuildHosts []string
	BaseImages []string
	Note       string
}

// ImageState is the Image page as it stands: the recipe (the default stack with nothing of its own while none is saved), the newest build (nil: none), the end of its log, the hosts
// the proxy refused it, and the stacks this release ships.
type ImageState struct {
	Recipe       ImageRecipe
	Build        *ImageBuild
	LogEnd       string
	RefusedHosts []string
	Stacks       []string
}

// ImageSaved is what a save and build came to: the recipe version, and the build it started. Problem says why no build runs although the recipe is saved.
type ImageSaved struct {
	Version int
	Build   int64
	Status  string
	Problem string
}

// ImagesAPI is what the project's Image page does: read the recipe and the newest build, save the recipe and build it, start a build of the saved one (an ok build pins itself) and
// list the builds. A project is named by its slug; the system project has no image page.
type ImagesAPI interface {
	Recipe(ctx context.Context, project string) (ImageState, error)
	SaveAndBuild(ctx context.Context, by int64, project string, rc ImageRecipe) (ImageSaved, error)
	Rebuild(ctx context.Context, by int64, project string) (int64, error)
	Builds(ctx context.Context, project string) ([]ImageBuild, error)
}

// DeployAPI is Settings, Update Paranoia (pkg/ops Deploy): ask the box to deploy the protected main, or the newer release of the GitHub repository (Source) the install came from, and
// read the last outcome in words. The box backs up, checks health and restores by itself.
type DeployAPI interface {
	Request(ctx context.Context, by int64, who, release, commit string) error
	Source() string
	StatusWords(ctx context.Context) (string, error)
	// RequestMemory is the Memory page's Connect harness-memory: the box installs the memory service from the running release and deploys it again with memory on.
	RequestMemory(ctx context.Context, by int64, who string) error
}

// SchedulesAPI is the part of the Schedules service the registry may call: the one the owner's list on Settings → Deputy-owner calls. Switching one on or off is Update with enabled.
type SchedulesAPI interface {
	List(ctx context.Context) ([]dsch.Schedule, error)
	Create(ctx context.Context, by contract.ActorID, in dsch.Input) (int64, error)
	Update(ctx context.Context, by contract.ActorID, id int64, in dsch.Input) error
	Remove(ctx context.Context, by contract.ActorID, id int64) error
}

// Services are the methods the registry may call, and no others: each interface lists exactly the methods of one service that an action calls (TestTheServicesOfTheRegistryAreTheOnesItNames),
// so a credential, a token, a deploy or a merge is not reachable even by a later edit that forgets a test. The real services satisfy them (cmd/ao/chat.go).
type Services struct {
	Workflows    WorkflowsAPI
	Agents       AgentsAPI
	Environments EnvironmentsAPI
	Projects     ProjectsAPI
	Settings     SettingsAPI
	Providers    ProvidersAPI
	ToolServers  ToolServersAPI
	SkillSources SkillSourcesAPI
	Skills       LocalSkillsAPI
	Cards        CardsAPI
	Moves        MovesAPI
	Provision    ProvisionAPI
	CodeHosts    CodeHostsAPI
	Images       ImagesAPI
	Deploy       DeployAPI
	Schedules    SchedulesAPI
	Orders       OrdersAPI
}
