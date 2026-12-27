package imagebuild

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// projectImages is how a project's built image is named (begin); the stacks' images and what the box builds for itself are named otherwise.
const projectImages = "localhost/ao-project-"

// Orphans removes the project images and build folders that no build in the database names and that are older than keep: what is left of a deleted project. An image an environment version
// names stays, its build row or not. The folders and images are listed before the database is read, so a build started meanwhile is never taken. One that cannot be removed does not
// stop the others and is found again by the next call. An empty Dir leaves the folders alone. dry only names them.
//
// An image's name carries no instance: a process with another database and the same podman user would take this install's images for leftovers. Each install has its own user.
func (r *Runner) Orphans(ctx context.Context, keep time.Duration, dry bool) ([]string, error) {
	var errs []error
	var folders []int64
	if r.Dir != "" {
		ents, err := os.ReadDir(r.Dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for _, e := range ents {
			id, err := strconv.ParseInt(e.Name(), 10, 64)
			if err != nil || !e.IsDir() || idDir(id) != e.Name() {
				continue
			}
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) >= keep {
				folders = append(folders, id)
			}
		}
	}
	images, err := r.images(ctx, keep)
	if err != nil {
		errs = append(errs, err)
	}
	if len(folders) == 0 && len(images) == 0 {
		return nil, errors.Join(errs...)
	}
	rows, err := r.DB.Query(ctx, `SELECT id, image_ref FROM ao.project_image_builds UNION ALL SELECT 0, image_ref FROM ao.env_versions`)
	if err != nil {
		return nil, errors.Join(append(errs, err)...)
	}
	ids, refs := map[int64]bool{}, map[string]bool{}
	for rows.Next() {
		var id int64
		var ref string
		if err := rows.Scan(&id, &ref); err != nil {
			rows.Close()
			return nil, errors.Join(append(errs, err)...)
		}
		ids[id], refs[ref] = true, true
	}
	if err := rows.Err(); err != nil { // half a list would make the rest look like leftovers
		return nil, errors.Join(append(errs, err)...)
	}
	var gone []string
	for _, ref := range images {
		if ctx.Err() != nil { // a command with a time limit: the rest is found by the next call
			return gone, errors.Join(append(errs, ctx.Err())...)
		}
		if refs[ref] {
			continue
		}
		if !dry {
			if out, err := r.run(ctx, "podman", "rmi", "--ignore", ref); err != nil {
				errs = append(errs, fmt.Errorf("remove image %s: %v: %s", ref, err, out))
				continue
			}
		}
		gone = append(gone, "image "+ref+" of no build removed")
	}
	for _, id := range folders {
		if ctx.Err() != nil {
			return gone, errors.Join(append(errs, ctx.Err())...)
		}
		if ids[id] {
			continue
		}
		if !dry { // the build's own store holds files of the user namespace's other users
			if out, err := r.run(ctx, "podman", "unshare", "rm", "-rf", r.dir(id)); err != nil {
				errs = append(errs, fmt.Errorf("remove build folder %s: %v: %s", r.dir(id), err, out))
				continue
			}
		}
		gone = append(gone, "build folder "+idDir(id)+" of no build removed")
	}
	return gone, errors.Join(errs...)
}

// images names the project images podman holds that were made more than keep ago.
func (r *Runner) images(ctx context.Context, keep time.Duration) ([]string, error) {
	out, err := r.run(ctx, "podman", "images", "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("list images: %v: %s", err, out)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	if i := strings.Index("\n"+out, "\n["); i > 0 { // warnings on stderr come before the list
		out = out[i:]
	}
	var all []struct {
		Names   []string
		Created int64
	}
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	var names []string
	for _, i := range all {
		for _, n := range i.Names {
			if strings.HasPrefix(n, projectImages) && time.Since(time.Unix(i.Created, 0)) >= keep {
				names = append(names, n)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
