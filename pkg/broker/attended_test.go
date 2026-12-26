package broker

import "testing"

// Which calls of an attended run are held: every call to a credentialed server, but the deputy-owner's own tools (held by tool class in their own code); on any other server (memory mount, browser,
// no credential) every call that changes something: a tool the owner has not classed read, and of a memory mount everything but recall.
func TestAnAttendedRunsCallsAreHeldOnlyWhereTheRuleSays(t *testing.T) {
	cred := &SecretRef{Name: "k"}
	memory := ServerGrant{Name: "project_memory", Cred: cred, Keeps: true}
	for _, c := range []struct {
		sg        ServerGrant
		tool      string
		ownerRead bool
		want      bool
	}{
		{ServerGrant{Name: "crm", Cred: cred}, "get", false, true},
		{ServerGrant{Name: "crm", Cred: cred}, "get", true, true}, // a credential is never used for a read either
		{ServerGrant{Name: "browser"}, "look", false, true},       // no credential: a write, or a read nobody classed, is held
		{ServerGrant{Name: "browser"}, "look", true, false},
		{ServerGrant{Name: deputyToolsServer, Cred: cred}, "act", false, false},
		{memory, "recall", true, false},
		{memory, "recall", false, true},
		{memory, "learn", true, true}, // classed read so that a read-only run may learn
		{memory, "retire", true, true},
	} {
		if got := c.sg.holdsAttended(c.tool, c.ownerRead); got != c.want {
			t.Errorf("%s.%s ownerRead=%v: held=%v, want %v", c.sg.Name, c.tool, c.ownerRead, got, c.want)
		}
	}
}
