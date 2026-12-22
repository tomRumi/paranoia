package alerts

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/broker"
)

type countingPhone struct{ asked int }

func (p *countingPhone) Notify(context.Context, string, string, int) error { return nil }
func (p *countingPhone) NotifyStatus(context.Context) (broker.NotifyStatus, error) {
	p.asked++
	return broker.NotifyStatus{Configured: true, Topic: "t"}, nil
}

// The fingerprint is polled by every open page: it reuses the broker's status (which reads the vault) for PhoneEvery, while a drawn page asks the broker each time.
func TestFingerprintDoesNotAskTheBrokerEachPoll(t *testing.T) {
	p := &countingPhone{}
	s := &S{Phone: p}
	for i := 0; i < 10; i++ {
		s.phoneCached(context.Background())
	}
	if p.asked != 1 {
		t.Fatalf("10 polls asked the broker %d times, want 1", p.asked)
	}
	s.phoneFresh(context.Background())
	if p.asked != 2 {
		t.Fatalf("a draw did not ask the broker: %d", p.asked)
	}
}
