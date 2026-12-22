package image

import (
	"bytes"
	"errors"
	"html/template"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/web/core"
)

// Journey 3, step 3.7: pressing Check on an image Podman cannot read answered with Podman's own error. The owner reads what happened and what to do, with a link to the field that fixes it.
func TestACheckThatCannotRunIsRefusedInPlainWords(t *testing.T) {
	raw := errors.New(`exit status 125: Error: parsing reference "docker.io/library/alpine@sha256:abc@sha256:abc": invalid reference format`)
	w := checkRefusal(raw)
	for _, bad := range []string{"exit status", "parsing reference", "sha256", "125"} {
		if strings.Contains(w.Words, bad) {
			t.Errorf("the refusal still shows %q: %q", bad, w.Words)
		}
	}
	if !strings.Contains(w.Words, "Pin") || w.Href == "" || w.Label == "" {
		t.Errorf("the refusal does not say what to do and link to it: %+v", w)
	}
	if o := checkRefusal(errors.New("the environment's image has no digest recorded")); !strings.Contains(strings.ToLower(o.Words), "no image") && !strings.Contains(strings.ToLower(o.Words), "not pinned") {
		t.Errorf("an environment with no pinned image: %+v", o)
	}
}

// The page leads with what the owner needs (the pinned image, Check, an image on this box) and keeps the builder's words (Containerfile, stack, FROM, base images, build hosts) behind
// an "Advanced" disclosure; a refusal links to its fix.
func TestTheImagePageKeepsBuilderTermsBehindAdvanced(t *testing.T) {
	tpl := template.Must(template.New("").Funcs(core.Funcs()).Parse(pageTpl))
	stacks, err := imagebuild.Stacks()
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := tpl.ExecuteTemplate(&b, "page", map[string]any{"Slug": "demo", "CanEdit": true, "CanBuild": true, "CanCheck": true, "Stack": "runtime", "Stacks": stacks, "File": imagebuild.EmptyPart,
		"Image": imagebuild.ImageState{Ref: "localhost/x"}, "Refusal": "The image could not be checked.", "RefusalHref": "#image-on-box", "RefusalLabel": "Pin an image on this box"}); err != nil {
		t.Fatal(err)
	}
	h := b.String()
	i := strings.Index(h, `id="image-advanced"`)
	if i < 0 {
		t.Fatalf("no Advanced disclosure:\n%s", h)
	}
	if !regexp.MustCompile(`<details[^>]*id="image-advanced"[^>]*>\s*<summary[^>]*>Advanced`).MatchString(h) {
		t.Errorf("the disclosure is not a details with an Advanced summary")
	}
	before := regexp.MustCompile(`(?s)<[^>]+>`).ReplaceAllString(h[:i], " ")
	for _, term := range []string{"Containerfile", "FROM", "stack", "Base images", "Build hosts"} {
		if strings.Contains(before, term) {
			t.Errorf("the builder term %q is outside Advanced", term)
		}
	}
	if !strings.Contains(h[i:], "Containerfile") || !strings.Contains(h[i:], `id="save-image"`) {
		t.Errorf("the recipe is not inside Advanced")
	}
	if !strings.Contains(h, `id="refusal"`) || !strings.Contains(h, `href="#image-on-box"`) || !strings.Contains(h, "Pin an image on this box") {
		t.Errorf("the refusal has no link to its fix")
	}
}
