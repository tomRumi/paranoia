package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
)

// Opener is the app's side of the broker (it implements launcher.Broker): it writes a run's grant and socket directory into the runs row, wakes the broker, and waits until
// the socket answers. The app holds no secret: the provider key comes from the broker's admin socket, for a run that is starting, and goes straight into the environment of
// the podman client.
type Opener struct {
	Pool       *pgxpool.Pool
	Admin      string        // path of the broker's admin socket
	SocketWait time.Duration // default 15 s
}

// Open: safe to repeat for one run.
func (o *Opener) Open(ctx context.Context, sp contract.WakeSpec, socketDir string) error {
	g, err := BuildGrant(ctx, o.Pool, sp.RunKey)
	if errors.Is(err, errRefused) { // what the agent or env names is not allowed: a person fixes the configuration
		return &ready.ProblemError{Problem: ready.Problem{Code: "grant_refused", Class: ready.Configuration, Text: strings.TrimPrefix(err.Error(), errRefused.Error()+": ") + ". Fix it in Settings, then Re-run."}}
	}
	if err != nil {
		return err
	}
	changed, err := RecordGrant(ctx, o.Pool, g, socketDir)
	if err != nil {
		return err
	}
	if changed {
		o.Pool.Exec(ctx, `SELECT pg_notify('ao_broker', $1)`, sp.RunKey)
	}
	wait := o.SocketWait
	if wait == 0 {
		wait = 15 * time.Second
	}
	sock := filepath.Join(socketDir, SocketName)
	end := time.Now().Add(wait)
	for {
		if c, err := net.DialTimeout("unix", sock, time.Second); err == nil {
			c.Close()
			return nil
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return &ready.ProblemError{Problem: ready.Problem{Code: "broker_down", Class: ready.Environment, Text: fmt.Sprintf("The broker did not open the socket of this run within %s (is it running?). It is asked again by itself.", wait)}}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// RecordGrant writes the run's grant, its socket directory and the plan the grant was built from (runs.plan, design v3 M4 §3.3) in one statement, so a run never has a grant
// without its plan. changed is false when the row already held all three. A run whose plan is not on its row afterwards (the write failed, or the run is not starting or
// running) is an error in words: it does not start, rather than start with no plan.
func RecordGrant(ctx context.Context, q store.Execer, g Grant, socketDir string) (changed bool, err error) {
	raw, _ := json.Marshal(g)
	plan := environment.Record(g.Plan)
	tag, err := q.Exec(ctx, `UPDATE ao.runs SET grant_json=$2, socket_dir=$3, plan=$4 WHERE run_key=$1 AND status IN ('starting','running')
		AND (grant_json IS DISTINCT FROM $2::jsonb OR socket_dir IS DISTINCT FROM $3 OR plan IS DISTINCT FROM $4::jsonb)`, g.RunKey, raw, socketDir, plan)
	if err != nil {
		return false, fmt.Errorf("the plan of run %s could not be recorded with its grant, so it does not start: %w", g.RunKey, err)
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var recorded bool
	if err := q.QueryRow(ctx, `SELECT plan IS NOT DISTINCT FROM $2::jsonb FROM ao.runs WHERE run_key=$1`, g.RunKey, plan).Scan(&recorded); err != nil {
		return false, fmt.Errorf("the plan of run %s cannot be read back from the run, so it does not start: %w", g.RunKey, err)
	}
	if !recorded {
		return false, fmt.Errorf("the plan of run %s is not recorded: the run is no longer starting or running, so it does not start", g.RunKey)
	}
	return false, nil
}

// ask makes one call on the broker's admin socket and returns the status and the (bounded) body. An error means the socket did not answer.
func (o *Opener) ask(ctx context.Context, method, path string) (int, []byte, error) {
	hc := unixClient(o.Admin, 20*time.Second)
	req, _ := http.NewRequestWithContext(ctx, method, "http://broker"+path, nil)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("the broker's admin socket does not answer: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, nil
}

// Redact returns text with the values the run was given taken out, as the broker (which alone knows them) answers. An error means the text could not be cleaned; the caller must not use it.
func (o *Opener) Redact(ctx context.Context, runKey string, text []byte) ([]byte, error) {
	hc := unixClient(o.Admin, 30*time.Second)
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://broker/redact/"+runKey, bytes.NewReader(text))
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the broker's admin socket does not answer: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, redactMax+1))
	if err != nil || len(b) > redactMax {
		return nil, fmt.Errorf("the broker's answer cannot be read")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("the broker would not clean the text (HTTP %d): %s", resp.StatusCode, cut.Short(string(b), 200))
	}
	return b, nil
}

// Up says whether the broker answers on its admin socket (readiness: "broker up").
func (o *Opener) Up(ctx context.Context) error {
	code, _, err := o.ask(ctx, "GET", "/healthz")
	if err == nil && code != 200 {
		err = fmt.Errorf("the broker answered HTTP %d", code)
	}
	return err
}

// SecretExists says whether the vault holds an entry at "mount/path", as the broker (which alone holds a vault identity) reports it: names, versions and last use, never a value.
func (o *Opener) SecretExists(ctx context.Context, bao string) (bool, error) {
	code, b, err := o.ask(ctx, "GET", "/secrets/meta")
	if err != nil {
		return false, err
	}
	if code != 200 {
		return false, fmt.Errorf("the broker answered HTTP %d", code)
	}
	var items []struct {
		Path    string `json:"path"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(b, &items); err != nil {
		return false, err
	}
	for _, it := range items {
		if it.Path == bao && it.Version > 0 {
			return true, nil
		}
	}
	return false, nil
}

// RunEnv asks the broker for the secrets of the run's start: its environment and its tool credential files.
func (o *Opener) RunEnv(ctx context.Context, sp contract.WakeSpec) (contract.RunSecrets, error) {
	var out contract.RunSecrets
	code, b, err := o.ask(ctx, "POST", "/runenv/"+sp.RunKey)
	if err != nil {
		return out, err
	}
	if code != 200 {
		return out, fmt.Errorf("the broker refused the run's environment (HTTP %d): %s", code, cut.Short(string(b), 1<<16))
	}
	err = json.Unmarshal(b, &out)
	return out, err
}

// Result is the typed result the run recorded through submit_result: the run's row, written by the broker's submit_result and kept as it is by the engine when the run ends (endRun).
func (o *Opener) Result(ctx context.Context, container string) (json.RawMessage, error) {
	var raw []byte
	if err := o.Pool.QueryRow(ctx, `SELECT result FROM ao.runs WHERE container_name=$1`, container).Scan(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}
