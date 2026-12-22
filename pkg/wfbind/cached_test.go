package wfbind

import (
	"context"
	"errors"
	"testing"
	"time"

	"agent_orchestrator/pkg/connector"
)

type counting struct {
	n   int
	err error
}

func (c *counting) Installed(context.Context) ([]connector.Offered, error) {
	c.n++
	return []connector.Offered{{Name: "x"}}, c.err
}

// One listing serves the settings page, a save and the project page for the TTL; a failure is not remembered.
func TestCachedAsksTheBrokerOncePerTTLAndRemembersNoFailure(t *testing.T) {
	src := &counting{}
	c := &Cached{From: src, TTL: time.Hour}
	for i := 0; i < 3; i++ {
		if l, err := c.Installed(context.Background()); err != nil || len(l) != 1 {
			t.Fatal(l, err)
		}
	}
	if src.n != 1 {
		t.Errorf("asked %d times", src.n)
	}
	c = &Cached{From: &counting{err: errors.New("down")}, TTL: time.Hour}
	c.Installed(context.Background())
	c.From.(*counting).err = nil
	if l, err := c.Installed(context.Background()); err != nil || len(l) != 1 || c.From.(*counting).n != 2 {
		t.Errorf("a failure was remembered: %v %v", l, err)
	}
}
