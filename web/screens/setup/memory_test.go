package setup_test

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/web/screens/setup"
	"github.com/jackc/pgx/v5/pgxpool"
)

type memoryBroker struct{ down bool }

func (b *memoryBroker) MemoryEnsure(context.Context, string, string) error {
	if b.down {
		return errors.New("the vault did not answer")
	}
	return nil
}
func (*memoryBroker) SecretExists(context.Context, string) (bool, error) { return true, nil }
func (*memoryBroker) WriteSecret(context.Context, string, string) error  { return nil }

// A new agent saved while its tokens cannot be made is saved all the same; its page says what is missing and one button makes it.
func TestANewAgentsPageMakesTheMemoryTokensASaveCouldNot(t *testing.T) {
	b := &memoryBroker{down: true}
	s := newSiteWith(t, func(pool *pgxpool.Pool, d *setup.Deps) {
		d.Memory = &provision.P{DB: pool, Admin: b, Mount: "agent_orchestrator"}
		if err := d.Memory.Servers(context.Background(), "http://127.0.0.1:1/mcp"); err != nil {
			t.Fatal(err)
		}
	})
	owner := s.client("boss")
	if _, body := s.get(owner, "/agents/new"); !strings.Contains(body, `maxlength="35"`) {
		t.Error("with a memory service the name field takes 35 characters")
	}
	code, refused := s.post(owner, "/agents/new", url.Values{"name": {"scout"}, "provider": {"anthropic-max"}, "model": {s.model("anthropic-max")}, "harness": {"claude"}, "instructions": {"Look."}})
	if code != 303 {
		t.Fatalf("the save stands although memory is down: %d %s", code, regexp.MustCompile(`Refused[^\n]{0,300}`).FindString(refused))
	}
	_, body := s.get(owner, "/agents/scout/config")
	if !strings.Contains(body, "A memory token is missing for scout: its own notebook") || !strings.Contains(body, `id="make-memory-tokens"`) {
		t.Fatal("the page does not say what is missing, with the button")
	}
	if code, body := s.post(owner, "/agents/scout/memory", nil); code != 502 || !strings.Contains(body, "did not answer") {
		t.Errorf("still down: %d", code)
	}
	b.down = false
	if code, _ := s.post(s.client("guest"), "/agents/scout/memory", nil); code != 403 {
		t.Errorf("a member made tokens: %d", code)
	}
	if code, _ := s.post(owner, "/agents/scout/memory", nil); code != 303 {
		t.Fatalf("the button: %d", code)
	}
	if _, body = s.get(owner, "/agents/scout/config"); strings.Contains(body, `id="memory-tokens"`) {
		t.Error("the page still says a token is missing")
	}
}
