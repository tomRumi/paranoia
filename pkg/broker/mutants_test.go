package broker

import (
	"context"
	"strings"
	"testing"
)

// Tests for rules that were green when broken (slice 2 review, finding 9): each of these goes red when its rule is removed.

// Redaction (design 7): a secret value seen in text about to be stored is replaced. The agent puts the back end's own token in the arguments of a call; the row keeps no trace of it.
func TestAGatewayCredentialInACallsArgumentsIsNotStored(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("site")
	if _, err := callTool(t, cs, "get_page", map[string]any{"v": "the token is " + upstreamToken}); err != nil {
		t.Fatal(err)
	}
	args := w.q(`(SELECT string_agg(args_redacted::text, ' ') FROM ao.tool_calls WHERE run_id=$1 AND tool='get_page')`, w.runID)
	if strings.Contains(args, upstreamToken) || !strings.Contains(args, "[redacted]") {
		t.Fatalf("the stored arguments are %q: the credential must be replaced by [redacted]", args)
	}
}

// The credential a run uses at the back end depends on its mode and the server's strategy (design 6.4): a read-only run on a source_credential server holds the READ-ONLY
// credential, which is the real wall; every other combination holds the rw one, outside the container.
func TestTheGatewayUsesTheCredentialThatTheModeAndStrategyChoose(t *testing.T) {
	for _, c := range []struct{ mode, strategy, want string }{
		{"ro", "source_credential", upstreamROToken},
		{"ro", "gateway_allowlist", upstreamToken},
		{"rw", "source_credential", upstreamToken},
	} {
		w := newWorld(t, opts{mode: c.mode})
		w.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('ro-cred','agent_orchestrator/ci/ro','value')`)
		w.pool.Exec(context.Background(), `UPDATE ao.mcp_servers SET ro_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='ro-cred'), ro_strategy=$1`, c.strategy)
		w.serve()
		if _, err := callTool(t, w.session("site"), "get_page", map[string]any{}); err != nil {
			t.Fatalf("%s/%s: %v", c.mode, c.strategy, err)
		}
		if got, _ := w.up.bearer.Load().(string); got != "Bearer "+c.want {
			t.Errorf("a %s run on a %s server reached the back end with %q, want the credential %q", c.mode, c.strategy, got, c.want)
		}
	}
}

// The environment of a run (its provider key) is handed out for a start only while the grant lasts: after the run ended the broker refuses.
func TestRunEnvIsRefusedAfterTheGrantEnded(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	c, _ := w.admin(t, false)
	if code, _ := post(c, "/runenv/"+w.key, ""); code != 200 {
		t.Fatalf("control: a live grant got %d", code)
	}
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`, w.runID)
	if code, out := post(c, "/runenv/"+w.key, ""); code != 403 || strings.Contains(out, "ABCDEF123456") {
		t.Fatalf("after the run ended the key was handed out: %d %s", code, out)
	}
}
