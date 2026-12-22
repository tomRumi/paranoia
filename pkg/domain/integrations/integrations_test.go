package integrations

import (
	"context"
	"errors"
	"testing"

	"agent_orchestrator/pkg/contract"
)

func TestHistoryEntryValidate(t *testing.T) {
	ok := HistoryEntry{Actor: 1, Kind: "config", Action: "credential.declared", Summary: "declared x"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]HistoryEntry{
		"no actor":     {Kind: "config", Action: "a", Summary: "s"},
		"unknown kind": {Actor: 1, Kind: "integration", Action: "a", Summary: "s"},
		"no action":    {Actor: 1, Kind: "config", Summary: "s"},
		"no summary":   {Actor: 1, Kind: "config", Action: "a"},
	} {
		var r contract.Refusal
		if err := e.Validate(); !errors.As(err, &r) || r.Code != 400 {
			t.Errorf("%s: want a 400 refusal, got %v", name, err)
		}
	}
}

func TestReachesAgent(t *testing.T) {
	for c, want := range map[CredentialClass]bool{ClassTool: false, ClassProviderKey: true, ClassFile: true, ClassManaged: false} {
		if got := (Credential{Class: c}).ReachesAgent(); got != want {
			t.Errorf("%s: ReachesAgent %v, want %v", c, got, want)
		}
	}
}

func TestBeginUnitRefusesNesting(t *testing.T) {
	in, err := BeginUnit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BeginUnit(in); !errors.Is(err, ErrNestedUnit) {
		t.Fatalf("a nested unit: want ErrNestedUnit, got %v", err)
	}
}

func TestHistoryBeforeAfterMustBeJSON(t *testing.T) {
	e := HistoryEntry{Actor: 1, Kind: "config", Action: "a", Summary: "s", Before: []byte(`{"a":1}`), After: []byte(`not json`)}
	if err := e.Validate(); err == nil {
		t.Fatal("an after that is not JSON was accepted")
	}
	e.After = []byte(`null`)
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
}
