package seed

// What the product brings besides the team: the system project (the home of chats and of the deputy-owner) and seed/system.json.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
)

// seedSystemProject makes the system project (AO itself, kind system, slug ao, design fn-projenv 2) when there is none: workflow skeleton, inactive (no card is placed in it, Q2),
// hidden from the board. Its env is the one system.json names as system_env when that env exists and nobody owns it (the deputy's workplace), else a copy of the template.
func seedSystemProject(ctx context.Context, tx pgx.Tx, root string, template, sys int64) (string, error) {
	rf, err := readSystem(root)
	if err != nil {
		return "", err
	}
	var pid int64
	err = tx.QueryRow(ctx, `INSERT INTO ao.projects(slug,prefix,kind,description,goals,workflow_id,active)
		SELECT 'ao','AO','system','AO itself: the environment of chats and of the deputy (VPS and AO DevOps). Not a board.',$1::text,w.id,false FROM ao.workflows w
		WHERE w.slug='skeleton' AND w.kind='template' AND NOT EXISTS (SELECT 1 FROM ao.projects WHERE kind='system') RETURNING id`, rf.Goals).Scan(&pid)
	if err == pgx.ErrNoRows {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if _, err := store.GiveProjectWorkflow(ctx, tx, pid, "skeleton", sys); err != nil { // its own copy, like every project (design fn-projenv 11)
		return "", err
	}
	if rf.SystemEnv != "" {
		var envID int64
		err := tx.QueryRow(ctx, `UPDATE ao.envs SET kind='project', project_id=$2 WHERE name=$1 AND project_id IS NULL AND kind='retired' RETURNING id`, rf.SystemEnv, pid).Scan(&envID)
		if err != nil && err != pgx.ErrNoRows {
			return "", err
		}
		if err == nil {
			// like every project's env (a copy of the template), the system env runs on the template's pinned image: without a digest chat and the deputy cannot start
			if _, err := store.PinTemplateImageIfNone(ctx, tx, envID, template, sys); err != nil {
				return "", err
			}
			return "system project ao (env " + rf.SystemEnv + ")", nil
		}
	}
	if _, err := store.GiveProjectEnv(ctx, tx, pid, template, sys); err != nil {
		return "", err
	}
	return "system project ao (env copied from the template)", nil
}

// systemFile is seed/system.json (optional): what the product itself brings besides base.json. The tool images' environments, the install's own MCP servers, and the system
// project's env and first goals. No provider, model or agent version: those are the owner's choice, made in the GUI or restored from the vps_config export.
type systemFile struct {
	// MCP: servers every project may use (a browser's), by the same shape as a project's mcp.json
	MCP *mcpFile `json:"mcp"`
	// Goals are the system project's on the install that makes it, so a chat can run; never written again
	Goals string `json:"goals"`
	// SystemEnv names the env of Envs that is the system project's (the deputy's workplace, design fn-projenv 7); the others are kept as retired envs.
	SystemEnv string `json:"system_env"`
	Envs      []struct {
		Name, Note string
		ImageRef   string   `json:"image_ref"`
		Tools      []string `json:"tools"`   // the stdio MCP servers the image carries
		Browser    bool     `json:"browser"` // the browser's seccomp profile, and readiness starts the browser once
		Memory     string   `json:"memory"`
		Pids       int      `json:"pids"`
	}
}

// readSystem reads root/system.json; a seed directory without one has nothing of it.
func readSystem(root string) (systemFile, error) {
	var sf systemFile
	raw, err := os.ReadFile(filepath.Join(root, "system.json"))
	if os.IsNotExist(err) {
		return sf, nil
	} else if err != nil {
		return sf, err
	}
	if err := json.Unmarshal(raw, &sf); err != nil {
		return sf, fmt.Errorf("system.json: %w", err)
	}
	return sf, nil
}

// applySystem adds the environments of the product's tool images (seed/system.json). It only adds: an environment that exists is left as the GUI has it. Its egress list starts empty:
// the hosts follow the owner's providers. An environment's image digest is NOT known here (the image is built on the box); `ao admin env-image` records it as a new version.
func applySystem(ctx context.Context, tx pgx.Tx, root string, sys int64) (string, error) {
	rf, err := readSystem(root)
	if err != nil {
		return "", err
	}
	for _, e := range rf.Envs {
		var id int64
		if err := tx.QueryRow(ctx, `WITH i AS (INSERT INTO ao.envs(name,description,kind) VALUES ($1,$2,'retired') ON CONFLICT (name) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.envs WHERE name=$1))`, e.Name, e.Note).Scan(&id); err != nil {
			return "", err
		}
		var have int
		tx.QueryRow(ctx, `SELECT count(*) FROM ao.env_versions WHERE env_id=$1`, id).Scan(&have)
		if have > 0 {
			continue
		}
		tools, _ := json.Marshal(nz(e.Tools))
		mem, pids := e.Memory, e.Pids
		if mem == "" {
			mem = "1g"
		}
		if pids == 0 {
			pids = 512
		}
		var ev int64
		ref, dig, err := contract.SplitImage(e.ImageRef, "")
		if err != nil {
			return "", fmt.Errorf("env %s: %w", e.Name, err)
		}
		if err := tx.QueryRow(ctx, `INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,egress,tools,browser,memory,pids,note,created_by) VALUES ($1,1,$2,nullif($3,''),'[]',$4,$5,$6,$7,$8,$9) RETURNING id`, id, ref, dig, tools, e.Browser, mem, pids, e.Note, sys).Scan(&ev); err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE ao.envs SET current_version_id=$2 WHERE id=$1`, id, ev); err != nil {
			return "", err
		}
	}
	// the servers of system.json (rf.MCP) are the install phase's (installPhase)
	if len(rf.Envs) == 0 {
		return "", nil
	}
	return fmt.Sprintf("system: %d envs", len(rf.Envs)), nil
}
