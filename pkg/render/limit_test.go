package render_test

import (
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// PAR-231 A4: the same agent's next run on the card is told the limit, its size and the last call, in a paragraph of its own; after a run that reached none it is not.
func TestTheNextRunIsToldAboutTheLimit(t *testing.T) {
	const hit = `{"pids":true,"pids_max":1024,"last_call":"Bash {\"command\":\"make -j\"}"}`
	for i, c := range []struct {
		name, before string
		answered     bool
	}{
		{"a first wake, a resumed wake", `UPDATE ao.runs SET limit_hit=$2::jsonb WHERE run_key=$1`, false},
		{"a wake with the owner's answer", `UPDATE ao.runs SET limit_hit=$2::jsonb WHERE run_key=$1`, true},
		{"a re-run after a block", `UPDATE ao.runs SET limit_hit=$2::jsonb, status='failed', fail_tag='INFRA', reason='harness crash (exit 13)', result=NULL WHERE run_key=$1`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			key := "lim" + string(rune('a'+i))
			ctx, pool := resumedCard(t, key, 7960+i)
			must(t, ctx, pool, c.before, key+"-prev", hit)
			if c.answered {
				answered(t, ctx, pool, key, actor(t, ctx, pool, "user", "ana"), "THE-ANSWER")
			}
			for _, verb := range []string{"start", "deliver"} {
				sp := contract.WakeSpec{RunKey: key + "-now", Verb: verb}
				if c.answered {
					sp.Message = "THE-ANSWER"
				}
				files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, sp)
				if err != nil {
					t.Fatal(err)
				}
				var m struct{ Text string }
				json.Unmarshal(files["inbox/msg.json"], &m)
				at := strings.Index(m.Text, "\n\nFrom Paranoia, about your last run on this card: ")
				if at < 0 {
					t.Fatalf("not told: %q", m.Text)
				}
				for _, want := range []string{"limit of 1024 processes", "`Bash {\"command\":\"make -j\"}`", "Do not start that command again unchanged."} {
					if !strings.Contains(m.Text[at:], want) {
						t.Errorf("lacks %q: %q", want, m.Text)
					}
				}
				if i := strings.Index(m.Text, "THE-ANSWER"); c.answered && (i < 0 || i > at) {
					t.Errorf("%s: the answer is missing or stands after the notice: %q", verb, m.Text)
				}
			}
			// a later run of the agent on the card that ended without reaching a limit
			must(t, ctx, pool, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, started_at, ended_at)
				SELECT $2,kind,project_id,card_id,agent_id,node_id,stage_key,attempt+1,phase,'ok',mode,agent_version_id,workflow_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,$2,now(),now() FROM ao.runs WHERE run_key=$1`, key+"-now", key+"-later")
			must(t, ctx, pool, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
				SELECT $2,kind,project_id,card_id,agent_id,node_id,stage_key,attempt+1,phase,'starting',mode,agent_version_id,workflow_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,$2 FROM ao.runs WHERE run_key=$1`, key+"-now", key+"-next")
			if s := string(wake(t, ctx, pool, key+"-next", "start")["inbox/msg.json"]); strings.Contains(s, "From Paranoia, about your last run") {
				t.Errorf("still told: %s", s)
			}
		})
	}
}

// PAR-30: the agent whose last run filled the disk is told so, and not to repeat a command: the run may have been doing its job.
func TestTheNextRunIsToldAboutAFilledDisk(t *testing.T) {
	ctx, pool := resumedCard(t, "limdisk", 7970)
	must(t, ctx, pool, `UPDATE ao.runs SET limit_hit=$2::jsonb WHERE run_key=$1`, "limdisk-prev", `{"disk":true,"disk_bytes":3221225472,"disk_folder":"/work","last_call":"Bash {}"}`)
	s := string(wake(t, ctx, pool, "limdisk-now", "start")["inbox/msg.json"])
	if !strings.Contains(s, "about your last run on this card: This run filled the disk: it wrote 3.0 GB") || strings.Contains(s, "Do not start that command") {
		t.Errorf("told: %s", s)
	}
}
