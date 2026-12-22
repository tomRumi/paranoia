package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/connector"
)

// CIReader reads the base branch's CI of one project from its code host. CIProjects lists the projects to read.
type (
	CIReader   func(ctx context.Context, project string) (*connector.CIRuns, error)
	CIProjects func(ctx context.Context) ([]string, error)
)

// CIEvery is how often the code hosts are asked: the ops loop runs every 30 s, and a CI result does not change that fast (a gate takes minutes to hours).
const CIEvery = 5 * time.Minute

// CICause reads the CI where it is recorded, the code host's Actions runs of each project's base branch head (the connector's ci_runs): ci.red when a head is red, and ci.stale when a
// run of a head has stayed unfinished longer than limit (nil: CIStale), which is a stuck or dead runner: a green head that is old is only a quiet repository. The hosts are asked once
// per `every` (0: each round); the rounds between repeat the last good answer, so a slow check costs the history nothing. A project that cannot be read is an error of the check, said in
// words, asked again next round (after FailRounds in a row, an alert of its own), never a red build; a round that could not read every project gives only the signals that fire, so it clears nothing it did not see.
func CICause(projects CIProjects, read CIReader, limit func(context.Context) time.Duration, every ...time.Duration) Cause {
	var gap time.Duration
	if len(every) > 0 {
		gap = every[0]
	}
	var last time.Time
	var sigs []Signal
	return Cause{Name: "ci", Check: func(ctx context.Context) ([]Signal, error) {
		if gap > 0 && !last.IsZero() && time.Since(last) < gap {
			return sigs, nil
		}
		lim := CIStale
		if limit != nil {
			lim = limit(ctx)
		}
		var err error
		if sigs, err = checkCI(ctx, projects, read, lim); err != nil {
			sigs = firing(sigs)
		}
		if err == nil { // an error is not kept: the next round asks again, and only a failure that lasts FailRounds rounds is an alert
			last = time.Now()
		}
		return sigs, err
	}}
}

// checkCI reads every project once.
func checkCI(ctx context.Context, projects CIProjects, read CIReader, lim time.Duration) ([]Signal, error) {
	slugs, err := projects(ctx)
	if err != nil {
		return nil, err
	}
	var red, stuck []string
	var errs []error
	for _, slug := range slugs {
		r, err := read(ctx, slug)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", slug, err))
			continue
		}
		if r.Base.State == connector.CIRed {
			red = append(red, fmt.Sprintf("%s on %s (%s): %s", slug, r.Base.Branch, sha7(r.Base.SHA), runsIn(r.Base.Runs, connector.CIRed)))
		}
		if s := unfinished(r.Base.Runs, lim); s != "" {
			stuck = append(stuck, fmt.Sprintf("%s on %s (%s): %s", slug, r.Base.Branch, sha7(r.Base.SHA), s))
		}
	}
	sigs := []Signal{{Key: "ci.red", Firing: len(red) > 0}, {Key: "ci.stale", Firing: len(stuck) > 0}}
	if len(red) > 0 {
		sigs[0].Text = "The CI of the base branch is red: " + strings.Join(red, "; ") + "."
	}
	if len(stuck) > 0 {
		sigs[1].Text = fmt.Sprintf("A CI run has not finished for more than %s (the limit): %s. Is the runner up? Red builds would go unseen.", dur(lim.Seconds()), strings.Join(stuck, "; "))
	}
	return sigs, errors.Join(errs...)
}

// firing keeps the signals that fire.
func firing(in []Signal) []Signal {
	var out []Signal
	for _, s := range in {
		if s.Firing {
			out = append(out, s)
		}
	}
	return out
}

// runsIn names the runs in a state, each with its link.
func runsIn(runs []connector.CIRun, state string) string {
	var out []string
	for _, r := range runs {
		if r.State == state {
			out = append(out, strings.TrimSpace(r.Workflow+" "+r.URL))
		}
	}
	return strings.Join(out, ", ")
}

// unfinished names the pending runs that started more than lim ago; "" when there are none (a run with no start time is not judged).
func unfinished(runs []connector.CIRun, lim time.Duration) string {
	var out []string
	for _, r := range runs {
		t, err := time.Parse(time.RFC3339, r.Created)
		if r.State == connector.CIPending && err == nil && time.Since(t) > lim {
			out = append(out, fmt.Sprintf("%s pending for %s %s", r.Workflow, dur(time.Since(t).Seconds()), r.URL))
		}
	}
	return strings.Join(out, ", ")
}

func sha7(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}
