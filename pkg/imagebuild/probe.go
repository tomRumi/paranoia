package imagebuild

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
)

// Whether an image can host a harness is read from the image itself (design v3 M4 §7), never from a label: when an image is built (the smoke start, Runner.pin) or pinned by
// hand, and when the owner presses Check, it is started once under the run walls and a run's limits, with no network, and its shell is asked `command -v` for every command the
// installed harnesses' manifests need ("needs", ops/harness-stage.sh). The answer is kept per digest (ao.image_checks, migration 0734): what was asked and what was not found.
// pkg/ready refuses a harness only on a need the image was asked about and lacks; an image never checked, or a need not asked yet, is "not checked" and never refused.

// Checker probes images and records the answers. Runner uses the same one for its smoke start.
type Checker struct {
	DB      *pgxpool.Pool
	Podman  string                                                                 // default "podman"
	Seccomp string                                                                 // the browser profile, as a run on the image would have
	Exec    func(ctx context.Context, name string, args ...string) (string, error) // runs podman; nil: the binary
}

// Checked is what one image was found to hold (the domain's type, through the store: the Environment plan reads the same answer).
type Checked = store.ImageCheck

const probeDone = "ao-probe: done"

// probeScript prints a line for each argument that is no command in the image, then probeDone: a shell that runs it to the end has answered for every need.
const probeScript = `for c do command -v "$c" >/dev/null 2>&1 || echo "ao-probe: missing $c"; done; echo "` + probeDone + `"`

func (c *Checker) run(ctx context.Context, name string, args ...string) (string, error) {
	if c.Exec != nil {
		return c.Exec(ctx, name, args...)
	}
	bin := name
	if name == "podman" && c.Podman != "" {
		bin = c.Podman
	}
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// probe starts img once as container name, under the run walls and a run's limits, with no network, and returns the needs its shell does not find. An image that does not
// start, or has no /bin/sh to answer, is an error.
func (c *Checker) probe(ctx context.Context, name, img string, needs []string) ([]string, error) {
	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	args := []string{"run", "--rm", "--name", name, "--network", "none", "--entrypoint", "/bin/sh"}
	args = append(append(append(args, launcher.IsolationFlags(c.Seccomp)...), launcher.LimitFlags(launcher.DefaultLimits)...), img, "-c", probeScript, "ao-probe")
	out, err := c.run(pctx, "podman", append(args, needs...)...)
	if err != nil || !strings.Contains(out, probeDone) {
		c.run(ctx, "podman", "rm", "-f", "-v", "-t", "0", "--ignore", name) // a start that timed out may still be there
		return nil, fmt.Errorf("the image does not start under the run walls (%v: %s)", err, short(out))
	}
	missing := []string{}
	for _, l := range strings.Split(out, "\n") {
		if n, ok := strings.CutPrefix(strings.TrimSpace(l), "ao-probe: missing "); ok && slices.Contains(needs, n) {
			missing = append(missing, n)
		}
	}
	return missing, nil
}

// Check probes the image ref@digest for what the installed harnesses need and records the answer.
func (c *Checker) Check(ctx context.Context, ref, digest string) (Checked, error) {
	img, err := contract.PinnedImage(ref, digest)
	if err != nil {
		return Checked{}, fmt.Errorf("the image cannot be checked: %w", err)
	}
	needs, err := Needs(ctx, c.DB)
	if err != nil {
		return Checked{}, err
	}
	missing, err := c.probe(ctx, fmt.Sprintf("ao-imgcheck-%d", time.Now().UnixNano()), img, needs)
	if err != nil {
		return Checked{}, err
	}
	if err := Record(ctx, c.DB, digest, needs, missing); err != nil {
		return Checked{}, err
	}
	return Checked{Probed: needs, Missing: missing, At: time.Now()}, nil
}

// Needs is every command an installed harness's manifest says it needs in the image (manifest "needs"), sorted.
func Needs(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) ([]string, error) {
	return store.ImageNeeds(ctx, q)
}

// Record keeps what the image of digest was found to hold (the newest check replaces the one before).
func Record(ctx context.Context, q store.Execer, digest string, probed, missing []string) error {
	if probed == nil {
		probed = []string{}
	}
	if missing == nil {
		missing = []string{}
	}
	_, err := q.Exec(ctx, `INSERT INTO ao.image_checks(digest, probed, missing) VALUES ($1,$2,$3)
		ON CONFLICT (digest) DO UPDATE SET probed=EXCLUDED.probed, missing=EXCLUDED.missing, checked_at=now()`, digest, probed, missing)
	return err
}

// CheckOf is what the image of digest was found to hold; nil: it was never checked.
func CheckOf(ctx context.Context, db *pgxpool.Pool, digest string) (*Checked, error) {
	return store.ImageCheckOf(ctx, db, digest)
}

// EnvImage is the image an environment's current version holds: a project's own (project > 0) or the template's (project 0).
func EnvImage(ctx context.Context, db *pgxpool.Pool, project int64) (ref, digest string, err error) {
	where := "e.kind='template'"
	args := []any{}
	if project > 0 {
		where, args = "e.project_id=$1", []any{project}
	}
	err = db.QueryRow(ctx, `SELECT ev.image_ref, coalesce(ev.image_digest,'') FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE `+where, args...).Scan(&ref, &digest)
	return ref, digest, err
}

// ImageState is the Image page's and the Health page's line about an image's check: what it lacks of the harnesses' needs, or that it was not checked.
type ImageState struct {
	Ref, Digest        string
	Checked            *Checked
	Missing, Unchecked []string // of the installed harnesses' needs
	Needs              []string
}

// State reads the check of the image ref@digest against what the installed harnesses need.
func State(ctx context.Context, db *pgxpool.Pool, ref, digest string) (ImageState, error) {
	st := ImageState{Ref: ref, Digest: digest}
	needs, err := Needs(ctx, db)
	if err != nil {
		return st, err
	}
	st.Needs = needs
	if digest != "" {
		if st.Checked, err = CheckOf(ctx, db, digest); err != nil {
			return st, err
		}
	}
	st.Missing, st.Unchecked = st.Checked.Lacks(needs)
	return st, nil
}
