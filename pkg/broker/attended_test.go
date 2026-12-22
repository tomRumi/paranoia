package broker

import "testing"

// Which calls of an attended run are held: every call to a credentialed server, but the deputy-owner's own tools (held by tool class in their own code); on any other server (memory mount, browser,
// no credential) every tool the owner has not classed read.
func TestAnAttendedRunsCallsAreHeldOnlyWhereTheRuleSays(t *testing.T) {
	cred := &SecretRef{Name: "k"}
	for _, c := range []struct {
		sg        ServerGrant
		ownerRead bool
		want      bool
	}{
		{ServerGrant{Name: "crm", Cred: cred}, false, true},
		{ServerGrant{Name: "crm", Cred: cred}, true, true}, // a credential is never used for a read either
		{ServerGrant{Name: "browser"}, false, true},        // no credential: a write, or a read nobody classed, is held
		{ServerGrant{Name: "browser"}, true, false},
		{ServerGrant{Name: deputyToolsServer, Cred: cred}, false, false},
		{ServerGrant{Name: "project_memory", Cred: cred, Keeps: true}, true, false},
		{ServerGrant{Name: "project_memory", Cred: cred, Keeps: true}, false, true},
	} {
		if got := c.sg.holdsAttended(c.ownerRead); got != c.want {
			t.Errorf("%s ownerRead=%v: held=%v, want %v", c.sg.Name, c.ownerRead, got, c.want)
		}
	}
}
