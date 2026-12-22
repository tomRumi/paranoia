package broker

import (
	"context"
	"strings"
	"testing"
)

// An instance with no memory service connected has no memory to remove, so a project's delete passes its memory step instead of stopping there for good (owner, 2026-12-17:
// Paranoia works without memory). A broker that should have memory but is not set up for it still refuses.
func TestTheMemoryStepOfADeleteIsNothingToDoWhereNoMemoryIsConnected(t *testing.T) {
	words, err := (&Admin{MemoryOff: true}).purgeMemory(context.Background(), "ao-p-demo")
	if err != nil || !strings.Contains(words, "no memory service") {
		t.Fatalf("no memory connected: %q, %v", words, err)
	}
	if _, err := (&Admin{}).purgeMemory(context.Background(), "ao-p-demo"); err == nil {
		t.Fatal("a broker with memory on but no provisioner must refuse")
	}
}
