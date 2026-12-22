package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/settings"
)

// notifyKeys are the instance rows of the Notifications page, in the order its history row names them.
var notifyKeys = []string{config.NtfyURL.Name, config.CIStaleHours.Name, config.CardSlowFactor.Name}

// text is a stored value as text: a JSON string as itself, anything else as written; "" for no row.
func text(raw []byte, ok bool) string {
	var s string
	if !ok {
		return ""
	}
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// SaveNotifications saves the signed-in owner's topic and the instance's ntfy address, CI age limit and slow-card factor, each checked, with one history row that keeps the old and
// the new values. An empty value removes its row (the default).
func (s *Service) SaveNotifications(ctx context.Context, by contract.ActorID, in settings.Notifications) error {
	if err := needActor(by); err != nil {
		return err
	}
	if err := in.Check(); err != nil {
		return err
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		old := settings.Notifications{}
		var err error
		if old.Topic, err = r.Users().NtfyTopic(ctx, int64(by)); err != nil {
			return err
		}
		cur := map[string]string{}
		for _, k := range notifyKeys {
			raw, ok, err := r.Settings().Lookup(ctx, k)
			if err != nil {
				return err
			}
			cur[k] = text(raw, ok)
		}
		old.URL, old.CIStaleHours, old.SlowFactor = cur[notifyKeys[0]], cur[notifyKeys[1]], cur[notifyKeys[2]]
		old.Muted, _ = config.Get(ctx, r.Settings(), config.NotifyMutedCauses) // a row that does not read is replaced by this save
		if err := r.Users().SetNtfyTopic(ctx, int64(by), in.Topic); err != nil {
			return err
		}
		if err := putMuted(ctx, r, by, in.Muted); err != nil {
			return err
		}
		for i, v := range []string{in.URL, in.CIStaleHours, in.SlowFactor} {
			if v == "" {
				err = r.Settings().Delete(ctx, notifyKeys[i])
			} else {
				var raw []byte
				if raw, err = json.Marshal(v); err == nil {
					err = r.Settings().Put(ctx, notifyKeys[i], raw, int64(by))
				}
			}
			if err != nil {
				return err
			}
		}
		in.Muted, _ = settings.MutedList(in.Muted) // checked above; kept once each, in the page's order
		if len(in.Muted) == 0 {
			in.Muted = nil
		}
		before, _ := json.Marshal(old)
		after, _ := json.Marshal(in)
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "notify.settings.saved", Link: "/settings/notifications", Before: before, After: after,
			Summary: fmt.Sprintf("notifications changed from topic %s, server %s, CI limit %s h, slow card %s x, muted: %s to topic %s, server %s, CI limit %s h, slow card %s x, muted: %s",
				dash(old.Topic), dash(old.URL), dash(old.CIStaleHours), dash(old.SlowFactor), dash(strings.Join(old.Muted, ", ")),
				dash(in.Topic), dash(in.URL), dash(in.CIStaleHours), dash(in.SlowFactor), dash(strings.Join(in.Muted, ", ")))})
	})
}

// putMuted saves the muted causes as one row, a JSON list of names in the page's order; none muted removes the row (everything pushes).
func putMuted(ctx context.Context, r settings.Repos, by contract.ActorID, names []string) error {
	list, err := settings.MutedList(names)
	if err != nil {
		return contract.Refuse(400, "Not saved: %s.", err)
	}
	if len(list) == 0 {
		return r.Settings().Delete(ctx, config.NotifyMutedCauses.Name)
	}
	raw, _ := json.Marshal(list)
	return r.Settings().Put(ctx, config.NotifyMutedCauses.Name, raw, int64(by))
}

// MutedCauses are the alert causes whose push to the phone is off, for the Notifications page.
func (s *Service) MutedCauses(ctx context.Context) ([]string, error) {
	return config.Get(ctx, s.UoW.Read().Settings(), config.NotifyMutedCauses)
}
