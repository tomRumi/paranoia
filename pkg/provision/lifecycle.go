package provision

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/store"
)

// A project's life after it is made (owner decision 2026-11-14): Archive stops it and keeps everything, Unarchive brings it back as it was, Delete removes it for good. The
// project page and `ao project delete` both call these functions: one implementation. The system project (kind system, AO itself) is never archived or deleted.

// PurgeSteps are the broker's steps of a delete, in their order (pkg/broker purge.go): the repository and the memory read their tokens from the vault, so the vault goes last.
// Each is recorded in project_provision as purge_<step> when it is done, and a delete asked again skips it.
var PurgeSteps = []string{"repo", "memory", "vault"}

// Purger runs one step of a delete outside the database and says what it removed (broker.AdminClient implements it). A step skips what is already gone.
type Purger interface {
	PurgeStep(ctx context.Context, slug, step string) (string, error)
}

// Purged is what a delete removed outside the database, per step, in words ("" when there was nothing).
type Purged struct {
	Repo, Memory, Vault, Git string
}

// busySQL counts what of project $1 is under way: a run starting or running (a memory curation run of it too, though it runs in the system project), or a card the engine has claimed (a transition in flight may start a run). Archive and delete
// wait for both.
const busySQL = `SELECT (SELECT count(*) FROM ao.runs WHERE status IN ('starting','running') AND (project_id=$1 OR chat_id IN (SELECT id FROM ao.chats WHERE curates_project=$1))),
	(SELECT count(*) FROM ao.cards WHERE project_id=$1 AND coalesce(claimed_until,'-infinity') > now()),
	(SELECT count(*) FROM ao.runs rr JOIN ao.runs c ON rr.run_key LIKE 'research:' || c.id || ':%' JOIN ao.chats ch ON ch.id=c.chat_id WHERE ch.project_id=$1 AND rr.status IN ('starting','running')),
	(SELECT count(*) FROM ao.card_research q JOIN ao.cards k ON k.id=q.card_id WHERE k.project_id=$1 AND q.state IN ('asked','running'))
	+ (SELECT count(*) FROM ao.runs rr JOIN ao.runs c ON rr.run_key LIKE 'research:' || c.id || ':c%' WHERE c.project_id=$1 AND rr.status IN ('starting','running'))`

type projRow struct {
	id       int64
	kind     string
	archived bool
	purging  bool // a delete has started: a purge step is recorded
}

func lockProject(ctx context.Context, tx pgx.Tx, slug string) (projRow, error) {
	var p projRow
	err := tx.QueryRow(ctx, `SELECT id, kind, archived_at IS NOT NULL, EXISTS (SELECT 1 FROM ao.project_provision WHERE project_id=p.id AND step LIKE 'purge_%')
		FROM ao.projects p WHERE slug=$1 FOR UPDATE`, slug).Scan(&p.id, &p.kind, &p.archived, &p.purging)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, store.ErrInput("The project " + slug + " does not exist.")
	}
	if err == nil && p.kind == "system" {
		return p, store.ErrInput("The system project " + slug + " is AO itself: it can be neither archived nor deleted.")
	}
	return p, err
}

func notBusy(ctx context.Context, tx pgx.Tx, p projRow, slug, what string) error {
	var runs, claimed, research, cardResearch int
	if err := tx.QueryRow(ctx, busySQL, p.id).Scan(&runs, &claimed, &research, &cardResearch); err != nil {
		return err
	}
	if runs > 0 {
		return store.ErrInput(fmt.Sprintf("%d run(s) of %s are live. Stop them on their cards, or wait until they end, then %s again.", runs, slug, what))
	}
	if research > 0 { // a research run belongs to no project, only to the session that asked
		return store.ErrInput(fmt.Sprintf("Research of a session about %s is running. Press End research in that session, or wait until it ends, then %s again.", slug, what))
	}
	if cardResearch > 0 { // nothing on a card ends a research; it ends by itself
		return store.ErrInput(fmt.Sprintf("Research of a card of %s is under way. Wait until it ends, then %s again.", slug, what))
	}
	if claimed > 0 {
		return store.ErrInput(fmt.Sprintf("The engine is moving %d card(s) of %s right now. Wait a few seconds, then %s again.", claimed, slug, what))
	}
	return nil
}

// Archive stops the project: the engine claims none of its cards (no new run, no move), the deputy starts no check on it, agents cannot file cards into it, and it leaves
// every list (store.ListedProjectSQL). Its settings, environment, workflow, cards, vault entries and memory stay as they are.
func Archive(ctx context.Context, db *pgxpool.Pool, slug string, by int64) error {
	return setArchived(ctx, db, slug, by, true)
}

// Unarchive brings an archived project back exactly as it was archived. Once a delete has started, it is refused: part of the project is already gone.
func Unarchive(ctx context.Context, db *pgxpool.Pool, slug string, by int64) error {
	return setArchived(ctx, db, slug, by, false)
}

func setArchived(ctx context.Context, db *pgxpool.Pool, slug string, by int64, on bool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	p, err := lockProject(ctx, tx, slug)
	if err != nil {
		return err
	}
	if !on && p.purging {
		return store.ErrInput("A delete of " + slug + " has started and stopped part way (see Archive or delete); part of it is already gone, so it cannot come back. Delete it again to finish.")
	}
	if p.archived == on {
		return nil
	}
	action, summary := "project.unarchived", "project "+slug+" unarchived"
	if on {
		if err := notBusy(ctx, tx, p, slug, "archive it"); err != nil {
			return err
		}
		action, summary = "project.archived", "project "+slug+" archived: no new runs, nothing deleted"
		if err := endSessions(ctx, tx, p.id, by); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.projects SET archived_at=CASE WHEN $2 THEN now() END WHERE id=$1`, p.id, on); err != nil {
		return store.Words(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ($1,'config',$2,$3,$4)`, by, action, p.id, summary); err != nil {
		return err
	}
	if on {
		if err := closeAlerts(ctx, tx, p.id, slug, "archived", by); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// endSessions ends the chat sessions about the project (PAR-110): their access stops in this transaction, and the chats' timer calls the named end function, which destroys the logins typed for them.
func endSessions(ctx context.Context, tx pgx.Tx, pid, by int64) error {
	for _, q := range []string{
		`UPDATE ao.proposals SET status='dropped', result='the project of the session was archived', decided_by=$2, decided_at=now() WHERE status='pending' AND chat_id IN (SELECT id FROM ao.chats WHERE project_id=$1 AND ended_at IS NULL)`,
		`UPDATE ao.proposals SET status='dropped', result='the project of the session was archived', told=true, decided_by=coalesce(decided_by,$2) WHERE kind='note' AND status IN ('queued','kept') AND chat_id IN (SELECT id FROM ao.chats WHERE project_id=$1)`,
		`UPDATE ao.session_access SET state='ended', closed_at=now(), decided_by=coalesce(decided_by,$2) WHERE state IN ('requested','allowed') AND chat_id IN (SELECT id FROM ao.chats WHERE project_id=$1)`,
		`UPDATE ao.chats SET ended_at=now(), ended_why='project', ended_by=$2, ending=ARRAY['session access'] WHERE project_id=$1 AND ended_at IS NULL`,
	} {
		if _, err := tx.Exec(ctx, q, pid, by); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `SELECT pg_notify('ao_broker','')`)
	return err
}

// deleteRows deletes the project's row and all that hangs on it. What was said in its sessions and its cards' research goes first: the cascade leaves
// the sessions' pictures and every research run behind.
func deleteRows(ctx context.Context, tx pgx.Tx, pid int64) error {
	if err := chat.ForgetCardResearch(ctx, tx, pid); err != nil {
		return err
	}
	if err := forgetSessions(ctx, tx, pid); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM ao.projects WHERE id=$1`, pid); err != nil {
		return store.Words(err)
	}
	return nil
}

// forgetSessions forgets and deletes the project's sessions, those that curated its memory too: the fence on their text goes with their row.
func forgetSessions(ctx context.Context, tx pgx.Tx, pid int64) error {
	rows, err := tx.Query(ctx, `SELECT id FROM ao.chats WHERE project_id=$1 OR curates_project=$1 ORDER BY id FOR UPDATE`, pid)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := chat.Forget(ctx, tx, id); err != nil {
			return err
		}
	}
	// now, while what the forgotten runs point at is still there: unsetting their chat_id later in the cascade rechecks every key of a row this transaction changed
	_, err = tx.Exec(ctx, `DELETE FROM ao.chats WHERE project_id=$1 OR curates_project=$1`, pid)
	return err
}

// closeAlerts closes the open alerts of the project and of its cards (alerts.project_id), so the phone is not tried for them again, with one history line that says how many.
// None is opened afterwards: ops.Store.Raise refuses an archived project.
func closeAlerts(ctx context.Context, tx pgx.Tx, pid int64, slug, what string, by int64) error {
	tag, err := tx.Exec(ctx, `UPDATE ao.alerts SET resolved_at=now(), resolved_by=(SELECT name FROM ao.actors WHERE id=$2), resolve_note=$3
		WHERE project_id=$1 AND resolved_at IS NULL`, pid, by, "project "+slug+" "+what)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, summary, link) VALUES ($1,'infra','alert.resolved',$2,$3,'/health')`, by, pid,
		fmt.Sprintf("closed %d open alert(s) of project %s", tag.RowsAffected(), slug))
	return err
}

// Delete removes the project for good, once confirm is its slug and nothing of it is under way. It archives the project (so nothing starts), then asks the broker for each
// purge step (PurgeSteps) that is not recorded as done and moves the git copies on this server aside (retireGit), recording each result in project_provision (the page shows it); then, in one transaction, it deletes every row the
// project owns (migration 0722: cards, runs, the workflow copy, the environment and its versions, ...) and the secret_refs rows of its vault paths. The history journal keeps
// its rows plus one "project.deleted" line that lists what went. A step that fails stops the delete with its words; the same call finishes it later. It runs to its end even
// when the caller goes away (a closed browser tab): a delete cut between its steps is the case the records exist for, not one to make likely.
func Delete(ctx context.Context, db *pgxpool.Pool, purge Purger, git GitCopies, slug, confirm string, by int64) (Purged, error) {
	ctx = context.WithoutCancel(ctx)
	var out Purged
	if confirm != slug {
		return out, store.ErrInput("Type the project's name, " + slug + ", to confirm the delete. Nothing was deleted.")
	}
	if purge == nil {
		return out, store.ErrInput("Deleting needs the broker (it removes the vault entries, the memory and the repository), and this instance has none. Nothing was deleted.")
	}
	id, err := archiveForDelete(ctx, db, slug, by)
	if err != nil {
		return out, err
	}
	said, err := purgeSteps(ctx, db, purge, id, slug)
	if err != nil {
		return out, err
	}
	gitSaid, err := retireGit(ctx, db, id, slug, git)
	if err != nil {
		return out, fmt.Errorf("the delete of %s stopped at its git copy (%v); what came before is removed, and the project stays archived. Delete it again to finish", slug, err)
	}
	out = Purged{Repo: said["repo"], Memory: said["memory"], Vault: said["vault"], Git: gitSaid}
	tx, err := db.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	p, err := lockProject(ctx, tx, slug)
	if err != nil {
		return out, err
	}
	if !p.archived {
		return out, store.ErrInput("The project " + slug + " is not archived any more; nothing more was deleted.")
	}
	if err := notBusy(ctx, tx, p, slug, "delete it"); err != nil {
		return out, err
	}
	if err := notBuilding(ctx, tx, p.id, slug); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('ao.purge_project', $1, true)`, fmt.Sprint(p.id)); err != nil {
		return out, err
	}
	// what was removed earlier is a tombstone that still names its credential (migration 0739); the project's secrets go with it, so the tombstones stop naming them (a removed tool
	// server goes whole: nothing else points at it)
	if err := releaseTombstones(ctx, tx, "projects/"+slug+"/%", memRefs(slug)); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM ao.secret_refs WHERE bao_path LIKE $1 OR name LIKE $2`, "projects/"+slug+"/%", memRefs(slug)); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23503" {
			return out, store.ErrInput("A secret of " + slug + " is still used by an MCP server or a provider; take it out there, then delete it again. Its repository, memory and vault entries are already removed; the project stays archived.")
		}
		return out, err
	}
	if err := closeAlerts(ctx, tx, p.id, slug, "deleted", by); err != nil { // what an earlier version's archive left open
		return out, err
	}
	if err := deleteRows(ctx, tx, p.id); err != nil {
		return out, err
	}
	summary := "project " + slug + " deleted: its cards, runs, workflow copy, environment and secret declarations; repository: " + orNone(out.Repo) +
		"; memory: " + orNone(out.Memory) + "; vault: " + orNone(out.Vault) + "; git copy on this server: " + out.Git
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ($1,'config','project.deleted',$2,$3)`, by, p.id, summary); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// purgeSteps runs the broker's steps of the delete, each recorded; one recorded ok is not run again. It answers what each step said.
func purgeSteps(ctx context.Context, db *pgxpool.Pool, purge Purger, id int64, slug string) (map[string]string, error) {
	said := map[string]string{}
	for _, step := range PurgeSteps {
		var done bool
		var detail string
		db.QueryRow(ctx, `SELECT status='ok', detail FROM ao.project_provision WHERE project_id=$1 AND step=$2`, id, "purge_"+step).Scan(&done, &detail)
		if done {
			said[step] = detail
			continue
		}
		words, err := purge.PurgeStep(ctx, slug, step)
		status, rec := "ok", words
		if err != nil {
			status, rec = "failed", err.Error()
		}
		if _, werr := db.Exec(ctx, `INSERT INTO ao.project_provision(project_id, step, status, detail, at) VALUES ($1,$2,$3,$4,now())
			ON CONFLICT (project_id, step) DO UPDATE SET status=EXCLUDED.status, detail=EXCLUDED.detail, at=now()`, id, "purge_"+step, status, rec); werr != nil && err == nil {
			return nil, fmt.Errorf("the delete of %s did its %s step but could not record it (%v); delete it again to finish", slug, step, werr)
		}
		if err != nil {
			return nil, fmt.Errorf("the delete of %s stopped at its %s step (%v); what came before is removed, and the project stays archived. Delete it again to finish", slug, step, err)
		}
		said[step] = words
	}
	return said, nil
}

// notBuilding refuses while an image of the project is being built: the build would load an image nothing names any more.
func notBuilding(ctx context.Context, tx pgx.Tx, project int64, slug string) error {
	var building bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.project_image_builds WHERE project_id=$1 AND status='running')`, project).Scan(&building); err != nil {
		return err
	}
	if building {
		return store.ErrInput("An image of " + slug + " is being built. Delete it again when the build has ended.")
	}
	return nil
}

// GitCopies moves a project's git copies on this server out of the way (gitsync.Store).
type GitCopies interface {
	Retire(ctx context.Context, project string) (moved bool, err error)
}

// retireGit is the delete's step for the git copy. It runs on every delete, a step recorded ok too: the delete's last part can still refuse, and a fetch of the view copy that was under
// way can have made the copy again.
func retireGit(ctx context.Context, db *pgxpool.Pool, project int64, slug string, git GitCopies) (string, error) {
	var before string
	err := db.QueryRow(ctx, `SELECT coalesce(detail,'') FROM ao.project_provision WHERE project_id=$1 AND step='purge_git' AND status='ok'`, project).Scan(&before)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	status, detail, moved := "ok", "no git store on this install", false
	var failed error
	if git != nil {
		moved, failed = git.Retire(ctx, slug)
		switch {
		case failed != nil:
			status, detail = "failed", failed.Error()
		case moved:
			detail = "moved aside, removed at the next clean-up"
		case before != "":
			detail = before
		default:
			detail = "none on this server"
		}
	}
	if _, err := db.Exec(ctx, `INSERT INTO ao.project_provision(project_id, step, status, detail) VALUES ($1,'purge_git',$2,$3)
		ON CONFLICT (project_id, step) DO UPDATE SET status=EXCLUDED.status, detail=EXCLUDED.detail, at=now()`, project, status, detail); err != nil {
		return "", err
	}
	return detail, failed
}

// archiveForDelete archives the project (when it is not already) with the delete's own checks, before anything is removed: nothing of it under way, and no secret of it used
// by an MCP server or a provider (which outlive the project).
func archiveForDelete(ctx context.Context, db *pgxpool.Pool, slug string, by int64) (int64, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	p, err := lockProject(ctx, tx, slug)
	if err != nil {
		return 0, err
	}
	if err := notBusy(ctx, tx, p, slug, "delete it"); err != nil {
		return 0, err
	}
	if err := notBuilding(ctx, tx, p.id, slug); err != nil {
		return 0, err
	}
	if err := ownServersGo(ctx, tx, p.id, slug, by); err != nil {
		return 0, err
	}
	var users []string
	if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT u.name ORDER BY u.name), '{}') FROM ao.secret_refs r JOIN (
			SELECT name, rw_secret_ref_id AS ref FROM ao.mcp_servers WHERE removed_at IS NULL UNION ALL SELECT name, ro_secret_ref_id FROM ao.mcp_servers WHERE removed_at IS NULL
			UNION ALL SELECT name, user_secret_ref_id FROM ao.mcp_servers WHERE removed_at IS NULL UNION ALL SELECT name, secret_ref_id FROM ao.providers WHERE removed_at IS NULL) u ON u.ref=r.id
		WHERE r.bao_path LIKE $1 OR r.name LIKE $2`, "projects/"+slug+"/%", memRefs(slug)).Scan(&users); err != nil {
		return 0, err
	}
	if len(users) > 0 {
		return 0, store.ErrInput("A secret of " + slug + " is used by " + strings.Join(users, ", ") + " (an MCP server or a provider, which outlive the project); take it out there first. Nothing was deleted.")
	}
	if p.archived {
		return p.id, nil
	}
	if err := endSessions(ctx, tx, p.id, by); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE id=$1`, p.id); err != nil {
		return 0, store.Words(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ($1,'config','project.archived',$2,$3)`, by, p.id, "project "+slug+" archived for its delete"); err != nil {
		return 0, err
	}
	if err := closeAlerts(ctx, tx, p.id, slug, "archived for its delete", by); err != nil {
		return 0, err
	}
	return p.id, tx.Commit(ctx)
}

// ownServersGo removes the MCP servers that are the project's own: scoped to it (mcp_servers.project_id, migration 0727) or holding only secrets of the project, and no
// other project's slot and no environment but the project's own lists them, no live run has them and they are not given to every run. A scoped one that another project
// still uses stays, and lets go of the project (the key's SET NULL): it is then every project's. Its keys go with the project (owner, Task 3), so such a server would be left pointing at
// nothing; one that anything else uses still refuses the delete.
func ownServersGo(ctx context.Context, tx pgx.Tx, pid int64, slug string, by int64) error {
	mine := `(r.bao_path LIKE $1 OR r.name LIKE $2)`
	rows, err := tx.Query(ctx, `SELECT m.id, m.name FROM ao.mcp_servers m
		WHERE (m.project_id=$3 OR (EXISTS (SELECT 1 FROM ao.secret_refs r WHERE r.id IN (m.rw_secret_ref_id, m.ro_secret_ref_id, m.user_secret_ref_id) AND `+mine+`)
		AND NOT EXISTS (SELECT 1 FROM ao.secret_refs r WHERE r.id IN (m.rw_secret_ref_id, m.ro_secret_ref_id, m.user_secret_ref_id) AND NOT `+mine+`)))
		AND NOT EXISTS (SELECT 1 FROM `+store.SlotAnswersSQL+` a WHERE a.server=m.id::text AND a.project_id<>$3)
		AND NOT EXISTS (SELECT 1 FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE m.id = ANY(ev.mcp_server_ids) AND e.project_id IS DISTINCT FROM $3)
		AND NOT EXISTS (SELECT 1 FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id WHERE r.status IN ('starting','running') AND m.id = ANY(ev.mcp_server_ids))
		AND NOT m.all_runs
		ORDER BY m.name`, "projects/"+slug+"/%", memRefs(slug), pid)
	if err != nil {
		return err
	}
	type srv struct {
		id   int64
		name string
	}
	var own []srv
	for rows.Next() {
		var s srv
		if err := rows.Scan(&s.id, &s.name); err != nil {
			rows.Close()
			return err
		}
		own = append(own, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range own { // the project's own server goes for good with its secrets: no tombstone, which would name a secret that is deleted (a Remove on the Integrations page keeps one)
		if err := purgeServers(ctx, tx, `id=$1`, s.id); err != nil {
			return store.Words(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, summary, link) VALUES ($1,'config','mcp.removed',$2,'/integrations/tools')`, by,
			"removed the MCP server "+s.name+" (it was the project "+slug+"'s own: its secrets went with the project)"); err != nil {
			return err
		}
	}
	return nil
}

// purgeServers deletes the tool servers (and their tools' classes) that where selects, for good.
func purgeServers(ctx context.Context, tx pgx.Tx, where string, args ...any) error {
	if _, err := tx.Exec(ctx, `DELETE FROM ao.mcp_tools WHERE server_id IN (SELECT id FROM ao.mcp_servers WHERE `+where+`)`, args...); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM ao.mcp_servers WHERE `+where, args...)
	return err
}

// memRefs is the LIKE pattern of the secret_refs rows of the project's memory namespace (memory/<ns>/<field>); a slug that names no namespace matches nothing.
func memRefs(slug string) string {
	ns, err := memory.ProjectNS(slug)
	if err != nil {
		return ""
	}
	return "memory/" + ns + "/%"
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// releaseTombstones lets the removed objects (migration 0739) stop naming the credentials whose path or name matches: a removed skill source, code host or provider loses the pointer,
// a removed tool server is deleted with its tools' classes.
func releaseTombstones(ctx context.Context, tx pgx.Tx, pathLike, nameLike string) error {
	gone := `(SELECT id FROM ao.secret_refs WHERE bao_path LIKE $1 OR name LIKE $2)`
	for _, q := range []string{
		`UPDATE ao.skill_sources SET credential_id=NULL WHERE removed_at IS NOT NULL AND credential_id IN ` + gone,
		`UPDATE ao.code_hosts SET token_ref_id=CASE WHEN token_ref_id IN ` + gone + ` THEN NULL ELSE token_ref_id END, webhook_ref_id=CASE WHEN webhook_ref_id IN ` + gone + ` THEN NULL ELSE webhook_ref_id END WHERE removed_at IS NOT NULL AND (token_ref_id IN ` + gone + ` OR webhook_ref_id IN ` + gone + `)`,
		`UPDATE ao.providers SET secret_ref_id=NULL WHERE removed_at IS NOT NULL AND secret_ref_id IN ` + gone,
	} {
		if _, err := tx.Exec(ctx, q, pathLike, nameLike); err != nil {
			return err
		}
	}
	return purgeServers(ctx, tx, `removed_at IS NOT NULL AND EXISTS (SELECT 1 FROM ao.secret_refs r WHERE r.id IN (rw_secret_ref_id, ro_secret_ref_id, user_secret_ref_id) AND (r.bao_path LIKE $1 OR r.name LIKE $2))`, pathLike, nameLike)
}
