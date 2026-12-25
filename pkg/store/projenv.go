package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
)

// ProjectHasEnvSQL is true when the project aliased p owns an env whose current version has a recorded image digest: what binding asks (graph.Project.HasEnv,
// design fn-projenv 3) and what the engine needs to start a run (fn-projenv 4). One rule, read by both.
const ProjectHasEnvSQL = `EXISTS (SELECT 1 FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.project_id=p.id AND coalesce(ev.image_digest,'')<>'')`

// ProjectSlotsSQL is the slot answers (env_versions.slots, environment.ParseSlots) of the current version of the env of the project aliased p: what binding reads. A run reads
// the version it was started with instead (PlanInputs).
const ProjectSlotsSQL = `coalesce((SELECT ev.slots FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.project_id=p.id), '{}'::jsonb)`

// SlotAnswersSQL is one row per slot answer of the current version of each project's env, as a subquery to alias: (project_id, slug, slot, server), server the answer as
// text (a server's id, or "none"). Every reader of "which project's slot names which server" reads this, never projects.mcp_slots (the mirror a binary rollback reads, 0731).
const SlotAnswersSQL = `(SELECT p.id AS project_id, p.slug, j.key AS slot, j.value AS server FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id
	JOIN ao.env_versions ev ON ev.id=e.current_version_id, jsonb_each_text(ev.slots) j)`

// RunSkillsSQL is the skills of the run aliased r with its agent version av, by name: the role's (agent_versions.skills) and those of the env version the run started with
// (env_versions.skills), the two lists Compose reads (PlanInputs). Never projects.skills (the mirror, 0731).
const RunSkillsSQL = `(av.skills || coalesce((SELECT ev.skills FROM ao.env_versions ev WHERE ev.id=r.env_version_id), '{}'))`

// ListedProjectSQL is true for a project aliased p that people work in: not archived, and not the system project (AO itself, kind system: the workplace of chats and
// the deputy, never a board, a list row or a binding). Every list of projects reads this one rule.
const ListedProjectSQL = `p.archived_at IS NULL AND p.kind <> 'system'`

// Execer is what GiveProjectEnv needs: a transaction or a pool.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// GiveProjectEnv makes the project's own env (named after its slug, kind project) as version 1, a copy of the current version of the env from (the template when a project
// is made, design fn-projenv 2), with no skills and no slot answers of its own (the Environment form gives them). Run it in the transaction that inserts the project.
// After that the project owns its env and nothing else changes it.
func GiveProjectEnv(ctx context.Context, q Execer, projectID, from, by int64) (envID int64, err error) {
	var slug, fromName string
	var fromVer int
	if err := q.QueryRow(ctx, `SELECT p.slug, e.name, ev.version FROM ao.projects p, ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.id=$1 AND e.id=$2`,
		projectID, from).Scan(&slug, &fromName, &fromVer); err != nil {
		return 0, fmt.Errorf("the environment to copy (%d) has no saved version, or the project %d does not exist: %w", from, projectID, err)
	}
	if err := q.QueryRow(ctx, `INSERT INTO ao.envs(name, description, kind, project_id) VALUES ($1, $2, 'project', $3) RETURNING id`,
		slug, "The environment of the project "+slug+".", projectID).Scan(&envID); err != nil {
		return 0, fmt.Errorf("the project %s cannot get its environment: %w", slug, err)
	}
	var ev int64
	if err := q.QueryRow(ctx, `INSERT INTO ao.env_versions(env_id, version, image_ref, image_digest, tools, mcp_server_ids, egress, secrets, memory, cpus, pids, shm, state_max_mb, browser, allow_dangerous, skills, slots, note, created_by, cache_folders, cache_command)
		SELECT $1, 1, image_ref, image_digest, tools, mcp_server_ids, egress, secrets, memory, cpus, pids, shm, state_max_mb, browser, allow_dangerous,
			'{}', '{}', $3, $4, cache_folders, cache_command
		FROM ao.env_versions WHERE id=(SELECT current_version_id FROM ao.envs WHERE id=$2) RETURNING id`,
		envID, from, fmt.Sprintf("copied from %s v%d", fromName, fromVer), by).Scan(&ev); err != nil {
		return 0, err
	}
	return envID, MakeEnvCurrent(ctx, q, envID, ev)
}

// MakeEnvCurrent makes version ver the current version of env envID and, for a project's env, writes the project's mirror of it in the same statement: projects.skills and
// projects.mcp_slots, which the binary before migration 0731 reads (a binary rollback then sees the current answers). "none" is mirrored as the JSON number 0, never false: the
// old reader unmarshals the slots into json.Number, so a bool would void every slot of the project, while 0 is no server (id > 0), filled to binding and no server's id. Every
// write of a current env version goes through here; M7's contract migration drops the mirror.
func MakeEnvCurrent(ctx context.Context, q Execer, envID, ver int64) error {
	_, err := q.Exec(ctx, `WITH cur AS (UPDATE ao.envs SET current_version_id=$2 WHERE id=$1 RETURNING project_id)
		UPDATE ao.projects p SET skills=ev.skills,
			mcp_slots=(SELECT coalesce(jsonb_object_agg(k, CASE WHEN v = '"none"'::jsonb THEN '0'::jsonb ELSE v END), '{}') FROM jsonb_each(ev.slots) AS s(k, v))
		FROM cur, ao.env_versions ev WHERE p.id=cur.project_id AND ev.id=$2`, envID, ver)
	return err
}

// TemplateEnv is the id of the one template env (0, pgx.ErrNoRows when there is none).
func TemplateEnv(ctx context.Context, q Execer) (id int64, err error) {
	err = q.QueryRow(ctx, `SELECT id FROM ao.envs WHERE kind='template'`).Scan(&id)
	return
}

// EnvChange is what the next version of an env changes. A nil field is copied from the current version (shm always is); the digest is copied only while the image stays the same.
type EnvChange struct {
	Image, Digest      *string
	Tools              []string // nil: copied; empty: none
	MCP                []int64  // nil: copied; empty: none
	Egress, Secrets    []byte   // JSON; nil: copied
	Memory             *string
	CPUs               *float64
	Pids, StateMB      *int
	Browser, Dangerous *bool
	Skills             []string                          // nil: copied; empty: none
	Slots              map[string]environment.SlotAnswer // merged into the current answers, slot by slot (nil: copied)
	ReplaceSlots       bool                              // Slots is the whole set of answers: a slot it leaves out is no longer answered
	Note               string
	CacheFolders       []string // nil: copied; empty: none
	CacheCommand       *string
}

// NewEnvVersion writes the next version of env envID from its current version with ch applied, and makes it current. It is the ONE insert of a later env version: the env
// editor, an ok image build, "Pin this build" and ao env-image all write through it, so a version is always the previous one plus a named change. The previous version is locked
// (FOR UPDATE of the env), so two saves cannot both make version n+1.
func NewEnvVersion(ctx context.Context, q Execer, envID, by int64, ch EnvChange) (version int, err error) {
	if err := splitChangedImage(&ch); err != nil {
		return 0, fmt.Errorf("the image cannot be saved: %w", err)
	}
	var cur int64
	if err := q.QueryRow(ctx, `SELECT ev.id, ev.version FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1 FOR UPDATE OF e`, envID).Scan(&cur, &version); err != nil {
		return 0, fmt.Errorf("the environment %d has no saved version: %w", envID, err)
	}
	var tools any
	if ch.Tools != nil {
		tools = ch.Tools
	}
	var mcp any
	if ch.MCP != nil {
		mcp = ch.MCP
	}
	var skills, slots any
	if ch.Skills != nil {
		skills = ch.Skills
	}
	if ch.Slots != nil {
		slots = environment.SlotsJSON(ch.Slots)
	}
	var folders any
	if ch.CacheFolders != nil {
		folders = ch.CacheFolders
	}
	var id int64
	if err := q.QueryRow(ctx, `INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,tools,mcp_server_ids,egress,secrets,memory,cpus,pids,shm,state_max_mb,browser,allow_dangerous,skills,slots,note,created_by,cache_folders,cache_command)
		SELECT env_id, version+1, coalesce($2::text,image_ref), CASE WHEN $3::text IS NOT NULL THEN $3 WHEN image_ref=coalesce($2::text,image_ref) THEN image_digest END,
			coalesce(to_jsonb($4::text[]),tools), coalesce($5::bigint[],mcp_server_ids), coalesce($6::jsonb,egress), coalesce($7::jsonb,secrets), coalesce($8::text,memory),
			coalesce($9::numeric,cpus), coalesce($10::integer,pids), shm, coalesce($11::integer,state_max_mb), coalesce($12::boolean,browser), coalesce($13::boolean,allow_dangerous),
			coalesce($16::text[],skills), CASE WHEN $18 THEN coalesce($17::jsonb,'{}') ELSE slots || coalesce($17::jsonb,'{}') END, $14, $15, coalesce($19::text[],cache_folders), coalesce($20::text,cache_command)
		FROM ao.env_versions WHERE id=$1 RETURNING id`,
		cur, ch.Image, ch.Digest, tools, mcp, ch.Egress, ch.Secrets, ch.Memory, ch.CPUs, ch.Pids, ch.StateMB, ch.Browser, ch.Dangerous, ch.Note, by, skills, slots, ch.ReplaceSlots, folders, ch.CacheCommand).Scan(&id); err != nil {
		return 0, err
	}
	if err := MakeEnvCurrent(ctx, q, envID, id); err != nil {
		return 0, err
	}
	return version + 1, nil
}

// PinProjectImage makes an ok build of this project whose image is still there the project's image: the project's env gets a new version holding the build's image (whose
// ref names the build, so the env is the one record of the pin, migration 0707), digest, browser and tools labels, everything else copied
// (design fn-projenv 2, "Image"). Runs read only the env version, so this is the one way a build reaches them. Run it in the transaction that records the build ok, or
// alone for "Pin this build" (a rollback). Returns the env version made.
func PinProjectImage(ctx context.Context, q Execer, projectID, buildID, by int64, note string) (int, error) {
	var ref, digest string
	var browser bool
	var tools []string
	if err := q.QueryRow(ctx, `SELECT image_ref, coalesce(image_digest,''), browser, coalesce((SELECT array_agg(t) FROM jsonb_array_elements_text(tools) t),'{}') FROM ao.project_image_builds
		WHERE id=$1 AND project_id=$2 AND status='ok' AND removed_at IS NULL`, buildID, projectID).Scan(&ref, &digest, &browser, &tools); err != nil {
		return 0, fmt.Errorf("build %d is not an ok build of this project whose image is still there: %w", buildID, err)
	}
	if digest == "" {
		return 0, fmt.Errorf("build %d has no recorded digest", buildID)
	}
	var envID int64
	if err := q.QueryRow(ctx, `SELECT id FROM ao.envs WHERE project_id=$1`, projectID).Scan(&envID); err != nil {
		return 0, fmt.Errorf("the project has no environment of its own to hold the image: %w", err)
	}
	return NewEnvVersion(ctx, q, envID, by, EnvChange{Image: &ref, Digest: &digest, Tools: tools, Browser: &browser, Note: note})
}

// splitChangedImage makes the change's image a stored reference: without a digest, which goes to the digest column (contract.SplitImage; a different digest in the two is refused).
func splitChangedImage(ch *EnvChange) error {
	if ch.Image == nil {
		return nil
	}
	var given string
	if ch.Digest != nil {
		given = *ch.Digest
	}
	bare, dig, err := contract.SplitImage(*ch.Image, given)
	if err != nil {
		return err
	}
	ch.Image = &bare
	if dig != "" {
		ch.Digest = &dig
	}
	return nil
}

// PinStackImage makes an ok stack build (one with no project, `ao image template-build`) the template environment's image, as PinProjectImage does for a project's build.
func PinStackImage(ctx context.Context, q Execer, buildID, by int64, note string) (int, error) {
	var ref, digest string
	var browser bool
	var tools []string
	if err := q.QueryRow(ctx, `SELECT image_ref, coalesce(image_digest,''), browser, coalesce((SELECT array_agg(t) FROM jsonb_array_elements_text(tools) t),'{}') FROM ao.project_image_builds
		WHERE id=$1 AND project_id IS NULL AND status='ok' AND removed_at IS NULL AND image_digest IS NOT NULL`, buildID).Scan(&ref, &digest, &browser, &tools); err != nil {
		return 0, fmt.Errorf("build %d is not an ok stack build whose image is still there: %w", buildID, err)
	}
	env, err := TemplateEnv(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("there is no template environment to hold the image: %w", err)
	}
	var prevRef, prevDigest string // the image the template had until now: what a project made before this build landed copied
	if err := q.QueryRow(ctx, `SELECT ev.image_ref, coalesce(ev.image_digest,'') FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, env).Scan(&prevRef, &prevDigest); err != nil {
		return 0, fmt.Errorf("the template env %d has no saved version: %w", env, err)
	}
	ver, err := NewEnvVersion(ctx, q, env, by, EnvChange{Image: &ref, Digest: &digest, Tools: tools, Browser: &browser, Note: note})
	if err != nil {
		return 0, err
	}
	// The install queues this build and does not wait for it (ops/deploy.sh template_image), so a project made in the first minutes holds a copy of the template as it was, the placeholder image,
	// and kept it when the build landed (real run 3). A project env that is still that copy, never saved by anyone since (version 1, the note GiveProjectEnv wrote, the template's previous
	// image), takes the template's new image with its tools and browser; one whose image or version someone made is the owner's and is left alone.
	var follow []int64
	if prevRef == ref && prevDigest == digest { // the same image again: nothing for a project to follow
		return ver, nil
	}
	if err := q.QueryRow(ctx, `SELECT coalesce(array_agg(e.id), '{}') FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id
		WHERE e.kind='project' AND ev.version=1 AND ev.note LIKE 'copied from template v%' AND ev.image_ref=$1 AND coalesce(ev.image_digest,'')=$2`, prevRef, prevDigest).Scan(&follow); err != nil {
		return 0, err
	}
	for _, id := range follow {
		if _, err := NewEnvVersion(ctx, q, id, by, EnvChange{Image: &ref, Digest: &digest, Tools: tools, Browser: &browser, Note: "image of the template, built after this project was made"}); err != nil {
			return 0, err
		}
	}
	return ver, nil
}

// ReleaseImageNote is the note of the version the record step writes when it moves the system environment to the release's image. It is its own, never env-image's, so that the next
// move knows this one as the release's.
const ReleaseImageNote = "image this release builds for the deputy-owner"

// SystemEnvImage is the system project's environment and whether the release may move its image: the version that last changed the image is the seed's or the release's own (the first
// version, the template image an earlier seed put there, a record step's move, `ao env-image` with the release's own repository, as an earlier release's record step did, or a config
// import of that repository, whose digest is the old server's). Any other image saved by a person, `ao env-image` or a config import is the owner's. "" when there is no such environment. In a transaction it locks the environment.
func SystemEnvImage(ctx context.Context, q Execer, release string) (name string, releaseOwned bool, err error) {
	var env int64
	err = q.QueryRow(ctx, `SELECT e.id, e.name FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system' AND e.current_version_id IS NOT NULL FOR UPDATE OF e`).Scan(&env, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	err = q.QueryRow(ctx, `SELECT (a.name='system' AND ((v.version=1 AND v.note<>'config import') OR v.note = ANY($2) OR (v.note='ao env-image' AND v.image_ref=$3)))
		OR (a.name='config-import' AND v.note='config import' AND regexp_replace(v.image_ref, ':[^:/]*$', '')=$3)
		FROM (SELECT version, note, created_by, image_ref, image_digest, lag(image_ref) OVER w AS ref_before, lag(image_digest) OVER w AS digest_before
			FROM ao.env_versions WHERE env_id=$1 WINDOW w AS (ORDER BY version)) v JOIN ao.actors a ON a.id=v.created_by
		WHERE v.version=1 OR v.image_ref IS DISTINCT FROM v.ref_before OR v.image_digest IS DISTINCT FROM v.digest_before ORDER BY v.version DESC LIMIT 1`,
		env, []string{ReleaseImageNote, "image of the template", "image of the template, built after this project was made"}, repoOf(release)).Scan(&releaseOwned)
	return name, releaseOwned, err
}

// repoOf is an image reference without its tag, as podman names a recorded image.
func repoOf(ref string) string {
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		return ref[:i]
	}
	return ref
}

// ImageRecipeSHA is the hash of a project's image recipe (project_image_versions.sha): the Containerfile, its build hosts and its base images. An unchanged recipe makes no new version.
func ImageRecipeSHA(stack, stackSHA, file string, hosts, bases []string) string {
	in := file + "\x00" + strings.Join(hosts, "\n") + "\x00" + strings.Join(bases, "\n")
	if stack != "" { // a stacked recipe (migration 0734) also hashes its stack; a whole recipe keeps the hash it always had
		in += "\x00" + stack + "\x00" + stackSHA
	}
	h := sha256.Sum256([]byte(in))
	return hex.EncodeToString(h[:])
}

// EnvOnImage is an environment whose current version names an image by its ref.
type EnvOnImage struct{ Name, Image string }

// EnvsOnImages are the environments whose current version names one of refs (the box images: `ao box-images build --record` gives each the digest just built), by name.
func EnvsOnImages(ctx context.Context, q Querier, refs []string) ([]EnvOnImage, error) {
	rows, err := q.Query(ctx, `SELECT e.name, ev.image_ref FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE ev.image_ref = ANY($1) ORDER BY e.name`, refs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (EnvOnImage, error) {
		var x EnvOnImage
		return x, r.Scan(&x.Name, &x.Image)
	})
}
