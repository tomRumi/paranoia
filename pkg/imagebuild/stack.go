package imagebuild

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"agent_orchestrator/images"
	"agent_orchestrator/pkg/store"
)

// A Stack is a shipped recipe for the stage a project's image starts from (design v3 M4 §7): images/stacks/<name>/Containerfile, whose last stage is named <name>, and
// images/stacks/<name>/hosts, the hosts its RUN steps fetch from. A stack whose first FROM names another stack is built on it: the other's text comes first. Its base images
// are the registry digests its text names (ops/pins.txt; a test holds them equal), so a stacked recipe declares only the bases of its own part. The release is the only
// writer; a newer release with other text is a newer stack (SHA), and nothing is rebuilt by itself: the Image page says so and the owner presses Build.
type Stack struct {
	Name  string
	Text  string   // the whole stack, its parents first
	Hosts []string // its own and its parents' build hosts
	Bases []string // the registry images its text names
	SHA   string   // of Text and Hosts: what a version and a build record
}

// StackStage is the stage a project's part starts from (FROM stack): Compose names the stack's last stage so, whichever stack the project picked.
const StackStage = "stack"

// DefaultStack is the stack a project made from a template starts on, and the template environment's image (StartStack).
const DefaultStack = store.TemplateStack

// EmptyPart is the project's part of a recipe that adds nothing to its stack.
const EmptyPart = "FROM " + StackStage + "\n"

var loadStacks = sync.OnceValues(func() ([]Stack, error) { return readStacks(images.FS, "stacks") })

// Stacks returns the stacks this release ships, the ones others build on first. An embedded stack that does not read is a broken release: every caller says so in words.
func Stacks() ([]Stack, error) { return loadStacks() }

// StackNamed returns the shipped stack of that name.
func StackNamed(name string) (Stack, error) {
	all, err := Stacks()
	if err != nil {
		return Stack{}, err
	}
	for _, s := range all {
		if s.Name == name {
			return s, nil
		}
	}
	return Stack{}, fmt.Errorf("this release ships no stack %q (it ships %s)", name, strings.Join(stackNames(all), ", "))
}

func stackNames(all []Stack) []string {
	var n []string
	for _, s := range all {
		n = append(n, s.Name)
	}
	return n
}

// Compose is the one Containerfile a stacked recipe is built as: the stack's text, its last stage named StackStage, then the project's part. One file keeps the build's fence
// as it is (registry bases only, check.go) and needs no local image in the build's store.
func Compose(s Stack, part string) string {
	if strings.TrimSpace(part) == "" {
		part = EmptyPart
	}
	return fmt.Sprintf("# stack %s, shipped with the release (sha %.12s)\n%s\nFROM %s AS %s\n# the project's part\n%s", s.Name, s.SHA, strings.TrimRight(s.Text, "\n"), s.Name, StackStage, part)
}

// CheckPart gives early words about a project's part on stack s: the CheckContainerfile rules, with the stack's stages (and StackStage) as earlier stages and the stack's
// bases as declared ones. Line numbers are the part's own.
func CheckPart(part string, s Stack, bases []string) error {
	return checkRecipe(part, union(s.Bases, bases), append(stageNames(s.Text), StackStage))
}

// readStacks reads every stack under dir. A stack must name its last stage after itself; its first FROM is a registry base or another stack (no cycle).
func readStacks(fsys fs.FS, dir string) ([]Stack, error) {
	ents, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("the release's stacks cannot be read: %w", err)
	}
	own := map[string]Stack{}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		text, err := fs.ReadFile(fsys, path.Join(dir, e.Name(), "Containerfile"))
		if err != nil {
			return nil, fmt.Errorf("stack %s: %w", e.Name(), err)
		}
		hosts, _ := fs.ReadFile(fsys, path.Join(dir, e.Name(), "hosts"))
		if st := stageNames(string(text)); len(st) == 0 || st[len(st)-1] != e.Name() {
			return nil, fmt.Errorf("stack %s: its last stage must be named %s (FROM ... AS %s)", e.Name(), e.Name(), e.Name())
		}
		own[e.Name()] = Stack{Name: e.Name(), Text: string(text), Hosts: ParseHosts(string(hosts))}
	}
	var out []Stack
	for len(own) > 0 {
		n := len(out)
		for _, name := range sortedKeys(own) {
			s := own[name]
			parent := firstFrom(s.Text)
			if _, waits := own[parent]; waits && parent != name {
				continue
			}
			if i := slices.IndexFunc(out, func(p Stack) bool { return p.Name == parent }); i >= 0 {
				s.Text, s.Hosts = out[i].Text+"\n"+s.Text, union(out[i].Hosts, s.Hosts)
			}
			s.Bases = registryRefs(s.Text)
			h := sha256.Sum256([]byte(s.Text + "\x00" + strings.Join(s.Hosts, "\n")))
			s.SHA = hex.EncodeToString(h[:])
			out = append(out, s)
			delete(own, name)
		}
		if len(out) == n {
			return nil, fmt.Errorf("stacks %s build on each other in a circle", strings.Join(sortedKeys(own), ", "))
		}
	}
	return out, nil
}

func sortedKeys(m map[string]Stack) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	slices.Sort(k)
	return k
}

// stageNames are the AS names of a Containerfile's stages, in order, lower case.
func stageNames(text string) []string {
	var out []string
	for _, in := range instructions(text) {
		f := strings.Fields(in.text)
		if strings.EqualFold(f[0], "FROM") && len(f) >= 4 && strings.EqualFold(f[2], "AS") {
			out = append(out, strings.ToLower(f[3]))
		}
	}
	return out
}

// firstFrom is the image of a Containerfile's first FROM.
func firstFrom(text string) string {
	for _, in := range instructions(text) {
		if f := strings.Fields(in.text); strings.EqualFold(f[0], "FROM") && len(f) > 1 {
			return strings.ToLower(f[1])
		}
	}
	return ""
}

// registryRefs are the registry digests a Containerfile starts FROM or copies --from, each once.
func registryRefs(text string) []string {
	var out []string
	for _, in := range instructions(text) {
		f := strings.Fields(in.text)
		for i, a := range f {
			ref := ""
			if strings.EqualFold(f[0], "FROM") && i == 1 {
				ref = a
			} else if v, ok := strings.CutPrefix(a, "--from="); ok && strings.EqualFold(f[0], "COPY") {
				ref = v
			}
			if baseRef.MatchString(ref) && !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// union is a then the items of b not in a.
func union(a, b []string) []string {
	out := append([]string{}, a...)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}
