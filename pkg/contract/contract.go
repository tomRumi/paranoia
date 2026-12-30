// Package contract holds the shared types. Types only; it imports nothing but the standard library.
package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ActorID is the id of a row in ao.actors: a user, an agent or the system.
type ActorID int64

// Problem is one thing a readiness check found wrong, in words.
type Problem struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// Command is what a person or a tool asks of a card (design 4.9). ID is the idempotency key.
type Command struct {
	ID        string
	Kind      string // approve, send_back, answer, move, cancel, rerun, decide, restore (Option: the point, "start" or "gate"), publish_unreviewed (Option: the head shown), start_anyway (Option: the cards shown as waited for), answer_for_owner
	Card      int64
	Placement int    // the placement the sender saw; 0 = not checked
	Node      string // the node the sender saw (gate id for approve/send_back)
	Round     int    // the round the sender saw; -1 = not checked
	Item      int64  // the Inbox item the sender answered; 0 = none. The engine refuses an item that is no longer open (the card left the gate).
	Visit     int    // the gate visit the sender saw (card page form); 0 = not checked
	By        ActorID
	Role      string // move role of the sender: "owner" for the owner, admins and members; "" refuses
	// Decider: the sender's login role is owner. Only the owner role passes a gate (design 12: permission is one function, true for the owner, false for anyone else);
	// a member or admin may move cards but cannot approve or send back.
	Decider bool
	// Asked: the deputy-owner sends this on the owner's word (a chat the owner typed, Do it). Without it the command is the deputy-owner's own and is held to more (engine byitself.go).
	Asked   bool
	Source  string // answer_for_owner: what the deputy-owner answers from
	Reason  string
	ToStage string
	Option  string
}

// Result answers a command. Duplicate is true when the id was applied before: Message is then the first answer.
type Result struct {
	Applied   bool
	Duplicate bool
	Recorded  bool // a refused command was written as 'dropped': the caller commits its transaction anyway
	Message   string
}

// Refusal is a command or move the rules do not allow. Code is the HTTP status the web layer answers with (409, 403, 400).
type Refusal struct {
	Code int
	Text string
}

func (r Refusal) Error() string { return r.Text }

// ErrBlockedNeedsReason: moving a card to Blocked by hand needs a reason in words. The web layer answers it with a question, not an error.
var ErrBlockedNeedsReason = Refusal{Code: 400, Text: "a reason is required to move a card to Blocked"}

// Refuse builds a Refusal.
func Refuse(code int, f string, a ...any) Refusal {
	return Refusal{Code: code, Text: fmt.Sprintf(f, a...)}
}

// Health is what /healthz and the watchdog read from the engine.
type Health struct {
	LoopAgeSeconds float64 `json:"loop_age_s"`
	MaxOverdueSecs float64 `json:"max_overdue_s"`
	Active         int     `json:"active"`
	Blocked        int     `json:"blocked"`
	LastError      string  `json:"last_error,omitempty"`
}

// SplitImage is how an image reference is stored: the reference without a digest, and the digest apart (env_versions.image_ref and image_digest, migration 0735). A reference that
// names a digest ("name@sha256:X", what `podman images` and a pasted reference give) is split: the digest after the "@" goes to the digest column when that is empty, and must be the
// same as the one given otherwise. A different digest is an error, never a choice: the rest of the system keys on the digest column (runs.image_digest, image_checks.digest), so the
// reference's own digest must never win over it. Every write of env_versions.image_ref goes through here.
func SplitImage(ref, digest string) (bare, dig string, err error) {
	bare, own, has := strings.Cut(ref, "@")
	if !has {
		return ref, digest, nil
	}
	if own == "" || strings.Contains(own, "@") {
		return "", "", fmt.Errorf("the image reference %q does not name a digest the way name@sha256:... does", ref)
	}
	if digest != "" && digest != own {
		return "", "", fmt.Errorf("the image reference %q names the digest %s, but the digest recorded for it is %s; they must be the same image", ref, own, digest)
	}
	return bare, own, nil
}

// PinnedImage is the reference a run's container is made from: the image reference pinned by its digest. The engine starts the run from it and readiness asks whether it is on the
// box: one function, so the two can never look at different images. Every join of a reference and a digest goes through it (ci/gates/image-ref-join.sh). A reference that already
// names the same digest is joined once (never "ref@sha256:X@sha256:X", which podman refuses with exit 125); one that names another digest, or a digest of none, is an error: it never
// chooses a digest for the caller. Stored references carry no digest (SplitImage, migration 0735), so a digest in the reference is the exception, not the normal case.
func PinnedImage(ref, digest string) (string, error) {
	bare, dig, err := SplitImage(ref, digest)
	if err != nil {
		return "", err
	}
	if dig == "" {
		return "", fmt.Errorf("the image %q has no digest recorded, so it cannot be pinned to one image", ref)
	}
	return bare + "@" + dig, nil
}

// WakeSpec is everything a launcher needs to start one container for a run. The engine fills it from the database; the launcher decides argv.
type WakeSpec struct {
	RunKey      string
	Name        string // container name, derived from RunKey: the name is the lock
	Image       string // reference with digest
	Harness     string // directory of the harness tree
	Verb        string // start or deliver
	Mode        string // ro or rw
	Project     string // slug
	CardKey     string // PREFIX-n
	CardUID     string
	CardTitle   string
	Agent       string
	Node        string
	Instance    string       // label ao.instance
	Message     string       // what the agent is told when it is woken to continue (the owner's answer to its question, or the nudge); "" = the card's title, as for a first wake
	Head        string       // the commit of the card's branch that the run's /work stands on, set by Prepare; "" when it is not known
	Attachments []Attachment // pictures the owner sent with the message (a chat turn): handed to the run under /inbox/attachments when its model can see them (pkg/render)
	// ScratchVolume names the podman volume that is this run's /state in place of the host's workspace directory (slice 10: the researcher's scratch, one per deputy-owner chat). "": the host's.
	ScratchVolume string
	Notice        string // set by the launcher's Prepare: what the run must know of its /work; it is in Message already, and a chat shows it as its own line
	Look          *Look  // the read-only source mounts, set by the launcher's Prepare; nil: none
	Nudge         bool   // Message is the engine's own request for a result (the run ended its turn with none), not the owner's answer: it is told as it is, never as an answer
}

// Look is the read-only source a run is given. A card's run has at most Paranoia: its /work is its own clone and Work is "".
type Look struct {
	Work           string // host folder mounted read-only at /work
	Project        string // the project whose code is in it; "" when it is empty
	Words          string // what /work holds, or why it is empty, as the run is told it
	Paranoia       string // host folder mounted read-only at /paranoia; "" none
	ParanoiaCommit string
	Changed        bool // Words or ParanoiaCommit differ from the turn before in this workspace
}

// Commit is one commit of a card's branch, as it is named to a person. Author and Subject are the commit's own words: data, never trusted.
type Commit struct {
	SHA     string `json:"sha"`
	Author  string `json:"author"`
	Subject string `json:"subject"`
}

// Attachment is one picture of a wake: its stored file on the box (the content-addressed artifact store), the name the owner gave it, and the type found from its bytes.
type Attachment struct {
	Name string
	Mime string
	Path string
}

// RunSecrets is what the broker hands the launcher for one start of a run: Env, variables by name (the provider key), and Files, the tool credentials of the run's environment
// (env_versions.secrets) by file name, mounted read-only at /run/secrets. Values only ever travel here, from the broker's admin socket to the podman client; never in a RunSpec.
type RunSecrets struct {
	Env   map[string]string `json:"env"`
	Files map[string]string `json:"files,omitempty"`
}

// ContainerState is what a launcher sees of one container.
type ContainerState struct {
	Exists    bool
	Status    string // running, exited, ...
	ExitCode  int
	OOMKilled bool
	Report    json.RawMessage // the harness's own result.json of an exited run: its stats and, for a stop at a cap, stop_reason and its final statement. Never a verdict: the verdict is Result. nil when it left none
	Received  json.RawMessage // the harness's own /outbox/received.json of an exited run: what it was given, names only (design v3 M4 §6.3). nil when it left none
	Result    json.RawMessage // the typed result of an exited run (its verdict and summary), nil when it has none. ONE place per launcher: the broker's record of submit_result (walled launcher), result.json (the slice-1 runner, which has no broker)
	Limits    *LimitCounts    // the container's own limit counters as the harness wrote them when it ended (PAR-231); nil when it left none or nothing readable
	LastCall  string          // the last tool call that had started, from the run's event log, read only for a run that ended badly; the agent's own text
}

// LimitCounts is /outbox/limits.json: processes refused at the limit (pids.events max), and memory.events oom and oom_kill. A counter that could not be read is nil.
type LimitCounts struct {
	PidsMax *int64 `json:"pids_max"`
	OOM     *int64 `json:"oom"`
	OOMKill *int64 `json:"oom_kill"`
}

// ContainerInfo is one entry of the launcher's inventory.
type ContainerInfo struct {
	Name    string
	RunKey  string
	Status  string
	Created time.Time // zero when the launcher cannot tell: the janitor then treats the container as young
}

// InboxItem is a row for the owner's Inbox. Key is unique: writing it twice is a no-op.
type InboxItem struct {
	Key, Kind, Title, Sub, Body string
	Card                        int64
	Run                         int64
	GateNode                    string
	From                        ActorID
	DecisionID                  int64
	Options                     json.RawMessage
}

// DecisionRec is a Decision row (every gate outcome is one). Key is unique.
type DecisionRec struct {
	Key, Kind, Title, Why, Chosen, Status string
	Project, Card, Run                    int64
	Options                               json.RawMessage
	RaisedBy, DecidedBy                   ActorID
	GateNode                              string
	Placement, Round                      int
}

// Alert is something worth waking a person for (the notifier lands in Inc 1; until then it is a history row).
type Alert struct {
	Level, Code, Text string
	Card              int64
}

type ownerAsked struct{}

// WithOwnerAsked marks the context of a deputy-owner's action the owner asked for (a turn they typed, Do it); OwnerAsked reads it where the command is made (Command.Asked).
func WithOwnerAsked(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerAsked{}, true)
}

func OwnerAsked(ctx context.Context) bool { v, _ := ctx.Value(ownerAsked{}).(bool); return v }
