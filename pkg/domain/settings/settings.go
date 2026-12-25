// Package settings is the pure part of the instance settings (design v3 §5): the pages Limits, Config, Notifications and Deputy-owner each save some rows of ao.settings. It holds
// the rules a value is held to and the ports the store implements; the service (pkg/service/settings) applies them, the store is behind UnitOfWork.
package settings

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// Repo is ao.settings as the pages save it. Lookup is config.Source.
type Repo interface {
	Lookup(ctx context.Context, name string) (raw []byte, ok bool, err error)
	// Lock reads a row and holds it until the unit ends (a read-modify-write of a list).
	Lock(ctx context.Context, name string) (raw []byte, ok bool, err error)
	// Put sets a row to a JSON value, stamping who and when.
	Put(ctx context.Context, name string, raw []byte, by int64) error
	// Delete removes a row (the setting is back to its default).
	Delete(ctx context.Context, name string) error
}

// UserRepo is the one column of ao.users the Notifications page saves.
type UserRepo interface {
	// NtfyTopic is the user's own topic, "" for none; a 404 refusal when there is no such user.
	NtfyTopic(ctx context.Context, id int64) (string, error)
	SetNtfyTopic(ctx context.Context, id int64, topic string) error
}

// ProjectRepo is what the settings pages read of the projects.
type ProjectRepo interface {
	// WithRepo is the slugs, in order, of the projects that hold a repository (a code connector) and are neither archived nor the system project.
	WithRepo(ctx context.Context) ([]string, error)
}

// Repos are the repositories of one unit of work.
type Repos interface {
	Settings() Repo
	Projects() ProjectRepo
	Providers() ProviderRepo
	Users() UserRepo
	History() integrations.HistoryRepo
}

// UnitOfWork runs changes in one transaction.
type UnitOfWork interface {
	Do(ctx context.Context, fn func(ctx context.Context, r Repos) error) error
	// Read is Repos outside any transaction; its writes fail with integrations.ErrReadOnly.
	Read() Repos
}

// BuildLimits are the owner's build limits (settings image_build_*). A missing or unreadable one is an error, never a default of the code's own.
type BuildLimits struct {
	Minutes int
	Memory  string
	CPUs    float64
	Pids    int
	DiskGiB int // the build's directory: checked free before it starts, and the job fails when the directory grows past it
}

// memRe is a podman memory size: a number and m or g.
var memRe = regexp.MustCompile(`^[1-9][0-9]*[mg]$`)

// Check is the one rule for what a build limit may be, used by the Limits page's save and by every build.
func (l BuildLimits) Check() error {
	switch {
	case l.Minutes < 1 || l.Minutes > 240:
		return fmt.Errorf("build minutes must be 1 to 240, not %d", l.Minutes)
	case !memRe.MatchString(l.Memory):
		return fmt.Errorf("build memory must be a size like 4g or 512m, not %q", l.Memory)
	case !(l.CPUs >= 0.5 && l.CPUs <= 16): // written so that NaN, which fails every comparison, is outside the range
		return fmt.Errorf("build cpus must be 0.5 to 16, not %g", l.CPUs)
	case l.Pids < 64 || l.Pids > 65536:
		return fmt.Errorf("build processes must be 64 to 65536, not %d", l.Pids)
	case l.DiskGiB < 1 || l.DiskGiB > 1024:
		return fmt.Errorf("build disk must be 1 to 1024 GiB, not %d", l.DiskGiB)
	}
	return nil
}

// The two limits of an agent run (setting names are config.NoProgressMin and config.RunHorizonHours).
const (
	MaxNoProgressMinutes = 10080
	MaxHorizonHours      = 720
)

// LimitRow is one setting of the Limits page that the engine and the broker read from its row. Max 0: a list of words, one per line; else a whole number from Min to Max.
type LimitRow struct {
	Key, Label, Help string
	Min, Max         int
	Default          string // what the reader of the row uses while there is none, shown in its place ("" for none)
	Value            string // as the page shows it: the number, or the list one per line
}

// LimitRows are the settings the page edits one by one, in the page's order. The key whitelist of SaveLimit.
var LimitRows = []LimitRow{
	{Key: "max_agents_global", Label: "Agents at once, all projects", Help: "No more agent containers than this run at the same time; each project has its own number too (its Settings).", Min: 1, Max: 1000},
	{Key: "backoff_minutes", Label: "Wait before trying again (minutes)", Help: "How long a card waits when its provider is busy or its environment is not ready, before it is tried again by itself.", Min: 1, Max: 1440},
	{Key: "restore_point_max_age_minutes", Label: "Rollback copy stays current for (minutes)", Help: "Before a publish, the system being changed must have a saved copy to roll back to that is younger than this; an older copy is replaced by a new one first.", Min: 1, Max: 10080},
	{Key: "ssh_timeout_seconds", Label: "SSH command time limit (seconds)", Help: "The broker's SSH tool ends a command that runs longer than this and says so. A tool call is given up 5 minutes after the longer of this and the research wait.", Min: 1, Max: 3600},
	{Key: "ssh_output_kib", Label: "SSH output kept (KiB)", Help: "The broker's SSH tool keeps this much of a command's output (stdout and stderr together) and ends a command that writes more.", Min: 1, Max: 4096},
	{Key: "session_idle_hours", Label: "Idle time before a session ends (hours)", Help: "A chat session ends by itself after this many hours without a message. It moves to Archived, and writing in it opens it again. 0: never.", Min: 0, Max: 8760, Default: "24"},
	{Key: "session_delete_days", Label: "Days before an ended session is deleted", Help: "An ended chat session is deleted, with what was said in it, this many days after its end. The records of its runs stay. 0: never.", Min: 0, Max: 3650, Default: "30"},
	{Key: "research_wait_minutes", Label: "Research answer wait (minutes)", Help: "How long the asking agent (the deputy-owner, or a card's agent) waits for an answer before carrying on; the research keeps running, and its answer appears in the chat, or wakes the card, when it comes. A tool call is given up 5 minutes after the longer of this and the SSH command time limit.", Min: 1, Max: 120},
	{Key: "research_idle_hours", Label: "Research workspace idle time (hours)", Help: "The researcher's workspace and session of a chat or a card are deleted after this many hours without a research call. The owner can end a chat's sooner in the thread, and a New session ends the old chat's; a card's also go when the card is Done.", Min: 1, Max: 8760},
	{Key: "research_scratch_mb", Label: "Research workspace size (MB)", Help: "How much one research workspace may hold. A chat's research call is refused while the workspace is over it (End research in the thread deletes it); a card's workspace over it is deleted and made new.", Min: 64, Max: 102400},
	{Key: "backup_keep_daily", Label: "Daily backups kept", Help: "The nightly backup keeps this many daily copies, applied on this box and off it. The next nightly run reads it.", Min: 1, Max: 3650, Default: "14"},
	{Key: "backup_keep_weekly", Label: "Weekly backups kept", Help: "The nightly backup also keeps this many weekly copies, applied on this box and off it. The next nightly run reads it.", Min: 1, Max: 520, Default: "8"},
	{Key: "never_alone", Label: "Never alone: the owner decides", Help: "One class of decision per line. An agent asks you and ends its turn before it decides one of these; its brief lists them."},
}

// TopicRe is what ntfy accepts as a topic name.
var TopicRe = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)

// NtfyURLProblem says, in words, why u cannot be the ntfy server, "" when it can: an https address, or http only to this machine (the token must not cross a network in clear).
func NtfyURLProblem(u string) string {
	if strings.TrimSpace(u) == "" {
		return "no ntfy server address is set (Settings > Notifications)"
	}
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return "the ntfy server address is not a URL"
	}
	switch p.Scheme {
	case "https":
		return ""
	case "http":
		h := p.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || (ip != nil && ip.IsLoopback()) {
			return ""
		}
	}
	return "the ntfy server address must be https (http only to this machine): the token would cross the network in clear"
}

// HostSyntax is the one rule for what may stand as a host name in the never list.
func HostSyntax(h string) bool { return environment.HostSyntax(h) }

// SameHost says two never-list entries name one host (case and a trailing dot do not matter).
func SameHost(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}

// AlertCause is one cause of owner alerts (pkg/ops: Cause.Name, and the cause an alert row carries) with the words of its phone switch on the Notifications page.
type AlertCause struct{ Name, Label string }

// AlertCauses is the one list of alert causes, in the page's order. The page shows a phone switch for each, the save refuses any other name, and a test in pkg/ops holds every
// cause the app runs to this list.
var AlertCauses = []AlertCause{
	{"engine", "Engine: loop stalled, card overdue"},
	{"readiness", "Disk, vault, egress proxy, memory service, broker"},
	{"ci", "CI of the base branches"},
	{"watchdog", "Watchdog"},
	{"card_slow", "Slow cards"},
	{"backup", "Nightly backup: failed or late"},
	{"host_memory", "Host memory low, kernel out-of-memory kills"},
	{"host_units", "Failed system units"},
	{"deputy_runs", "The deputy-owner stopped, or waits for your answer, in a project it runs"},
	{"box", "Box check: services back, tailnet, exposure, updates, pending reboot"},
	{"provider_limit", "Model limit reached, more than an hour to wait"},
}

// Notifications is what the Notifications page saves: the signed-in owner's topic and the instance's ntfy address, CI age limit and slow-card factor, and the alert causes whose
// pushes to the phone are off (Muted: names from AlertCauses; none: everything pushes). "" is unset (the default).
type Notifications struct {
	Topic        string   `json:"topic"`
	URL          string   `json:"ntfy_url"`
	CIStaleHours string   `json:"ci_stale_hours"`
	SlowFactor   string   `json:"card_slow_factor"`
	Muted        []string `json:"notify_muted_causes"`
}

// MutedList is names as the row keeps them: each cause once, in the order of AlertCauses; a name that is no cause is an error naming it.
func MutedList(names []string) ([]string, error) {
	out := []string{}
	for _, c := range AlertCauses {
		if slices.Contains(names, c.Name) {
			out = append(out, c.Name)
		}
	}
	for _, n := range names {
		if !slices.Contains(out, n) {
			return nil, fmt.Errorf("no alert cause called %q", n)
		}
	}
	return out, nil
}

// Check refuses a value the page would not take, in the page's words (each a 400).
func (n Notifications) Check() error {
	if n.Topic != "" && !TopicRe.MatchString(n.Topic) {
		return contract.Refuse(400, "Not saved: a topic is 1 to 64 letters, digits, - or _.")
	}
	if p := NtfyURLProblem(n.URL); n.URL != "" && p != "" {
		return contract.Refuse(400, "Not saved: %s.", p)
	}
	if !inRange(n.CIStaleHours, 1, 24*30) {
		return contract.Refuse(400, "Not saved: the CI age limit is a number of hours, 1 to 720 (empty: the default).")
	}
	if !inRange(n.SlowFactor, 1.5, 100) {
		return contract.Refuse(400, "Not saved: the slow-card factor is a number from 1.5 to 100 (empty: the default).")
	}
	if _, err := MutedList(n.Muted); err != nil {
		return contract.Refuse(400, "Not saved: %s.", err)
	}
	return nil
}

// inRange: empty (the default) or a finite number from lo to hi.
func inRange(s string, lo, hi float64) bool {
	if s == "" {
		return true
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsNaN(f) && f >= lo && f <= hi
}

// ProviderRepo is what the settings pages read of the model providers.
type ProviderRepo interface {
	// BearerKeyed is the names, in order, of the live (not removed) providers that sign in with a bearer key held in the vault: the ones whose key the broker may use for its own calls.
	BearerKeyed(ctx context.Context) ([]string, error)
}
