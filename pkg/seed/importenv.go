package seed

import (
	"encoding/json"
	"fmt"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/store"
)

// envs makes each env that does not exist (a project's env only with a project this import made) and its current version, servers and secret files by name.
func (im *importer) envs() error {
	for _, name := range sorted(im.c.Envs) {
		e := im.c.Envs[name]
		var pid *int64
		if e.Project != nil {
			id, ok := im.newProject[*e.Project]
			if !ok { // the project existed: it has its env already
				im.left++
				im.name("environment "+name, false)
				continue
			}
			pid = &id
		}
		id, err := im.insert("environment "+name, `INSERT INTO ao.envs(name,description,kind,project_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING RETURNING id`, name, e.Description, e.Kind, pid)
		if err != nil {
			return fmt.Errorf("env %s: %w", name, err)
		}
		v := e.Version
		if id == 0 || v == nil {
			continue
		}
		servers := []int64{}
		for _, s := range v.MCPServers {
			sid, err := im.server(s, "env "+name)
			if err != nil {
				return err
			}
			if sid != nil {
				servers = append(servers, *sid)
			}
		}
		files := []map[string]any{}
		for _, raw := range v.Secrets {
			var f map[string]any
			if err := json.Unmarshal(raw, &f); err != nil {
				return fmt.Errorf("env %s secret file: %w", name, err)
			}
			n, _ := f["secret"].(string)
			sid, err := im.ref("secret_refs", "name", &n)
			if err != nil {
				return fmt.Errorf("env %s: %w", name, err)
			}
			delete(f, "secret")
			f["secret_ref_id"] = *sid
			files = append(files, f)
		}
		sj, _ := json.Marshal(files)
		skills, slots, err := im.envAnswers(name, e)
		if err != nil {
			return err
		}
		var given string
		if v.ImageDigest != nil {
			given = *v.ImageDigest
		}
		ref, dig, err := contract.SplitImage(v.ImageRef, given)
		if err != nil {
			return fmt.Errorf("env %s: %w", name, err)
		}
		ver, err := im.insert("", `INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,tools,mcp_server_ids,egress,secrets,memory,cpus,pids,shm,state_max_mb,browser,allow_dangerous,skills,slots,note,created_by,cache_folders,cache_command)
			VALUES ($1,1,$2,nullif($3,''),$4,$5,$6,$7,$8,$9::text::numeric,$10,$11,$12,$13,$14,$15,$16,'config import',$17,$18,$19) RETURNING id`,
			id, ref, dig, arr(v.Tools), servers, arr(v.Egress), sj, v.Memory, v.CPUs.String(), v.Pids, v.Shm, v.StateMaxMB, v.Browser, v.AllowDangerous,
			nz(skills), environment.SlotsJSON(slots), im.by, nz(v.CacheFolders), v.CacheCommand)
		if err == nil {
			err = store.MakeEnvCurrent(im.ctx, im.tx, id, ver)
		}
		if err != nil {
			return fmt.Errorf("env %s: %w", name, err)
		}
	}
	return nil
}

// envAnswers are the skills and slot answers of an env of the files, slots by server name (or "none"). An export from before migration 0731 has them on the env's project
// (settings.json skills and mcp_slots, where any value but a server name is "none", the rule of 0731); a server the files name that is not here answers nothing (forSeed).
func (im *importer) envAnswers(name string, e *configexport.Env) ([]string, map[string]environment.SlotAnswer, error) {
	skills, byName := e.Version.Skills, map[string]any{}
	for k, v := range e.Version.Slots {
		byName[k] = v
	}
	if e.Version.Slots == nil && e.Project != nil {
		if pf := im.c.Projects[*e.Project]; pf != nil && pf.Settings != nil {
			skills, byName = pf.Settings.Skills, pf.Settings.MCPSlots
		}
	}
	out := map[string]environment.SlotAnswer{}
	for _, k := range sorted(byName) {
		server, isName := byName[k].(string)
		switch {
		case byName[k] == nil:
		case !isName || server == environment.NoneAnswer || server == "":
			out[k] = environment.SlotAnswer{None: true}
		default:
			id, err := im.server(server, "env "+name+" slot "+k)
			if err != nil {
				return nil, nil, err
			}
			if id != nil {
				out[k] = environment.SlotAnswer{Server: *id}
			}
		}
	}
	return skills, out, nil
}
