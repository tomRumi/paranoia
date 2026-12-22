package broker

import (
	"context"
	"testing"
)

// R-270 (ST6-1, 2026-11-13): a tester looked at the site at 375 and 1440 px, read the console and the requests, used the page, and its pass was refused again and again for "no console or requests
// read at the desktop width". Its harness ran browser calls in parallel (one "result ok" for two open calls), and it opened the page once more without reading the console. The record below is
// that run's own tool lines, as stored. The product does not judge the order of browser calls: with two stored screenshot images and a healthy site the pass is accepted.
func TestARealTestersPassIsNotRefusedForTheOrderOfItsBrowserCalls(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the page works")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence=jsonb_build_object('kind','web','url','https://site.example/'), connector='fake' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	w.serve()
	w.b.Health = func(ctx context.Context, project int64, touched []string) (string, error) { return "", nil }
	for i, l := range r270Lines {
		w.pool.Exec(ctxB, `INSERT INTO ao.log_lines(run_id, seq, kind, text) VALUES ($1,$2,'tool',$3)`, w.runID, i+1, l)
	}
	var actor, cardID int64
	w.pool.QueryRow(ctxB, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&actor)
	w.pool.QueryRow(ctxB, `SELECT card_id FROM ao.runs WHERE id=$1`, w.runID).Scan(&cardID)
	for _, n := range []string{"375", "1440"} {
		var a int64
		w.pool.QueryRow(ctxB, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,'s.png','image/png',4000) RETURNING id`, "r270"+n).Scan(&a)
		w.pool.Exec(ctxB, `INSERT INTO ao.evidence(card_id, run_id, kind, title, outbox_path, artifact_id, created_by) VALUES ($1,$2,'screenshot',$3,$4,$5,$6)`, cardID, w.runID, "Live home "+n, "evidence/live-"+n+".png", a, actor)
	}
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"layout"}, "criteria": okA1})
	if err != nil || res.IsError {
		t.Fatalf("the pass of R-270 was refused: %v %v", err, res)
	}
}

// r270Lines are the tool lines of run 270 (seq 4 to 152), as stored; the long arguments of the evaluate and submit_result calls are cut.
var r270Lines = []string{
	`mcp__playwright__browser_resize {"width":375,"height":812}`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__playwright__browser_evaluate {"truncated":true}`,
	`mcp__playwright__browser_network_requests {"static":true,"filter":"=> \\[[45]"}`,
	`result ok`,
	`result ok`,
	`mcp__playwright__browser_resize {"width":1440,"height":900}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`result ok`,
	`mcp__playwright__browser_click {"target":"main a:has(h2:text(\"Cselekedj\"))","element":"Cselekedj box"}`,
	`result ok`,
	`Bash {"truncated":true}`,
	`result ok`,
	`mcp__factory__attach_evidence {"kind":"screenshot","title":"Live home 375px","path":"evidence/live-375.png"}`,
	`result ok`,
	`mcp__factory__attach_evidence {"kind":"screenshot","title":"Live home 1440px","path":"evidence/live-1440.png"}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_resize {"width":375,"height":812}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":false}`,
	`result ok`,
	`mcp__playwright__browser_resize {"width":1440,"height":900}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":true,"filter":"site.example/$"}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_resize {"width":375,"height":812}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css","type":"png"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":false}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__playwright__browser_resize {"width":1440,"height":900}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":false}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css","type":"png"}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":true}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_resize {"width":1440,"height":900}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":true}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"info"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_tabs {"action":"close","index":1}`,
	`result ok`,
	`mcp__playwright__browser_resize {"width":1440,"height":900}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":false}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":true,"filter":"site.example/"}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_resize {"width":1440,"height":900}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":true,"filter":"site.example/$"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":false}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
	`result failed`,
	`mcp__playwright__browser_resize {"width":1440,"height":900}`,
	`result ok`,
	`mcp__playwright__browser_navigate {"url":"https://site.example/"}`,
	`result ok`,
	`mcp__playwright__browser_take_screenshot {"scale":"css"}`,
	`result ok`,
	`mcp__playwright__browser_console_messages {"level":"error"}`,
	`result ok`,
	`mcp__playwright__browser_network_requests {"static":false}`,
	`result ok`,
	`mcp__factory__submit_result {"truncated":true}`,
}
