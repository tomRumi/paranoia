package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
)

// ImageCheck is what one image was found to hold: the domain's type, which the Environment plan and the Image page both read.
type ImageCheck = environment.ImageCheck

// ShownImage is an image reference joined to its digest as a page shows it, once: a reference that already holds the same digest (the older rows do) is not joined to it again; a
// reference and a digest of two images are shown as they are, said.
func ShownImage(ref, digest string) string {
	if img, err := contract.PinnedImage(ref, digest); err == nil {
		return img
	}
	return ref + " (recorded digest " + digest + ")"
}

// ImageNeeds is every command an installed harness's manifest says it needs in the image (manifest "needs"), sorted.
func ImageNeeds(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) ([]string, error) {
	var needs []string
	err := q.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT n ORDER BY n), '{}') FROM ao.harness_versions h,
		jsonb_array_elements_text(CASE WHEN jsonb_typeof(h.manifest->'needs')='array' THEN h.manifest->'needs' ELSE '[]' END) n WHERE n <> ''`).Scan(&needs)
	return needs, err
}

// ImageCheckOf is what the image of digest was found to hold (ao.image_checks); nil: it was never checked.
func ImageCheckOf(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, digest string) (*environment.ImageCheck, error) {
	var c environment.ImageCheck
	err := q.QueryRow(ctx, `SELECT probed, missing, checked_at FROM ao.image_checks WHERE digest=$1`, digest).Scan(&c.Probed, &c.Missing, &c.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (e environmentRepo) ImageNeeds(ctx context.Context) ([]string, error) {
	return ImageNeeds(ctx, e.q)
}

// TemplateStack is the stack a project made from a template starts on, and the template environment's image (imagebuild.DefaultStack is this).
const TemplateStack = "runtime"

func (e environmentRepo) ImageBuild(ctx context.Context, project string) (*environment.ImageBuild, error) {
	var b environment.ImageBuild
	// the project's own build, or a build of the stack it stands on: its newest recipe's stack, or (no recipe saved: the image came from the template) the template's runtime stack. A
	// whole Containerfile of its own stands on no stack, so no stack build is its cause.
	err := e.q.QueryRow(ctx, `SELECT b.id, b.status, coalesce(b.reason,'') FROM ao.project_image_builds b
		WHERE b.project_id=(SELECT id FROM ao.projects WHERE slug=$1)
		   OR (b.project_id IS NULL AND b.stack = CASE WHEN EXISTS (SELECT 1 FROM ao.project_image_versions v WHERE v.project_id=(SELECT id FROM ao.projects WHERE slug=$1))
		        THEN (SELECT v.stack FROM ao.project_image_versions v WHERE v.project_id=(SELECT id FROM ao.projects WHERE slug=$1) ORDER BY v.version DESC LIMIT 1)
		        ELSE $2 END)
		ORDER BY b.id DESC LIMIT 1`, project, TemplateStack).Scan(&b.ID, &b.Status, &b.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (e environmentRepo) FolderIncomplete(ctx context.Context, project string) (bool, error) {
	var id int64
	if err := e.q.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, project).Scan(&id); err != nil {
		return false, err
	}
	return ProjectIncomplete(ctx, e.q, id)
}

func (e environmentRepo) ImageCheck(ctx context.Context, digest string) (*environment.ImageCheck, error) {
	return ImageCheckOf(ctx, e.q, digest)
}
