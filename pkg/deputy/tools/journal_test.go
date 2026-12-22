package tools

import (
	"context"
	"os/exec"
	"path"
	"strings"
	"testing"
)

func journalArgs(t *testing.T, d Deps, unit string) string {
	t.Helper()
	var got []string
	d.Who = chatRun
	d.Journal = func(_ context.Context, a []string) ([]byte, error) { got = a; return []byte("line\n"), nil }
	if _, err := New(d, "tok").Call(context.Background(), 1, "read_journal", `{"unit":`+jsonStr(unit)+`}`); err != nil {
		t.Fatalf("%s: %v", unit, err)
	}
	return strings.Join(got, " ")
}

// An operator of Paranoia reads the journals of the units it runs on: the app, broker, proxy, memory, phone push, vault and Postgres of its install, and the box's Forgejo, its two
// runners and the deploy units. Production's names, by the key the agent uses.
func TestReadJournalReadsTheOperatorsUnits(t *testing.T) {
	for name, want := range map[string]string{
		"ao": "-u ao.service", "ao-broker": "-u ao-broker.service", "ao-squid": "--user -u ao-squid.service", "ao-hms": "-u ao-hms.service", "ao-ntfy": "-u ao-ntfy.service",
		"openbao": "-u openbao.service", "postgres": "-u postgresql@*-main.service", "forgejo": "-u forgejo.service", "forgejo-runner": "-u forgejo-runner.service",
		"forgejo-gates-runner": "-u forgejo-gates-runner.service", "paranoia-autodeploy": "-u paranoia-autodeploy.service", "paranoia-deploy-now": "-u paranoia-deploy-now.service",
	} {
		if got := journalArgs(t, Deps{}, name); !strings.HasPrefix(got, want+" ") {
			t.Errorf("%s: journalctl %q, want it to start with %q", name, got, want)
		}
	}
}

// An instance (AO_INSTANCE, AO_SQUID) reads its own units, never production's; the box's shared units are the same.
func TestReadJournalFollowsTheInstance(t *testing.T) {
	d := Deps{Instance: "ao-ti5", Squid: "ao-ti5-squid"}
	for name, want := range map[string]string{
		"ao": "-u ao-ti5.service", "ao-broker": "-u ao-broker-ti5.service", "ao-squid": "--user -u ao-ti5-squid.service", "ao-hms": "-u ao-hms-ti5.service", "ao-ntfy": "-u ao-ntfy-ti5.service",
		"openbao": "-u ao-bao-ti5.service", "postgres": "-u postgresql@*-ao_ti5.service", "forgejo": "-u forgejo.service", "paranoia-deploy-now": "-u paranoia-deploy-now.service",
	} {
		if got := journalArgs(t, d, name); !strings.HasPrefix(got, want+" ") {
			t.Errorf("%s: journalctl %q, want it to start with %q", name, got, want)
		}
	}
}

// The names are ops/instance.sh's table, not a copy that can drift: each install's units as that script names them are the ones UnitsFor gives.
func TestUnitsAreTheNamesOfInstanceSh(t *testing.T) {
	for _, inst := range []string{"", "ti5", "x1"} {
		out, err := exec.Command("bash", "-c", `cd ../../.. && AO_INST=$1 POSTGRES_MAJOR=18 . ops/instance.sh >/dev/null && echo "$INST_LABEL $U_BRK $U_HMS $U_NTFY $U_BAO $SQUID_PREFIX-squid $PG_CLUSTER"`, "bash", inst).CombinedOutput()
		if err != nil {
			t.Fatalf("ops/instance.sh for %q: %v %s", inst, err, out)
		}
		f := strings.Fields(string(out))
		label, brk, hms, ntfy, bao, squid, cluster := f[0], f[1], f[2], f[3], f[4], f[5], f[6]
		u := UnitsFor(label, squid)
		for key, want := range map[string]string{"ao": label, "ao-broker": brk, "ao-hms": hms, "ao-ntfy": ntfy, "openbao": bao, "ao-squid": squid} {
			if u[key].Unit != want+".service" {
				t.Errorf("install %q, %s: unit %q, ops/instance.sh says %q", inst, key, u[key].Unit, want+".service")
			}
		}
		if ok, _ := path.Match(u["postgres"].Unit, "postgresql@18-"+cluster+".service"); !ok {
			t.Errorf("install %q: postgres unit pattern %q does not match the cluster unit postgresql@18-%s.service", inst, u["postgres"].Unit, cluster)
		}
	}
}
