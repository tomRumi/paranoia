package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// The health rule (design 4.6, the `health` verb). A connector's own "ok" is not trusted for whether the outside system still WORKS after a change. The product asks the connector's
// `health` verb (the connector knows its target; the product knows none), records the answer before a change as the target's baseline, asks again after, and compares (Health, Judge):
//
//	check          the target works now, else ok:false (problems say what); the input may list "touched" pages/things that health must look at too
//	restore_point  refused, and not asked of the connector, while the target does not work (a point of a broken target is not a way back); after it the target must still work
//	verify         verified:false while the target does not work
//	restore        may start on a broken target (it can be the cure); after it health must be ok, else ok:false, ran:true saying the restore ran and the target is broken
//	publish        refused while the target does not work; after it health (with the thing it returns as "url", and any "touched") must be ok and nothing that was ok in the baseline may
//	               have stopped: else ok:false saying the publish ran and the target is broken (restore the point)
//	effect_check   "applied" while the target does not work becomes "unknown"
//
// Every connector answers `health` (a connector with nothing to look at answers ok); a connector that does not is refused in words, never skipped.
// The rule is the site profile's. A code verb (code.go) is run as it is: its change is to a branch, and the connector itself reads the host after it (merge says the base's commit),
// while whether the code still works is the CI result that merge waits for. A call in ProviderWork is to a model provider module (design M3 §4.1): its `check` shares the site
// profile's name and answer shape, but there is no target to keep working and no `health` verb, so it is run as it is.
func (r *Runner) guarded(ctx context.Context, name, slug, verb string, in any, config map[string]any, secrets map[string]string) ([]byte, error) {
	if slug == ProviderWork && !InProfile("provider", verb) { // ProviderWork means a provider module's call: no other profile's verb runs there, unguarded
		return nil, fmt.Errorf("%w: %s is not a verb of a provider module, the only connector called in %s", ErrRequest, verb, ProviderWork)
	}
	if verb == "manifest" || verb == "health" || !InProfile("site", verb) || slug == ProviderWork {
		return r.run(ctx, name, slug, verb, in, config, secrets)
	}
	if _, err := request(name, slug, verb, in); err != nil { // a request the contract refuses starts nothing, health included
		return nil, err
	}
	var pages []string
	if m, ok := in.(map[string]any); ok && verb == "check" { // the engine's own look after a publish names the pages the publish touched
		pages = append(pages, stringsOf(m["touched"])...)
	}
	look := func(extra ...string) (Health, error) {
		b, err := r.run(ctx, name, slug, "health", map[string]any{"touched": append(append([]string{}, pages...), extra...)}, config, secrets)
		if err != nil {
			return Health{}, fmt.Errorf("the connector's health could not be asked, so the target is not known to work: %w", err)
		}
		return ParseHealth(b)
	}
	var before Health
	switch verb {
	case "restore_point", "restore", "publish":
		var err error
		if before, err = look(); err != nil {
			return nil, err
		}
		if before.Bad() && verb != "restore" {
			return nil, fmt.Errorf("the %s was not started: %s. Nothing was written", verb, before.Words())
		}
	}
	out, err := r.run(ctx, name, slug, verb, in, config, secrets)
	if err != nil {
		return out, err
	}
	var m map[string]any
	if json.Unmarshal(out, &m) != nil {
		return out, nil
	}
	var extra []string
	if verb == "publish" {
		if u, _ := m["url"].(string); u != "" {
			extra = append(extra, u)
		}
		extra = append(extra, stringsOf(m["touched"])...)
	}
	after, err := look(extra...)
	if err != nil {
		return nil, err
	}
	words := Judge(before, after)
	if !after.Bad() && words == "" {
		return out, nil // the connector's own answer, untouched
	}
	if err := amend(verb, m, words); err != nil {
		return nil, err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := Validate(verb, b); err != nil {
		return nil, err
	}
	return b, nil
}

// amend writes into the connector's answer m that the target does not work after verb (words: Judge's), in the shape each verb's reader takes.
func amend(verb string, m map[string]any, words string) error {
	switch verb {
	case "check":
		m["ok"] = false
		m["problems"] = append(stringsOf(m["problems"]), words)
	case "verify":
		m["verified"] = false
		m["detail"] = joinWords(m["detail"], words)
	case "restore_point":
		return fmt.Errorf("the restore point was taken but %s; it is not accepted", words)
	case "restore":
		if m["ok"] == true { // the connector says it restored: it RAN, and the target does not work after it; the engine reads ran (ok:false alone is a refusal: nothing restored)
			m["ran"] = true
			m["detail"] = joinWords(m["detail"], "the restore ran, but "+words)
		} else { // the connector's own ok:false: ran stays as it gave it (a refusal on a broken target did not run)
			m["detail"] = joinWords(m["detail"], "the target does not work: "+words)
		}
		m["ok"] = false
	case "publish":
		m["ok"] = false
		m["broken"] = words // the publish RAN; the engine reads this (not ok:false alone, which is a refusal) and asks the owner restore or keep
		m["summary"] = joinWords(m["summary"], "the publish ran, but "+words+". The target needs the restore point")
	case "effect_check":
		if m["state"] == "applied" {
			m["state"] = "unknown"
			m["detail"] = joinWords(m["detail"], words)
		}
	}
	return nil
}

func stringsOf(v any) []string {
	var out []string
	if arr, ok := v.([]any); ok {
		for _, x := range arr {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func joinWords(old any, add string) string {
	if s, _ := old.(string); strings.TrimSpace(s) != "" {
		return s + "; " + add
	}
	return add
}
