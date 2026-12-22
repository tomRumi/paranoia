package actions

import (
	"context"
	"fmt"

	"agent_orchestrator/pkg/contract"
)

// updateActions are the owner's Update Paranoia button and the project Image page's Build. The deploy keeps its own backup, health check and restore (the box does them, not the app), and a
// merge to a fence path stays the owner's: there is no merge here. The system project's image and the environment templates are the policy's exclusions, as for environments.
func updateActions(s Services) []Action {
	const c = "updates"
	return []Action{
		act(c+"_request_deploy", c, "deploy.Request", "Press Settings, Update Paranoia: ask the box to deploy the protected main. The box proves the release, takes a backup, deploys, checks health and restores by itself when the check fails; it is queued while any agent run is live (this run counts) and starts by itself when none is. Nothing is merged by this. The outcome is updates_deploy_status.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindDeploy, Name: "update"}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Deploy.Request(ctx, int64(by), DeputyAgent)
					return Done{Summary: "asked the box to deploy the protected main; it is queued until no agent run is live (this run counts) and then starts by itself", Path: "/settings/deploy"}, err
				}
			}),
		read(c+"_deploy_status", c, "deploy.StatusWords", "Read the last update's outcome (deployed, nothing, waiting, running, failed or stuck) and whether a request is still waiting for the box.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindDeploy, Name: "update"}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					w, err := s.Deploy.StatusWords(ctx)
					return Done{Summary: w}, err
				}
			}),
		act(c+"_rebuild_image", c, "images.Rebuild", "Rebuild a project's environment image from its saved recipe (the Build button of its Image page). A build that succeeds pins itself as the project's image. It runs in the background: read its outcome with updates_image_builds. The system project's image is refused.",
			`{"type":"object","properties":{"project":{"type":"string"}},"required":["project"]}`,
			func(in struct{ Project string }) (Target, runFn) {
				return Target{Kind: KindEnvironment, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					b, err := s.Images.Rebuild(ctx, int64(by), in.Project)
					return Done{Summary: fmt.Sprintf("started image build %d of project %s", b, in.Project), Path: "/projects/" + in.Project + "/environment/image/builds/" + fmt.Sprint(b)}, err
				}
			}),
		read(c+"_image_builds", c, "images.Builds", "List the newest builds of a project's image: number, recipe version, status (running, ok or failed), the reason it failed and the image it made. The system project is refused.",
			`{"type":"object","properties":{"project":{"type":"string"}},"required":["project"]}`,
			func(in struct{ Project string }) (Target, runFn) {
				return Target{Kind: KindEnvironment, Project: in.Project}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					bs, err := s.Images.Builds(ctx, in.Project)
					return Done{Summary: fmt.Sprintf("%d builds of the image of project %s", len(bs), in.Project), Result: bs}, err
				}
			}),
	}
}
