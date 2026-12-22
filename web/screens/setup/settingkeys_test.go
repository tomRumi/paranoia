package setup_test

// The settings keys the instance-settings service writes (pkg/domain/config) are the ones the engine packages read. This check imports those packages, which reach the
// database, so it lives here and not in pkg/service/settings, whose tests run with no database (ci/gates/service-tests-no-db.sh).

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/pkg/progress"
)

func TestKeyNamesAreTheOnesTheEngineReads(t *testing.T) {
	if progress.SettingKey != config.NoProgressMin.Name || progress.HorizonKey != config.RunHorizonHours.Name || deputy.Setting != config.AllowUnattendedOAuth.Name {
		t.Fatal("a settings key differs from the one the reader uses")
	}
	// the delegation switches the deputy-owner's gateway reads (pkg/service/settings DeputyMay) are the ao.settings rows named deputy_may_<class>
	for _, c := range config.DeputyClasses {
		if c.Key.Name != "deputy_may_"+c.Name || c.Key.Default {
			t.Errorf("class %s: key %q default %v", c.Name, c.Key.Name, c.Key.Default)
		}
	}
	got := []string{config.ImageBuildMin.Name, config.ImageBuildMemory.Name, config.ImageBuildCPUs.Name, config.ImageBuildPids.Name, config.ImageBuildDisk.Name}
	if strings.Join(got, ",") != strings.Join(imagebuild.LimitKeys, ",") {
		t.Fatalf("build keys %v, imagebuild reads %v", got, imagebuild.LimitKeys)
	}
}
