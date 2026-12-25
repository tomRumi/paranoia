// Package imagebuild builds one image per project from a Containerfile the owner keeps on the project's page, behind the same egress wall as a run, and pins it (design-fn-image.md).
// The recipe and every build live in the database (migration 0680); the build runs in a builder container whose only network is the build's wall, detached in a user unit so an
// app restart does not lose it. Pinned is the one place the pin is read.
//
// The fence is structural, not parsed: the owner DECLARES the base images (CheckBases), the box pulls exactly those into a store of the build's own, and the builder container sees
// only that store and only the wall's network, building with --pull=never. A recipe that names anything else fails inside the builder; a RUN that asks for the host's network gets
// the builder's, which is the wall (spike 2026-11-12, design-fn-image.md). CheckContainerfile below only gives early words.
package imagebuild

import (
	"agent_orchestrator/pkg/cut"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"agent_orchestrator/pkg/launcher"
)

// baseRef is a declared base: <registry host>/<path>@sha256:<64 hex>. The host must be a registry name (a dot in it, an optional port), so a transport (oci-archive:, dir:,
// docker-archive:, docker://), a bare name that podman would resolve through its search list, and localhost/ (an image already on the box: another project's) never match.
var baseRef = regexp.MustCompile(`^([a-z0-9-]+(\.[a-z0-9-]+)+)(:[0-9]{1,5})?/[a-z0-9._-]+(/[a-z0-9._-]+)*@sha256:[a-f0-9]{64}$`)

// CheckBases is the rule for the declared base images, the only images a build can start from or copy out of: each is a digest reference on a registry (baseRef), and its
// registry host passes CheckHosts (the never list, the same rule as a run's egress list), because the box pulls it over its own network.
func CheckBases(bases, never []string) error {
	if len(bases) == 0 {
		return fmt.Errorf("no base image is declared: name each image the recipe starts FROM or copies --from, as host/path@sha256:<64 hex>")
	}
	var hosts []string
	for _, b := range bases {
		m := baseRef.FindStringSubmatch(b)
		if m == nil || m[1] == "localhost" {
			return fmt.Errorf("base %q is not a registry image named by digest (host/path@sha256:<64 hex>; no transport, no localhost)", b)
		}
		hosts = append(hosts, m[1])
	}
	return launcher.CheckHosts(hosts, never)
}

// CheckContainerfile gives the owner early words about a recipe: a FROM or COPY --from that is neither a declared base nor an earlier stage, ADD, flags on RUN and FROM. It is NOT
// the boundary (the builder parses the file its own way; what holds is the declared bases, --pull=never and the wall, see the package comment); do not grow it into one.
func CheckContainerfile(text string, bases []string) error { return checkRecipe(text, bases, nil) }

// checkRecipe is CheckContainerfile with stages that stand before the text (a stack's, CheckPart).
func checkRecipe(text string, bases, earlier []string) error {
	var probs []string
	stages := map[string]bool{}
	for _, s := range earlier {
		stages[s] = true
	}
	n, froms := 0, 0
	for _, in := range instructions(text) {
		f := strings.Fields(in.text)
		op := strings.ToUpper(f[0])
		args := f[1:]
		bad := func(why string) { probs = append(probs, fmt.Sprintf("line %d: %s %s", in.line, short(in.text), why)) }
		switch op {
		case "FROM":
			if len(args) == 0 {
				bad("names no image")
				continue
			}
			if strings.HasPrefix(args[0], "--") {
				bad("has a flag; a build's FROM takes none")
				continue
			}
			if img := args[0]; !stages[strings.ToLower(img)] && !slices.Contains(bases, img) {
				bad("is not one of the declared base images")
			}
			if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
				stages[strings.ToLower(args[2])] = true
			}
			stages[fmt.Sprint(n)] = true
			n++
			froms++
		case "COPY":
			for _, a := range args {
				if v, ok := strings.CutPrefix(a, "--from="); ok && !stages[strings.ToLower(v)] && !slices.Contains(bases, v) {
					bad("copies from an image that is not a declared base, or from a stage not defined above")
				}
			}
		case "ADD":
			bad("is not supported: use COPY --from=<a declared base> or a RUN that fetches through the proxy")
		case "RUN":
			if len(args) > 0 && strings.HasPrefix(args[0], "--") {
				bad("has a flag; the build's network and mounts are the app's, not the recipe's")
			}
		}
	}
	if froms == 0 {
		probs = append(probs, "no FROM: the recipe names no base image")
	}
	if len(probs) > 0 {
		return fmt.Errorf("%s", strings.Join(probs, "; "))
	}
	return nil
}

type instruction struct {
	line int
	text string
}

// instructions joins continued lines (a trailing backslash) and drops comments and blank lines; each instruction keeps the line it starts on.
func instructions(text string) []instruction {
	var out []instruction
	var cur strings.Builder
	start := 0
	for i, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if cur.Len() == 0 && (t == "" || strings.HasPrefix(t, "#")) {
			continue
		}
		if cur.Len() == 0 {
			start = i + 1
		} else if strings.HasPrefix(t, "#") { // a comment inside a continued instruction is dropped, as the builder does
			continue
		}
		if s, ok := strings.CutSuffix(t, "\\"); ok {
			cur.WriteString(s + " ")
			continue
		}
		cur.WriteString(t)
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, instruction{start, s})
		}
		cur.Reset()
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, instruction{start, s})
	}
	return out
}

func short(s string) string {
	if len(s) > 60 {
		return cut.At(s, 60) + "..."
	}
	return s
}

// ParseHosts reads the build hosts (or the base images) as the owner typed them: separated by spaces, commas or lines, lower case, no trailing dot, each once, in the order given.
func ParseHosts(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		h = strings.TrimSuffix(strings.ToLower(h), ".")
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}
