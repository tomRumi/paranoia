package image

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/web/core"
)

// The page and the build page render with real values (no database needed): the log polls while the build runs and stops when it has ended.
func TestThePagesRender(t *testing.T) {
	tpl := template.Must(template.New("").Funcs(core.Funcs()).Parse(pageTpl))
	now := time.Now()
	var b bytes.Buffer
	if err := tpl.ExecuteTemplate(&b, "page", map[string]any{"Slug": "demo", "CanEdit": true, "CanBuild": true, "File": imagebuild.EmptyPart, "Hosts": "a", "Pinned": true,
		"Pin":      imagebuild.Pin{BuildID: 3, Ref: "localhost/ao-project-demo", Digest: "sha256:x", Browser: true, Tools: []string{"playwright"}},
		"Versions": []imagebuild.Version{{Version: 2, By: "boss", At: now, Hosts: []string{"a"}}}, "Builds": []imagebuild.Build{{ID: 3, Version: 2, Status: "ok", Pinned: true, Started: now}, {ID: 4, Version: 2, Status: "failed", Reason: "exit 1", Started: now}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "localhost/ao-project-demo@sha256:x") || !strings.Contains(b.String(), "exit 1") {
		t.Fatal(b.String())
	}
	for status, polls := range map[string]bool{"running": true, "ok": false, "failed": false} {
		b.Reset()
		if err := tpl.ExecuteTemplate(&b, "build", map[string]any{"Slug": "demo", "Self": "/p", "Log": "STEP 1/2 <x>", "B": imagebuild.Build{ID: 4, Status: status}}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), `hx-trigger="every 2s"`) != polls || !strings.Contains(b.String(), "STEP 1/2 &lt;x&gt;") {
			t.Fatalf("%s: %s", status, b.String())
		}
	}
}

// The Image page offers the shipped stacks under "Start from", shows the picked stack's text, and says when the pinned build's stack is older than this release's.
func TestThePageOffersTheStacks(t *testing.T) {
	tpl := template.Must(template.New("").Funcs(core.Funcs()).Parse(pageTpl))
	stacks, err := imagebuild.Stacks()
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range []bool{false, true} {
		var b bytes.Buffer
		if err := tpl.ExecuteTemplate(&b, "page", map[string]any{"Slug": "demo", "CanEdit": true, "CanBuild": true, "Stack": "browser", "Stacks": stacks, "File": imagebuild.EmptyPart,
			"Pinned": true, "StackChanged": changed, "Pin": imagebuild.Pin{BuildID: 3, Ref: "localhost/ao-project-demo", Digest: "sha256:x", Stack: "browser", StackSHA: "old"}}); err != nil {
			t.Fatal(err)
		}
		h := b.String()
		for _, want := range []string{`<option value="runtime">the runtime stack`, `<option value="browser" selected>the browser stack`, `<option value="">my own recipe`, `id="stack-text"`, "@playwright/mcp@0.0.83"} {
			if !strings.Contains(h, want) {
				t.Errorf("the page lacks %q", want)
			}
		}
		if strings.Contains(h, "Stack browser changed with this release: Build to use it") != changed {
			t.Errorf("changed=%v, but the note is %v", changed, !changed)
		}
	}
}

// The pinned box says what the env's image was found to hold, read from the image itself: not checked (with Check), what it lacks by name, or that it has what is needed.
func TestThePageSaysWhatTheImageHolds(t *testing.T) {
	tpl := template.Must(template.New("").Funcs(core.Funcs()).Parse(pageTpl))
	for want, st := range map[string]imagebuild.ImageState{
		"not checked":                 {Ref: "localhost/ao-env", Unchecked: []string{"bash"}},
		"lacks bash, jq":              {Ref: "alpine", Checked: &imagebuild.Checked{Probed: []string{"bash", "jq"}, Missing: []string{"bash", "jq"}}, Missing: []string{"bash", "jq"}},
		"has what the harnesses need": {Ref: "debian", Checked: &imagebuild.Checked{Probed: []string{"bash", "jq"}, At: time.Now()}},
	} {
		var b bytes.Buffer
		if err := tpl.ExecuteTemplate(&b, "page", map[string]any{"Slug": "demo", "CanEdit": true, "CanCheck": true, "Image": st, "File": imagebuild.EmptyPart}); err != nil {
			t.Fatal(err)
		}
		if h := b.String(); !strings.Contains(h, want) || !strings.Contains(h, `id="check-image"`) {
			t.Errorf("%s: the page lacks it or the Check button", want)
		}
	}
}
