// Package config is the typed model of ao.settings: one Key per setting, with its default, and Get, the one rule for reading it.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Key names a setting and the value it has when no row holds it.
type Key[T any] struct {
	Name    string
	Default T
}

// Source reads the raw JSON value of a setting; ok is false when no row holds it.
type Source interface {
	Lookup(ctx context.Context, name string) (raw []byte, ok bool, err error)
}

// Get reads k from s. A missing row is k's default; a value of the wrong type (null included) is an error, never a zero value.
func Get[T any](ctx context.Context, s Source, k Key[T]) (T, error) {
	var v T
	raw, ok, err := s.Lookup(ctx, k.Name)
	if err != nil {
		return v, fmt.Errorf("setting %s: %w", k.Name, err)
	}
	if !ok {
		return k.Default, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return v, fmt.Errorf("setting %s is null, not a %T", k.Name, v)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("setting %s is not a %T: %.80s", k.Name, v, raw)
	}
	return v, nil
}

// The hours alert_look_hours may hold.
const AlertLookHoursMin, AlertLookHoursMax = 1, 168

// The settings M3 reads through Get (design M3 §2.2); the other keys move in M7.
var (
	// AllowUnattendedOAuth lets the deputy-owner start checks on its own on an OAuth provider. A missing row keeps checks waiting for Check now.
	AllowUnattendedOAuth = Key[bool]{Name: "allow_unattended_oauth", Default: false}
	// AlertLookHours is how often the same open problem may wake the deputy-owner, in hours (pkg/deputy/looks).
	AlertLookHours = Key[int]{Name: "alert_look_hours", Default: 6}
	// SkillsRepo is the address a new box clones the local skills from; "" means this box's own directory.
	SkillsRepo = Key[string]{Name: "skills_repo", Default: ""}
	// ForgejoURL is the web address of the Forgejo the runs' pages link to; "" means none.
	ForgejoURL = Key[string]{Name: "forgejo_url", Default: ""}
)

// Must reads k from s like Get, but a missing row is an error, not the default: for the settings whose absence must stop work (the never list, the build limits, the run limits).
func Must[T any](ctx context.Context, s Source, k Key[T]) (T, error) {
	var v T
	raw, ok, err := s.Lookup(ctx, k.Name)
	if err == nil && !ok {
		return v, fmt.Errorf("setting %s is not set", k.Name)
	}
	if err != nil {
		return v, fmt.Errorf("setting %s: %w", k.Name, err)
	}
	return Get(ctx, fixed{k.Name, raw}, k)
}

type fixed struct {
	name string
	raw  []byte
}

func (f fixed) Lookup(context.Context, string) ([]byte, bool, error) { return f.raw, true, nil }

// The instance settings the Limits, Config, Notifications and Deputy-owner pages save (design v3 §5). The value is JSON as the engine and the broker read it.
var (
	Paused           = Key[bool]{Name: "paused", Default: false}
	ConfigRepo       = Key[string]{Name: "config_repo", Default: ""}
	EgressNeverHosts = Key[[]string]{Name: "egress_never_hosts"}
	NoProgressMin    = Key[int]{Name: "no_progress_minutes"}
	RunHorizonHours  = Key[int]{Name: "run_horizon_hours"}
	// ResearchWaitMin: how long the deputy-owner's research tool waits for the researcher's answer (Limits page); a missing row is the default.
	ResearchWaitMin  = Key[int]{Name: "research_wait_minutes", Default: 10}
	ImageBuildMin    = Key[int]{Name: "image_build_minutes"}
	ImageBuildMemory = Key[string]{Name: "image_build_memory"}
	ImageBuildCPUs   = Key[float64]{Name: "image_build_cpus"}
	ImageBuildPids   = Key[int]{Name: "image_build_pids"}
	ImageBuildDisk   = Key[int]{Name: "image_build_disk_gib"}
	// The bounds of the broker's SSH tool (Limits page): the longest a command may run, and how much of its output is kept.
	SSHTimeoutSeconds = Key[int]{Name: "ssh_timeout_seconds"}
	SSHOutputKiB      = Key[int]{Name: "ssh_output_kib"}
	// The notification settings are stored as text, "" meaning no row.
	NtfyURL        = Key[string]{Name: "ntfy_url"}
	CIStaleHours   = Key[string]{Name: "ci_stale_hours"}
	CardSlowFactor = Key[string]{Name: "card_slow_factor"}
	// The alert causes whose push to the phone is off (names from settings.AlertCauses); no row: everything pushes. The Notifier reads it (pkg/ops).
	NotifyMutedCauses = Key[[]string]{Name: "notify_muted_causes"}
)

// ToolCallMargin is what a tool call gets beyond the longest wait the owner set: connecting, and screening a research answer.
const ToolCallMargin = 5 * time.Minute

// RunCheckLimit is how long a command of the run_check tool may run (pkg/runcheck).
const RunCheckLimit = 10 * time.Minute

// ToolCallLimit is how long one tool call may take before it is given up: the longest of the research wait, the SSH command limit and RunCheckLimit, plus ToolCallMargin.
func ToolCallLimit(ctx context.Context, s Source) (time.Duration, error) {
	wait, werr := Get(ctx, s, ResearchWaitMin)
	secs, serr := Get(ctx, s, SSHTimeoutSeconds)
	return max(time.Duration(wait)*time.Minute, time.Duration(secs)*time.Second, RunCheckLimit) + ToolCallMargin, errors.Join(werr, serr)
}

// The delegation switches (design: the deputy-owner's gateway, pkg/deputy/actions): one per class of the owner's service actions, set on /settings/deputy. A missing row is off.
var (
	DeputyMayWorkflows    = Key[bool]{Name: "deputy_may_workflows", Default: false}
	DeputyMayAgents       = Key[bool]{Name: "deputy_may_agents", Default: false}
	DeputyMayEnvironments = Key[bool]{Name: "deputy_may_environments", Default: false}
	DeputyMayProjects     = Key[bool]{Name: "deputy_may_projects", Default: false}
	DeputyMayLimits       = Key[bool]{Name: "deputy_may_limits", Default: false}
	DeputyMayResume       = Key[bool]{Name: "deputy_may_resume", Default: false}
	DeputyMayNeverAlone   = Key[bool]{Name: "deputy_may_never_alone", Default: false}
	DeputyMayIntegrations = Key[bool]{Name: "deputy_may_integrations", Default: false}
	DeputyMayCards        = Key[bool]{Name: "deputy_may_cards", Default: false}
	DeputyMaySetup        = Key[bool]{Name: "deputy_may_setup", Default: false}
	DeputyMayUpdates      = Key[bool]{Name: "deputy_may_updates", Default: false}
	DeputyMaySchedules    = Key[bool]{Name: "deputy_may_schedules", Default: false}
)

// DeputyClass is one class of delegated actions and the switch it sits behind.
type DeputyClass struct {
	Name, Title, Words string
	Except             string // what the gateway's policy refuses within the class (pkg/deputy/actions PolicyOf): the page says it
	Key                Key[bool]
}

// DeputyClasses are the classes in the order the page lists them.
var DeputyClasses = []DeputyClass{
	{"workflows", "Workflows", "save, restore and create workflows and update a project's workflow from its template (a change that gives it a new move or takes a gate from you still waits for your Do it)", "the system project's workflows", DeputyMayWorkflows},
	{"agents", "Agents", "save the instructions and config (provider, model and permissions included) of any agent except the deputy-owner, and the common and a project's own instructions", "the deputy-owner's own agent, and the system project's instructions", DeputyMayAgents},
	{"environments", "Environments", "save a project's own environment, pin its image, and read, save and build its image recipe", "the system project's environment and the environment templates", DeputyMayEnvironments},
	{"projects", "Projects", "save a project's settings, goals included", "the system project's settings and goals", DeputyMayProjects},
	{"limits", "Limits and pause", "set the run and build limits and the one-by-one limits, and pause the factory", "", DeputyMayLimits},
	{"resume", "Resume after a pause", "resume the factory after it was paused, by you or by the deputy-owner", "", DeputyMayResume},
	{"never_alone", "Never-alone list", "edit the never-alone list, the classes of decision an agent must leave to you", "", DeputyMayNeverAlone},
	{"integrations", "Resources", "add, check, enable and remove model providers, tool servers and skill sources; read every skill and write the local ones. A tool server's sign-in names which credential it uses; the deputy-owner can choose that credential but never a secret value, and never sets a key", "the tool servers its own runs get (the system environment's, every run's, an agent's own, the memory servers), those scoped to the system project, and seeded ones; and the model provider, the skills and the skill sources the deputy-owner itself runs on", DeputyMayIntegrations},
	{"cards", "Backlog triage", "edit the title, notes and acceptance criteria of a card waiting in a Backlog, rank it, move it between the Backlog lists (Qualified, Keep for later), and close or reopen it", "cards in a stage of a workflow, every grade and decision on a card, and the system project", DeputyMayCards},
	{"setup", "New projects", "create a project from a workflow template as New project does, and give it a code host repository, an existing one or a new one the host's bot makes", "the system project", DeputyMaySetup},
	{"updates", "Updates", "press Update Paranoia (the box backs up, checks health and restores by itself) and rebuild a project's environment image; a merge is never part of it", "the system project's environment and image, and the environment templates", DeputyMayUpdates},
	{"schedules", "Scheduled tasks", "add, change, switch on and off, and remove its own scheduled tasks (the list below), each a message it is sent on a schedule in a chat of its own", "", DeputyMaySchedules},
}

// DeputyClassByName is the class of that name.
func DeputyClassByName(name string) (DeputyClass, bool) {
	for _, c := range DeputyClasses {
		if c.Name == name {
			return c, true
		}
	}
	return DeputyClass{}, false
}

// The holds after research (slice 10C, design "Trust"): in a research-marked turn of the deputy-owner (it has received a research answer, pkg/chat), a write of a held class and a call to a
// tool server that carries a credential wait for the owner's Do it (the proposal path of attended runs). Low-impact, reversible, visible writes stay free: its comments, proposals and
// checks (pkg/deputy/tools), and backlog triage (the cards class). Each held one has a switch, "allowed after research without confirmation", set by the owner on /settings/deputy, off
// until set; it never widens the delegation switch, which applies as well.
type AfterResearch struct {
	Name, Title, Words string
	Note               string // what the switch does not cover, said beside it ("" = nothing to say)
	Key                Key[bool]
}

// afterResearchNotes are the notes of the held classes: a scheduled task runs in a chat of its own, which no research reached, so the hold does not follow it.
var afterResearchNotes = map[string]string{
	"schedules": "A schedule made in a research-marked turn runs later unmarked, in a chat of its own: its message is not held after research, so read it before your Do it",
}

// afterResearchPrefix names a held class's switch: deputy_after_research_<class> (each is in configexport.KnownSettings, which its test holds).
const afterResearchPrefix = "deputy_after_research_"

// freeAfterResearch are the delegation classes a research-marked turn uses without Do it.
var freeAfterResearch = map[string]bool{"cards": true}

// ToolServersAfterResearch is the switch of the credentialed tool-server calls (the broker holds them, pkg/broker attended.go).
var ToolServersAfterResearch = AfterResearch{Name: "toolservers", Title: "Tool servers with a login", Words: "call a tool server that carries a credential (an SSH host, an MCP server with a login)",
	Key: Key[bool]{Name: "deputy_after_research_toolservers"}}

// AfterResearchSwitches are the held ones, in the page's order: the delegation classes that are not free, then the tool servers.
var AfterResearchSwitches = func() []AfterResearch {
	var out []AfterResearch
	for _, c := range DeputyClasses {
		if !freeAfterResearch[c.Name] {
			out = append(out, AfterResearch{Name: c.Name, Title: c.Title, Words: c.Words, Note: afterResearchNotes[c.Name], Key: Key[bool]{Name: afterResearchPrefix + c.Name}})
		}
	}
	return append(out, ToolServersAfterResearch)
}()

// FreeAfterResearch says whether a delegation class is used without Do it in a research-marked turn.
func FreeAfterResearch(class string) bool { return freeAfterResearch[class] }

// AfterResearchKey is the switch of a held class (or "toolservers"); false for a free class or a name that is none.
func AfterResearchKey(name string) (Key[bool], bool) {
	for _, s := range AfterResearchSwitches {
		if s.Name == name {
			return s.Key, true
		}
	}
	return Key[bool]{}, false
}

// The screen (slice 10): every research answer is scored for instructions aimed at an AI agent before the deputy-owner reads it. Set on Settings -> Deputy-owner; the broker reads them at each call.
var (
	// ScreenBackend is the scorer: "clef" or "none" ("none" screens nothing: the broker answers off, and an answer is shown and given with no mark).
	ScreenBackend = Key[string]{Name: "screen_backend", Default: "clef"}
	// ScreenThreshold is the score from which an answer is flagged.
	ScreenThreshold = Key[float64]{Name: "screen_threshold", Default: 0.5}
	// ScreenProvider names the model provider whose key the scorer's calls use (an OpenRouter provider); "" none is chosen yet, so nothing is scored.
	ScreenProvider = Key[string]{Name: "screen_provider", Default: ""}
)
