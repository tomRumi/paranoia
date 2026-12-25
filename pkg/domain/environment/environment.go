// Package environment is what a run gets from where it runs (design v3 M4 §3.1): the inputs one store function loads (store.PlanInputs) and the one computation over them
// (Compose). The broker's grant, the run's render and the readiness check all take the plan Compose returns, so the three cannot disagree about a run's tools or files.
// Pure Go: no database, no I/O.
package environment

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// FixedTools are the tool names a workflow node may list that are not server slots: the factory and the two memories every run is given by the product itself. The workflow
// check (pkg/graph Validate) and the canvas's list of names both read this one list.
const FixedTools = "factory project_memory agent_memory"

// Fixed says whether name is one of FixedTools.
func Fixed(name string) bool { return slices.Contains(strings.Fields(FixedTools), name) }

// The transports of a tool server (mcp_servers.transport): an http one is reached through the broker's gateway, a stdio one is started by the harness inside the run's image.
const (
	KindHTTP  = "http"
	KindStdio = "stdio"
)

// Server is one tool server row as Compose needs it (ao.mcp_servers).
type Server struct {
	ID      int64
	Name    string
	Kind    string // KindHTTP or KindStdio
	AllRuns bool   // every run gets it (memory), whatever its environment lists
	Owner   int64  // the agent that owns it (mcp_servers.agent_id; 0: shared): only that agent's runs with no card get it
}

// SlotAnswer is a project's answer to a slot its workflow's nodes name (env_versions.slots, see slots.go): a server, or None ("this project has none"). A slot with no answer
// is not in the map at all.
type SlotAnswer struct {
	Server int64
	None   bool
}

// FileUse is one tool credential of an environment version (env_versions.secrets), given to a run as a file under /run/secrets.
type FileUse struct {
	Secret     int64  `json:"secret_ref_id"`
	File       string `json:"file_name"`
	InRO       bool   `json:"in_ro"`
	Credential string `json:"credential,omitempty"` // the credential's name (secret_refs.name), filled by Compose for a plan; never stored on the environment
}

// Environment is one version of a project's environment, as far as a run's tools and files go.
type Environment struct {
	Version         int64                 // env_versions.id
	Number          int                   // env_versions.version: the number the GUI shows
	Image           string                // the image reference joined with its digest by contract.PinnedImage (env_versions.image_ref holds no digest, migration 0735)
	Extra           []int64               // env_versions.mcp_server_ids: every run of the project also gets these, in this order
	AllowDangerous  bool                  // env_versions.allow_dangerous
	Carried         []string              // env_versions.tools: the stdio servers the image carries (CarriedTools)
	Files           []FileUse             // env_versions.secrets
	FilesUnreadable string                // the reason env_versions.secrets could not be read as a list ("" when it could): a plan problem, never a silent empty list
	Slots           map[string]SlotAnswer // env_versions.slots: the project's answers to its workflow's slots
	Skills          []string              // env_versions.skills: the project's skills (qualified names)
	Egress          []EgressRow           // env_versions.egress: the hosts a run may reach, each with the mode of the runs that may
}

// NodeSlots is one node of the run's workflow version and the slots it lists (cfg.mcp).
type NodeSlots struct {
	ID    string
	Slots []string
}

// Inputs is everything Compose reads, loaded by one store function (store.PlanInputs) for a run or for a run that would start now.
type Inputs struct {
	Project       string
	Mode          string      // ro, rw or brainstorm
	Agent         int64       // ao.agents.id of the run's agent
	CardLess      bool        // a run with no card (a chat, a check): the agent's own servers are its
	Node          string      // the workflow node the run is for ("" for none)
	Workflow      []NodeSlots // every node of the run's workflow version (nil when the run has no node or its graph cannot be read)
	Env           Environment
	Servers       map[int64]Server // every tool server row, by id
	Harness       string           // the harness of the run's agent version and its version ("pi 0.9")
	Role          []string         // the role skills of the run's agent version (agent_versions.skills)
	AllSkills     []string         // the skill sources whose switch "every run gets all its skills" is on (skill_sources.all_skills), local first
	Provider      Provider         // the run's model provider: its hosts are added to the run's egress list
	Names         map[int64]string // the names of the credentials the environment's files name (secret_refs.name), by id
	Targets       []Target         // the project's live targets (ao.project_targets), by name: what a node that names the slot TargetSlot gets
	NoToolServers bool             // the run's agent version is set to no tool servers: Compose gives it no server and no credential file
	Session       bool             // a turn of a chat session about a project (PAR-110): it gets the project's targets' servers, and reaches those and the listed ones only after the owner's click
}

// ToolUse is one tool server of a plan and why the run has it.
type ToolUse struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Carried bool   `json:"carried,omitempty"` // a stdio server: the image carries it (else the run is not given it)
	Why     string `json:"why"`               // WhyEnv, WhySlot ("slot <s> of node <n>"), WhyEveryRun or WhyOwn
	Access  bool   `json:"access,omitempty"`  // of a session about a project: no call to it without the owner's Allow in that session
}

// SkillUse is one skill of a plan and why the run has it.
type SkillUse struct {
	Name string `json:"name"` // the qualified name (source/skill; an unqualified one is local's)
	Why  string `json:"why"`  // WhyRole or WhyProject
}

// The reasons a run has a tool server.
const (
	WhyEnv      = "the environment lists it"
	WhyEveryRun = "every run gets it"
	WhyOwn      = "the agent's own, for its runs with no card"
	WhyRole     = "a role skill of the agent"
	WhyProject  = "the environment lists it"
)

// WhySlot is the reason for a server a project gives one of its node's slots.
func WhySlot(slot, node string) string { return "slot " + slot + " of node " + node }

// Finding is a fact of the plan that a person fixes in the configuration.
type Finding struct {
	Code string `json:"code"` // ProblemFiles, ProblemStdio, ProblemSlot (a plan from Compose) or ProblemImage, ProblemSkill (the page adds them)
	Name string `json:"name"` // the server, file or slot it is about ("" for none)
	Text string `json:"text"`
}

// The kinds of plan problem.
const (
	ProblemFiles = "env_files"         // the environment's tool credentials cannot be given: no run of it starts
	ProblemStdio = "stdio_not_carried" // a filled slot of the workflow names a stdio server the image does not carry: no run is given it
	ProblemSlot  = "slot_unanswered"   // a slot the run's node asks for has no answer in the environment: the run starts without it
	ProblemSkill = "skill_missing"     // a skill of the plan that no skill source holds (image.go has ProblemImage): the plan page adds it, no run records it
)

// RunPlan is what a run gets: where it runs (environment version, image, harness), its tool servers in grant order, its skills, its files, and the problems of the
// configuration. The grant records it on the run (runs.plan) as JSON: names and ids only, never a secret's value.
type RunPlan struct {
	Node           string      `json:"node,omitempty"`
	Mode           string      `json:"mode"`
	EnvVersion     int         `json:"env_version"` // the version number the GUI shows
	Image          string      `json:"image"`
	Harness        string      `json:"harness"`
	Tools          []ToolUse   `json:"tools"`
	AllowDangerous bool        `json:"allow_dangerous,omitempty"`
	Skills         []SkillUse  `json:"skills"`
	Sources        []string    `json:"skill_sources,omitempty"` // the skill sources every skill of which the run is given (their switch is on); the launcher adds those skills to Skills at the commit the run uses
	Egress         []EgressUse `json:"egress"`                  // the hosts the run may reach: the environment's for its mode, then its provider's (the never list is applied on top, at the proxy)
	Files          []FileUse   `json:"files"`                   // the tool credentials this run's mode gets
	Targets        []TargetUse `json:"targets,omitempty"`       // the project's targets the run gets (its node names the slot TargetSlot), each with its access: the broker's read-only check asks them
	Problems       []Finding   `json:"problems"`
}

// Problem is the plan's first problem of code, or nil.
func (p RunPlan) Problem(code string) *Finding {
	for i := range p.Problems {
		if p.Problems[i].Code == code {
			return &p.Problems[i]
		}
	}
	return nil
}

// Names are the Name of each problem of code, in order (ProblemStdio: the servers no run is given).
func (p RunPlan) Names(code string) []string {
	var out []string
	for _, f := range p.Problems {
		if f.Code == code {
			out = append(out, f.Name)
		}
	}
	return out
}

// CarriedTools reads env_versions.tools, a JSON list of the stdio server names an image build sets from the image's own label. What cannot be read carries nothing.
func CarriedTools(raw []byte) []string {
	var carried []string
	json.Unmarshal(raw, &carried)
	return carried
}

// ImageCarries is the ONE rule for whether an environment's image carries a stdio tool server: its name is in the version's tools. A run is given the server by it, the
// readiness check finds a missing one by it, and the environment page says it beside the tick by it.
func ImageCarries(tools []byte, name string) bool { return slices.Contains(CarriedTools(tools), name) }

// secretFileRe is a file name under /run/secrets: one plain name, no directory, and a letter or digit first, so no dotfile (the harness's /run/secrets/* glob would skip it, and
// its value would not be masked) and never "." or "..".
var secretFileRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// SecretFileName says whether name may be the file of a tool credential. The plan, the environment form and the launcher that writes the file all ask it.
func SecretFileName(name string) bool { return secretFileRe.MatchString(name) }
