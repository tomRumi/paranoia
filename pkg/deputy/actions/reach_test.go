package actions_test

import (
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy/actions"
	svc "agent_orchestrator/pkg/service/agents"
)

// The reach of an agent (open web, accepting the token exposure, no tool servers) is the owner's alone to set (slice 10): the deputy-owner's gateway has no way to write it. This holds it
// mechanically: the Agents service the registry may call has no method that saves it, the config the agents_save_config action decodes has no field that carries it, and no action is named
// for it. A change that gave the gateway any of these fails here and has to be argued with the owner.
func TestTheGatewayCannotSetAnAgentsReach(t *testing.T) {
	api := reflect.TypeOf((*actions.AgentsAPI)(nil)).Elem()
	for i := 0; i < api.NumMethod(); i++ {
		if n := api.Method(i).Name; strings.Contains(n, "Reach") || strings.Contains(n, "Web") {
			t.Errorf("the gateway's Agents service has the method %s", n)
		}
	}
	cfg := reflect.TypeOf(svc.Config{})
	for i := 0; i < cfg.NumField(); i++ {
		n := strings.ToLower(cfg.Field(i).Name)
		for _, w := range []string{"web", "exposure", "toolserver", "reach"} {
			if strings.Contains(n, w) {
				t.Errorf("agents_save_config carries the field %s", cfg.Field(i).Name)
			}
		}
	}
	for _, a := range actions.Registry(actions.Services{}) {
		n := strings.ToLower(a.Name)
		if strings.Contains(n, "reach") || strings.Contains(n, "web") || strings.Contains(n, "exposure") {
			t.Errorf("an action is named %s", a.Name)
		}
	}
}
