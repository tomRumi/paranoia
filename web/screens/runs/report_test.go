package runs_test

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	figureRe = regexp.MustCompile(`<a href="(/runs/report\?[^"]*show=[^"]*)">([^<]*)</a>`)
	totalRe  = regexp.MustCompile(`id="report-total">([^<]*)<`)
	bodyRe   = regexp.MustCompile(`(?s)<tbody.*?</tbody>`)
	leading  = regexp.MustCompile(`^[\d,]+`)
)

// Every figure of the report is a link, and its list holds what the figure counts, also above 100 rows.
func TestEveryFigureOfTheReportOpensWhatItCounts(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// 130 more runs of the card of the site's run, one in five failed and followed by another attempt, two in three with their counts
	exec(`INSERT INTO ao.runs(run_key,kind,project_id,card_id,agent_id,node_id,stage_key,workflow_version_id,attempt,status,reason,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,model_calls,input_tokens,output_tokens,cache_tokens,created_at,started_at,ended_at)
		SELECT 'rep-'||(i-(i%5=1)::int)||':a'||(1+(i%5=1)::int),r.kind,r.project_id,r.card_id,r.agent_id,r.node_id,r.stage_key,r.workflow_version_id,1+(i%5=1)::int,
		CASE WHEN i%5=0 THEN 'failed' ELSE 'ok' END,CASE WHEN i%5=0 THEN 'broke' END,r.mode,r.agent_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,'rep'||i,
		(i%3<>0)::int*2,(i%3<>0)::int*1000,(i%3<>0)::int*10,(i%3<>0)::int*900, now()-i*interval '1 hour', now()-i*interval '1 hour', now()-i*interval '1 hour'+interval '30 minutes'
		FROM ao.runs r, generate_series(0,129) i WHERE r.id=$1`, s.run)
	exec(`INSERT INTO ao.history(at,actor_id,kind,action,project_id,card_id,summary,after)
		SELECT now()-x.at,c.created_by,'card',x.action,c.project_id,c.id,x.action,x.after::jsonb FROM ao.cards c JOIN ao.runs r ON r.card_id=c.id AND r.id=$1,
		(VALUES (interval '140 hours','card.placed','{"stage":"build","node":"n3"}'),(interval '100 hours','connector.sent_back','{"stage":"build","node":"n3","back":"ci"}'),
		(interval '90 hours','connector.sent_back','{"stage":"build","node":"n3"}'),(interval '50 hours','card.blocked','{"stage":"build","node":"n3"}'),
		(interval '40 hours','card.unblocked','{"stage":"build","node":"n3"}')) AS x(at,action,after) ORDER BY x.at DESC`, s.run)

	exec(`UPDATE ao.cards c SET workflow_version_id=r.workflow_version_id FROM ao.runs r WHERE r.card_id=c.id AND r.id=$1`, s.run)
	// a card with a row from before the history named the step
	exec(`INSERT INTO ao.history(at,actor_id,kind,action,project_id,card_id,summary,after) SELECT now()-interval '20 hours',c.created_by,'card','card.placed',c.project_id,c.id,'placed','{"stage":"build"}'
		FROM ao.cards c JOIN ao.runs r ON r.card_id=c.id AND r.id=$1`, s.run)

	// a run created before the period that still worked in it: not one of its runs, but its time is
	var early int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO ao.runs(run_key,kind,project_id,card_id,agent_id,node_id,stage_key,workflow_version_id,attempt,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,created_at,started_at,ended_at)
		SELECT 'rep-early',kind,project_id,card_id,agent_id,node_id,stage_key,workflow_version_id,1,'ok',mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,'early',now()-interval '8 days',now()-interval '8 days',now()-interval '6 days'
		FROM ao.runs WHERE id=$1 RETURNING id`, s.run).Scan(&early); err != nil {
		t.Fatal(err)
	}
	for what, want := range map[string]bool{"worked": true, "": false} {
		if _, list := s.get(t, "/runs/report?days=7&show=runs&what="+what); strings.Contains(list, fmt.Sprintf(">R-%d<", early)) != want {
			t.Errorf("the run from before the period in the list %q: want %v", what, want)
		}
	}

	code, page := s.get(t, "/runs/report?days=7")
	if code != 200 {
		t.Fatalf("the report: %d", code)
	}
	seen := map[string]bool{}
	longest := 0
	for _, m := range figureRe.FindAllStringSubmatch(page, -1) {
		href, figure := html.UnescapeString(m[1]), html.UnescapeString(m[2])
		code, list := s.get(t, href)
		tm := totalRe.FindStringSubmatch(list)
		if code != 200 || tm == nil {
			t.Fatalf("%s (%s): %d, no total", href, figure, code)
		}
		total := html.UnescapeString(tm[1])
		rows := strings.Count(bodyRe.FindString(list), "<tr")
		longest = max(longest, rows)
		kind := regexp.MustCompile(`show=(\w+)`).FindStringSubmatch(href)[1]
		seen[kind+" "+regexp.MustCompile(`what=(\w*)|$`).FindStringSubmatch(href)[1]] = true
		// the number of rows the total names
		n := leading.FindString(total)
		if kind == "time" || strings.Contains(href, "what=worked") {
			n = regexp.MustCompile(`in ([\d,]+) `).FindStringSubmatch(total)[1]
		}
		if want, _ := strconv.Atoi(strings.ReplaceAll(n, ",", "")); want != rows && !(want == 0 && rows == 1) { // an empty table has its one "nothing" row
			t.Errorf("%s: %d rows, the total says %q", href, rows, total)
		}
		ok := false
		switch {
		case strings.Contains(href, "what=unknown") && kind == "time":
			ok = strings.HasSuffix(total, " of "+figure)
		case figure == "unknown", strings.HasSuffix(figure, "runs each"):
			ok = true
		case strings.HasSuffix(figure, " in"):
			ok = strings.Contains(total, "; "+strings.TrimSuffix(figure, " in")+" tokens in (")
		case strings.HasSuffix(figure, " cached"):
			ok = strings.Contains(total, "("+figure+")")
		case strings.HasSuffix(figure, " out"):
			ok = strings.Contains(total, "), "+figure+",")
		case kind == "time" || strings.Contains(href, "what=worked"):
			ok = strings.HasPrefix(total, figure+" in ")
		case strings.Contains(href, "what=known"):
			ok = strings.Contains(total, " "+figure+" model calls")
		default:
			ok = leading.FindString(total) == leading.FindString(figure)
		}
		if !ok {
			t.Errorf("%s: the figure %q, the list says %q", href, figure, total)
		}
	}
	for _, k := range []string{"runs ", "runs failed", "runs repeated", "runs known", "runs worked", "cards ", "sendbacks ", "sendbacks ci", "sendbacks unknown", "time worked", "time answer", "time rest"} {
		if !seen[k] {
			t.Errorf("no figure of the report opens %q", k)
		}
	}
	if longest <= 100 {
		t.Errorf("the longest list has %d rows, the test is for more than 100", longest)
	}
}
