package broker

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/integrations"
)

// What a run's container holds, told apart (slice 10): the subscription token as environment, and tool credentials as files. Open web may be accepted by the owner for the token alone;
// a credential file is never exposed, and an API or bearer key the broker holds is not in the container at all.
func TestAGrantTellsTheTokenFromCredentialFilesAndFromABrokerHeldKey(t *testing.T) {
	ref := &SecretRef{Name: "k", Mount: "m", Path: "p", Field: "f"}
	for _, c := range []struct {
		name                string
		g                   Grant
		holds, token, files bool
	}{
		{"nothing", Grant{}, false, false, false},
		{"the subscription token as environment", Grant{Provider: ProviderGrant{Key: ref, EnvName: "CLAUDE_CODE_OAUTH_TOKEN"}}, true, true, false},
		{"a key the broker holds", Grant{Provider: ProviderGrant{Key: ref, EnvName: "ANTHROPIC_API_KEY", Proxied: true}}, false, false, false},
		{"a tool credential as a file", Grant{Files: []FileGrant{{File: "t", Ref: ref}}}, true, false, true},
		{"both", Grant{Provider: ProviderGrant{Key: ref, EnvName: "X"}, Files: []FileGrant{{File: "t", Ref: ref}}}, true, true, true},
	} {
		if got := c.g.HoldsSecrets(); got != c.holds {
			t.Errorf("%s: HoldsSecrets %v, want %v", c.name, got, c.holds)
		}
		if got := c.g.HoldsToken(); got != c.token {
			t.Errorf("%s: HoldsToken %v, want %v", c.name, got, c.token)
		}
		if got := c.g.HoldsCredentialFiles(); got != c.files {
			t.Errorf("%s: HoldsCredentialFiles %v, want %v", c.name, got, c.files)
		}
	}
}

// What a model provider's page says about a sign-in is what the grant does with it: the two lines of providerGrant that decide, and the words of each kind.
func TestTheWordsOfASignInSayWhatTheGrantDoesWithIt(t *testing.T) {
	ref := &SecretRef{Name: "k", Mount: "m", Path: "p", Field: "f"}
	for _, a := range []integrations.AuthKind{integrations.AuthAnthropicOAuth, integrations.AuthAnthropicKey, integrations.AuthBearer} {
		g := Grant{Provider: ProviderGrant{Key: ref, EnvName: integrations.EnvVarFor(a), Proxied: integrations.KeyViaBroker(a, true)}}
		words := integrations.AuthOption{Kind: a}.KeyWords()
		if g.HoldsToken() != integrations.TokenInContainer(a) {
			t.Errorf("%s: the grant holds the token %v, TokenInContainer says %v", a, g.HoldsToken(), integrations.TokenInContainer(a))
		}
		readable, held := strings.Contains(words, "The agent can read it"), strings.Contains(words, "cannot read the key") && strings.Contains(words, "placeholder")
		if readable != g.HoldsToken() || held == g.HoldsToken() {
			t.Errorf("%s: the run holds it in its container: %v, but the page says %q", a, g.HoldsToken(), words)
		}
	}
	if integrations.TokenInContainer(integrations.AuthNone) {
		t.Error("a provider with no key puts no token into the container")
	}
}
