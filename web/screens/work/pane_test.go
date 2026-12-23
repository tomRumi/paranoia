package work

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/web/webtest"
)

func wholeForm(mark string) string {
	o := func(l, leads string) decision.Option {
		return decision.Option{Label: l, Consequence: l + " consequence", Pros: l + " pros", Cons: l + " cons", CostRisk: l + " cost", Undo: l + " undo", LeadsTo: leads}
	}
	b, _ := json.Marshal(decision.Decision{What: "what " + mark, Why: "why " + mark, Options: []decision.Option{o("Alpha", decision.GoOn), o("Beta", decision.SendBack)}, Recommended: "Alpha", Reason: "reason " + mark})
	return string(b)
}

// atGate puts a card of waitCard at the software workflow's refinement gate with an open approval item carrying options.
func atGate(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key, options string) (item int64) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET state='waiting_gate', engine_node='n4', workflow_version_id=(SELECT current_version_id FROM ao.workflows WHERE slug='software')
		WHERE id=(SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1)`, key); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,gate_node_id,from_actor,title,body,options) SELECT 'gate:'||c.id,'approval',c.id,'n4',(SELECT id FROM ao.actors WHERE name='boss'),'Refinement gate',c.title,$2::jsonb
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1 RETURNING id`, key, options).Scan(&item); err != nil {
		t.Fatal(err)
	}
	return item
}

// paneText is the text of the page's first pane.
func paneText(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `<section class="pane`)
	if i < 0 {
		t.Fatalf("no pane on the page:\n%s", page)
	}
	s := page[i:]
	return s[:strings.Index(s, "</section>")]
}

func TestTheInboxAndTheCardPageShowEveryPartOfTheDecision(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, _ := waitCard(t, ctx, pool, "parts", "idle", "", "", "")
	item := atGate(t, ctx, pool, key, wholeForm("GATE"))
	for _, u := range []string{fmt.Sprintf("/inbox/%d", item), "/card/" + key} {
		p := paneText(t, get(t, c, base+u))
		for _, want := range []string{">What<", "what GATE", "Why now", "why GATE", "Recommended", "Recommendation", "reason GATE", "Where it leads", "<textarea", "send-back"} {
			if !strings.Contains(p, want) {
				t.Errorf("%s lacks %q:\n%s", u, want, p)
			}
		}
		for _, l := range []string{"Alpha", "Beta"} {
			for _, part := range []string{"consequence", "pros", "cons", "cost", "undo"} {
				if !strings.Contains(p, l+" "+part) {
					t.Errorf("%s lacks %s of %s", u, part, l)
				}
			}
		}
		if !strings.Contains(p, "boss asks ") {
			t.Errorf("%s does not say who asks:\n%s", u, p)
		}
		// each option's own button is inside its box, above the note
		for i, box := range strings.Split(p[:strings.Index(p, "pane-rec")], `<div class="pane-opt`)[2:] { // [1] is the list, pane-opts
			if i < 2 && !strings.Contains(box, `name="pick"`) {
				t.Errorf("%s: option %d has no button in its box:\n%s", u, i+1, box)
			}
		}
		if n := strings.Count(p, ">Recommended<"); n != 1 {
			t.Errorf("%s marks %d options recommended", u, n)
		}
		if strings.Contains(p, "<details") && strings.Index(p, "<details") < strings.Index(p, "pane-rec") && strings.Contains(p[strings.Index(p, "<details"):strings.Index(p, "pane-rec")], "what GATE") {
			t.Errorf("%s hides the decision behind a fold", u)
		}
	}
}

// Requests opened before the update (no options, or plain words) still show a pane and are answered.
func TestOldRequestsStillShowAPaneAndAreAnswered(t *testing.T) {
	ctx, pool, c, base := waitsWorldWith(t, true)
	qkey, q := waitCard(t, ctx, pool, "old question", "waiting_owner", "", "question", "Which colour is it?")
	pool.Exec(ctx, `UPDATE ao.inbox_items SET options='["red","blue"]' WHERE id=$1`, q)
	dkey, d := waitCard(t, ctx, pool, "old decision", "idle", "", "", "")
	if err := pool.QueryRow(ctx, `WITH d AS (INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,why,options,status,raised_by)
		SELECT 'old-'||c.id, c.project_id, c.id, 'choice', 'Old decision?', 'asked long ago', '[]', 'waiting', (SELECT id FROM ao.actors WHERE name='boss') FROM ao.cards c WHERE c.title='old decision' RETURNING id, card_id)
		INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,options,decision_id) SELECT 'decision:'||d.id,'decision',d.card_id,(SELECT id FROM ao.actors WHERE name='boss'),'Old decision?','asked long ago','[]',d.id FROM d RETURNING id`).Scan(&d); err != nil {
		t.Fatal(err)
	}
	akey, _ := waitCard(t, ctx, pool, "old approval", "idle", "", "", "")
	a := atGate(t, ctx, pool, akey, `[]`)
	mkey, _ := waitCard(t, ctx, pool, "moved by hand", "idle", "", "", "")
	m := atGate(t, ctx, pool, mkey, `[]`)
	pool.Exec(ctx, `DELETE FROM ao.inbox_items WHERE id=$1`, m) // a gate with no request behind it
	for key, want := range map[string][]string{qkey: {"Which colour is it?", "answer-red-", "answer-blue-", `id="answer-`}, dkey: {"Old decision?", "asked long ago", `id="decide-`},
		akey: {"may “old approval” pass?", "gate-approve", "gate-back", "Where it leads"}, mkey: {"gate-approve", "gate-back"}} {
		p := paneText(t, get(t, c, base+"/card/"+key))
		for _, w := range want {
			if !strings.Contains(html.UnescapeString(p), w) {
				t.Errorf("card %s lacks %q:\n%s", key, w, p)
			}
		}
	}
	for _, item := range []int64{q, d, a} {
		paneText(t, get(t, c, base+fmt.Sprintf("/inbox/%d", item)))
	}
	// own words, typed in the Inbox, at the agent-less decision
	resp, err := webtest.PostForm(c, base+fmt.Sprintf("/inbox/%d/decide", d), url.Values{"cmd": {"old-d"}, "pick": {"words"}, "reason": {"my own words for it"}})
	if err != nil || resp.StatusCode != 303 {
		t.Fatalf("answer in own words: %v %v", resp, err)
	}
	var said string
	pool.QueryRow(ctx, `SELECT coalesce(answer,'') FROM ao.inbox_items WHERE id=$1 AND status='resolved'`, d).Scan(&said)
	if said != "my own words for it" {
		t.Errorf("the decision's answer is %q", said)
	}
	page := get(t, c, base+"/decisions?f=decided")
	if !strings.Contains(page, "my own words for it") {
		t.Errorf("Decisions does not show the words:\n%s", page)
	}
}

func TestDecisionsShowsWhatWasChosenAndWhatWasOffered(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	waitCard(t, ctx, pool, "decided gate", "idle", "", "", "")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,why,options,chosen,status,raised_by,decided_by,decided_at,gate_node_id)
		SELECT 'g-'||c.id, c.project_id, c.id, 'gate', 'Refinement gate on X', E'Chose: Beta\nNote: the note in full', $1::jsonb, 'send_back', 'decided', a.id, a.id, now(), 'n4' FROM ao.cards c, ao.actors a WHERE c.title='decided gate' AND a.name='boss'`, wholeForm("DEC")); err != nil {
		t.Fatal(err)
	}
	page := get(t, c, base+"/decisions?f=decided")
	for _, want := range []string{"Alpha", "Beta", "(chosen)", "the note in full"} {
		if !strings.Contains(page, want) {
			t.Errorf("Decisions lacks %q:\n%s", want, page)
		}
	}
}

// Nothing an agent writes becomes markup of its own, and no picture of an outside address loads.
func TestAgentTextNeverBecomesRawHTML(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	bad := "<script>alert(1)</script> <img src=x onerror=alert(2)> [a](javascript:alert(3)) [b](data:text/html,x) ![p](http://evil.example/p.png) [c](/&#47;evil.example) [d](http://x.example/\"onmouseover=\"alert(4)) **unclosed `tick [e]( |a|b|\n|--|"
	key, _ := waitCard(t, ctx, pool, "hostile", "idle", "", "", "")
	o := decision.Option{Label: "<script>alert(5)</script>", Consequence: bad, Pros: bad, Cons: bad, CostRisk: bad, Undo: bad, LeadsTo: decision.GoOn}
	form, _ := json.Marshal(decision.Decision{What: bad, Why: bad, Reason: bad, Recommended: o.Label, Options: []decision.Option{o}})
	item := atGate(t, ctx, pool, key, string(form))
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET body_md=$1, scope_md=$1 WHERE title='hostile'`, bad); err != nil {
		t.Fatal(err)
	}
	raw := regexp.MustCompile(`(?i)<script>alert|<img[^>]*(onerror|evil)|<[a-z][^<>]*\son[a-z]+=|(href|src)="\s*(javascript|data):|(href|src)="//`)
	for _, u := range []string{"/card/" + key, fmt.Sprintf("/inbox/%d", item), "/inbox", "/decisions", "/board/demo"} {
		if m := raw.FindString(get(t, c, base+u)); m != "" {
			t.Errorf("%s has %q", u, m)
		}
	}
}

// PAR-53: a decision says who acts by name, never I, you or we: the factory's own words in the pane, and in the duty an agent is given.
func TestThePaneNamesWhoActs(t *testing.T) {
	pronoun := regexp.MustCompile(`\b(I|[Yy]ou|[Yy]our|[Ww]e|[Oo]ur|my)\b`)
	var said []string
	for _, q := range []paneRequest{
		{kind: "approval", title: "Build gate", cardTitle: "a card"},
		{kind: "approval", title: "Build gate", raw: []byte(`{"what":"w","why":"y","options":[{"label":"Accept","consequence":"c","pros":"p","cons":"c","cost_risk":"r","undo":"u","leads_to":"go_on"},{"label":"Refuse","consequence":"c","pros":"p","cons":"c","cost_risk":"r","undo":"u","leads_to":"send_back"}],"recommended":"Accept","reason":"z"}`)},
		{kind: "question", title: "Which?"},
		{kind: "decision", decisionKind: "engine", title: "Go on?", raw: []byte(`["continue","stop","restore","keep","mark done","publish again"]`)},
	} {
		q.owner = "boss"
		q.asker = "The tester"
		p := paneOf(q, nil, true)
		if !strings.HasPrefix(p.Heading, "The tester asks boss") {
			t.Errorf("the heading does not say who asks whom: %q", p.Heading)
		}
		said = append(said, p.Heading, p.NoteLabel)
		for _, b := range p.Buttons {
			said = append(said, b.Label)
		}
		for _, o := range p.Options {
			said = append(said, string(o.Consequence), string(o.Pros), string(o.Cons), string(o.CostRisk), string(o.Undo), o.Goes)
		}
	}
	said = append(said, decision.Format(true))
	for _, s := range said {
		if s = strings.ReplaceAll(s, "never I, you or we", ""); pronoun.MatchString(s) {
			t.Errorf("says I, you or we: %q", s)
		}
	}
	if !strings.Contains(strings.Join(said, "\n"), "boss") {
		t.Error("the owner is not named")
	}
}

// The live redraw morphs the block by id and keeps a node wherever its id turns up: every id in a request's box must name that request, or a typed note, or the
// focused button with the next Enter, moves to the request that just arrived.
func TestANewRequestOnTheCardLeavesTheFirstOnesIdsAlone(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, first := waitCard(t, ctx, pool, "two asks", "waiting_owner", "", "question", "Send it in Hungarian too?")
	pool.Exec(ctx, `UPDATE ao.inbox_items SET options='["Yes","No"]' WHERE id=$1`, first)
	ids := func() map[string]string { // request -> the ids inside its box, in page order
		page := get(t, c, base+"/card/"+key)
		page = page[strings.Index(page, `id="owner-waits"`):strings.Index(page, `id="card-panel"`)]
		out := map[string]string{}
		for _, box := range strings.Split(page, `<div class="wait-item pane-wait" id="wait-`)[1:] {
			item := box[:strings.Index(box, `"`)]
			if i := strings.Index(box, "</section>"); i >= 0 {
				box = box[:i]
			}
			for _, m := range regexp.MustCompile(` id="([^"]+)"`).FindAllStringSubmatch(box[len(item)+1:], -1) {
				out[item] += " " + m[1]
			}
		}
		return out
	}
	before := ids()
	var second int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,options) SELECT 'second:'||id,'question',card_id,from_actor,'Delete the old uploads?','Delete the old uploads?',options FROM ao.inbox_items WHERE id=$1 RETURNING id`, first).Scan(&second); err != nil {
		t.Fatal(err)
	}
	after, k := ids(), fmt.Sprint(first)
	if len(before) != 1 || len(after) != 2 {
		t.Fatalf("boxes of the card page: before %v, after %v", before, after)
	}
	if after[k] != before[k] {
		t.Errorf("the first request's ids moved: before %q, after %q", before[k], after[k])
	}
	for item, in := range after {
		for _, id := range strings.Fields(in) {
			if !strings.HasSuffix(id, "-"+item) {
				t.Errorf("the id %q in the box of request %s does not name it", id, item)
			}
		}
	}
	if p := get(t, c, base+"/card/"+key); !strings.Contains(p, `hx-sse:connect="/events?waits=`+key+`" hx-swap="innerMorph"`) {
		t.Error("the live redraw replaces the block, and the typed note with it")
	}
}
