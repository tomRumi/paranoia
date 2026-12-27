package imagebuild

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/settings"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
)

// Version is one saved recipe of a project's image. With a Stack, Containerfile is the project's part on it (Compose), and StackSHA the stack's text it was saved or built with.
type Version struct {
	ID            int64
	Version       int
	Stack         string
	StackSHA      string
	Containerfile string
	Hosts         []string
	Bases         []string
	Note, By      string
	At            time.Time
}

// Build is one build of a version.
type Build struct {
	ID, ProjectID, VersionID int64
	Version                  int
	Status, Reason           string
	Ref, Digest              string
	Browser                  bool
	Tools                    []string
	Minutes                  int
	Memory                   string
	CPUs                     float64
	Pids                     int
	DiskGiB                  int // 0: a build from before the disk limit (migration 0706)
	Started                  time.Time
	Ended                    *time.Time
	Removed                  bool
	Pinned                   bool
	Stack, StackSHA          string // the stack it was built on ("" a whole recipe)
}

// Pin is the build whose image the project's env holds now. Runs read only the env version (store.PinProjectImage wrote it); this is what the image page shows of it.
type Pin struct {
	BuildID         int64
	Ref, Digest     string
	Browser         bool
	Tools           []string
	Stack, StackSHA string // the stack the pinned build was built on ("" a whole recipe)
}

// StackChanged is the note of the Image page: the pin was built on a stack whose text this release has changed, so a Build would use the newer one. Nothing switches by itself.
func (p Pin) StackChanged() bool {
	if p.Stack == "" {
		return false
	}
	s, err := StackNamed(p.Stack)
	return err != nil || s.SHA != p.StackSHA
}

// pinnedSQL is true when build b (of project p) is the image the project's env holds now: the env's current version names its ref (which names the build) and digest. The env
// is the one source (migration 0707): an owner who set another image in the env editor has unpinned it. Read by Pinned, the build list and Prune.
const pinnedSQL = `EXISTS (SELECT 1 FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.project_id=p.id AND ev.image_ref=b.image_ref AND ev.image_digest=b.image_digest)`

// Pinned returns the build the project's env holds now, and false when the env holds an image that is no build of this project (the template's, or one set by hand).
func Pinned(ctx context.Context, db *pgxpool.Pool, projectID int64) (Pin, bool, error) {
	var p Pin
	var tools []byte
	err := db.QueryRow(ctx, `SELECT b.id, b.image_ref, b.image_digest, b.browser, b.tools, coalesce(b.stack,''), coalesce(b.stack_sha,'') FROM ao.projects p JOIN ao.project_image_builds b ON b.project_id=p.id AND b.status='ok' WHERE p.id=$1 AND `+pinnedSQL, projectID).
		Scan(&p.BuildID, &p.Ref, &p.Digest, &p.Browser, &tools, &p.Stack, &p.StackSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return Pin{}, false, nil
	}
	if err != nil {
		return Pin{}, false, err
	}
	json.Unmarshal(tools, &p.Tools)
	return p, true, nil
}

// Recipe is what the owner saves: a stack and the project's part on it, or (Stack "") a whole Containerfile; its build hosts and the base images of the owner's own text.
type Recipe struct {
	Stack, File  string
	Hosts, Bases []string
	Note         string
}

// check is the save's and the build's rule: declared bases that CheckBases refuses (a stacked recipe may declare none: its stack's are shipped), a host CheckHosts refuses (the
// never list, the same rule as a run's list), a stack this release does not ship, or a recipe the pre-check has words for. It returns the stack ("" none).
func (rc Recipe) check(never []string) (Stack, error) {
	if rc.Stack == "" || len(rc.Bases) > 0 {
		if err := CheckBases(rc.Bases, never); err != nil {
			return Stack{}, err
		}
	}
	if err := launcher.CheckHosts(rc.Hosts, never); err != nil {
		return Stack{}, err
	}
	if rc.Stack == "" {
		return Stack{}, CheckContainerfile(rc.File, rc.Bases)
	}
	s, err := StackNamed(rc.Stack)
	if err != nil {
		return Stack{}, err
	}
	return s, CheckPart(rc.File, s, rc.Bases)
}

// Save checks a recipe (Recipe.check) and makes it the project's next version, with a history row; a refused one saves nothing. An unchanged recipe makes no version.
func Save(ctx context.Context, db *pgxpool.Pool, projectID, by int64, rc Recipe, never []string) (int, error) {
	return save(ctx, db, projectID, by, rc, never, nil)
}

// SaveOver is Save only while base is still the newest version (0: there is none yet), looked at under the project's lock.
func SaveOver(ctx context.Context, db *pgxpool.Pool, projectID, by int64, base int, rc Recipe, never []string) (int, error) {
	return save(ctx, db, projectID, by, rc, never, &base)
}

func save(ctx context.Context, db *pgxpool.Pool, projectID, by int64, rc Recipe, never []string, base *int) (int, error) {
	s, err := rc.check(never)
	if err != nil {
		return 0, contract.Refuse(422, "Not saved: %v.", err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tx.QueryRow(ctx, `SELECT id FROM ao.projects WHERE id=$1 FOR UPDATE`, projectID).Scan(new(int64))
	if base != nil {
		var cur int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version),0) FROM ao.project_image_versions WHERE project_id=$1`, projectID).Scan(&cur); err != nil {
			return 0, err
		}
		if cur != *base {
			return 0, contract.Refuse(409, "Not saved: the recipe is at version %d, not %d. Read it again and save over that.", cur, *base)
		}
	}
	v, err := saveVersion(ctx, tx, projectID, by, rc, s.SHA)
	if err != nil {
		return 0, err
	}
	return v, tx.Commit(ctx)
}

// saveVersion writes rc as the project's next version (stack sha stackSHA) unless the newest version is the same recipe, with a history row. The caller holds the project's lock.
func saveVersion(ctx context.Context, tx pgx.Tx, projectID, by int64, rc Recipe, stackSHA string) (int, error) {
	sum := store.ImageRecipeSHA(rc.Stack, stackSHA, rc.File, rc.Hosts, rc.Bases)
	var cur int
	var curSha string
	tx.QueryRow(ctx, `SELECT version, sha FROM ao.project_image_versions WHERE project_id=$1 ORDER BY version DESC LIMIT 1`, projectID).Scan(&cur, &curSha)
	if curSha == sum {
		return cur, nil
	}
	hosts, bases := rc.Hosts, rc.Bases
	if hosts == nil {
		hosts = []string{}
	}
	if bases == nil {
		bases = []string{}
	}
	var stack, ssha *string
	from := "its own recipe"
	if rc.Stack != "" {
		stack, ssha, from = &rc.Stack, &stackSHA, "the "+rc.Stack+" stack"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.project_image_versions(project_id,version,containerfile,build_hosts,bases,sha,note,created_by,stack,stack_sha) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		projectID, cur+1, rc.File, hosts, bases, sum, rc.Note, by, stack, ssha); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config','project.image.saved',$2,$3)`,
		by, projectID, fmt.Sprintf("saved the image recipe, version %d (starts from %s; %d build hosts, %d base images)", cur+1, from, len(hosts), len(bases))); err != nil {
		return 0, err
	}
	return cur + 1, nil
}

// Versions returns the project's recipes, newest first.
func Versions(ctx context.Context, db *pgxpool.Pool, projectID int64) ([]Version, error) {
	rows, err := db.Query(ctx, `SELECT v.id, v.version, coalesce(v.stack,''), coalesce(v.stack_sha,''), v.containerfile, v.build_hosts, v.bases, v.note, a.name, v.created_at FROM ao.project_image_versions v JOIN ao.actors a ON a.id=v.created_by
		WHERE v.project_id=$1 ORDER BY v.version DESC`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Version, error) {
		var v Version
		return v, r.Scan(&v.ID, &v.Version, &v.Stack, &v.StackSHA, &v.Containerfile, &v.Hosts, &v.Bases, &v.Note, &v.By, &v.At)
	})
}

const buildCols = `b.id, b.project_id, b.version_id, v.version, b.status, coalesce(b.reason,''), b.image_ref, coalesce(b.image_digest,''), b.browser, b.tools, b.minutes, b.memory,
	b.cpus::float8, b.pids, coalesce(b.disk_gib,0), b.started_at, b.ended_at, b.removed_at IS NOT NULL, coalesce(` + pinnedSQL + `,false), coalesce(b.stack,''), coalesce(b.stack_sha,'')
	FROM ao.project_image_builds b JOIN ao.project_image_versions v ON v.id=b.version_id JOIN ao.projects p ON p.id=b.project_id`

func scanBuild(r pgx.CollectableRow) (Build, error) {
	var b Build
	var tools []byte
	err := r.Scan(&b.ID, &b.ProjectID, &b.VersionID, &b.Version, &b.Status, &b.Reason, &b.Ref, &b.Digest, &b.Browser, &tools, &b.Minutes, &b.Memory, &b.CPUs, &b.Pids, &b.DiskGiB, &b.Started, &b.Ended, &b.Removed, &b.Pinned, &b.Stack, &b.StackSHA)
	json.Unmarshal(tools, &b.Tools)
	return b, err
}

// Builds returns the project's builds, newest first.
func Builds(ctx context.Context, db *pgxpool.Pool, projectID int64, limit int) ([]Build, error) {
	rows, err := db.Query(ctx, `SELECT `+buildCols+` WHERE b.project_id=$1 ORDER BY b.id DESC LIMIT $2`, projectID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanBuild)
}

// One returns a build of the project.
func One(ctx context.Context, db *pgxpool.Pool, projectID, id int64) (Build, error) {
	rows, err := db.Query(ctx, `SELECT `+buildCols+` WHERE b.project_id=$1 AND b.id=$2`, projectID, id)
	if err != nil {
		return Build{}, err
	}
	return pgx.CollectExactlyOneRow(rows, scanBuild)
}

// Limits are the owner's build limits, from the Limits page (settings image_build_minutes, _memory, _cpus, _pids, migration 0680; _disk_gib, migration 0706). A missing or unreadable one is
// an error, never a default of the code's own. They bound the builder container, so every RUN step of the build (its processes are the builder's) is inside them.
type Limits = settings.BuildLimits // the rule (Check) is the domain's: the Limits page saves under the same one

// LimitKeys are the settings the Limits page edits.
var LimitKeys = []string{"image_build_minutes", "image_build_memory", "image_build_cpus", "image_build_pids", "image_build_disk_gib"}

// ReadLimits reads the build limits.
func ReadLimits(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (Limits, error) {
	var l Limits
	err := q.QueryRow(ctx, `SELECT (SELECT (value#>>'{}')::int FROM ao.settings WHERE key='image_build_minutes'), (SELECT value#>>'{}' FROM ao.settings WHERE key='image_build_memory'),
		(SELECT (value#>>'{}')::float8 FROM ao.settings WHERE key='image_build_cpus'), (SELECT (value#>>'{}')::int FROM ao.settings WHERE key='image_build_pids'),
		(SELECT (value#>>'{}')::int FROM ao.settings WHERE key='image_build_disk_gib')`).Scan(&l.Minutes, &l.Memory, &l.CPUs, &l.Pids, &l.DiskGiB)
	if err != nil {
		return l, fmt.Errorf("the build limits on the Limits page are not set or not readable: %w", err)
	}
	return l, l.Check()
}

// PinBuild makes an earlier ok build the project's image again (the owner's "Pin this build", a rollback), with a history row. The trigger of migration 0680 is the rule: an ok
// build of the same project whose image is still there; anything else is refused.
func PinBuild(ctx context.Context, db *pgxpool.Pool, projectID, buildID, by int64) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var ref, digest string
	if err := tx.QueryRow(ctx, `SELECT image_ref, coalesce(image_digest,'') FROM ao.project_image_builds WHERE id=$1 AND project_id=$2 AND status='ok' AND removed_at IS NULL`, buildID, projectID).
		Scan(&ref, &digest); err != nil {
		return contract.Refuse(409, "Build %d cannot be pinned: only an ok build of this project whose image is still there can.", buildID)
	}
	pinned, err := contract.PinnedImage(ref, digest)
	if err != nil {
		return contract.Refuse(409, "Build %d cannot be pinned: %v.", buildID, err)
	}
	ver, err := store.PinProjectImage(ctx, tx, projectID, buildID, by, fmt.Sprintf("image build %d, pinned by hand", buildID))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config','project.image.pinned',$2,$3)`,
		by, projectID, fmt.Sprintf("pinned image build %d by hand: %s (environment version %d)", buildID, pinned, ver)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Refusal is a host a build asked for that the proxy refused, and how many times (the product's own record of the proxy's log: ao.egress_hosts, attributed to the build by its network,
// pkg/egress and migration 0681).
type Refusal struct {
	Host string
	N    int
}

// Refusals returns the hosts the proxy refused to a build, most refused first. It is read from what the egress collector keeps, never from the build's log.
func Refusals(ctx context.Context, db *pgxpool.Pool, buildID int64) ([]Refusal, error) {
	rows, err := db.Query(ctx, `SELECT host, sum(refused)::int FROM ao.egress_hosts WHERE build_id=$1 AND refused>0 GROUP BY host ORDER BY sum(refused) DESC, host`, buildID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Refusal, error) {
		var x Refusal
		return x, r.Scan(&x.Host, &x.N)
	})
}

// TemplateBuilt says why the template environment needs no build of stack now ("" it does): its image was not checked (the check could not run: it is left as it is), or it
// holds everything the installed harnesses need, or a stack build of it is running or ok. `ao image template-build` checks the template's image first and then asks it, so an
// upgrade never rebuilds by itself: only a template whose own image lacks a need (a fresh install's alpine) gets the runtime stack, once.
func TemplateBuilt(ctx context.Context, db *pgxpool.Pool, stack string) (string, error) {
	ref, digest, err := EnvImage(ctx, db, 0)
	if err != nil {
		return "", fmt.Errorf("the template environment has no saved version: %w", err)
	}
	st, err := State(ctx, db, ref, digest)
	if err != nil {
		return "", err
	}
	switch {
	case st.Checked == nil:
		return "the template holds " + ref + ", which was not checked; it is left as it is", nil
	case len(st.Missing) == 0:
		return "the template's image " + ref + " has everything the installed harnesses need", nil
	}
	var id int64
	var status string
	err = db.QueryRow(ctx, `SELECT id, status FROM ao.project_image_builds WHERE project_id IS NULL AND stack=$1 AND (status='running' OR (status='ok' AND removed_at IS NULL)) ORDER BY id DESC LIMIT 1`, stack).Scan(&id, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("build %d of the %s stack is %s", id, stack, status), nil
}
