package imagebuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/envimage"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
)

// Network is the wall a build runs behind: launcher.Walls' OpenBuildNetwork and CloseBuildNetwork.
type Network interface {
	OpenBuildNetwork(ctx context.Context, name string, hosts []string, holderImage string) (launcher.BuildNet, error)
	CloseBuildNetwork(ctx context.Context, name string) error
}

// Runner starts builds and finishes them. A build runs in a transient user unit (systemd-run --user, as the app's own user, rootless), so an app restart does not lose it. The
// unit runs the build's job (RunJob, `ao imagebuild-job <dir>`) and writes its exit status to a file as its last act. Reconcile, called by the app's loop, finishes every build
// whose unit has ended: it removes what the build left (builder, holder, network, the build's own store), then pins an exit 0 (inspected, started once under the run walls, one
// transaction) or fails anything else (an exit code, a timeout or a kill that left no status), leaving the pin as it was. Start and Reconcile hold one lock, so Reconcile never
// sees a build between its row and its unit.
type Runner struct {
	DB       *pgxpool.Pool
	Net      Network
	Podman   string                                                                 // default "podman"
	Exec     func(ctx context.Context, name string, args ...string) (string, error) // runs podman, systemd-run, systemctl; nil: the binaries
	Instance string
	Dir      string                                      // <Dir>/<build id>/: plan.json, work/ (Containerfile, context/ empty), store/ (the declared bases), build.log, status
	Holder   string                                      // the image of the build network's holder (the pinned step image, AO_HOLDER_IMAGE)
	Builder  string                                      // the builder image, podman in a container, pinned by digest (AO_BUILDER_IMAGE)
	Job      []string                                    // the unit's command before <dir>; nil: this binary's `imagebuild-job`
	Never    func(ctx context.Context) ([]string, error) // the egress never list, for the bases' registry hosts
	Seccomp  string                                      // the browser profile: runs on a project image always use it, so the smoke start does too
	Resolve  func(ctx context.Context, image string) (envimage.Info, error)
	mu       sync.Mutex
}

func idDir(id int64) string            { return strconv.FormatInt(id, 10) }
func (r *Runner) unit(id int64) string { return fmt.Sprintf("ao-imgbuild-%s-%d", r.Instance, id) }
func (r *Runner) dir(id int64) string  { return filepath.Join(r.Dir, idDir(id)) }

func (r *Runner) run(ctx context.Context, name string, args ...string) (string, error) {
	return r.checker().run(ctx, name, args...)
}

// checker is the Checker of the runner's podman and walls: the smoke start of a build is its probe.
func (r *Runner) checker() *Checker {
	return &Checker{DB: r.DB, Podman: r.Podman, Seccomp: r.Seccomp, Exec: r.Exec}
}

// Start builds the project's newest recipe. Refused, with words: no recipe yet, a recipe Recipe.check refuses (the never list may have grown since the save), limits that are
// not set, a build of the project already running (the partial unique index of migration 0680 is the lock). A stacked recipe is built on the stack this release ships: when
// the release changed it since the save, the build is of a new version that says so. A build whose network or unit cannot start is failed at once, and the error says why.
func (r *Runner) Start(ctx context.Context, projectID, by int64) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	never, err := r.never(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var slug, savedSHA string
	var verID int64
	var rc Recipe
	var archived bool
	if err := tx.QueryRow(ctx, `SELECT p.archived_at IS NOT NULL, p.slug, v.id, coalesce(v.stack,''), coalesce(v.stack_sha,''), v.containerfile, v.build_hosts, v.bases FROM ao.projects p JOIN ao.project_image_versions v ON v.project_id=p.id
		WHERE p.id=$1 ORDER BY v.version DESC LIMIT 1 FOR UPDATE OF p`, projectID).Scan(&archived, &slug, &verID, &rc.Stack, &savedSHA, &rc.File, &rc.Hosts, &rc.Bases); err != nil {
		return 0, contract.Refuse(409, "This project has no image recipe yet: save one first.")
	}
	if archived {
		return 0, contract.Refuse(409, "This project is archived: unarchive it to build its image.")
	}
	st, err := rc.check(never)
	if err != nil {
		return 0, contract.Refuse(422, "Not built: %v. Save a corrected recipe.", err)
	}
	if rc.Stack != "" && savedSHA != st.SHA { // the release changed the stack since the save: what is built is recorded as what it is
		rc.Note = "the " + rc.Stack + " stack changed with this release"
		v, err := saveVersion(ctx, tx, projectID, by, rc, st.SHA)
		if err != nil {
			return 0, err
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM ao.project_image_versions WHERE project_id=$1 AND version=$2`, projectID, v).Scan(&verID); err != nil {
			return 0, err
		}
	}
	return r.begin(ctx, tx, target{project: &projectID, version: &verID, stack: st, name: "project-" + slug, what: "this project"}, rc.composed(st), by)
}

// StartStack builds a shipped stack alone, with no project, and an ok build becomes the template environment's image (store.PinStackImage): `ao image template-build`, which
// the install queues in the background. The same builder, wall, limits and smoke start as a project's build.
func (r *Runner) StartStack(ctx context.Context, name string, by int64) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	never, err := r.never(ctx)
	if err != nil {
		return 0, err
	}
	st, err := StackNamed(name)
	if err != nil {
		return 0, contract.Refuse(422, "Not built: %v.", err)
	}
	rc := Recipe{Stack: name, File: EmptyPart}
	if _, err := rc.check(never); err != nil {
		return 0, contract.Refuse(422, "Not built: %v.", err)
	}
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	return r.begin(ctx, tx, target{stack: st, name: "stack-" + name, what: "the " + name + " stack"}, rc.composed(st), by)
}

func (r *Runner) never(ctx context.Context) ([]string, error) {
	if r.Never == nil {
		return nil, nil
	}
	return r.Never(ctx)
}

// target is what a build is of: a project's version (project, version), or a stack alone (both nil). name is its image's name, what its words.
type target struct {
	project, version *int64
	stack            Stack // Name "": a whole recipe
	name, what       string
}

// composed is the Containerfile, build hosts and bases a build of rc on stack st runs with.
func (rc Recipe) composed(st Stack) Recipe {
	if rc.Stack == "" {
		return rc
	}
	return Recipe{Stack: rc.Stack, File: Compose(st, rc.File), Hosts: union(st.Hosts, rc.Hosts), Bases: union(st.Bases, rc.Bases)}
}

// begin records the build (its limits, ref and unit, a history row), launches it and commits tx. The launch comes first: the row is invisible to the engine's Reconcile (and to
// the install's other process) until systemd-run has returned, so a unit systemd does not know ("not-found") always means it ran and is gone. A launch that fails marks the row
// failed in this same transaction; nothing of the build is left.
func (r *Runner) begin(ctx context.Context, tx pgx.Tx, t target, rc Recipe, by int64) (int64, error) {
	lim, err := ReadLimits(ctx, tx)
	if err != nil {
		return 0, contract.Refuse(409, "Not built: %v.", err)
	}
	var stack, ssha *string
	if t.stack.Name != "" {
		stack, ssha = &t.stack.Name, &t.stack.SHA
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,minutes,memory,cpus,pids,disk_gib,created_by,stack,stack_sha) VALUES ($1,$2,'',$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
		t.project, t.version, lim.Minutes, lim.Memory, lim.CPUs, lim.Pids, lim.DiskGiB, by, stack, ssha).Scan(&id); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return 0, contract.Refuse(409, "A build of %s is running; wait for it to end.", t.what)
		}
		return 0, err
	}
	ref := fmt.Sprintf("localhost/ao-%s:%d", t.name, id)
	if _, err := tx.Exec(ctx, `UPDATE ao.project_image_builds SET image_ref=$2, unit=$3 WHERE id=$1`, id, ref, r.unit(id)); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config','project.image.build',$2,$3)`, by, t.project, fmt.Sprintf("started image build %d of %s", id, t.what)); err != nil {
		return 0, err
	}
	if err := r.launch(ctx, id, rc.File, rc.Hosts, rc.Bases, ref, lim); err != nil {
		r.release(ctx, id)
		r.failIn(ctx, tx, id, err.Error())
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		r.note(id, "failed: "+err.Error()+"; the pin is unchanged")
		return id, contract.Refuse(502, "The build did not start: %v.", err)
	}
	if err := tx.Commit(ctx); err != nil {
		r.release(ctx, id)
		return 0, err
	}
	return id, nil
}

func (r *Runner) launch(ctx context.Context, id int64, file string, hosts, bases []string, ref string, lim Limits) error {
	dir := r.dir(id)
	if err := os.MkdirAll(filepath.Join(dir, "work", "context"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "work", "Containerfile"), []byte(file), 0o600); err != nil {
		return err
	}
	os.WriteFile(filepath.Join(dir, "build.log"), []byte(fmt.Sprintf("build %d: %s, limits %d min, %s memory, %g cpus, %d processes, %d GiB disk\nbase images: %s\nhosts the RUN steps may reach: %s\n",
		id, ref, lim.Minutes, lim.Memory, lim.CPUs, lim.Pids, lim.DiskGiB, hostList(bases), hostList(hosts))), 0o600)
	bn, err := r.Net.OpenBuildNetwork(ctx, r.unit(id), hosts, r.Holder)
	if err != nil {
		return err
	}
	podman := r.Podman
	if podman == "" {
		podman = "podman"
	}
	plan := Plan{Podman: podman, Bases: bases, Builder: r.Builder, Container: r.unit(id) + "-builder", Net: bn, Ref: ref, Limits: lim}
	if err := plan.write(dir); err != nil {
		return err
	}
	job := r.Job
	if job == nil {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		job = []string{self, "imagebuild-job"}
	}
	if out, err := r.run(ctx, "systemd-run", unitArgs(r.unit(id), lim, filepath.Join(dir, "build.log"), filepath.Join(dir, "status"), append(job, dir))...); err != nil {
		return fmt.Errorf("systemd-run: %v: %s", err, out)
	}
	return nil
}

// unitArgs is the systemd-run of a build: a transient user unit; one that fails stays (failed) until the build is cleaned up, so systemd still knows it ran. Its run time is the owner's limit plus a margin: the job stops itself at the limit (and
// removes its builder), so the unit's own limit only catches a job that hangs. The build's memory, cpu and process limits are on the builder container (RunJob), which holds every
// RUN step; the unit bounds the job and the podman client the same way.
func unitArgs(unit string, lim Limits, logf, status string, job []string) []string {
	return []string{"--user", "--quiet", "--unit", unit,
		"-p", fmt.Sprintf("RuntimeMaxSec=%d", lim.Minutes*60+jobMargin), "-p", "MemoryMax=" + strings.ToUpper(lim.Memory), "-p", fmt.Sprintf("CPUQuota=%d%%", int(lim.CPUs*100)),
		"-p", fmt.Sprintf("TasksMax=%d", lim.Pids), "-p", "StandardOutput=append:" + logf, "-p", "StandardError=append:" + logf,
		"--", "/bin/sh", "-c", shellJoin(job) + "; echo $? > " + shellJoin([]string{status})}
}

// jobMargin is the seconds the unit outlives the owner's build limit: time for the job to remove its builder and load nothing.
const jobMargin = 120

func shellJoin(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// Reconcile finishes every running build whose unit has ended.
func (r *Runner) Reconcile(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.DB.Query(ctx, `SELECT id, project_id, image_ref FROM ao.project_image_builds WHERE status='running' ORDER BY id`)
	if err != nil {
		return
	}
	type running struct {
		id      int64
		project *int64 // nil: a stack build
		ref     string
	}
	var rs []running
	for rows.Next() {
		var x running
		if rows.Scan(&x.id, &x.project, &x.ref) == nil {
			rs = append(rs, x)
		}
	}
	rows.Close()
	for _, b := range rs {
		if !r.unitEnded(ctx, b.id) {
			continue // only a unit that ran and ended is ended: running, starting, stopping, not started yet, an unknown answer or no answer all mean "look again later"
		}
		// the status is the unit's last write (unitArgs), so it is final only once the unit has ended: read it after that answer, never before (a build that ends between the two would look killed)
		raw, err := os.ReadFile(filepath.Join(r.dir(b.id), "status"))
		r.cleanup(ctx, b.id)
		switch code := strings.TrimSpace(string(raw)); {
		case err != nil: // the unit ended (it ran: its row was committed after systemd-run) and wrote no status: a time limit, a kill, a SIGTERM, a reboot
			r.fail(ctx, b.id, ReasonNoStatus)
		case code != "0":
			r.fail(ctx, b.id, fmt.Sprintf("The image could not be built: the build exited with %s. The build's log says why; open it on the Image page, then fix the recipe and Retry", code))
		default:
			if err := r.pin(ctx, b.id, b.project, b.ref); err != nil {
				r.fail(ctx, b.id, notBuilt(err))
			} else if gone, err := r.Prune(ctx, false); err != nil {
				r.note(b.id, "removing older images: "+err.Error())
			} else if len(gone) > 0 {
				r.note(b.id, "removed older images: "+strings.Join(gone, " "))
			}
		}
	}
}

// ReasonNoStatus is why a build whose unit failed (the time limit, a kill) wrote no exit status; it is the failure's own words, as the plan page shows it.
const ReasonNoStatus = "The image could not be built: the build stopped before it finished, past its time limit or killed. The build's log says how far it got; open it on the Image page, then Retry"

// unitEnded says whether the build's unit ran and ended, from systemd's own record (systemctl show): its unit is loaded and inactive or failed, or systemd does not know it any
// more ("not-found", inactive): a transient unit that ended is collected, and a build's row is committed only after systemd-run returned (begin), so an unknown unit is one that
// ran and is gone, with or without a status file (its sh got SIGTERM, a reboot, a user-manager restart). A failed unit is kept (unitArgs has no --collect) until cleanup.
func (r *Runner) unitEnded(ctx context.Context, id int64) bool {
	out, _ := r.run(ctx, "systemctl", "--user", "show", "-p", "LoadState,ActiveState", r.unit(id))
	var load, active string
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "LoadState="); ok {
			load = v
		} else if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ActiveState="); ok {
			active = v
		}
	}
	switch {
	case load == "loaded":
		return active == "inactive" || active == "failed"
	case load == "not-found":
		return active == "inactive"
	}
	return false
}

// cleanup removes what a build leaves besides its image and its log: the builder and smoke containers (a builder joined the holder's namespace, so it goes first), the holder,
// network and list, and the build's own store of base images and its work directory. Each step is safe when its thing is already gone; a step that fails is noted in the log
// and the janitor's sweeps find it later.
func (r *Runner) cleanup(ctx context.Context, id int64) {
	u := r.unit(id)
	if out, err := r.run(ctx, "podman", "rm", "-f", "-v", "-t", "0", "--ignore", u+"-builder", u+"-smoke"); err != nil {
		r.note(id, fmt.Sprintf("removing the builder: %v: %s", err, short(out)))
	}
	if err := r.Net.CloseBuildNetwork(ctx, u); err != nil {
		r.note(id, "removing the build's network: "+err.Error())
	}
	r.run(ctx, "systemctl", "--user", "reset-failed", u) // a failed unit is kept for Reconcile to read; its record goes with the build
	d := r.dir(id)
	if out, err := r.run(ctx, "podman", "unshare", "rm", "-rf", filepath.Join(d, "store"), filepath.Join(d, "runroot"), filepath.Join(d, "work")); err != nil { // the store's files belong to the user namespace
		r.note(id, fmt.Sprintf("removing the build's store: %v: %s", err, short(out)))
	}
}

// pin refuses an image that carries ONBUILD triggers (removed, so no image on the box ever has one), resolves the built image, starts it once under the run walls and a run's
// limits (no network: the probe, Checker.probe, which also asks it for what the harnesses need), and records it ok, what it holds (image_checks) and pinned in one transaction:
// a project's build in the project's env, a stack build in the template env.
func (r *Runner) pin(ctx context.Context, id int64, project *int64, ref string) error {
	if err := onBuildEmpty(func(args ...string) (string, error) { return r.run(ctx, "podman", args...) }, ref); err != nil {
		r.run(ctx, "podman", "rmi", "--ignore", ref)
		return fmt.Errorf("%v; it is removed and not pinned", err)
	}
	info, err := r.Resolve(ctx, ref)
	if err != nil {
		return err
	}
	img, err := contract.PinnedImage(info.Ref, info.Digest)
	if err != nil {
		return fmt.Errorf("the image cannot be pinned: %w", err)
	}
	needs, err := Needs(ctx, r.DB)
	if err != nil {
		return err
	}
	missing, err := r.checker().probe(ctx, r.unit(id)+"-smoke", img, needs)
	if err != nil {
		return err
	}
	tools := info.Tools
	if tools == nil {
		tools = []string{}
	}
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE ao.project_image_builds SET status='ok', image_digest=$2, browser=$3, tools=to_jsonb($4::text[]), ended_at=now() WHERE id=$1 AND status='running'`,
		id, info.Digest, info.Browser, tools); err != nil {
		return err
	}
	if err := Record(ctx, tx, info.Digest, needs, missing); err != nil {
		return err
	}
	var by int64
	if err := tx.QueryRow(ctx, `SELECT created_by FROM ao.project_image_builds WHERE id=$1`, id).Scan(&by); err != nil {
		return err
	}
	var ver int
	if project != nil {
		ver, err = store.PinProjectImage(ctx, tx, *project, id, by, fmt.Sprintf("image build %d", id))
	} else {
		ver, err = store.PinStackImage(ctx, tx, id, by, fmt.Sprintf("stack image build %d", id))
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config','project.image.pinned',$2,$3)`,
		by, project, fmt.Sprintf("image build %d pinned: %s (environment version %d)", id, img, ver)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	r.note(id, "pinned "+img)
	return nil
}

// fail stops the build's unit (a build failed while it runs must not go on), removes what it left, and marks it failed; the pin is not touched.
func (r *Runner) fail(ctx context.Context, id int64, reason string) {
	r.release(ctx, id)
	r.failIn(ctx, r.DB, id, reason)
	r.note(id, "failed: "+reason+"; the pin is unchanged")
}

// release stops the build's unit and removes what it left.
func (r *Runner) release(ctx context.Context, id int64) {
	r.run(ctx, "systemctl", "--user", "stop", r.unit(id))
	r.cleanup(ctx, id)
}

// notBuilt puts a failure in the plan page's words: it starts "The image could not be built" and says what to do.
func notBuilt(err error) string {
	m := err.Error()
	if strings.HasPrefix(m, "The image could not be built") {
		return m
	}
	return "The image could not be built: " + m + ". Open the build's log on the Image page, fix the recipe if it says so, then Retry"
}

// execer is a pool or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (r *Runner) failIn(ctx context.Context, q execer, id int64, reason string) {
	q.Exec(ctx, `WITH b AS (UPDATE ao.project_image_builds SET status='failed', reason=$2, ended_at=now() WHERE id=$1 AND status='running' RETURNING created_by, project_id)
		INSERT INTO ao.history(actor_id,kind,action,project_id,summary) SELECT created_by,'config','project.image.failed',project_id,$3 FROM b`, id, reason, fmt.Sprintf("image build %d failed: %s; the pin is unchanged", id, reason))
}

func (r *Runner) note(id int64, line string) {
	w := cappedLog(filepath.Join(r.dir(id), "build.log"))
	fmt.Fprintf(w, "\n%s %s\n", time.Now().UTC().Format(time.RFC3339), line)
	w.Close()
}

// Log returns the end of a build's log (at most max bytes). The file itself is never larger than LogMax (cappedLog).
func (r *Runner) Log(id int64, max int64) string {
	f, err := os.Open(filepath.Join(r.dir(id), "build.log"))
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > max {
		f.Seek(st.Size()-max, 0)
	}
	b := make([]byte, max)
	n, _ := f.Read(b)
	return string(b[:n])
}

// Prune removes the images of ended builds that nothing uses, and marks them removed; each build's log stays (the record of why a build failed), whatever else of its directory
// is left goes. In use (kept): an image any env's current version holds (the pin, or an env pointed at it by hand), one a starting or running run was started on, and the newest
// ok build of a project that is not the pinned one (the rollback). A build's image is matched by its ref, which names the build (an image of the same digest under another
// build's tag stays with that tag). With dry set it only lists. One that cannot be removed does not stop
// the others and stays unmarked, so the next call tries it again.
func (r *Runner) Prune(ctx context.Context, dry bool) ([]string, error) {
	rows, err := r.DB.Query(ctx, `SELECT b.id, b.image_ref FROM ao.project_image_builds b
		WHERE b.status<>'running' AND b.removed_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE ev.image_ref=b.image_ref)
		  AND NOT EXISTS (SELECT 1 FROM ao.runs u JOIN ao.env_versions ev ON ev.id=u.env_version_id WHERE u.status IN ('starting','running') AND ev.image_ref=b.image_ref)
		  AND b.id IS DISTINCT FROM (SELECT max(o.id) FROM ao.project_image_builds o WHERE (o.project_id=b.project_id OR (o.project_id IS NULL AND b.project_id IS NULL AND o.stack=b.stack)) AND o.status='ok' AND o.removed_at IS NULL
		                             AND NOT EXISTS (SELECT 1 FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE ev.image_ref=o.image_ref))
		ORDER BY b.id`)
	if err != nil {
		return nil, err
	}
	type old struct {
		id  int64
		ref string
	}
	var olds []old
	for rows.Next() {
		var o old
		if rows.Scan(&o.id, &o.ref) == nil {
			olds = append(olds, o)
		}
	}
	rows.Close()
	var gone []string
	var errs []error
	for _, o := range olds {
		if !dry {
			if out, err := r.run(ctx, "podman", "rmi", "--ignore", o.ref); err != nil {
				errs = append(errs, fmt.Errorf("remove image %s: %v: %s", o.ref, err, out))
				continue
			}
			if out, err := r.run(ctx, "podman", "unshare", "rm", "-rf", filepath.Join(r.dir(o.id), "store"), filepath.Join(r.dir(o.id), "runroot"), filepath.Join(r.dir(o.id), "work")); err != nil {
				errs = append(errs, fmt.Errorf("remove the build folder of %s: %v: %s", o.ref, err, out))
				continue
			}
			if _, err := r.DB.Exec(ctx, `UPDATE ao.project_image_builds SET removed_at=now() WHERE id=$1`, o.id); err != nil {
				return gone, errors.Join(append(errs, err)...)
			}
		}
		gone = append(gone, o.ref)
	}
	return gone, errors.Join(errs...)
}

func hostList(h []string) string {
	if len(h) == 0 {
		return "(none)"
	}
	return strings.Join(h, " ")
}
