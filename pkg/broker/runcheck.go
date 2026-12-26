package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
)

// The run_check tool (PAR-23). The broker runs nothing: it writes the command into ao.run_checks, tells the app (pg_notify, pkg/runcheck) and waits on the row. The app runs it in this
// run's container and writes how it ended; the broker's role cannot write that. The run is the grant's, never an argument.

// runCheckLock serialises "one command per run at a time" with its insert.
const runCheckLock = 727006

func (lr *liveRun) runCheck(ctx context.Context, _ int64, args json.RawMessage) (string, error) {
	var a struct {
		Command string `json:"command"`
	}
	if err := decodeReq(args, &a, "command", &a.Command); err != nil {
		return "", err
	}
	if strings.ContainsRune(a.Command, 0) {
		return "", errors.New("the command holds a zero byte; nothing was run")
	}
	if n := len([]rune(a.Command)); n > contract.RunCheckCommandMax {
		return "", fmt.Errorf("the command is %d characters; keep it under %d (put a long one in a script file under /work or /state and run that)", n, contract.RunCheckCommandMax)
	}
	if lr.grant.CardID == 0 {
		return "", errors.New("run_check records the look of a card's run, and this run has no card")
	}
	if !lr.secretsReadable() {
		return "", errors.New("the command was not run: a secret of this run could not be read just now, so it could not be checked that the command is free of it. Try again in a moment.")
	}
	if lr.carriesSecret(args) {
		return "", errors.New("the command was not run: it holds one of this run's secret values, and the command is kept on the card. Name the file or variable that holds the value instead.")
	}
	id, err := lr.askRunCheck(ctx, a.Command)
	if err != nil {
		return "", err
	}
	return lr.awaitRunCheck(ctx, id)
}

func (lr *liveRun) askRunCheck(ctx context.Context, command string) (int64, error) {
	tx, err := lr.b.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, runCheckLock); err != nil {
		return 0, err
	}
	// a row the app never took, or never closed, is left to it and blocks nothing: it is past the age at which it could be started or still run
	var open int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.run_checks WHERE run_id=$1 AND ((state=$2 AND created_at > now() - $4::interval) OR (state=$3 AND created_at > now() - $5::interval))`,
		lr.grant.RunID, contract.RunCheckAsked, contract.RunCheckRunning, contract.RunCheckTake.String(), (config.RunCheckLimit + runCheckSlack).String()).Scan(&open); err != nil {
		return 0, err
	}
	if open > 0 {
		return 0, errors.New("a command of this run is still running under run_check: one at a time")
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO ao.run_checks(run_id, card_id, command) VALUES ($1,$2,$3) RETURNING id`, lr.grant.RunID, lr.grant.CardID, command).Scan(&id); err != nil {
		return 0, fmt.Errorf("the command could not be recorded, so it was not run: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, '')`, contract.RunCheckNotify); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// runCheckSlack is what the wait gets beyond the command's limit: the start, the cleaning of the output and the write.
const runCheckSlack = 2 * time.Minute

func (lr *liveRun) awaitRunCheck(ctx context.Context, id int64) (string, error) {
	pickup, poll := lr.b.RunCheckPickup, lr.b.RunCheckPoll
	if pickup <= 0 {
		pickup = 2 * contract.RunCheckTake
	}
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	start := time.Now()
	for {
		var state, output, why string
		var exit *int
		if err := lr.b.Pool.QueryRow(ctx, `SELECT state, exit_code, coalesce(output,''), coalesce(why,'') FROM ao.run_checks WHERE id=$1`, id).Scan(&state, &exit, &output, &why); err != nil {
			return "", fmt.Errorf("the record of the command could not be read: %w", err)
		}
		if output != "" {
			output = "\n\nOutput:\n" + output
		}
		switch {
		case state == contract.RunCheckDone && *exit == 0:
			return "Exit code 0. Paranoia ran the command in this run's container and recorded it: it counts as your look." + output, nil
		case state == contract.RunCheckDone:
			return fmt.Sprintf("Exit code %d. Recorded, but only a command that ends with exit code 0 counts as a look.", *exit) + output, nil
		case state == contract.RunCheckUnfinished:
			return "", errors.New("this does not count as a look: " + why + output)
		case state == contract.RunCheckAsked && time.Since(start) > pickup:
			return "", errors.New("Paranoia did not start the command, so nothing was recorded. Try again in a moment; if it happens again, end with could_not_finish, cause infra.")
		case time.Since(start) > config.RunCheckLimit+runCheckSlack:
			return "", errors.New("Paranoia has not reported how the command ended, so it does not count")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(poll):
		}
	}
}
