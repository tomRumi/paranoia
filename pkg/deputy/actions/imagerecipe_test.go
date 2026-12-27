package actions_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy/actions"
)

// A recipe that names a build host, a base image or a stack the saved one does not is a widening (the gateway's holds keep it for the owner's Do it); a change of the own part and
// a removal are not. With no saved recipe the comparison is with the default stack and no hosts or base images.
func TestARecipeThatTakesInSomethingNewWidens(t *testing.T) {
	saved := actions.ImageRecipe{Base: 2, Stack: "go", OwnPart: "RUN a\nRUN b", BuildHosts: []string{"proxy.example"}, BaseImages: []string{"docker.io/library/alpine"}}
	none := actions.ImageRecipe{Stack: "go"}
	for _, c := range []struct {
		name  string
		cur   actions.ImageRecipe
		next  actions.ImageRecipe
		widen []string // nil: no widening
		lines []string
	}{
		{"a new build host", saved, actions.ImageRecipe{Base: 2, Stack: "go", OwnPart: saved.OwnPart, BuildHosts: []string{"proxy.example", "cdn.example"}, BaseImages: saved.BaseImages},
			[]string{"build host cdn.example"}, []string{"Build host added: cdn.example"}},
		{"a new base image", saved, actions.ImageRecipe{Base: 2, Stack: "go", OwnPart: saved.OwnPart, BuildHosts: saved.BuildHosts, BaseImages: []string{"docker.io/library/alpine", "docker.io/library/debian"}},
			[]string{"base image docker.io/library/debian"}, []string{"Base image added: docker.io/library/debian"}},
		{"another stack", saved, actions.ImageRecipe{Base: 2, Stack: "node", OwnPart: saved.OwnPart, BuildHosts: saved.BuildHosts, BaseImages: saved.BaseImages},
			[]string{"stack node"}, []string{"Stack: the go stack becomes the node stack"}},
		{"the own part", saved, actions.ImageRecipe{Base: 2, Stack: "go", OwnPart: "RUN a\nRUN c", BuildHosts: saved.BuildHosts, BaseImages: saved.BaseImages},
			nil, []string{"Own part - RUN b", "Own part + RUN c"}},
		{"removals", saved, actions.ImageRecipe{Base: 2, Stack: "go", OwnPart: saved.OwnPart},
			nil, []string{"Build host removed: proxy.example", "Base image removed: docker.io/library/alpine"}},
		{"the same host written another way", saved, actions.ImageRecipe{Base: 2, Stack: "go", OwnPart: saved.OwnPart, BuildHosts: []string{"Proxy.Example."}, BaseImages: saved.BaseImages}, nil, nil},
		{"no saved recipe, the default stack", none, actions.ImageRecipe{Stack: "go", OwnPart: "RUN x"}, nil, []string{"Own part + RUN x"}},
		{"no saved recipe, a host", none, actions.ImageRecipe{Stack: "go", BuildHosts: []string{"cdn.example"}}, []string{"build host cdn.example"}, []string{"Build host added: cdn.example"}},
		{"no saved recipe, another stack", none, actions.ImageRecipe{Stack: "node"}, []string{"stack node"}, []string{"Stack: the go stack becomes the node stack"}},
	} {
		r := &rec{recipe: c.cur}
		g, _, _ := gateway(r, "environments")
		b, err := json.Marshal(map[string]any{"project": "shop", "recipe": c.next})
		if err != nil {
			t.Fatal(err)
		}
		w, err := g.Widening(context.Background(), "environments_build_image", b)
		if err != nil || (w == "") != (c.widen == nil) {
			t.Errorf("%s: widening %q %v", c.name, w, err)
		}
		for _, x := range c.widen {
			if !strings.Contains(w, x) {
				t.Errorf("%s: %q does not name %q", c.name, w, x)
			}
		}
		lines, err := g.Changes(context.Background(), "environments_build_image", b)
		if err != nil || len(lines) == 0 {
			t.Fatalf("%s: %q %v", c.name, lines, err)
		}
		for _, x := range c.lines {
			if !slices.Contains(lines, x) {
				t.Errorf("%s: no line %q in %q", c.name, x, lines)
			}
		}
		if slices.Contains(r.calls, "images.SaveAndBuild") {
			t.Errorf("%s: comparing saved the recipe", c.name)
		}
	}
}

// A recipe made over an older version than the saved one is not compared: the call is refused, and a proposal held before the save says so.
func TestAStaleRecipeIsRefusedInTheComparison(t *testing.T) {
	g, _, _ := gateway(&rec{recipe: actions.ImageRecipe{Base: 3, Stack: "go"}}, "environments")
	in := json.RawMessage(`{"project":"shop","recipe":{"Base":2,"Stack":"go"}}`)
	if _, err := g.Widening(context.Background(), "environments_build_image", in); err == nil || !strings.Contains(err.Error(), "version 3, not 2") {
		t.Errorf("widening over an old version: %v", err)
	}
	lines, err := g.Changes(context.Background(), "environments_build_image", in)
	if got := fmt.Sprint(lines); err != nil || !strings.Contains(got, "Do it will be refused") {
		t.Errorf("changes over an old version: %q %v", lines, err)
	}
}
