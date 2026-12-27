package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/settings"
)

func imagePath(project string) string { return "/projects/" + project + "/environment/image" }

type imageBuildInput struct {
	Project string
	Recipe  ImageRecipe
}

// imageBuildAction saves a project's image recipe and builds it. A recipe that names a build host, a base image or a stack the saved one does not waits for the owner's Do it,
// whatever the switches say: it lets the build, and every run on the image, take something in that they could not before.
func imageBuildAction(s Services) Action {
	const c = "environments"
	a := act(c+"_build_image", c, "images.SaveAndBuild", "Save a project's image recipe as its next version and build it; an ok build becomes the project's image. The recipe replaces the saved one: read it first with environments_get_image and send it back edited, Base included. A recipe that names a build host, a base image or a stack the saved one does not waits for the owner's Do it. After 3 builds in a row without success the owner is next. The system project and the environment templates are refused.",
		`{"type":"object","properties":{"project":{"type":"string"},"recipe":{"type":"object","description":"field names as written here","properties":{"Base":{"type":"integer"},"Stack":{"type":"string","description":"empty: OwnPart is a whole Containerfile"},"OwnPart":{"type":"string"},"BuildHosts":{"type":"array","items":{"type":"string"}},"BaseImages":{"type":"array","items":{"type":"string"}},"Note":{"type":"string"}}}},"required":["project","recipe"]}`,
		func(in imageBuildInput) (Target, runFn) {
			return Target{Kind: KindEnvironment, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
				r, err := s.Images.SaveAndBuild(ctx, int64(by), in.Project, in.Recipe)
				if err != nil {
					return Done{}, err
				}
				sum := fmt.Sprintf("saved the image recipe of project %s as version %d and started build %d (%s)", in.Project, r.Version, r.Build, r.Status)
				if r.Problem != "" {
					sum = fmt.Sprintf("saved the image recipe of project %s as version %d, but no build of it runs: %s", in.Project, r.Version, r.Problem)
				}
				return Done{Summary: sum, Result: r, Path: imagePath(in.Project)}, nil
			}
		})
	a.Widens, a.Changes = imageRecipeChecks(s.Images)
	return a
}

// imageRecipeChecks are the action's Widens and Changes: both compare the proposed recipe with the saved one.
func imageRecipeChecks(images ImagesAPI) (func(context.Context, json.RawMessage) (string, error), func(context.Context, json.RawMessage) ([]string, error)) {
	// compare reads the input and the recipe it is saved over. As with a workflow save, the comparison holds only for the version the save is made over.
	compare := func(ctx context.Context, raw json.RawMessage) (imageBuildInput, ImageRecipe, error) {
		var in imageBuildInput
		if err := json.Unmarshal(raw, &in); err != nil {
			return in, ImageRecipe{}, err
		}
		st, err := images.Recipe(ctx, in.Project)
		if err == nil && st.Recipe.Base != in.Recipe.Base {
			err = contract.Refuse(409, "Not saved: the recipe of project %s is at version %d, not %d. Read it again (environments_get_image) and save over that.", in.Project, st.Recipe.Base, in.Recipe.Base)
		}
		return in, st.Recipe, err
	}
	widens := func(ctx context.Context, raw json.RawMessage) (string, error) {
		in, cur, err := compare(ctx, raw)
		if err != nil {
			return "", err
		}
		var w []string
		if in.Recipe.Stack != "" && in.Recipe.Stack != cur.Stack {
			w = append(w, "stack "+in.Recipe.Stack)
		}
		for _, h := range added(cur.BuildHosts, in.Recipe.BuildHosts) {
			w = append(w, "build host "+h)
		}
		for _, b := range added(cur.BaseImages, in.Recipe.BaseImages) {
			w = append(w, "base image "+b)
		}
		if len(w) == 0 {
			return "", nil
		}
		return "The image recipe of project " + in.Project + " would take in what it does not have now: " + strings.Join(w, "; ") + ".", nil
	}
	changes := func(ctx context.Context, raw json.RawMessage) ([]string, error) {
		in, cur, err := compare(ctx, raw)
		var stale contract.Refusal
		switch {
		case errors.As(err, &stale) && stale.Code == 409:
			return []string{"The recipe was saved again since this was proposed: Do it will be refused (" + stale.Text + ")"}, nil
		case err != nil:
			return nil, err
		}
		next := in.Recipe
		var d []string
		if next.Stack != cur.Stack {
			d = append(d, fmt.Sprintf("Stack: %s becomes %s", stackWords(cur.Stack), stackWords(next.Stack)))
		}
		for _, x := range []struct {
			what      string
			was, will []string
		}{{"Build host", cur.BuildHosts, next.BuildHosts}, {"Base image", cur.BaseImages, next.BaseImages}} {
			for _, v := range added(x.was, x.will) {
				d = append(d, x.what+" added: "+v)
			}
			for _, v := range added(x.will, x.was) {
				d = append(d, x.what+" removed: "+v)
			}
		}
		for _, l := range lineChanges(cur.OwnPart, next.OwnPart) {
			d = append(d, "Own part "+l)
		}
		if len(d) == 0 {
			return []string{"The recipe of project " + in.Project + " stays as it is and is built again."}, nil
		}
		return append([]string{"The image recipe of project " + in.Project + " would change, and be built:"}, d...), nil
	}
	return widens, changes
}

func stackWords(s string) string {
	if s == "" {
		return "a whole Containerfile"
	}
	return "the " + s + " stack"
}

// added is what next names that cur does not, read as the Image page reads a list: split at blanks and commas, one host whatever its case or trailing dot.
func added(cur, next []string) []string {
	split := func(l []string) []string {
		return strings.FieldsFunc(strings.Join(l, " "), func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' })
	}
	have := split(cur)
	var out []string
	for _, n := range split(next) {
		if !slices.ContainsFunc(have, func(h string) bool { return settings.SameHost(h, n) }) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// lineChanges is the lines taken out ("- ") and put in ("+ ") from was to is, in order; lines both keep are left out.
func lineChanges(was, is string) []string {
	lines := func(s string) []string {
		s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
	a, b := lines(was), lines(is)
	var out []string
	if len(a)*len(b) > 4_000_000 { // too long to match up: all of the old, then all of the new
		for _, l := range a {
			out = append(out, "- "+l)
		}
		for _, l := range b {
			out = append(out, "+ "+l)
		}
		return out
	}
	// common[i][j]: the longest run of lines a[i:] and b[j:] both keep in order
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case i < len(a) && (j == len(b) || common[i+1][j] >= common[i][j+1]):
			out, i = append(out, "- "+a[i]), i+1
		default:
			out, j = append(out, "+ "+b[j]), j+1
		}
	}
	return out
}
