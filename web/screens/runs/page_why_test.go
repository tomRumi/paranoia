package runs_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// Journey 4, step 4.5, on the page: a failed run's "Why it ended" is a plain sentence with a link to the fix; the raw log is behind a "Details" disclosure outside it; the badge is
// plain words; Re-run is not the primary action when a re-run cannot help; the image is shown once, not digest twice.
func TestAFailedRunPageSaysWhyAndLinksToTheFix(t *testing.T) {
	s := newSite(t)
	raw := "The git helper could not bring the card's branch to this agent's copy: exit status 125: Error: Trying to pull localhost/ao-tools-build:1 ... dial tcp 127.0.0.1:443: connect: connection refused"
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.runs SET status='failed', fail_tag='INFRA', reason=$2, ended_at=now() WHERE id=$1`, s.run, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.env_versions SET image_ref = image_ref || '@sha256:x' WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$1)`, s.run); err != nil {
		t.Log("(the env row keeps its ref: ", err, ")")
	}
	_, page := s.get(t, idPath(s, ""))
	i := strings.Index(page, `id="run-reason"`)
	if i < 0 {
		t.Fatalf("no reason:\n%s", page)
	}
	box := page[i : i+strings.Index(page[i:], "</div>")]
	for _, bad := range []string{"exit status", "dial tcp", "Trying to pull", "INFRA"} {
		if strings.Contains(box, bad) {
			t.Errorf("the reason still shows %q: %s", bad, box)
		}
	}
	if !strings.Contains(box, `href="/health`) {
		t.Errorf("the reason does not link to the page that fixes it: %s", box)
	}
	d := regexp.MustCompile(`(?s)<details[^>]*id="run-details"[^>]*>\s*<summary[^>]*>Details</summary>(.*?)</details>`).FindStringSubmatch(page)
	if d == nil || !strings.Contains(d[1], "exit status 125") {
		t.Errorf("the raw reason is not behind a Details disclosure:\n%s", page)
	}
	if strings.Contains(page, `id="run-tag">INFRA`) || !strings.Contains(page, "setup problem") {
		t.Errorf("the badge is not in plain words")
	}
	if strings.Contains(page, `id="run-rerun"`) && regexp.MustCompile(`class="btn btn-sm btn-primary"[^>]*id="run-rerun"|id="run-rerun"[^>]*class="btn btn-sm btn-primary"`).MatchString(page) {
		t.Errorf("Re-run is the primary action although a re-run cannot help")
	}
	if !regexp.MustCompile(`id="run-fix"`).MatchString(page) {
		t.Errorf("the fix is not the primary action")
	}
	if m := regexp.MustCompile(`@sha256:[0-9a-fx]+@sha256:`).FindString(page); m != "" {
		t.Errorf("the image shows its digest twice: %s", m)
	}
}

// A run that stopped because the project's own image is not on this machine links to the project's Environment image page, the page its card's block recorded (blocked_fix), not to
// Health: the run page, the card and its tile read one source.
func TestARunWhoseProjectImageIsMissingLinksToTheEnvironmentImagePage(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	raw := "The image localhost/jr1-app:1 of this run's environment is not on this machine. Build it or pin another on the project's Environment page, under Image, then Re-run."
	if _, err := s.pool.Exec(ctx, `UPDATE ao.runs SET status='failed', fail_tag='INFRA', reason=$2, ended_at=now() WHERE id=$1`, s.run, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE ao.cards SET state='blocked', blocked_tag='INFRA', blocked_fix=jsonb_build_object('href',(SELECT '/projects/'||p.slug||'/environment/image' FROM ao.projects p WHERE p.id=ao.cards.project_id),'label','Open the image') WHERE id=(SELECT card_id FROM ao.runs WHERE id=$1)`, s.run); err != nil {
		t.Fatal(err)
	}
	var slug string
	s.pool.QueryRow(ctx, `SELECT p.slug FROM ao.runs r JOIN ao.projects p ON p.id=r.project_id WHERE r.id=$1`, s.run).Scan(&slug)
	_, page := s.get(t, idPath(s, ""))
	i := strings.Index(page, `id="run-reason"`)
	if i < 0 {
		t.Fatalf("no reason:\n%s", page)
	}
	box := page[i : i+strings.Index(page[i:], "</div>")]
	if !strings.Contains(box, `href="/projects/`+slug+`/environment/image"`) || strings.Contains(box, `href="/health`) {
		t.Errorf("the reason does not link to the project's image page: %s", box)
	}
}

// PAR-231 A1, A3: the run page says the limit, its size and the last started call, links to the limits with the block's link recorded, and the call's words change neither.
func TestARunPageSaysTheLimitAndTheLastCall(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	for _, q := range []string{
		`UPDATE ao.runs SET status='failed', fail_tag='INFRA', reason='harness crash (exit 13)', ended_at=now(), limit_hit='{"pids":true,"pids_max":64,"last_call":"Bash {\"command\":\"<skill>\"}"}' WHERE id=$1`,
		`UPDATE ao.cards c SET state='blocked', blocked_tag='INFRA', blocked_fix=jsonb_build_object('href','/projects/'||p.slug||'/container#env-limits','label','Open the limits') FROM ao.projects p WHERE p.id=c.project_id AND c.id=(SELECT card_id FROM ao.runs WHERE id=$1)`,
	} {
		if _, err := s.pool.Exec(ctx, q, s.run); err != nil {
			t.Fatal(err)
		}
	}
	_, page := s.get(t, idPath(s, ""))
	box := regexp.MustCompile(`(?s)id="run-reason">(.*?)</div>\s*(<details|</div>)`).FindString(page)
	for _, want := range []string{"limit of 64 processes", `/container#env-limits`, "Last tool call that had started", "&lt;skill&gt;"} {
		if !strings.Contains(box, want) {
			t.Errorf("lacks %q: %s", want, box)
		}
	}
	if strings.Contains(box, "exit 13") {
		t.Errorf("the raw reason speaks first: %s", box)
	}
}
