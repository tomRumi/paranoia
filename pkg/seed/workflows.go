package seed

// The workflow part of the seed: seed/graphs/*.json become templates and their versions, and the seed never reverts a version the owner saved in the designer.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
)

// seedWorkflows adds the workflows of seed/graphs/*.json (a new version only when the file's hash differs from the current one, and only over a version the seed wrote itself:
// a version the owner saved in the designer stands) and returns the parsed graphs by slug, for binding the projects it makes.
func seedWorkflows(ctx context.Context, tx pgx.Tx, root string, sys int64) (map[string]*graph.Graph, []string, error) {
	var err error
	var out []string
	x, q := stepper(ctx, tx, &err)
	files, _ := filepath.Glob(filepath.Join(root, "graphs", "*.json"))
	graphs := map[string]*graph.Graph{}
	for _, f := range files {
		raw, rerr := os.ReadFile(f)
		if rerr != nil {
			return nil, nil, rerr
		}
		g, perr := graph.Parse(raw)
		if perr != nil {
			return nil, nil, fmt.Errorf("%s: %w", f, perr)
		}
		if errs := graph.Validate(g, graph.Catalog{}); len(errs) > 0 { // the structural rules of design 4.2; the names are the designer's business
			return nil, nil, fmt.Errorf("%s breaks the workflow rules: %s", filepath.Base(f), strings.Join(errs, "; "))
		}
		slug := strings.TrimSuffix(filepath.Base(f), ".json")
		graphs[slug] = g
		var wid int64
		q(`WITH i AS (INSERT INTO ao.workflows(slug,name,kind) VALUES ($1,$2,'template') ON CONFLICT (slug) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.workflows WHERE slug=$1 AND kind='template'))`, &wid, slug, slug)
		var cur *string
		var curID int64
		var curGraph []byte
		var bySeed bool // the current version is the seed's own: written by the system with the note 'seed'
		q(`SELECT v.graph_sha256, coalesce(v.id,0), v.graph::text, coalesce(v.note='seed' AND v.created_by=$2, true) FROM ao.workflows w LEFT JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.id=$1 FOR UPDATE OF w`,
			[]any{&cur, &curID, &curGraph, &bySeed}, wid, sys) // the workflow row is locked, as a save in the designer locks it: no save lands between this read and the write
		if err == nil && !bySeed { // the owner saved a version in the designer: the seed never reverts a GUI choice, and the projects bind to what runs
			if cg, cerr := graph.Parse(curGraph); cerr == nil {
				graphs[slug] = cg
			}
			out = append(out, "workflow "+slug+": the current version was saved in the designer; the seed leaves it")
			continue
		}
		if err != nil || (cur != nil && *cur == g.SHA256) {
			continue
		}
		// A template is bound by no project (design fn-projenv 11): a project runs its own copy and takes a new template version only through "Update from template",
		// which checks that one project then. So the seed's new version is simply the template's new current.
		var vid int64
		q(`INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by) VALUES ($1,(SELECT coalesce(max(version),0)+1 FROM ao.workflow_versions WHERE workflow_id=$1),$2,$3,'seed',$4) RETURNING id`, &vid, wid, raw, g.SHA256, sys)
		x(`UPDATE ao.workflows SET current_version_id=$2 WHERE id=$1`, wid, vid)
		out = append(out, "workflow "+slug+" new version")
	}
	return graphs, out, err
}

// connectorManifest runs the manifest verb of a project's connector from the seed folder, to bind the workflow now. The runner of the broker (pkg/connector) is what runs it for real, root-owned and
// with a timeout; this is the same question asked once at seed time, with the config only, a timeout, and no environment.
func connectorManifest(exe string, config map[string]any) ([]string, bool, error) {
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	in, _ := json.Marshal(map[string]any{"config": config})
	cmd := exec.CommandContext(cctx, exe, "manifest")
	cmd.Stdin, cmd.Env = bytes.NewReader(in), []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	out, err := cmd.Output()
	if err != nil {
		return nil, false, fmt.Errorf("the connector's manifest could not be read from %s: %v", exe, err)
	}
	var m struct {
		Verbs         []string `json:"verbs"`
		PublishIsNoop bool     `json:"publish_is_noop"`
	}
	if err := json.Unmarshal(out, &m); err != nil {
		return nil, false, fmt.Errorf("the connector's manifest is not JSON: %v", err)
	}
	return m.Verbs, m.PublishIsNoop, nil
}
