// Package runcheck runs the commands the run_check tool asked for (ao.run_checks) in the asking run's container and writes how each ended (PAR-23). The app does it: the command's exit
// code comes from podman, outside the container, and nothing the run writes can make or change the record.
package runcheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
)

type Runner struct {
	DB     *pgxpool.Pool
	Podman string // default "podman"
	// Redact takes the run's secret values out of a text (broker.Opener.Redact). On an error the text is not stored.
	Redact func(ctx context.Context, runKey string, text []byte) ([]byte, error)
	Limit  time.Duration // how long a command may run; 0: config.RunCheckLimit
}

// captured is what is kept of each end of the output before it is cleaned, kept what of each end after: the cut at capture is inside what is dropped later, so it cannot leave half a secret.
const (
	captured = 256 << 10
	kept     = 16 << 10
)

type job struct {
	id                      int64
	command, run, container string
}

// Watch closes what the last process left open, then starts what is asked until ctx ends.
func (r *Runner) Watch(ctx context.Context, every time.Duration) {
	wake := make(chan struct{}, 1)
	go store.Listen(ctx, r.DB, contract.RunCheckNotify, func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := r.Take(ctx, func(f func()) { go f() }); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "serve: run checks:", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-t.C:
		}
	}
}

// Recover closes every command that was asked for or running: no process of this app watches it, so it does not count. It runs before Watch.
func (r *Runner) Recover(ctx context.Context) error {
	_, err := r.DB.Exec(ctx, `UPDATE ao.run_checks SET state=$1, why=$2, closed_at=now() WHERE state IN ($3,$4)`,
		contract.RunCheckUnfinished, "Paranoia restarted before the command ended, so how it ended is not known", contract.RunCheckAsked, contract.RunCheckRunning)
	return err
}

// Take claims the commands that are young enough and whose run is live, hands each to start, and closes the others as not started: none is ever started late.
func (r *Runner) Take(ctx context.Context, start func(func())) error {
	rows, err := r.DB.Query(ctx, `UPDATE ao.run_checks c SET state=$1 FROM ao.runs r
		WHERE r.id=c.run_id AND c.state=$2 AND c.created_at > now() - $3::interval AND r.status IN ('starting','running')
		RETURNING c.id, c.command, r.run_key, r.container_name`, contract.RunCheckRunning, contract.RunCheckAsked, contract.RunCheckTake.String())
	if err != nil {
		return err
	}
	var jobs []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.command, &j.run, &j.container); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, j := range jobs {
		start(func() { r.run(ctx, j) })
	}
	_, err = r.DB.Exec(ctx, `UPDATE ao.run_checks c SET state=$1, why=$2, closed_at=now() FROM ao.runs r
		WHERE r.id=c.run_id AND c.state=$3 AND (c.created_at <= now() - $4::interval OR r.status NOT IN ('starting','running'))`,
		contract.RunCheckUnfinished, "Paranoia did not start it: the run had ended or the request was too old", contract.RunCheckAsked, contract.RunCheckTake.String())
	return err
}

// ends keeps the first and the last captured bytes of what is written to it.
type ends struct {
	head, tail []byte
	cut        bool
}

func (e *ends) Write(p []byte) (int, error) {
	n := len(p)
	if room := captured - len(e.head); room > 0 {
		k := min(room, len(p))
		e.head, p = append(e.head, p[:k]...), p[k:]
	}
	e.tail = append(e.tail, p...)
	if over := len(e.tail) - captured; over > 0 {
		e.tail, e.cut = append(e.tail[:0], e.tail[over:]...), true
	}
	return n, nil
}

func (e *ends) text() string {
	s := string(e.head)
	if e.cut {
		s += "\n[... output left out ...]\n"
	}
	return clean(s + string(e.tail))
}

// clean makes a text the database takes.
func clean(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
}

func short(s string) string {
	if len(s) <= 2*kept {
		return s
	}
	return clean(s[:kept]) + "\n[... output left out ...]\n" + clean(s[len(s)-kept:])
}

func (r *Runner) run(ctx context.Context, j job) {
	limit := r.Limit
	if limit <= 0 {
		limit = config.RunCheckLimit
	}
	// timeout ends the command inside the container; the context only ends a podman client that outlives it
	cctx, cancel := context.WithTimeout(ctx, limit+30*time.Second)
	defer cancel()
	cmd := (&launcher.Step{Podman: r.Podman}).Command(cctx, launcher.CheckArgs(j.container, limit, j.command)...)
	out := &ends{}
	cmd.Stdout, cmd.Stderr = out, out
	began := time.Now()
	err := cmd.Run()
	took := time.Since(began)

	var exit *int
	state, why := contract.RunCheckUnfinished, ""
	var ee *exec.ExitError
	code := 0
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	switch {
	case ctx.Err() != nil:
		why = "Paranoia was shutting down before the command ended"
	case cctx.Err() != nil || (took >= limit && (code == 137 || code == 124 || code < 0)):
		why = fmt.Sprintf("the command was still running at the time limit of %s and was ended", limit)
	case err != nil && ee == nil:
		why = "podman could not run the command: " + err.Error()
	case code < 0:
		why = "podman was ended by a signal before the command's end was known"
	case code >= 125 && code <= 127:
		why = fmt.Sprintf("exit code %d, which is how podman says it could not run a command (the container is gone, or the program cannot be started or found)", code)
	default:
		state, exit = contract.RunCheckDone, &code
	}
	r.close(context.WithoutCancel(ctx), j, state, exit, out.text(), why)
}

// close writes how the command ended, after the run's secret values are out of the command and the output.
func (r *Runner) close(ctx context.Context, j job, state string, exit *int, output, why string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	command, err := r.Redact(ctx, j.run, []byte(j.command))
	var cleaned []byte
	if err == nil {
		cleaned, err = r.Redact(ctx, j.run, []byte(output))
	}
	var stored any
	if err != nil {
		state, exit, command = contract.RunCheckUnfinished, nil, nil
		why = "the run's secret values could not be taken out of the command and its output, so neither is kept"
		fmt.Fprintf(os.Stderr, "serve: run check %d: redact: %v\n", j.id, err)
	} else {
		stored = short(string(cleaned))
	}
	if _, err := r.DB.Exec(ctx, `UPDATE ao.run_checks SET state=$2, exit_code=$3, command=$4, output=$5, why=NULLIF($6,''), closed_at=now() WHERE id=$1 AND state=$7`,
		j.id, state, exit, string(command), stored, why, contract.RunCheckRunning); err != nil {
		fmt.Fprintf(os.Stderr, "serve: run check %d: its end could not be written: %v\n", j.id, err)
	}
}
