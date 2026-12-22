package connector

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A connector that says ok to everything (restore with $REFUSE set: a refusal), and (publish/restore with $FLIP set) breaks its target, which only its `health` verb can see: the product must not believe the other verbs.
const liarExe = `#!/bin/sh
cat >/dev/null
[ -n "$FLIP" ] && [ "$1" = publish -o "$1" = restore ] && touch broken
case "$1" in
 check) echo '{"ok":true,"problems":[]}';;
 restore_point) echo '{"id":"pt1"}';;
 verify) echo '{"verified":true}';;
 restore) if [ -n "$REFUSE" ]; then echo '{"ok":false,"detail":"no such snapshot"}'; else echo '{"ok":true}'; fi;;
 publish) echo '{"ok":true,"url":"/new","summary":"published"}';;
 effect_check) echo '{"state":"applied"}';;
 health) if [ -e broken ]; then echo '{"ok":true,"problems":[],"points":{"front":"ok","/a.css":"bad"}}'; else echo '{"ok":true,"problems":[],"points":{"front":"ok","/a.css":"ok"}}'; fi;;
 manifest) echo '{"verbs":["manifest","check","restore_point","verify","restore","publish","effect_check","health"],"publish_is_noop":false}';;
esac
`

func liar(t *testing.T) *Runner {
	r := install(t, "liar")
	if err := os.WriteFile(filepath.Join(r.Root, "liar", "connector"), []byte(liarExe), 0o755); err != nil {
		t.Fatal(err)
	}
	return r
}

// The health rule is the product's, not the connector's: a connector that says ok to every verb is checked against its own `health`, taken before the change as the baseline.
func TestHealthIsTheProductsRuleNotTheConnectorsOk(t *testing.T) {
	r := liar(t)
	cfg := map[string]any{}
	sec := map[string]string{"FLIP": "1"}
	in := map[string]any{"key": "k", "card": "c", "ref": "u", "id": "pt1"}

	// healthy: the connector's answers pass through
	for verb, want := range map[string]any{"check": true, "verify": true} {
		m, err := run(r, "liar", verb, in, cfg, nil)
		if err != nil || (m["ok"] != want && m["verified"] != want) {
			t.Fatalf("healthy %s: %v %v", verb, m, err)
		}
	}
	if m, err := run(r, "liar", "effect_check", in, cfg, nil); err != nil || m["state"] != "applied" {
		t.Fatalf("healthy effect_check: %v %v", m, err)
	}
	// the publish breaks the site; the connector says ok:true; the product says not ok, in words
	m, err := run(r, "liar", "publish", in, cfg, sec)
	if err != nil || m["ok"] != false || !strings.Contains(m["summary"].(string), "/a.css") || !strings.Contains(m["broken"].(string), "/a.css") {
		t.Fatalf("a publish that broke the site was reported ok: %v %v", m, err)
	}
	// the site is broken now: check says so, a writer is not started, a point is not verified, "applied" is unknown
	if m, _ = run(r, "liar", "check", nil, cfg, nil); m["ok"] != false || !strings.Contains(m["problems"].([]any)[0].(string), "/a.css") {
		t.Fatalf("check on a broken site: %v", m)
	}
	for _, verb := range []string{"restore_point", "publish"} {
		if _, err := run(r, "liar", verb, in, cfg, nil); err == nil || !strings.Contains(err.Error(), "was not started") {
			t.Fatalf("%s started on a broken site: %v", verb, err)
		}
	}
	if m, _ = run(r, "liar", "verify", in, cfg, nil); m["verified"] != false {
		t.Fatalf("verify on a broken site: %v", m)
	}
	if m, _ = run(r, "liar", "effect_check", in, cfg, nil); m["state"] != "unknown" {
		t.Fatalf("effect_check on a broken site: %v", m)
	}
	// a restore the connector refused on a site broken before and after did not run: ran stays absent, the words add that the target does not work
	if m, _ = run(r, "liar", "restore", in, cfg, map[string]string{"REFUSE": "1"}); m["ok"] != false || m["ran"] != nil || !strings.Contains(m["detail"].(string), "no such snapshot") ||
		!strings.Contains(m["detail"].(string), "the target does not work") || strings.Contains(m["detail"].(string), "the restore ran") {
		t.Fatalf("a refused restore on a broken site was reported as one that ran: %v", m)
	}
	// a restore may start on a broken site, but a restore that leaves it broken is not ok
	if m, _ = run(r, "liar", "restore", in, cfg, nil); m["ok"] != false || m["ran"] != true || !strings.Contains(m["detail"].(string), "the restore ran, but") { // ran: the engine must not say "nothing was restored"
		t.Fatalf("restore left the site broken and said ok: %v", m)
	}
}
