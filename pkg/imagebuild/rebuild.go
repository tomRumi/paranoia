package imagebuild

// A restore brings back the database, not the images that were built on the old server (PAR-47): those are built again from their recipes, one at a time.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// Lost is an environment whose image is not in this server's store. Project 0 is the template environment. Stack: the image is that stack's own, with no recipe. Build: it can be
// built again here (Why says why not).
type Lost struct {
	Project            int64
	Name, Image, Stack string
	Build              bool
	Why                string
}

// Missing lists the lost images, the template's first: building it also moves the projects that hold a copy of its image.
func (r *Runner) Missing(ctx context.Context, present func(context.Context, string) (bool, error)) ([]Lost, error) {
	rows, err := r.DB.Query(ctx, `SELECT coalesce(p.id,0), coalesce(p.slug,'the template'), ev.image_ref, coalesce(ev.image_digest,''),
			EXISTS (SELECT 1 FROM ao.project_image_versions v WHERE v.project_id=p.id),
			coalesce((SELECT b.stack FROM ao.project_image_builds b WHERE b.project_id IS NULL AND b.status='ok' AND b.image_digest=ev.image_digest ORDER BY b.id DESC LIMIT 1),'')
		FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id LEFT JOIN ao.projects p ON p.id=e.project_id
		WHERE e.kind='template' OR (e.kind='project' AND p.archived_at IS NULL) ORDER BY e.kind<>'template', p.id`)
	if err != nil {
		return nil, err
	}
	type env struct {
		Project           int64
		Name, Ref, Digest string
		Recipe            bool
		Stack             string
	}
	envs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[env])
	if err != nil {
		return nil, err
	}
	var out []Lost
	for _, e := range envs {
		image := e.Ref
		if e.Digest != "" {
			if image, err = contract.PinnedImage(e.Ref, e.Digest); err != nil {
				return nil, fmt.Errorf("the image of %s: %w", e.Name, err)
			}
		}
		ok, err := present(ctx, image)
		if err != nil {
			return nil, err
		}
		if ok {
			continue
		}
		l := Lost{Project: e.Project, Name: e.Name, Image: image}
		switch {
		case !strings.HasPrefix(e.Ref, "localhost/"):
			l.Why = "it was not built here: pull it, or set another image"
		case e.Recipe:
			l.Build = true
		case e.Stack != "":
			l.Build, l.Stack = true, e.Stack
		default:
			l.Why = "it has no recipe"
		}
		out = append(out, l)
	}
	return out, nil
}

// Rebuild builds every lost image that can be built, one at a time. tick waits a moment between two looks at the running build, which the app's loop ends (Reconcile). The error says
// that a build failed; say got the reason.
func (r *Runner) Rebuild(ctx context.Context, by int64, present func(context.Context, string) (bool, error), tick func(context.Context) error, say func(string)) error {
	tried := map[int64]bool{}
	failed := 0
	for {
		lost, err := r.Missing(ctx, present)
		if err != nil {
			return err
		}
		var next *Lost
		for i := range lost {
			if !tried[lost[i].Project] && lost[i].Build {
				next = &lost[i]
				break
			}
		}
		if next == nil {
			for _, l := range lost {
				if !l.Build {
					say(fmt.Sprintf("%s: %s is not on this server and was not built: %s", l.Name, l.Image, l.Why))
				}
			}
			if failed > 0 {
				return fmt.Errorf("%d image(s) could not be built", failed)
			}
			return nil
		}
		tried[next.Project] = true
		id, err := r.buildLost(ctx, *next, by)
		if err != nil {
			failed++
			say(next.Name + ": " + err.Error())
			continue
		}
		say(fmt.Sprintf("%s: build %d started", next.Name, id))
		status, reason, err := r.await(ctx, id, tick)
		if err != nil {
			return err
		}
		if status != "ok" {
			failed++
			say(fmt.Sprintf("%s: build %d %s: %s", next.Name, id, status, reason))
			continue
		}
		say(fmt.Sprintf("%s: build %d is its image now", next.Name, id))
	}
}

// buildLost starts the build of l, or takes the one that is running already. A project on a stack's own image gets that stack as its recipe: the template's new image goes only to projects
// nobody has saved settings of (store.PinStackImage).
func (r *Runner) buildLost(ctx context.Context, l Lost, by int64) (int64, error) {
	var project *int64
	if l.Project != 0 {
		project = &l.Project
	}
	var id int64
	err := r.DB.QueryRow(ctx, `SELECT id FROM ao.project_image_builds WHERE status='running' AND project_id IS NOT DISTINCT FROM $1 AND ($1::bigint IS NOT NULL OR stack=$2)`, project, l.Stack).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	if project == nil {
		return r.StartStack(ctx, l.Stack, by)
	}
	if l.Stack != "" {
		never, err := r.never(ctx)
		if err != nil {
			return 0, err
		}
		if _, err := SaveOver(ctx, r.DB, l.Project, by, 0, Recipe{Stack: l.Stack, File: EmptyPart, Note: "the stack's image it used, built again after a restore"}, never); err != nil {
			return 0, err
		}
	}
	return r.Start(ctx, *project, by)
}

// await follows a build to its end; one still running long after its own time limit means nothing is there to end it.
func (r *Runner) await(ctx context.Context, id int64, tick func(context.Context) error) (status, reason string, err error) {
	for {
		var late bool
		if err := r.DB.QueryRow(ctx, `SELECT status, coalesce(reason,''), now() > started_at + (minutes+10) * interval '1 minute' FROM ao.project_image_builds WHERE id=$1`, id).Scan(&status, &reason, &late); err != nil {
			return "", "", err
		}
		if status != "running" {
			return status, reason, nil
		}
		if late {
			return "", "", fmt.Errorf("build %d did not end: is the app running?", id)
		}
		if err := tick(ctx); err != nil {
			return "", "", err
		}
	}
}
