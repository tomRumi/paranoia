package ready

import "testing"

// The one never-list rule: a host is refused when it is a never host, covers one (a leading-dot domain above it) or sits under a never domain; case and a final dot do not
// matter; a neighbour that only shares a suffix is not a hit.
func TestNeverHitCoversBothWays(t *testing.T) {
	never := []string{"shop.example.org", ".secret.test."}
	for host, want := range map[string]bool{
		"shop.example.org": true, "SHOP.example.org.": true, ".example.org": true, ".shop.example.org": true,
		"a.secret.test": true, "secret.test": true, ".secret.test": true, ".test": true,
		"example.org": false, "myshop.example.org": false, "notsecret.test": false, "other.example.org": false,
	} {
		if _, hit := NeverHit(host, never); hit != want {
			t.Errorf("NeverHit(%q) = %v, want %v", host, hit, want)
		}
	}
}

// The one host-name rule (egress list, never list, seed, launcher): a port, a star, a slash, a space or a non-ASCII letter is not a host name; a leading dot is the only wildcard.
func TestHostSyntaxIsTheOneHostNameRule(t *testing.T) {
	for host, want := range map[string]bool{
		"example.org": true, ".example.org": true, "a-b.example.org.": true, "Example.ORG": true,
		"": false, "a b": false, "a/b": false, "a#b": false, "example.org:443": false, "*.example.org": false, "exämple.org": false,
	} {
		if got := HostSyntax(host); got != want {
			t.Errorf("HostSyntax(%q) = %v, want %v", host, got, want)
		}
	}
}

// An environment row never opens egress: a star that got into the stored list (past the form's HostSyntax) is dropped from the run's list; only the run's own row adds it (cmd/ao hostsOf).
func TestEgressHostsDropsAStarFromAnEnvRow(t *testing.T) {
	got, err := EgressHosts([]byte(`[{"host":"*","allowed_in":"both"},{"host":"a.test","allowed_in":"both"}]`), "rw", nil)
	if err != nil || len(got) != 1 || got[0] != "a.test" {
		t.Errorf("%v %v", got, err)
	}
}
