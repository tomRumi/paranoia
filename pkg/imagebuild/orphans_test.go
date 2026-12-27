package imagebuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// PAR-230 A2, A4: what deleted projects left (images and build folders of no build) goes, beside what stays: the builds of projects, archived ones too, an image an environment
// version names though no build row does (a restored database), the stacks' images, box-images, and what is just being made. One that cannot be removed does not stop the others.
func TestOrphansRemovesOnlyWhatNoBuildNames(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	var id int64
	f.save(t, "FROM "+baseAlp+"\n")
	if err := f.pool.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id, version_id, status, ended_at, image_ref, image_digest, minutes, memory, cpus, pids, created_by)
		SELECT $1, id, 'ok', now(), 'localhost/ao-project-kept:1','sha256:'||repeat('a',64),30,'4g',1,512,$2 FROM ao.project_image_versions WHERE project_id=$1 RETURNING id`, f.project, f.owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE id=$1`, f.project); err != nil {
		t.Fatal(err)
	}
	// env_versions rows are immutable: a new version of the first env names the image
	if _, err := f.pool.Exec(ctx, `INSERT INTO ao.env_versions OVERRIDING SYSTEM VALUE SELECT (r).* FROM (SELECT jsonb_populate_record(v, jsonb_build_object('id', v.id+100000, 'version', v.version+100,
		'image_ref', 'localhost/ao-project-env:7')) AS r FROM ao.env_versions v ORDER BY v.id LIMIT 1) x`); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	mk := func(name string, when time.Time) {
		p := filepath.Join(f.r.Dir, name)
		os.MkdirAll(p, 0o700)
		os.Chtimes(p, when, when)
	}
	mk(idDir(id), old)
	mk("900001", old)
	mk("900002", old)
	mk("900003", time.Now())
	mk("box-images", old)
	list := fmt.Sprintf(`time="x" level=warning msg="a warning"
[{"Names":["localhost/ao-project-kept:1"],"Created":%[1]d},{"Names":["localhost/ao-project-env:7"],"Created":%[1]d},{"Names":["localhost/ao-project-gone:2"],"Created":%[1]d},
{"Names":["localhost/ao-project-gone:3"],"Created":%[1]d},{"Names":["localhost/ao-project-young:4"],"Created":%[2]d},{"Names":["localhost/ao-stack-go:1"],"Created":%[1]d}]`, old.Unix(), time.Now().Unix())
	var removed []string
	broken := map[string]bool{"localhost/ao-project-gone:2": true, f.r.Dir + "/900001": true} // the first removal of each fails once
	f.r.Exec = func(_ context.Context, _ string, args ...string) (string, error) {
		if args[0] == "images" {
			return list, nil
		}
		what := args[len(args)-1]
		if broken[what] {
			delete(broken, what)
			return "in use", errors.New("exit status 2")
		}
		removed = append(removed, strings.Join(args, " "))
		if args[0] == "unshare" {
			return "", os.RemoveAll(what)
		}
		list = strings.Replace(list, what, "localhost/ao-removed", 1)
		return "", nil
	}
	want := func(lines ...string) {
		t.Helper()
		slices.Sort(removed)
		if !slices.Equal(removed, lines) {
			t.Errorf("removed %q, want %q", removed, lines)
		}
		removed = nil
	}
	if acts, err := f.r.Orphans(ctx, 10*time.Minute, true); err != nil || len(acts) != 4 {
		t.Fatalf("a dry run: %q %v", acts, err)
	}
	want()
	if _, err := f.r.Orphans(ctx, 10*time.Minute, false); err == nil || !strings.Contains(err.Error(), "gone:2") || !strings.Contains(err.Error(), "900001") {
		t.Fatalf("the failures are not said: %v", err)
	}
	want("rmi --ignore localhost/ao-project-gone:3", "unshare rm -rf "+f.r.Dir+"/900002")
	if _, err := f.r.Orphans(ctx, 10*time.Minute, false); err != nil {
		t.Fatal(err)
	}
	want("rmi --ignore localhost/ao-project-gone:2", "unshare rm -rf "+f.r.Dir+"/900001")
}

// PAR-230: an archived project starts no build, so no image appears between the delete's check and its rows.
func TestAnArchivedProjectStartsNoBuild(t *testing.T) {
	f := newFixture(t)
	f.save(t, "FROM "+baseAlp+"\n")
	if _, err := f.pool.Exec(context.Background(), `UPDATE ao.projects SET archived_at=now() WHERE id=$1`, f.project); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Start(context.Background(), f.project, f.owner); err == nil || !strings.Contains(err.Error(), "archived") {
		t.Fatalf("a build of an archived project: %v", err)
	}
}
