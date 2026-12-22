package actions

import (
	"context"
	"fmt"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/settings"
)

func limitActions(s Services) []Action {
	const c = "limits"
	return []Action{
		read(c+"_get", c, "settings.Limits", "Read the Limits page: paused, the build limits, the run limits, the one-by-one limits with their keys and values, and the never list.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "limits"}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					p, err := s.Settings.Limits(ctx)
					return Done{Summary: "the limits", Result: p}, err
				}
			}),
		act(c+"_save_run", c, "settings.SaveRunLimits", "Set the run limits: minutes without progress before a run is stopped, and the hours a run may last. Both are replaced (read them with limits_get).",
			`{"type":"object","properties":{"minutes":{"type":"integer"},"hours":{"type":"integer"}},"required":["minutes","hours"]}`,
			func(in struct{ Minutes, Hours int }) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "run limits"}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Settings.SaveRunLimits(ctx, by, in.Minutes, in.Hours)
					return Done{Summary: fmt.Sprintf("set the run limits: no progress for %d minutes, horizon %d hours", in.Minutes, in.Hours), Path: "/settings/limits"}, err
				}
			}),
		act(c+"_save_build", c, "settings.SaveBuildLimits", "Set the limits every project image build runs under. All five are replaced: one you leave out is zero and refused (read them with limits_get).",
			`{"type":"object","properties":{"minutes":{"type":"integer"},"memory":{"type":"string","description":"like 4g or 512m"},"cpus":{"type":"number"},"pids":{"type":"integer"},"disk_gib":{"type":"integer"}},"required":["minutes","memory","cpus","pids","disk_gib"]}`,
			func(in struct {
				Minutes int
				Memory  string
				CPUs    float64
				Pids    int
				DiskGiB int `json:"disk_gib"`
			}) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "build limits"}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Settings.SaveBuildLimits(ctx, by, settings.BuildLimits{Minutes: in.Minutes, Memory: in.Memory, CPUs: in.CPUs, Pids: in.Pids, DiskGiB: in.DiskGiB})
					return Done{Summary: fmt.Sprintf("set the build limits: %d minutes, %s, %g cpus, %d processes, %d GiB", in.Minutes, in.Memory, in.CPUs, in.Pids, in.DiskGiB), Path: "/settings/limits"}, err
				}
			}),
		act(c+"_save_limit", c, "settings.SaveLimit", "Set one of the one-by-one limits on the Limits page by its key (limits_get lists them), with the value as the page takes it; the value replaces the row's whole value. The never_alone list is not one of them: it has never_alone_save.",
			`{"type":"object","properties":{"key":{"type":"string"},"value":{"type":"string"}},"required":["key","value"]}`,
			func(in struct{ Key, Value string }) (Target, runFn) {
				return Target{Kind: KindSetting, Name: in.Key}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					if in.Key == neverAlone {
						return Done{}, contract.Refuse(400, "refused: the never-alone list has its own action, never_alone_save, behind its own switch")
					}
					err := s.Settings.SaveLimit(ctx, by, in.Key, in.Value)
					return Done{Summary: fmt.Sprintf("set %s to %s", in.Key, in.Value), Path: "/settings/limits"}, err
				}
			}),
		act(c+"_pause", c, "settings.SetPaused", "Pause the factory: no new container starts. Lifting the pause is limits_resume, behind its own switch.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "paused"}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					return Done{Summary: "paused the factory", Path: "/settings/limits"}, s.Settings.SetPaused(ctx, by, true)
				}
			}),
	}
}

// neverAlone is the Limits page row that lists the classes of decision an agent leaves to the owner (settings.LimitRows).
const neverAlone = "never_alone"

// brakeActions are the two actions with a switch of their own: lifting a pause, and the never-alone list. A class never depends on the input, so they are not limits actions.
func brakeActions(s Services) []Action {
	return []Action{
		act("limits_resume", "resume", "settings.SetPaused", "Lift the pause: resume the factory.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "paused"}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					return Done{Summary: "resumed the factory", Path: "/settings/limits"}, s.Settings.SetPaused(ctx, by, false)
				}
			}),
		read("never_alone_get", "never_alone", "settings.Limits", "Read the never-alone list: one class of decision per line.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindSetting, Name: neverAlone}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					p, err := s.Settings.Limits(ctx)
					for _, r := range p.Rows {
						if r.Key == neverAlone {
							return Done{Summary: "the never-alone list", Result: struct{ Text string }{r.Value}}, err
						}
					}
					return Done{Summary: "the never-alone list", Result: struct{ Text string }{}}, err
				}
			}),
		act("never_alone_save", "never_alone", "settings.SaveLimit", "Set the never-alone list: the classes of decision an agent leaves to the owner, one per line. The text replaces the whole list: a line you leave out is removed (read it first with never_alone_get).",
			`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`,
			func(in struct{ Text string }) (Target, runFn) {
				return Target{Kind: KindSetting, Name: neverAlone}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					return Done{Summary: "saved the never-alone list", Path: "/settings/limits"}, s.Settings.SaveLimit(ctx, by, neverAlone, in.Text)
				}
			}),
	}
}
