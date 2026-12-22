package connector

import (
	"errors"
	"testing"
)

// The profiles: a manifest names one (none = site), and offers only that profile's verbs; the code profile's answers carry the proof the contract asks (R20).
func TestProfilesAndTheCodeAnswers(t *testing.T) {
	green := `{"state":"success","sha":"a1","url":"u","runs":[{"workflow":"smoke.yml","state":"success","url":"r"}]}`
	for _, c := range []struct {
		verb, out string
		ok        bool
	}{
		{"manifest", `{"verbs":["manifest","check","health"]}`, true}, // no profile: site
		{"manifest", `{"profile":"code","verbs":["manifest","health","branch_open","mr_open","ci_status","merge"]}`, true},
		{"manifest", `{"profile":"code","verbs":["manifest","publish"]}`, false}, // a site verb in the code profile
		{"manifest", `{"verbs":["manifest","merge"]}`, false},                    // a code verb in the site profile
		{"manifest", `{"profile":"film","verbs":["manifest"]}`, false},
		{"manifest", `{"profile":"code","verbs":["manifest"],"git":{"url":"https://h/o/r.git","base":"main","token_env":"FORGEJO_TOKEN"}}`, true},
		{"manifest", `{"profile":"code","verbs":["manifest"],"git":{"url":"file:///o/r.git","base":"main","token_env":"FORGEJO_TOKEN"}}`, false}, // git's own protocols are not a code host
		{"manifest", `{"profile":"code","verbs":["manifest"],"git":{"url":"https://h/o/r.git","base":"-x","token_env":"T"}}`, false},
		{"manifest", `{"verbs":["manifest"],"git":{"url":"https://h/o/r.git","base":"main","token_env":"T"}}`, false}, // a site connector has no repository
		{"branch_open", `{"branch":"card/A-1","sha":"a1","created":true}`, true},
		{"branch_open", `{"branch":"card/A-1"}`, false},
		{"mr_open", `{"number":3,"url":"u","sha":"a1"}`, true},
		{"mr_open", `{"number":"3","url":"u"}`, false},
		{"ci_status", green, true},
		{"ci_status", `{"state":"none","runs":[]}`, true},
		{"ci_status", `{"state":"success","sha":"a1","runs":[]}`, false}, // green with no run is no proof CI ran
		{"ci_status", `{"state":"success","sha":"a1","runs":[{"workflow":"w","state":"failure"}]}`, false},
		{"ci_status", `{"state":"green"}`, false},
		{"ci_runs", `{"base":{"branch":"main","state":"success","sha":"a1","url":"u","runs":[{"workflow":"smoke.yml","state":"success","url":"r"}]},"prs":[{"number":4,"url":"p","ci":{"state":"pending","sha":"b2","runs":[]}}],"more":0}`, true},
		{"ci_runs", `{"base":{"branch":"main","state":"none","sha":"a1","runs":[]},"prs":[]}`, true},
		{"ci_runs", `{"base":{"state":"success","sha":"a1","runs":[{"workflow":"w","state":"success"}]},"prs":[]}`, false}, // no branch named
		{"ci_runs", `{"base":{"branch":"main","state":"success","sha":"a1","runs":[]},"prs":[]}`, false},                   // green with no run is no proof
		{"ci_runs", `{"base":{"branch":"main","state":"none","sha":"a1","runs":[]},"prs":[{"number":0,"url":"p","ci":{"state":"none","runs":[]}}]}`, false},
		{"merge", `{"result":"merged","url":"u","sha":"a1","ci":` + green + `}`, true},
		{"merge", `{"result":"merged","url":"u","sha":"a1"}`, false},                                                                                    // merged without the green CI it was judged on
		{"merge", `{"result":"merged","already":true,"url":"u","sha":"a1","ci":{"state":"failure","runs":[{"workflow":"w","state":"failure"}]}}`, true}, // the owner's force merge: a fact
		{"merge", `{"result":"needs_owner","url":"u","ci":{"state":"pending","runs":[{"workflow":"w","state":"pending"}]}}`, false},                     // to the owner only once green (R20 a)
		{"merge", `{"result":"needs_owner","url":"u","ci":` + green + `}`, true},
		{"merge", `{"result":"ci_not_green","url":"u","ci":{"state":"pending","runs":[]}}`, true},
		{"merge", `{"result":"pending","url":"u","detail":"Forgejo is still checking whether pull request 1 can be merged."}`, true},
		{"merge", `{"result":"done","url":"u"}`, false},
		{"merge", `{"result":"refused"}`, false}, // no link
	} {
		err := Validate(c.verb, []byte(c.out))
		if (err == nil) != c.ok {
			t.Errorf("%s %s: got %v, want ok=%v", c.verb, c.out, err, c.ok)
		}
		if err != nil && !errors.Is(err, ErrAnswer) {
			t.Errorf("%s: %v is not ErrAnswer", c.verb, err)
		}
	}
	if !ValidVerb("merge") || !ValidVerb("publish") || ValidVerb("deploy") || InProfile("site", "merge") || !InProfile("code", "health") {
		t.Error("ValidVerb is any profile's verb, InProfile one profile's")
	}
	if _, err := request("p", "p", "merge", map[string]any{}); !errors.Is(err, ErrRequest) {
		t.Errorf("merge without a card: %v", err)
	}
}
