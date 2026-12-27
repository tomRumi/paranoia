// Package settings is the service behind the instance settings pages (design v3 §5): Limits (pause, build limits, run limits, the one-by-one limits, the never list), the config
// repository, Notifications and the Deputy-owner switch. Every rule a save is held to, the history row and the actor live here, so a button and the deputy-owner get the same checks
// and the same refusals. It imports the domain only: the store is behind domain/settings.UnitOfWork.
package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/settings"
)

// Service reads and saves the instance settings.
type Service struct {
	UoW settings.UnitOfWork
	// IsGitDir says whether path holds a .git directory this app can read (the config repository check looks at the disk).
	IsGitDir func(path string) bool
}

func needActor(by contract.ActorID) error {
	if by <= 0 {
		return contract.Refuse(400, "a change needs the actor who made it")
	}
	return nil
}

// put sets a row to v (as JSON) and records the change; every save of one value goes through here.
func put(ctx context.Context, r settings.Repos, by contract.ActorID, key string, v any, action, summary string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := r.Settings().Put(ctx, key, raw, int64(by)); err != nil {
		return err
	}
	return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: action, Summary: summary})
}

// SetPaused pauses the factory (no new container starts) or resumes it.
func (s *Service) SetPaused(ctx context.Context, by contract.ActorID, paused bool) error {
	if err := needActor(by); err != nil {
		return err
	}
	what := map[bool]string{true: "paused the factory: no new container starts", false: "resumed the factory"}[paused]
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		return put(ctx, r, by, config.Paused.Name, paused, "settings.paused", what)
	})
}

// SaveBuildLimits sets the limits every project image build runs under, by the one rule (BuildLimits.Check).
func (s *Service) SaveBuildLimits(ctx context.Context, by contract.ActorID, l settings.BuildLimits) error {
	if err := needActor(by); err != nil {
		return err
	}
	l.Memory = strings.ToLower(strings.TrimSpace(l.Memory))
	if err := l.Check(); err != nil {
		return contract.Refuse(422, "Not saved: %s.", err)
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		for _, w := range []struct {
			k string
			v any
		}{{config.ImageBuildMin.Name, l.Minutes}, {config.ImageBuildMemory.Name, l.Memory}, {config.ImageBuildCPUs.Name, l.CPUs}, {config.ImageBuildPids.Name, l.Pids}, {config.ImageBuildDisk.Name, l.DiskGiB}} {
			raw, err := json.Marshal(w.v)
			if err == nil {
				err = r.Settings().Put(ctx, w.k, raw, int64(by))
			}
			if err != nil {
				return err
			}
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "settings.image_build",
			Summary: fmt.Sprintf("set the image build limits: %d min, %s memory, %g cpus, %d processes, %d GiB disk", l.Minutes, l.Memory, l.CPUs, l.Pids, l.DiskGiB)})
	})
}

// SaveRunLimits sets the two limits an agent run has: minutes without a log line or tool call, and the horizon in hours.
func (s *Service) SaveRunLimits(ctx context.Context, by contract.ActorID, minutes, hours int) error {
	if err := needActor(by); err != nil {
		return err
	}
	if minutes < 1 || minutes > settings.MaxNoProgressMinutes || hours < 1 || hours > settings.MaxHorizonHours {
		return contract.Refuse(422, "Not saved: minutes without progress is a whole number from 1 to %d, the longest a run may take a whole number of hours from 1 to %d.", settings.MaxNoProgressMinutes, settings.MaxHorizonHours)
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		for _, w := range []struct {
			k string
			v int
		}{{config.NoProgressMin.Name, minutes}, {config.RunHorizonHours.Name, hours}} {
			raw, err := json.Marshal(w.v)
			if err == nil {
				err = r.Settings().Put(ctx, w.k, raw, int64(by))
			}
			if err != nil {
				return err
			}
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "settings.run_limits",
			Summary: fmt.Sprintf("set the run limits: no progress for %d minutes, horizon %d hours", minutes, hours)})
	})
}

// SaveLimit sets one row of settings.LimitRows: the key (only those rows), and the value as the page types it (a whole number from the row's Min to Max, or a list one per line).
// An unknown or empty key is refused before anything is written.
func (s *Service) SaveLimit(ctx context.Context, by contract.ActorID, key, value string) error {
	if err := needActor(by); err != nil {
		return err
	}
	var row *settings.LimitRow
	for i := range settings.LimitRows {
		if settings.LimitRows[i].Key == key {
			row = &settings.LimitRows[i]
		}
	}
	if row == nil {
		return contract.Refuse(400, "no such setting")
	}
	var v any
	text := strings.TrimSpace(value)
	if row.Max == 0 {
		l := []string{}
		for _, x := range strings.Split(text, "\n") {
			if x = strings.TrimSpace(x); x != "" {
				l = append(l, x)
			}
		}
		v, text = l, strings.Join(l, "; ")
	} else {
		n, err := strconv.Atoi(text)
		if err != nil || n < row.Min || n > row.Max {
			return contract.Refuse(422, "Not saved: %s is a whole number from %d to %d.", row.Label, row.Min, row.Max)
		}
		v = n
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		return put(ctx, r, by, row.Key, v, "settings."+row.Key, fmt.Sprintf("set %s: %s", row.Label, text))
	})
}

// AddNeverHost puts a host on the never list (setting egress_never_hosts: the hosts no run may ever reach). It must be a host name by the one rule (HostSyntax) and not on the list yet.
func (s *Service) AddNeverHost(ctx context.Context, by contract.ActorID, host string) error {
	host = strings.TrimSpace(host)
	if err := needActor(by); err != nil {
		return err
	}
	if !settings.HostSyntax(host) {
		return contract.Refuse(422, "Not saved: %q is not a host name (letters, digits, dots and dashes; a leading dot covers a domain; no port, no star, no slash).", host)
	}
	return s.changeNever(ctx, by, host, true)
}

// RemoveNeverHost takes a host off the never list. The hosts of the server's never-hosts file come back at each deploy.
func (s *Service) RemoveNeverHost(ctx context.Context, by contract.ActorID, host string) error {
	if err := needActor(by); err != nil {
		return err
	}
	return s.changeNever(ctx, by, strings.TrimSpace(host), false)
}

func (s *Service) changeNever(ctx context.Context, by contract.ActorID, host string, add bool) error {
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		var have []string
		raw, ok, err := r.Settings().Lock(ctx, config.EgressNeverHosts.Name)
		if err == nil && ok {
			err = json.Unmarshal(raw, &have)
		}
		if err != nil || !ok {
			return contract.Refuse(503, "Not saved: the never list (setting %s) cannot be read.", config.EgressNeverHosts.Name)
		}
		keep, found := []string{}, false
		for _, h := range have {
			if settings.SameHost(h, host) {
				found = true
				if !add {
					continue
				}
			}
			keep = append(keep, h)
		}
		switch {
		case add && found:
			return contract.Refuse(422, "%s is on the never list already.", host)
		case !add && !found:
			return contract.Refuse(422, "%s is not on the never list.", host)
		case add:
			keep = append(keep, host)
		}
		what := "removed " + host + " from the never list"
		if add {
			what = "added " + host + " to the never list"
		}
		return put(ctx, r, by, config.EgressNeverHosts.Name, keep, "settings.never_hosts", what)
	})
}

// SetConfigRepo sets the config repository: an absolute, clean path of a git working copy that is there.
func (s *Service) SetConfigRepo(ctx context.Context, by contract.ActorID, repo string) error {
	if err := needActor(by); err != nil {
		return err
	}
	if !filepath.IsAbs(repo) || filepath.Clean(repo) != repo {
		return contract.Refuse(422, "Not saved: %q is not an absolute path (like /srv/owner-config).", repo)
	}
	if s.IsGitDir == nil {
		return contract.Refuse(503, "Not saved: this instance cannot look at the disk.")
	}
	if !s.IsGitDir(repo) {
		return contract.Refuse(422, "Not saved: %s is not a git working copy this app can read (it has no .git directory).", repo)
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		return put(ctx, r, by, config.ConfigRepo.Name, repo, "settings.config_repo", "set the config repository to "+repo+": an export also commits there")
	})
}

// ClearConfigRepo clears the config repository: an export is a download only.
func (s *Service) ClearConfigRepo(ctx context.Context, by contract.ActorID) error {
	if err := needActor(by); err != nil {
		return err
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		if err := r.Settings().Delete(ctx, config.ConfigRepo.Name); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "settings.config_repo", Summary: "cleared the config repository: an export is a download only"})
	})
}

// SetUnattendedOAuth lets the deputy-owner check Done cards on its own (setting allow_unattended_oauth), or stops it.
func (s *Service) SetUnattendedOAuth(ctx context.Context, by contract.ActorID, on bool) error {
	if err := needActor(by); err != nil {
		return err
	}
	k := config.AllowUnattendedOAuth.Name
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		return put(ctx, r, by, k, on, "setting.saved", fmt.Sprintf("%s set to %v", k, on))
	})
}

// SetAlertLookHours sets how often the same open problem may wake the deputy-owner (setting alert_look_hours).
func (s *Service) SetAlertLookHours(ctx context.Context, by contract.ActorID, hours int) error {
	if err := needActor(by); err != nil {
		return err
	}
	if hours < config.AlertLookHoursMin || hours > config.AlertLookHoursMax {
		return contract.Refuse(422, "The hours between looks at one problem are %d to %d.", config.AlertLookHoursMin, config.AlertLookHoursMax)
	}
	k := config.AlertLookHours.Name
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		return put(ctx, r, by, k, hours, "setting.saved", fmt.Sprintf("%s set to %d", k, hours))
	})
}

// DeputyMay says whether the owner has delegated a class of actions to the deputy-owner (setting deputy_may_<class>). It is read at every call: no cache. A class that does not exist is
// an error; a missing row is off.
func (s *Service) DeputyMay(ctx context.Context, class string) (bool, error) {
	c, ok := config.DeputyClassByName(class)
	if !ok {
		return false, fmt.Errorf("there is no class of delegated actions named %q", class)
	}
	return config.Get(ctx, s.UoW.Read().Settings(), c.Key)
}

// Delegation is every class's switch, for the Deputy-owner page.
func (s *Service) Delegation(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	for _, c := range config.DeputyClasses {
		on, err := config.Get(ctx, s.UoW.Read().Settings(), c.Key)
		if err != nil {
			return nil, err
		}
		out[c.Name] = on
	}
	return out, nil
}

// SetDeputyMay turns a class of delegated actions on or off, with its history row. Only the owner's page calls it: the deputy-owner's gateway has no such action.
func (s *Service) SetDeputyMay(ctx context.Context, by contract.ActorID, class string, on bool) error {
	if err := needActor(by); err != nil {
		return err
	}
	c, ok := config.DeputyClassByName(class)
	if !ok {
		return contract.Refuse(400, "no such class of delegated actions")
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		what := map[bool]string{true: "delegated the %s actions to the deputy-owner", false: "took the %s actions back from the deputy-owner"}[on]
		return put(ctx, r, by, c.Key.Name, on, "settings.deputy_may", fmt.Sprintf(what, c.Name))
	})
}
