package main

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	deputytools "agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/pkg/store"
)

// imageBuilder is what imagebuild.Runner is to the deputy-owner's actions and to the alerts.
type imageBuilder interface {
	Start(ctx context.Context, projectID, by int64) (int64, error)
	Log(id int64, max int64) string
}

// deputyImages is a project's Image page: the recipe, Save and build (imagebuild.SaveOver, Runner.Start) and the list of builds. The project is found as the page finds it, so the
// system project is not.
type deputyImages struct {
	DB  *pgxpool.Pool
	Run imageBuilder // nil: this instance has no walls, so it cannot build
}

func newDeputyImages(pool *pgxpool.Pool, r *imagebuild.Runner) deputyImages {
	if r == nil {
		return deputyImages{DB: pool}
	}
	return deputyImages{DB: pool, Run: r}
}

func (d deputyImages) project(ctx context.Context, slug string) (int64, error) {
	var id int64
	if d.DB.QueryRow(ctx, `SELECT p.id FROM ao.projects p WHERE p.slug=$1 AND `+store.ListedProjectSQL, slug).Scan(&id) != nil {
		return 0, contract.Refuse(404, "There is no project %q with an image page.", slug)
	}
	return id, nil
}

func recipePage(slug string) string {
	href, _ := blockfix.ImageRecipe(slug)
	return href
}

// buildable is the project an action may start a build of: this instance builds, and the deputy-owner's tries are not spent.
func (d deputyImages) buildable(ctx context.Context, slug string) (int64, error) {
	if d.Run == nil {
		return 0, contract.Refuse(503, "This instance is not set up to build images (no holder or builder image, AO_HOLDER_IMAGE and AO_BUILDER_IMAGE).")
	}
	id, err := d.project(ctx, slug)
	if err != nil {
		return 0, err
	}
	spent, err := store.DeputyImageTriesSpent(ctx, d.DB, id, slug, recipePage(slug))
	if err == nil && spent != "" {
		err = contract.Refuse(409, "Not built. %s", spent)
	}
	return id, err
}

func (d deputyImages) Rebuild(ctx context.Context, by int64, slug string) (int64, error) {
	id, err := d.buildable(ctx, slug)
	if err != nil {
		return 0, err
	}
	b, err := d.Run.Start(ctx, id, by)
	if err != nil && b == 0 {
		return 0, err
	}
	return b, nil // a build that failed to start has its row and its reason: updates_image_builds shows them
}

func actionBuild(b imagebuild.Build) actions.ImageBuild {
	return actions.ImageBuild{ID: b.ID, Version: b.Version, Status: b.Status, Reason: string(deputytools.RedactPatterns([]byte(b.Reason))), Ref: b.Ref}
}

func (d deputyImages) Builds(ctx context.Context, slug string) ([]actions.ImageBuild, error) {
	id, err := d.project(ctx, slug)
	if err != nil {
		return nil, err
	}
	bs, err := imagebuild.Builds(ctx, d.DB, id, 10)
	var out []actions.ImageBuild
	for _, b := range bs {
		out = append(out, actionBuild(b))
	}
	return out, err
}

// buildLogEnd is the end of a build's log, at most 4000 bytes from a line's start, with what looks like a secret taken out: it is read before it is cut, so no secret is halved.
func buildLogEnd(run imageBuilder, id int64) string {
	if run == nil {
		return ""
	}
	const keep = 4000
	s := strings.TrimSpace(strings.ToValidUTF8(string(deputytools.RedactPatterns([]byte(run.Log(id, 4*keep)))), ""))
	if len(s) <= keep {
		return s
	}
	i := len(s) - keep
	if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
		return s[i+n+1:]
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

func (d deputyImages) Recipe(ctx context.Context, slug string) (actions.ImageState, error) {
	var st actions.ImageState
	id, err := d.project(ctx, slug)
	if err != nil {
		return st, err
	}
	vers, err := imagebuild.Versions(ctx, d.DB, id)
	if err != nil {
		return st, err
	}
	st.Recipe = actions.ImageRecipe{Stack: imagebuild.DefaultStack, OwnPart: imagebuild.EmptyPart} // as the Image page shows a project with none saved
	if len(vers) > 0 {
		v := vers[0]
		st.Recipe = actions.ImageRecipe{Base: v.Version, Stack: v.Stack, OwnPart: v.Containerfile, BuildHosts: v.Hosts, BaseImages: v.Bases, Note: v.Note}
	}
	stacks, err := imagebuild.Stacks()
	if err != nil {
		return st, err
	}
	for _, s := range stacks {
		st.Stacks = append(st.Stacks, s.Name)
	}
	bs, err := imagebuild.Builds(ctx, d.DB, id, 1)
	if err != nil || len(bs) == 0 {
		return st, err
	}
	b := actionBuild(bs[0])
	st.Build, st.LogEnd = &b, buildLogEnd(d.Run, b.ID)
	refused, err := imagebuild.Refusals(ctx, d.DB, b.ID)
	for _, r := range refused {
		st.RefusedHosts = append(st.RefusedHosts, r.Host)
	}
	return st, err
}

func (d deputyImages) SaveAndBuild(ctx context.Context, by int64, slug string, rc actions.ImageRecipe) (actions.ImageSaved, error) {
	var out actions.ImageSaved
	id, err := d.buildable(ctx, slug) // before the save: a recipe of the deputy-owner's that cannot be built is not saved either
	if err != nil {
		return out, err
	}
	never, err := neverHosts(ctx, d.DB)
	if err != nil {
		return out, err
	}
	out.Version, err = imagebuild.SaveOver(ctx, d.DB, id, by, rc.Base, imagebuild.Recipe{Stack: rc.Stack, File: rc.OwnPart, Note: strings.TrimSpace(rc.Note),
		Hosts: imagebuild.ParseHosts(strings.Join(rc.BuildHosts, "\n")), Bases: imagebuild.ParseHosts(strings.Join(rc.BaseImages, "\n"))}, never)
	if err != nil {
		return out, err
	}
	out.Build, err = d.Run.Start(ctx, id, by)
	if err != nil {
		out.Problem = err.Error()
		return out, nil // the recipe is saved: the answer says both
	}
	out.Status = "running"
	return out, nil
}
