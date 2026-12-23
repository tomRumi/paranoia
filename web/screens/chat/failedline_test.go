package chat

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/chat"
)

// A turn that failed because the provider does not know the model links the provider's Models page in the thread.
func TestAFailedTurnLinksTheModelsPage(t *testing.T) {
	ms := Msgs([]chat.Message{{ID: 1, Role: "system", RunID: 41, Body: "The turn ended failed: " + blockfix.UnknownModel("claude-max", "claude-opus-9")}})
	body := string(Page(Templates(), ThreadVM{Agent: "deputy-owner", ChatID: 5, Key: "k", Msgs: ms}).Body)
	if !strings.Contains(body, `href="/integrations/providers/claude-max/models">Open the Models page</a>`) {
		t.Fatalf("no link to the Models page:\n%s", body)
	}
}
