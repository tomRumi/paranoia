package work

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/runlimit"
)

// PAR-30: the card of a run that filled the disk says so once (the block's reason is that sentence) and links to Health.
func TestACardBlockedByAFullDiskSaysItOnceAndOpensHealth(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	words := runlimit.Hit{Disk: true, DiskBytes: 3 << 30, DiskFolder: "/work"}.DiskWords()
	key, _ := waitCard(t, ctx, pool, "fills", "blocked", words, "", "")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET blocked_tag='INFRA' WHERE state='blocked'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,limit_hit,reason)
		SELECT 'disk-run','step',a.id,'failed','rw',a.current_version_id,e.current_version_id,'sha256:x',(SELECT min(id) FROM ao.harness_versions),(SELECT min(id) FROM ao.providers),'m','high','disk-run',c.project_id,c.id,'{"disk":true,"disk_bytes":3221225472,"disk_folder":"/work"}',c.state_detail
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id JOIN ao.envs e ON e.project_id=p.id, ao.agents a WHERE a.name='engineer' AND c.state='blocked'`); err != nil {
		t.Fatal(err)
	}
	page := get(t, c, base+"/card/"+key)
	at := strings.Index(page, `id="blocked-banner"`)
	if at < 0 {
		t.Fatal("no banner")
	}
	banner := page[at:]
	banner = banner[:strings.Index(banner, `id="rerun"`)]
	if n := strings.Count(banner, "This run filled the disk"); n != 1 || !strings.Contains(banner, `href="/health"`) || strings.Contains(banner, "Open the limits") {
		t.Errorf("said %d times: %s", n, banner)
	}
}
