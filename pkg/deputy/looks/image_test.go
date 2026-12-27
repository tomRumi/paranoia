package looks_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store"
)

// PAR-54 A3 and A5: a card blocked on a missing program, and a failed image build of the deputy-owner's, each make one alert that wakes one look and closes by itself. A person's
// failed build makes none.
func TestTheImageAlertsWakeOnceAndCloseByThemselves(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	p := ops.ImageAlerts{Store: r.alerts, LogEnd: func(int64) string { return "E: Unable to locate package pytest" }}
	once := func() {
		t.Helper()
		if err := p.Once(ctx); err != nil {
			t.Fatal(err)
		}
		r.exec(`UPDATE ao.alerts SET opened_at=$1 WHERE resolved_at IS NULL AND opened_at>$1`, r.now)
	}
	returned := func(q string, args ...any) (s string) {
		t.Helper()
		if err := r.pool.QueryRow(ctx, q, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return s
	}
	open := func(cause string) string {
		return r.str(`SELECT string_agg(text, ' || ' ORDER BY id) FROM ao.alerts WHERE cause=$1 AND resolved_at IS NULL`, cause)
	}
	card := returned(`INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,state,blocked_tag,blocked_fix,state_detail)
		SELECT id,90,'needs pytest','build',(SELECT id FROM ao.actors WHERE name='system'),'blocked','INFRA','{"href":"/projects/demo/environment/image#image-advanced","label":"x"}',$1
		FROM ao.projects WHERE slug='demo' RETURNING id::text`, store.MissingProgramBlock+"pytest, which the agent needs")
	history := func() {
		r.exec(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) SELECT created_by,'card','card.blocked',project_id,id,'blocked' FROM ao.cards WHERE id=$1::bigint`, card)
	}
	history()
	once()
	once()
	if got := open(ops.ImageProgramName); strings.Count(got, "||") != 0 || !strings.Contains(got, "DEMO-90 of project demo is blocked on a missing program.") || !strings.Contains(got, "pytest") {
		t.Fatalf("the alert of the blocked card: %q", got)
	}
	key := r.str(`SELECT key FROM ao.alerts WHERE cause=$1`, ops.ImageProgramName)
	r.later(2 * time.Minute)
	r.later(2 * time.Minute)
	r.turnsAre(key)
	r.exec(`UPDATE ao.cards SET state='ready', blocked_tag=NULL, blocked_fix=NULL, state_detail='' WHERE id=$1::bigint`, card)
	once()
	if got := open(ops.ImageProgramName); got != "" {
		t.Fatalf("the card runs again and its alert is open: %q", got)
	}

	build := func(by string) string {
		return returned(`WITH v AS (INSERT INTO ao.project_image_versions(project_id,version,containerfile,sha,created_by)
				SELECT p.id, 1+coalesce((SELECT max(version) FROM ao.project_image_versions WHERE project_id=p.id),0), '', 's', a.id FROM ao.projects p, ao.actors a WHERE p.slug='demo' AND a.name=$1 RETURNING id, project_id, created_by)
			INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,minutes,memory,cpus,pids,disk_gib,created_by,status,reason,ended_at)
			SELECT project_id,id,'x',5,'1g',1,100,1,created_by,'failed','no such package',now() FROM v RETURNING id::text`, by)
	}
	id := build("deputy-owner")
	once()
	once()
	want := fmt.Sprintf("Image build %s of project demo, started by the deputy-owner, failed: no such package (/projects/demo/environment/image", id)
	if got := open(ops.ImageBuildName); strings.Count(got, "||") != 0 || !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "E: Unable to locate package pytest") {
		t.Fatalf("the alert of the failed build: %q", got)
	}
	r.later(2 * time.Minute)
	r.later(2 * time.Minute)
	r.turnsAre(key, "image.build:"+id)

	// the third in a row: the alert says the owner is next, before the log
	build("deputy-owner")
	third := build("deputy-owner")
	once()
	got := open(ops.ImageBuildName)
	if at, log := strings.Index(got, "The owner is next"), strings.Index(got, "The end of its log"); at < 0 || log < at || strings.Contains(got, "||") || !strings.Contains(got, "build "+third+" ") {
		t.Fatalf("after three: %q", got)
	}
	// a person's build, failed too, closes it and makes none of its own
	r.exec(`INSERT INTO ao.actors(kind,name) VALUES ('user','a-person')`)
	build("a-person")
	once()
	if got := open(ops.ImageBuildName); got != "" {
		t.Fatalf("a person's failed build: %q", got)
	}
}
