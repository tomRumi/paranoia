package deputy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy"
)

// The owner confirms what they can read: Full is every argument, uncut, while Line (history, system line) is short.
func TestAProposalIsShownInFullAndOnlyTheHistoryLineIsCut(t *testing.T) {
	long := strings.Repeat("x", 2000)
	args, _ := json.Marshal(map[string]string{"text": long, "zz": "END-OF-ARGUMENTS"})
	p := deputy.Proposal{Source: deputy.SourceToolServer, Name: "crm", Tool: "send", Args: args}
	if f := p.Full(); !strings.Contains(f, long) || !strings.Contains(f, "END-OF-ARGUMENTS") || !strings.HasPrefix(f, "crm / send\n") {
		t.Errorf("Full is cut or lacks the tool: %d bytes", len(f))
	}
	if l := p.Line(); len(l) > 640 || strings.Contains(l, "END-OF-ARGUMENTS") {
		t.Errorf("Line is not short: %d bytes", len(l))
	}
}
