package launcher

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// fakeNetPodman answers the podman calls Prepare and teardown make about networks: the network exists once created (a state file holds its subnet); `network rm` fails while
// the file "busy" exists.
func fakeNetPodman(t *testing.T) (stub, dir string) {
	dir = t.TempDir()
	stub = filepath.Join(dir, "podman")
	script := `#!/bin/sh
d=` + dir + `
case "$1 $2" in
"image exists") exit 0;;
"network inspect") [ -f $d/net ] && cat $d/net && exit 0; exit 1;;
"network create") for a in "$@"; do case "$prev" in --subnet) echo "$a" > $d/net;; esac; prev=$a; done; exit 0;;
"network connect"|"network disconnect") exit 0;;
"network rm") [ -f $d/busy ] && { echo "network is being used"; exit 2; }; rm -f $d/net; exit 0;;
esac
echo "unexpected: $*"; exit 3
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stub, dir
}

// The run's network is recorded when Prepare has it (octet and name, on every Prepare: the record is the caller's to keep idempotent), and its end only once podman has really
// removed it: a network still in use keeps its run's window open (the proxy's lines from it still belong to that run).
func TestTheRunsNetworkIsRecordedAndItsEndOnlyWhenRemoved(t *testing.T) {
	stub, dir := fakeNetPodman(t)
	type rec struct {
		key, net string
		oct      int
	}
	var got []rec
	var gone []string
	w := &Walls{Step: Step{Podman: stub, RunDir: filepath.Join(dir, "runs")},
		Net: NetConfig{Base: "10.90", First: 7, Last: 7, Squid: "ao-squid", ListsDir: dir},
		Network: func(_ context.Context, sp contract.WakeSpec, oct int, net string) error {
			got = append(got, rec{sp.RunKey, net, oct})
			return nil
		},
		NetworkGone: func(_ context.Context, name string) { gone = append(gone, name) }}
	sp := contract.WakeSpec{Name: "ao-card-x-a1", RunKey: "card:x:p1:a1", Image: "img"}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := w.Prepare(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || got[0] != (rec{"card:x:p1:a1", "aonet-ao-card-x-a1", 7}) || got[1] != got[0] {
		t.Fatalf("recorded %+v", got)
	}
	os.WriteFile(filepath.Join(dir, "busy"), nil, 0o644)
	if err := w.teardown(ctx, sp.Name); err == nil || len(gone) != 0 {
		t.Fatalf("a network podman would not remove: err %v, recorded gone %v", err, gone)
	}
	os.Remove(filepath.Join(dir, "busy"))
	if err := w.teardown(ctx, sp.Name); err != nil || strings.Join(gone, ",") != sp.Name {
		t.Fatalf("removed network: err %v, recorded gone %v", err, gone)
	}
}

// A run whose network cannot be recorded is not prepared: its traffic could not be told from the next run's on the same octet.
func TestAFailedNetworkRecordStopsPrepare(t *testing.T) {
	stub, dir := fakeNetPodman(t)
	w := &Walls{Step: Step{Podman: stub, RunDir: filepath.Join(dir, "runs")}, Net: NetConfig{Base: "10.90", First: 7, Last: 7, Squid: "ao-squid", ListsDir: dir},
		Network: func(context.Context, contract.WakeSpec, int, string) error { return os.ErrPermission }}
	if _, err := w.Prepare(context.Background(), contract.WakeSpec{Name: "ao-card-y-a1", RunKey: "k", Image: "img"}); err == nil || !strings.Contains(err.Error(), "record the run's network") {
		t.Fatalf("Prepare = %v", err)
	}
}

// A network already gone when the run is torn down (removed by hand, or by an earlier teardown whose record failed) still ends the run's window: the end is recorded on that path too.
func TestTheEndIsRecordedWhenTheNetworkIsAlreadyGone(t *testing.T) {
	stub, dir := fakeNetPodman(t)
	var gone []string
	w := &Walls{Step: Step{Podman: stub, RunDir: filepath.Join(dir, "runs")}, Net: NetConfig{Base: "10.90", First: 7, Last: 7, Squid: "ao-squid", ListsDir: dir},
		NetworkGone: func(_ context.Context, name string) { gone = append(gone, name) }}
	if err := w.teardown(context.Background(), "ao-card-z-a1"); err != nil || strings.Join(gone, ",") != "ao-card-z-a1" {
		t.Fatalf("teardown of a run whose network is gone: err %v, recorded gone %v", err, gone)
	}
}

// orderBroker notes when the grant was opened.
type orderBroker struct{ calls *[]string }

func (b orderBroker) Open(context.Context, contract.WakeSpec, string) error {
	*b.calls = append(*b.calls, "open")
	return nil
}
func (orderBroker) RunEnv(context.Context, contract.WakeSpec) (contract.RunSecrets, error) {
	return contract.RunSecrets{}, nil
}
func (orderBroker) Result(context.Context, string) (json.RawMessage, error) { return nil, nil }

// The product's records of a prepared run are written after the broker holds its grant (the broker cleans them of the run's secrets as they are written), and a failed record
// stops Prepare.
func TestTheRunsRecordsAreWrittenOnceItsGrantIsOpen(t *testing.T) {
	stub, dir := fakeNetPodman(t)
	var calls []string
	w := &Walls{Step: Step{Podman: stub, RunDir: filepath.Join(dir, "runs")}, Net: NetConfig{Base: "10.90", First: 7, Last: 7, Squid: "ao-squid", ListsDir: dir},
		Broker: orderBroker{&calls}, Record: func(context.Context, contract.WakeSpec) error { calls = append(calls, "record"); return nil }}
	sp := contract.WakeSpec{Name: "ao-card-z-a1", RunKey: "kz", Image: "img"}
	if _, err := w.Prepare(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "open,record" {
		t.Fatalf("Prepare called %v; want the grant opened, then the records", calls)
	}
	w.Record = func(context.Context, contract.WakeSpec) error { return os.ErrPermission }
	if _, err := w.Prepare(context.Background(), sp); err == nil {
		t.Fatal("a failed record did not stop Prepare")
	}
}
