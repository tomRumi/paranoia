package integrations

import (
	"strings"
	"testing"
)

// Classify is the one table of what a holder can do without the object: a list membership is released, a required dependency needs a replacement of the object's kind, a hand-made
// connector can be neither, and a run that is going is no holder but a stop.
func TestClassifyHolders(t *testing.T) {
	use := func(k UseKind, n string) Use { return Use{Kind: k, Name: n, Href: "/" + n} }
	cases := []struct {
		obj        ObjectKind
		u          Use
		releasable bool
		needs      ObjectKind
	}{
		{ObjToolServer, use(UseEnvironment, "demo"), true, ""},
		{ObjToolServer, use(UseSlot, "target"), false, ObjToolServer},
		{ObjSkillSource, use(UseAgent, "engineer"), true, ""},
		{ObjSkillSource, use(UseProject, "demo"), true, ""},
		{ObjProvider, use(UseAgent, "engineer"), false, ObjModel},
		{ObjModel, use(UseAgent, "engineer"), false, ObjModel},
		{ObjCredential, use(UseEnvFile, "demo"), true, ""},
		{ObjCredential, use(UseProvider, "claude"), false, ObjCredential},
		{ObjCredential, use(UseCodeHost, "forgejo"), false, ObjCredential},
		{ObjCredential, use(UseToolServer, "site"), false, ObjCredential},
		{ObjCredential, use(UseSkillSource, "team"), false, ObjCredential},
		{ObjCodeHost, use(UseCodeHost, "demo"), false, ObjCodeHost},
	}
	if h := Classify(ObjModel, "x", []Use{use(UseArchivedAgent, "old")}).Holders[0]; h.Releasable || h.Needs != "" || !strings.Contains(h.Why, "archived") {
		t.Errorf("an archived agent: %+v", h)
	}
	for _, c := range cases {
		h := Classify(c.obj, "x", []Use{c.u}).Holders[0]
		if h.Releasable != c.releasable || h.Needs != c.needs || h.Why != "" {
			t.Errorf("%s held by %s: %+v", c.obj, c.u.Kind, h)
		}
	}
	h := Classify(ObjCredential, "x", []Use{use(UseConnector, "demo")}).Holders[0]
	if h.Releasable || h.Needs != "" || !strings.Contains(h.Why, "configured by hand") {
		t.Errorf("a hand-made connector: %+v", h)
	}
	r := Classify(ObjToolServer, "site", []Use{use(UseEnvironment, "demo"), use(UseSlot, "target"), use(UseLiveRun, "demo-3")})
	if len(r.Holders) != 2 || len(r.Live) != 1 || r.Live[0].Name != "demo-3" {
		t.Fatalf("the split: %+v", r)
	}
	err := r.Refuse(nil)
	cr, ok := err.(*CannotRemove)
	if !ok || cr.Code() != 409 || len(cr.Open) != 1 || cr.Open[0].Name != "target" || !strings.Contains(err.Error(), "run demo-3") || !strings.Contains(err.Error(), "needs another tool server") {
		t.Fatalf("refusal: %v", err)
	}
	if err := r.Refuse(Replacements{ObjToolServer: "other"}); err == nil || len(err.(*CannotRemove).Open) != 0 {
		t.Fatalf("a run that is going refuses whatever is picked: %v", err)
	}
	if got := r.Kinds(); len(got) != 1 || got[0] != ObjToolServer {
		t.Fatalf("the pickers: %v", got)
	}
	if err := Classify(ObjToolServer, "site", []Use{use(UseEnvironment, "demo")}).Refuse(nil); err != nil {
		t.Fatalf("a releasable holder refused: %v", err)
	}
}
