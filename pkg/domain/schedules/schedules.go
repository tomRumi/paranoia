package schedules

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// The limits of a schedule's text.
const (
	MaxName   = 80
	MaxPrompt = 8000
)

// DutyMemory is the curation of the projects' memory (pkg/deputy/curate).
const DutyMemory = "memory"

// DutyReview is the weekly review: a turn of the deputy-owner with Prompt and, under it, what Paranoia measured (pkg/review).
const DutyReview = "review"

// The outcomes a run of a schedule leaves on it.
const (
	Running     = "running"
	OK          = "ok"
	Failed      = "failed"
	Interrupted = "interrupted" // the app stopped while it ran: not a failure of the task
)

// Schedule is one scheduled task of the deputy-owner.
type Schedule struct {
	ID         int64
	Name       string
	Prompt     string // what the deputy-owner is told when it fires
	Spec       string // the canonical text (Spec.String)
	Enabled    bool
	NextRunAt  time.Time
	LastRunAt  *time.Time
	LastStatus string // "" before the first run
	LastNote   string // in words: what the last run ended with
	LastRunID  int64  // 0: none
	ChatID     int64  // the chat of its latest firing, where its run and answer appear; 0 before the first run
	FailStreak int    // runs in a row that failed
	LimitRuns  int    // runs in a row that ended on the model's limit; over 0: it waits to run again
	Waiting    string // as the list reads it: why it waits for the model and until when, in words; "" when it does not
	CreatedBy  int64
	CreatedAt  time.Time
	// Duty is the fixed key of a task the product ships. DutyMemory: the app runs it itself and Prompt only says what it does. DutyReview and "": a turn of the deputy-owner with Prompt.
	Duty string
}

// Input is what a person or the deputy-owner gives for a schedule.
type Input struct {
	Name, Prompt, Spec string
	Enabled            bool
}

// Check holds the input to its rules and returns the parsed schedule. Words are for the person who typed it.
func (in Input) Check() (Spec, error) {
	switch n := len([]rune(strings.TrimSpace(in.Name))); {
	case n == 0:
		return Spec{}, errors.New("a schedule needs a name")
	case n > MaxName:
		return Spec{}, fmt.Errorf("the name is at most %d characters", MaxName)
	}
	switch n := len([]rune(strings.TrimSpace(in.Prompt))); {
	case n == 0:
		return Spec{}, errors.New("a schedule needs a prompt: what the deputy-owner is told when it fires")
	case n > MaxPrompt:
		return Spec{}, fmt.Errorf("the prompt is at most %d characters", MaxPrompt)
	}
	return ParseSpec(in.Spec)
}

// ErrNoSchedule is the answer for an id that is not a live schedule.
var ErrNoSchedule = contract.Refuse(404, "there is no such schedule")

// ErrNameTaken is the answer for a name another live schedule has.
func ErrNameTaken(name string) error {
	return contract.Refuse(409, "Not saved: a schedule named %q exists already.", name)
}

// AlertKey is the one alert of a schedule: the loop raises it at the second failure in a row, and removing the schedule resolves it.
func AlertKey(id int64) string { return fmt.Sprintf("schedule:%d", id) }

// Alerts is the part of the owner's alert store a removal needs: close the open alert of a key for the actor who removed what it was about, in history. False when none was open.
type Alerts interface {
	ResolveBy(ctx context.Context, key string, actor int64, why string) (bool, error)
}

// Repo is the schedules of the owner's pages and the deputy-owner's actions. Removed ones stay as rows (their chats keep their origin), in no list.
type Repo interface {
	List(ctx context.Context) ([]Schedule, error)
	// Lock reads a live schedule and holds it until the unit ends; ErrNoSchedule when there is none.
	Lock(ctx context.Context, id int64) (Schedule, error)
	// Add stores a new schedule and returns its id; ErrNameTaken when a live one has the name.
	Add(ctx context.Context, s Schedule) (int64, error)
	// Save writes the name, prompt, schedule, enabled and next run of a live schedule; ErrNameTaken when another live one has the name.
	Save(ctx context.Context, s Schedule) error
	Remove(ctx context.Context, id int64) error
}

// Repos are the repositories of one unit of work.
type Repos interface {
	Schedules() Repo
	History() integrations.HistoryRepo
}

// UnitOfWork runs changes in one transaction.
type UnitOfWork interface {
	Do(ctx context.Context, fn func(ctx context.Context, r Repos) error) error
	// Read is Repos outside any transaction; its writes fail with integrations.ErrReadOnly.
	Read() Repos
}

// Claimed is a schedule that is due and that this process now owns: its next run is already moved, so no other claimer takes it.
type Claimed struct {
	ID     int64
	Name   string
	Prompt string
	By     int64     // the actor it was made by: its chat is that actor's
	ChatID int64     // its chat, made by the claim when there was none; 0 when the deputy-owner agent does not exist
	Due    time.Time // the next_run_at it was claimed at, in the key of its firing
	Duty   string    // the task's fixed key, "" for the owner's own
	Cannot string    // in words, when the claim found it cannot run (no deputy-owner agent, a schedule text that cannot be read): the loop ends it failed without a run
	// LimitRuns is the runs in a row before this one that ended on the model's limit, CutAt when the last of them started.
	LimitRuns int
	CutAt     time.Time
}

// Result is how a run of a schedule ended.
type Result struct {
	Status string // OK, Failed or Interrupted
	Note   string // in words
	RunID  int64  // 0: no run was made
	// Limited: it ended on the model's limit or waited for it. It runs again at Retry, or at its next time when that is earlier; At is when it ended.
	Limited   bool
	At, Retry time.Time
}

// Finished is what ending a run left on the schedule: the name for the alert, the failures in a row.
type Finished struct {
	Name   string
	Streak int
	Status string // what was written; "" means the result's own
}

// Queue is the loop's side of the store: it is not a unit of work (a claim is one transaction of its own) and it writes no history (the history is the owner's changes).
type Queue interface {
	// Claim takes the enabled schedules whose time has come and whose last run is not still going, at most max of them, and in the same transaction moves each next run to its first
	// time after now: a schedule missed for days is claimed once. Two claimers never take the same schedule.
	Claim(ctx context.Context, now time.Time, max int) ([]Claimed, error)
	// Due says whether an enabled schedule's time has come.
	Due(ctx context.Context, now time.Time) (bool, error)
	// Finish records how the run ended; a failure adds to the failures in a row, a success clears them, an interruption leaves them. A limited one is no failure and runs again, until
	// the third in a row, which is failed and waits for its next time.
	Finish(ctx context.Context, id int64, r Result) (Finished, error)
	// Recover ends the runs the last process left going, as interrupted.
	Recover(ctx context.Context) (int, error)
}
