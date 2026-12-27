// Package schedules is the service behind the deputy-owner's scheduled tasks: the list on Settings → Deputy-owner and the deputy-owner's own schedules_* actions both call it, so a
// button and the deputy-owner get the same checks, the same refusals and the same history row. It imports the domain only: the store is behind schedules.UnitOfWork. Firing is not here
// (pkg/schedule).
package schedules

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/schedules"
)

// Link is the page that lists the schedules.
const Link = "/settings/deputy#schedules"

// Service reads and changes the schedules.
type Service struct {
	UoW schedules.UnitOfWork
	Now func() time.Time // nil: the clock
	// Alerts closes the open alert of a removed schedule (the owner's alert store, pkg/ops). nil: none is closed.
	Alerts schedules.Alerts
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func needActor(by contract.ActorID) error {
	if by <= 0 {
		return contract.Refuse(400, "a change needs the actor who made it")
	}
	return nil
}

func refuse(err error) error {
	return contract.Refuse(422, "Not saved: %s.", err)
}

func record(ctx context.Context, r schedules.Repos, by contract.ActorID, action, summary string) error {
	return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: action, Summary: summary, Link: Link})
}

// List is the live schedules, by name.
func (s *Service) List(ctx context.Context) ([]schedules.Schedule, error) {
	return s.UoW.Read().Schedules().List(ctx)
}

// Create adds a schedule. A schedule that is on first runs at its first time after now, never at once.
func (s *Service) Create(ctx context.Context, by contract.ActorID, in schedules.Input) (int64, error) {
	if err := needActor(by); err != nil {
		return 0, err
	}
	spec, err := in.Check()
	if err != nil {
		return 0, refuse(err)
	}
	row := schedules.Schedule{Name: trim(in.Name), Prompt: trim(in.Prompt), Spec: spec.String(), Enabled: in.Enabled, NextRunAt: spec.Next(s.now()), CreatedBy: int64(by)}
	var id int64
	err = s.UoW.Do(ctx, func(ctx context.Context, r schedules.Repos) error {
		var err error
		if id, err = r.Schedules().Add(ctx, row); err != nil {
			return err
		}
		return record(ctx, r, by, "schedules.create", fmt.Sprintf("added the schedule %q: %s (UTC)%s", row.Name, row.Spec, offNote(row.Enabled)))
	})
	return id, err
}

// Update replaces a schedule's name, prompt, schedule and switch. Its next run is counted again only when the schedule text, or the switch (off to on), changed.
func (s *Service) Update(ctx context.Context, by contract.ActorID, id int64, in schedules.Input) error {
	if err := needActor(by); err != nil {
		return err
	}
	spec, err := in.Check()
	if err != nil {
		return refuse(err)
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r schedules.Repos) error {
		cur, err := r.Schedules().Lock(ctx, id)
		if err != nil {
			return err
		}
		if cur.Duty == schedules.DutyMemory { // what the app does itself is not said by this text
			in.Prompt = cur.Prompt
		}
		next := cur.NextRunAt
		if cur.Spec != spec.String() || (in.Enabled && !cur.Enabled) {
			next = spec.Next(s.now())
		}
		row := schedules.Schedule{ID: id, Name: trim(in.Name), Prompt: trim(in.Prompt), Spec: spec.String(), Enabled: in.Enabled, NextRunAt: next}
		if err := r.Schedules().Save(ctx, row); err != nil {
			return err
		}
		return record(ctx, r, by, "schedules.update", fmt.Sprintf("changed the schedule %q: %s (UTC)%s", row.Name, row.Spec, offNote(row.Enabled)))
	})
}

// SetEnabled switches a schedule on or off. Switched on, it runs next at its first time after now: the runs missed while it was off are not made up.
func (s *Service) SetEnabled(ctx context.Context, by contract.ActorID, id int64, on bool) error {
	if err := needActor(by); err != nil {
		return err
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r schedules.Repos) error {
		cur, err := r.Schedules().Lock(ctx, id)
		if err != nil {
			return err
		}
		if cur.Enabled == on {
			return nil
		}
		spec, err := schedules.ParseSpec(cur.Spec)
		if err != nil {
			return err
		}
		cur.Enabled = on
		if on {
			cur.NextRunAt = spec.Next(s.now())
		}
		if err := r.Schedules().Save(ctx, cur); err != nil {
			return err
		}
		action, word := "schedules.disable", "switched off"
		if on {
			action, word = "schedules.enable", "switched on"
		}
		return record(ctx, r, by, action, fmt.Sprintf("%s the schedule %q", word, cur.Name))
	})
}

// Remove ends a schedule and closes its own open alert, so none is left that nothing can clear. Its chats and the runs in them stay.
func (s *Service) Remove(ctx context.Context, by contract.ActorID, id int64) error {
	if err := needActor(by); err != nil {
		return err
	}
	var name string
	err := s.UoW.Do(ctx, func(ctx context.Context, r schedules.Repos) error {
		cur, err := r.Schedules().Lock(ctx, id)
		if err != nil {
			return err
		}
		name = cur.Name
		if err := r.Schedules().Remove(ctx, id); err != nil {
			return err
		}
		return record(ctx, r, by, "schedules.remove", fmt.Sprintf("removed the schedule %q (%s)", cur.Name, cur.Spec))
	})
	if err != nil || s.Alerts == nil {
		return err
	}
	if _, err := s.Alerts.ResolveBy(ctx, schedules.AlertKey(id), int64(by), fmt.Sprintf("the schedule %q was removed", name)); err != nil {
		return fmt.Errorf("the schedule %q is removed, but its alert could not be closed: %w", name, err)
	}
	return nil
}

func offNote(on bool) string {
	if on {
		return ""
	}
	return ", switched off"
}

func trim(s string) string { return strings.TrimSpace(s) }
