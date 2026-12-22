// Package boximages builds the box images (the tool images: the git helper's image and the images of the system's agent environments) on this box, by the user whose podman
// runs the agents. Their one list is images/tools/images.txt, embedded in the binary: the build (`ao box-images build`, which a deploy runs), the Health page (its Build
// button starts the same build as a transient unit, Job) and the readiness words read it. An image is labelled with the hash of its recipe (ao.recipe: its Containerfile and
// its base's hash), so a missing image, a new tag and a changed recipe under the same tag are all "needs a build", and an image that is there and current is never rebuilt.
package boximages

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"agent_orchestrator/images"
)

// Label is the image label that holds the hash of the recipe an image was built from.
const Label = "ao.recipe"

// Fix is where the box images are seen and built in the GUI: the Box images box of the Health page.
const Fix = "/health#box-images"

// Image is one line of images.txt.
type Image struct {
	Ref    string   // localhost/ao-tools-<kind>:<tag>
	File   string   // the Containerfile's name in images/tools
	Base   string   // the ref of the image it is built on ("" Debian by digest, the Containerfile's own default)
	Checks []string // what is run in the built image: tools, browser
	Use    string   // what it is for, in words
	Recipe string   // sha256 of the Containerfile's text and the base's recipe
	text   string
}

// List is the box images of this release, bases before the images built on them.
func List() ([]Image, error) { return parse(images.Tools, "tools") }

// Has says whether ref (or ref@digest) is one of the box images.
func Has(ref string) bool {
	ref, _, _ = strings.Cut(ref, "@")
	all, err := List()
	if err != nil {
		return false
	}
	for _, im := range all {
		if im.Ref == ref {
			return true
		}
	}
	return false
}

// parse reads dir/images.txt of fsys. A base must be a ref of an earlier line; a Containerfile must be there; every check must be known.
func parse(fsys fs.FS, dir string) ([]Image, error) {
	raw, err := fs.ReadFile(fsys, dir+"/images.txt")
	if err != nil {
		return nil, fmt.Errorf("the release's list of box images cannot be read: %w", err)
	}
	var out []Image
	recipe := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for n := 1; sc.Scan(); n++ {
		f := strings.Fields(sc.Text())
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) < 5 {
			return nil, fmt.Errorf("images.txt line %d: want <ref> <Containerfile> <base or -> <checks> <what it is for>", n)
		}
		im := Image{Ref: f[0], File: f[1], Checks: strings.Split(f[3], ","), Use: strings.Join(f[4:], " ")}
		if _, dup := recipe[im.Ref]; dup {
			return nil, fmt.Errorf("images.txt line %d: %s is listed twice", n, im.Ref)
		}
		if f[2] != "-" {
			if _, ok := recipe[f[2]]; !ok {
				return nil, fmt.Errorf("images.txt line %d: the base %s is not an image listed above it", n, f[2])
			}
			im.Base = f[2]
		}
		for _, c := range im.Checks {
			if _, ok := checks[c]; !ok {
				return nil, fmt.Errorf("images.txt line %d: no check %q (known: tools, browser)", n, c)
			}
		}
		text, err := fs.ReadFile(fsys, dir+"/"+im.File)
		if err != nil {
			return nil, fmt.Errorf("images.txt line %d: %w", n, err)
		}
		im.text = string(text)
		h := sha256.Sum256([]byte(im.text + "\x00" + im.Base + "\x00" + recipe[im.Base]))
		im.Recipe = hex.EncodeToString(h[:])
		recipe[im.Ref] = im.Recipe
		out = append(out, im)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("images.txt lists no image")
	}
	return out, nil
}

// checks are the commands run in a built image, by name (images.txt).
var checks = map[string]string{
	"tools":   `jq --version >/dev/null && git --version >/dev/null && bash --version >/dev/null && timeout 1 true && date -d "2026-01-01T00:00:00Z" +%s >/dev/null`,
	"browser": `test -x /usr/local/bin/playwright-mcp && ls /opt/pw-browsers | grep -q chromium_headless_shell`,
}

// Status is what this box has of one image.
type Status struct {
	Image
	State string // ok, missing, stale (there, but built from another recipe)
}

// Box reads and builds the box images with a podman. Podman "" is podman on PATH.
type Box struct {
	Podman string
	list   []Image // nil: List()
}

func (b *Box) images() ([]Image, error) {
	if b.list != nil {
		return b.list, nil
	}
	return List()
}

func (b *Box) pod(ctx context.Context, w io.Writer, args ...string) (string, error) {
	p := b.Podman
	if p == "" {
		p = "podman"
	}
	cmd := exec.CommandContext(ctx, p, args...)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	if w != nil {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(&out, w), io.MultiWriter(&out, w)
	}
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// State says, for every box image, whether this box has it as its recipe says.
func (b *Box) State(ctx context.Context) ([]Status, error) {
	all, err := b.images()
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, im := range all {
		st := Status{Image: im, State: "ok"}
		got, err := b.pod(ctx, nil, "image", "inspect", "--format", `{{index .Labels "`+Label+`"}}`, im.Ref)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			st.State = "missing"
		case got != im.Recipe:
			st.State = "stale"
		}
		out = append(out, st)
	}
	return out, nil
}

// NotReady is "" when every box image is there and current, else the sentence that says which are not.
func NotReady(sts []Status) string {
	var miss, stale []string
	for _, s := range sts {
		switch s.State {
		case "missing":
			miss = append(miss, s.Ref)
		case "stale":
			stale = append(stale, s.Ref)
		}
	}
	var parts []string
	if len(miss) > 0 {
		parts = append(parts, "not built: "+strings.Join(miss, ", "))
	}
	if len(stale) > 0 {
		parts = append(parts, "built from an older recipe: "+strings.Join(stale, ", "))
	}
	return strings.Join(parts, "; ")
}

// Build builds every box image that is missing or stale (all of them with all set), bases first, each labelled with its recipe, and runs its checks in it. What it does
// goes to w, one line per image. The first image that does not build or pass its checks ends it with an error that names it.
func (b *Box) Build(ctx context.Context, w io.Writer, all bool) error {
	sts, err := b.State(ctx)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "ao-box-images-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	built := 0
	for _, s := range sts {
		if s.State == "ok" && !all {
			fmt.Fprintf(w, "%s: present, built from this recipe\n", s.Ref)
			continue
		}
		if err := b.buildOne(ctx, w, work, s.Image); err != nil {
			return fmt.Errorf("%s (%s): %w", s.Ref, s.State, err)
		}
		built++
	}
	fmt.Fprintf(w, "box images: %d built, %d already current\n", built, len(sts)-built)
	return nil
}

func (b *Box) buildOne(ctx context.Context, w io.Writer, work string, im Image) error {
	file := filepath.Join(work, im.File)
	if err := os.WriteFile(file, []byte(im.text), 0o600); err != nil {
		return err
	}
	args := []string{"build", "-q", "-t", im.Ref, "--label", Label + "=" + im.Recipe}
	if im.Base != "" {
		args = append(args, "--build-arg", "BASE="+im.Base)
	}
	ctxDir := filepath.Join(work, "context") // the recipes copy nothing from a context: an empty one
	if err := os.MkdirAll(ctxDir, 0o700); err != nil {
		return err
	}
	if out, err := b.pod(ctx, nil, append(args, "-f", file, ctxDir)...); err != nil {
		return fmt.Errorf("podman build: %v: %s", err, tail(out))
	}
	for _, c := range im.Checks {
		if out, err := b.pod(ctx, nil, "run", "--rm", "--network", "none", im.Ref, "sh", "-c", checks[c]); err != nil {
			return fmt.Errorf("the %s check fails in the built image: %v: %s", c, err, tail(out))
		}
	}
	fmt.Fprintf(w, "%s: built (recipe %.12s), checks %s pass\n", im.Ref, im.Recipe, strings.Join(im.Checks, ", "))
	return nil
}

func tail(s string) string {
	if len(s) > 2000 {
		return "..." + s[len(s)-2000:]
	}
	return s
}

// MissingError says that an image a step needs is not on this box (or is not current). The launcher turns it into a configuration finding that links to Fix.
type MissingError struct{ Ref, Why string }

func (e *MissingError) Error() string {
	why := e.Why
	if why == "" {
		why = "it is not built on this box"
	}
	return "the image " + e.Ref + " is not usable: " + why
}

// MissingImage names the image (an interface a caller can match without importing this package).
func (e *MissingError) MissingImage() string { return e.Ref }
