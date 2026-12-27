package actions

import (
	"context"
	"fmt"

	"agent_orchestrator/pkg/contract"
	dsch "agent_orchestrator/pkg/domain/schedules"
)

// scheduleRow is a schedule as the deputy-owner reads it: what it needs to change one, and how its last run went.
type scheduleRow struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Prompt     string `json:"prompt"`
	Schedule   string `json:"schedule"`
	Enabled    bool   `json:"enabled"`
	NextRunUTC string `json:"next_run_utc"`
	LastStatus string `json:"last_status,omitempty"`
	LastNote   string `json:"last_note,omitempty"`
	FailedRuns int    `json:"failed_runs_in_a_row,omitempty"`
}

// scheduleIn is the input of a create and an update. Enabled is a pointer: a create that does not say is on, an update that does not say is refused, so that leaving it out never switches a
// schedule off.
type scheduleIn struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Prompt   string `json:"prompt"`
	Schedule string `json:"schedule"`
	Enabled  *bool  `json:"enabled"`
}

const scheduleProps = `"name":{"type":"string"},"prompt":{"type":"string","description":"what you are told when it fires"},"schedule":{"type":"string","description":"` + dsch.Forms + `"},"enabled":{"type":"boolean"}`

func scheduleActions(s Services) []Action {
	const c = "schedules"
	target := Target{Kind: KindSetting, Name: "schedules"}
	return []Action{
		read(c+"_list", c, "schedules.List", "Read the scheduled tasks: id, name, prompt, schedule (UTC), whether it is on, its next run (UTC) and how its last run went. Each runs as a message to you in a chat of its own.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return target, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					l, err := s.Schedules.List(ctx)
					if err != nil {
						return Done{}, err
					}
					rows := []scheduleRow{}
					for _, x := range l {
						status, note := x.LastStatus, x.LastNote
						if x.Waiting != "" {
							status, note = "waiting", x.Waiting
						}
						rows = append(rows, scheduleRow{x.ID, x.Name, x.Prompt, x.Spec, x.Enabled, x.NextRunAt.UTC().Format("2006-01-02 15:04 UTC"), status, note, x.FailStreak})
					}
					return Done{Summary: fmt.Sprintf("%d scheduled task(s)", len(rows)), Result: rows}, nil
				}
			}),
		act(c+"_create", c, "schedules.Create", "Add a scheduled task: a message you are sent on a schedule, in a chat of its own. The first run is at the first time after now. It is on unless you say enabled false.",
			`{"type":"object","properties":{`+scheduleProps+`},"required":["name","prompt","schedule"]}`,
			func(in scheduleIn) (Target, runFn) {
				return target, func(ctx context.Context, by contract.ActorID) (Done, error) {
					on := in.Enabled == nil || *in.Enabled
					id, err := s.Schedules.Create(ctx, by, dsch.Input{Name: in.Name, Prompt: in.Prompt, Spec: in.Schedule, Enabled: on})
					return Done{Summary: fmt.Sprintf("added the scheduled task %q (id %d): %s UTC", in.Name, id, in.Schedule), Path: "/settings/deputy#schedules"}, err
				}
			}),
		act(c+"_update", c, "schedules.Update", "Change a scheduled task, and switch it on or off with enabled. All four fields are replaced: read them with schedules_list. Its next run is counted again when the schedule changes or it is switched on.",
			`{"type":"object","properties":{"id":{"type":"integer"},`+scheduleProps+`},"required":["id","name","prompt","schedule","enabled"]}`,
			func(in scheduleIn) (Target, runFn) {
				return target, func(ctx context.Context, by contract.ActorID) (Done, error) {
					if in.Enabled == nil {
						return Done{}, contract.Refuse(400, "refused: schedules_update replaces the whole task: say enabled true or false (schedules_list shows it)")
					}
					err := s.Schedules.Update(ctx, by, in.ID, dsch.Input{Name: in.Name, Prompt: in.Prompt, Spec: in.Schedule, Enabled: *in.Enabled})
					return Done{Summary: fmt.Sprintf("changed the scheduled task %q (id %d): %s UTC, enabled %v", in.Name, in.ID, in.Schedule, *in.Enabled), Path: "/settings/deputy#schedules"}, err
				}
			}),
		act(c+"_remove", c, "schedules.Remove", "Remove a scheduled task. Its chat and the runs in it stay.", `{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`,
			func(in struct{ ID int64 }) (Target, runFn) {
				return target, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Schedules.Remove(ctx, by, in.ID)
					return Done{Summary: fmt.Sprintf("removed the scheduled task %d", in.ID), Path: "/settings/deputy#schedules"}, err
				}
			}),
	}
}
