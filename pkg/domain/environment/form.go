package environment

import (
	"fmt"
	"regexp"
	"sort"
	"time"
)

// The kinds of environment (ao.envs.kind): the template a new project copies, and a project's own.
const (
	KindTemplate = "template"
	KindProject  = "project"
)

// SystemProject is the kind of the project that is Paranoia itself (projects.kind): chats and the deputy run in its environment.
const SystemProject = "system"

// Limits are what a run's container may use (env_versions.memory, cpus, pids, state_max_mb).
type Limits struct {
	Memory  string // 512m, 2g
	CPUs    float64
	Pids    int
	StateMB int
}

var memoryRE = regexp.MustCompile(`^[1-9][0-9]{0,5}[mg]$`)

// Check is the rule a version's limits meet, in words.
func (l Limits) Check() error {
	switch {
	case !memoryRE.MatchString(l.Memory):
		return fmt.Errorf("Memory is a number with m or g, for example 512m or 2g.")
	case l.CPUs < 0.1 || l.CPUs > 64:
		return fmt.Errorf("CPUs must be 0.1 to 64.")
	case l.Pids < 16 || l.Pids > 32768:
		return fmt.Errorf("Processes (pids) must be 16 to 32768.")
	case l.StateMB < 16 || l.StateMB > 102400:
		return fmt.Errorf("State size must be 16 to 102400 MB.")
	}
	return nil
}

// Image is the image of a version: its reference, the digest runs are pinned to, and the stdio tool servers it carries (its ao.tools label).
type Image struct {
	Ref, Digest string
	Carried     []string
}

// Current is the current version of one environment, with whose it is.
type Current struct {
	Name, Kind  string
	Project     string // the project's slug ("" for the template)
	ProjectKind string // SystemProject for Paranoia's own
	Version     int
	Image       Image
	Limits      Limits
	Browser     bool // the browser seccomp profile; readiness starts the browser
	Dangerous   bool // dangerous tools are allowed in read-write runs
	Note        string
	Egress      []EgressRow
	Files       []FileUse
	Extra       []int64 // every run of the project also gets these tool servers
	Slots       map[string]SlotAnswer
	Skills      []string // qualified skill names
	// The shared build cache (PAR-180): the folders below /state that runs get layered over one base, and the command Paranoia fills the base with. Both or neither.
	CacheFolders []string
	CacheCommand string
	Cache        CacheState // what the box holds of that cache now; no part of a version
}

// CacheState is the line under the cache's fields: the published base, what the agents' own layers take, and why there is no newer one.
type CacheState struct {
	Commit             string // "" : no base
	BuiltAt            time.Time
	Bytes, LayersBytes int64
	Note, Failed       string // why no fill starts; why the last fill failed
}

// VersionRow is one saved version, for the list of versions.
type VersionRow struct {
	Version       int
	Who, At, Note string
	Image         string
}

// WorkflowNode is one agent or gate node of a project's current workflow: whose run it starts, in which mode, and the slots it asks for (cfg.mcp).
type WorkflowNode struct {
	ID, Name, Agent, Mode string
	Slots                 []string
}

// AgentRole is what the environment form shows of an agent a workflow node runs, read only: it is chosen on the agent (D-1).
type AgentRole struct {
	Name, Harness, HarnessVersion string
	Proven                        bool // the harness version's contract was proven
	Provider, Model               string
	Skills                        []string // the role's skills (agent_versions.skills)
}

// Pin is an image found on this box: its digest and labels, as the env-image command reads them.
type Pin struct {
	Ref, Digest string
	Tools       []string
	Browser     bool
}

// Change is a save of the form: every field it shows, as the next version holds it. The image changes only with a Pin; everything the form does not show carries over.
type Change struct {
	Limits             Limits
	Browser, Dangerous bool
	Note               string
	Egress             []EgressRow
	Files              []FileUse
	Extra              []int64
	Slots              map[string]SlotAnswer // the whole set of answers: a slot left out is no longer answered
	Skills             []string
	Pin                *Pin
	CacheFolders       []string
	CacheCommand       string
}

// AskedSlots is, for each slot the nodes ask for, the nodes that ask (sorted): FixedTools are not slots.
func AskedSlots(nodes []WorkflowNode) map[string][]string {
	out := map[string][]string{}
	for _, n := range nodes {
		for _, s := range n.Slots {
			if s != "" && !Fixed(s) {
				out[s] = append(out[s], n.ID)
			}
		}
	}
	for _, ids := range out {
		sort.Strings(ids)
	}
	return out
}

var slotNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)

// SlotName says whether s may name a slot: lower case letters, digits, hyphens and underscores, a letter first.
func SlotName(s string) bool { return slotNameRE.MatchString(s) }
