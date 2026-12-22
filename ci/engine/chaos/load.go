package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	mrand "math/rand/v2"
	"mime/multipart"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The load generator: an owner who clicks. Every action goes through the real HTTP handlers of a randomly chosen live engine (board move, card gate form, rerun, cancel,
// new card), the way the browser sends them. It reads the cards from the database to decide what to click, like a person looking at the board.

type cardRow struct {
	ID                 int64
	Key, State, Node   string
	Stage, UID, Rounds string
	Placement, GateSeq int
	Total              int
	Waited             float64 // seconds the card has waited at its present place (0 when it does not wait)
}

func (e *Env) cards(ctx context.Context) ([]cardRow, error) {
	rows, err := e.Pool.Query(ctx, `SELECT c.id, p.prefix||'-'||c.no, c.state, coalesce(c.engine_node,''), c.stage_key, c.uid::text, c.rounds::text, c.placement_seq, c.gate_seq, coalesce(extract(epoch FROM now()-c.waiting_since),0)::float8
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='sw' ORDER BY c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cardRow
	for rows.Next() {
		var c cardRow
		if err := rows.Scan(&c.ID, &c.Key, &c.State, &c.Node, &c.Stage, &c.UID, &c.Rounds, &c.Placement, &c.GateSeq, &c.Waited); err != nil {
			return nil, err
		}
		var m map[string]int
		json.Unmarshal([]byte(c.Rounds), &m)
		for _, v := range m {
			c.Total += v
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func randID() string { b := make([]byte, 6); rand.Read(b); return hex.EncodeToString(b) }

// post sends a form to one of the live engines (a random one first, then the others when it does not answer). It counts an owner action when some engine answers.
func (e *Env) post(path string, v url.Values) (int, string, error) {
	live := e.liveEngines()
	if len(live) == 0 {
		return 0, "", fmt.Errorf("no engine is alive")
	}
	first := mrand.IntN(len(live))
	var lastErr error
	for i := range live {
		g := live[(first+i)%len(live)]
		resp, err := e.client.PostForm(fmt.Sprintf("http://127.0.0.1:%d%s", g.port, path), v)
		if err != nil {
			lastErr = err
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		e.posts.Add(1)
		if resp.StatusCode >= 500 || resp.StatusCode == 404 || resp.StatusCode == 400 {
			msg := strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(string(b), " ")), " ")
			if len(msg) > 200 {
				e.logf("HTTP %d from %s: %s", resp.StatusCode, path, msg[:200])
			}
			e.count(fmt.Sprintf("load: HTTP %d: %s", resp.StatusCode, msg[:min(len(msg), 70)])).add(1, 0)
		}
		if i > 0 {
			e.observe("U-move-restart") // the first engine tried did not answer; another one did, and the click was not lost
		}
		return resp.StatusCode, string(b), nil
	}
	return 0, "", lastErr
}

func (e *Env) newCard(i int) {
	// the new-card dialog posts multipart/form-data (it can carry files)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("project", "sw")
	mw.WriteField("title", fmt.Sprintf("soak card %d %s", i, randID()))
	mw.WriteField("body", "made by the load generator")
	mw.Close()
	live := e.liveEngines()
	if len(live) == 0 {
		return
	}
	g := live[mrand.IntN(len(live))]
	resp, err := e.client.Post(fmt.Sprintf("http://127.0.0.1:%d/cards", g.port), mw.FormDataContentType(), &buf)
	if err != nil {
		return
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	e.posts.Add(1)
	if resp.StatusCode >= 400 {
		e.count(fmt.Sprintf("load: new card answered %d", resp.StatusCode)).add(1, 0)
	}
}

// evidence supplies what the gates ask for, as the broker would (rows the engine reads): every row belongs to the run that produced it (design 4.4: the work's evidence counts by
// placement, the reviewer's own by the reviewer's run alone). The reviewer's own entries have to be there when its run ends, so the generator writes them while the run is going.
// It leaves something out now and then, so that the send-back and the refusal paths are walked too.
func (e *Env) evidence(ctx context.Context, run, card int64, node string) {
	give := func(kind string) {
		if _, err := e.Pool.Exec(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,created_by) VALUES ($1,$2,$3,$3,(SELECT id FROM ao.actors WHERE name='system'))`, card, run, kind); err != nil && ctx.Err() == nil {
			e.count("load: evidence insert failed: "+err.Error()[:min(len(err.Error()), 60)]).add(1, 0)
		}
	}
	switch node {
	case "n6": // the engineer's proposal
		give("report")
	case "n7": // the reviewer's own read, in its own run
		e.toolcall(ctx, run)
	case "n10": // the reviewer's check run: screenshots and diff, and the artifact it produced itself
		var shot int64 // a screenshot is a stored image (evidence.Typed): the gate reads the stored file
		if err := e.Pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,'s.png','image/png',1) RETURNING id`, randID()+randID()+randID()+randID()+randID()+randID()+randID()+randID()+randID()).Scan(&shot); err == nil {
			e.Pool.Exec(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,artifact_id,created_by) VALUES ($1,$2,'screenshot','screenshot',$3,(SELECT id FROM ao.actors WHERE name='system'))`, card, run, shot)
		}
		give("diff")
		var aid int64
		if err := e.Pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,'c.txt','text/plain',1) RETURNING id`, randID()+randID()+randID()+randID()+randID()+randID()+randID()+randID()+randID()).Scan(&aid); err == nil {
			e.Pool.Exec(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,artifact_id,created_by) VALUES ($1,$2,'reviewer_check','checks',$3,(SELECT id FROM ao.actors WHERE name='system'))`, card, run, aid)
		}
	case "n13":
		give("report")
	}
}

func (e *Env) toolcall(ctx context.Context, run int64) {
	_, err := e.Pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id,server,tool,class,allowed,status) VALUES ($1,'target','read','read',true,'ok')`, run)
	if err != nil && ctx.Err() == nil {
		e.count("load: tool call insert failed: "+err.Error()[:min(len(err.Error()), 60)]).add(1, 0)
	}
}

// qrow is an open question of an agent (ask_owner, design 5.5) on a card that waits for the answer.
type qrow struct {
	Item   int64
	Key    string
	Waited float64
}

// questions are the open questions of cards that wait for the owner, as the Inbox shows them.
func (e *Env) questions(ctx context.Context) ([]qrow, error) {
	rows, err := e.Pool.Query(ctx, `SELECT i.id, p.prefix||'-'||c.no, extract(epoch FROM now() - i.created_at) FROM ao.inbox_items i JOIN ao.cards c ON c.id=i.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE p.slug='sw' AND i.kind='question' AND i.status='open' AND c.state='waiting_owner' ORDER BY i.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []qrow
	for rows.Next() {
		var q qrow
		if err := rows.Scan(&q.Item, &q.Key, &q.Waited); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// answer answers an agent's question the way the Inbox does (a button of its options). Observed: the owner's answer was accepted (the card then resumes with it, and the check of the end state
// proves that no card is left waiting).
func (e *Env) answer(q qrow, dbl bool) {
	e.fire("U-answer")
	form := url.Values{"option": {[]string{"yes", "no"}[mrand.IntN(2)]}, "cmd": {randID()}}
	code, body, err := e.post(fmt.Sprintf("/inbox/%d/answer", q.Item), form)
	if err == nil && code < 400 {
		e.observe("U-answer")
	} else if err == nil {
		msg := strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, " ")), " ")
		if i := strings.Index(msg, "Refused"); i >= 0 {
			msg = msg[i:]
		}
		if len(msg) > 220 {
			msg = msg[:220]
		}
		e.logf("answer to item %d of %s was answered %d: %s", q.Item, q.Key, code, msg)
	}
	if dbl && err == nil { // a double click: the same command id again is the same answer, once
		e.post(fmt.Sprintf("/inbox/%d/answer", q.Item), form)
	}
}

// gate answers a waiting gate the way the card page does: with the position the page was drawn at. stale sends an older one; dbl sends the same answer twice at once.
func (e *Env) gate(c cardRow, action string, stale, dbl bool) int {
	form := url.Values{"action": {action}, "node": {c.Node}, "placement": {fmt.Sprint(c.Placement)}, "round": {fmt.Sprint(c.Total)}, "visit": {fmt.Sprint(c.GateSeq)}, "cmd": {randID()}}
	if action == "send_back" {
		form.Set("reason", "the soak sends it back")
	}
	if stale {
		form.Set("placement", fmt.Sprint(c.Placement+3))
		e.fire("U-stale")
	}
	if dbl {
		e.fire("U-double")
		var wg sync.WaitGroup
		codes := make([]int, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes[i], _, _ = e.post("/cards/"+c.Key+"/gate", form)
			}(i)
		}
		wg.Wait()
		go e.checkDouble(form.Get("cmd"), c.ID)
		return 0
	}
	code, _, err := e.post("/cards/"+c.Key+"/gate", form)
	if stale && err == nil && (code == 409 || code == 200) {
		go e.checkStale(form.Get("cmd"))
	}
	return code
}

// checkDouble: the same command id sent twice must leave one command row (the idempotency key) and one decision.
func (e *Env) checkDouble(cmd string, card int64) {
	time.Sleep(2 * time.Second)
	ctx := context.Background()
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM ao.commands WHERE id LIKE 'ui:%:'||$1`, cmd).Scan(&n); err != nil {
		return
	}
	if n == 1 {
		e.observe("U-double")
	} else if n > 1 {
		e.find("double work", "command id %s was applied %d times (the id is the idempotency key)", cmd, n)
	}
}

func (e *Env) checkStale(cmd string) {
	time.Sleep(2 * time.Second)
	var st string
	if err := e.Pool.QueryRow(context.Background(), `SELECT status FROM ao.commands WHERE id LIKE 'ui:%:'||$1`, cmd).Scan(&st); err == nil && st == "dropped" {
		e.observe("U-stale")
	}
}

func (e *Env) move(c cardRow, to, reason string) (int, string) {
	code, body, err := e.post("/board/sw/move", url.Values{"card": {c.Key}, "to": {to}, "reason": {reason}, "scope": {"all"}, "cmd": {randID()}})
	if err != nil {
		return 0, ""
	}
	if code < 400 {
		e.checkAfterMove()
	}
	return code, body
}

// checkAfterMove: the invariants, right after a hand move was answered (at most once a second). A move is where places are released and states change; the state a defect leaves
// there can be gone before the next round (20 s) looks, because the load places the card again.
func (e *Env) checkAfterMove() {
	e.mu.Lock()
	if time.Since(e.lastMoveCheck) < time.Second {
		e.mu.Unlock()
		return
	}
	e.lastMoveCheck = time.Now()
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	e.checkInvariants(ctx)
}

var columns = []string{"backlog", "refinement", "build", "qa", "done", "blocked"}

// act does one owner action.
func (e *Env) act(ctx context.Context, target int, drain bool) {
	cs, err := e.cards(ctx)
	if err != nil {
		time.Sleep(time.Second)
		return
	}
	var idle, running, waiting, blocked []cardRow
	inflight := 0
	for _, c := range cs {
		switch c.State {
		case "idle":
			idle = append(idle, c)
		case "running":
			running = append(running, c)
			inflight++
		case "waiting_gate":
			waiting = append(waiting, c)
			inflight++
		case "blocked":
			blocked = append(blocked, c)
			inflight++
		case "done":
		default:
			inflight++
		}
	}
	pick := func(l []cardRow) cardRow { return l[mrand.IntN(len(l))] }
	// the owner answers an agent's question after a think time like a gate's (5 to 30 s); the drain answers at once
	var askable []qrow
	if qs, qerr := e.questions(ctx); qerr == nil {
		for _, q := range qs {
			if drain || q.Waited >= float64(5+int(crc32.ChecksumIEEE([]byte(fmt.Sprint(q.Key, q.Item)))%26)) {
				askable = append(askable, q)
			}
		}
	}
	// Every fifth card is on the through road: the owner never cancels it, never moves it at random and answers every gate (the faults and the agents' own failures still hit it).
	// Without them nearly no card lived long enough to reach the publish step (8 and 11 effects of a fault that only a card there can feel in 4 h, 0 in the last hour), and
	// the late half of the flow, with its publish and effect-check rules, was hardly exercised.
	prot := func(c cardRow) bool { return c.ID%5 == 0 }
	unprot := func(l []cardRow) []cardRow {
		var o []cardRow
		for _, c := range l {
			if !prot(c) {
				o = append(o, c)
			}
		}
		return o
	}
	freeRunning, freeAll, freeWaiting := unprot(running), unprot(cs), unprot(waiting)
	// An owner takes a few seconds to answer a gate (5 to 30 s, a fixed think time per card and visit): without that every Inbox item was answered within a second of opening, the
	// Inbox held 0 items nearly always, and the check of the Inbox compared two empty lists. (The drain answers at once.)
	var answerable []cardRow
	for _, c := range waiting {
		if drain || c.Waited >= float64(5+int(crc32.ChecksumIEEE([]byte(fmt.Sprint(c.Key, c.GateSeq, c.Placement)))%26)) {
			answerable = append(answerable, c)
		}
	}
	r := mrand.IntN(100)
	switch {
	case len(askable) > 0 && (drain || r < 45):
		e.answer(askable[mrand.IntN(len(askable))], mrand.IntN(100) < 8 && !drain)
	case len(idle) > 0 && r < 25 && !drain: // cards in the Backlog are placed first: a new card is made only when nothing waits to be placed
		c := pick(idle)
		e.fire("U-place")
		if code, _ := e.move(c, "refinement", ""); code > 0 && code < 400 { // placed: the board answered the move, not a refusal or an error
			e.observe("U-place")
		}
		if mrand.IntN(100) < 10 && !prot(c) { // cancel immediately after the card was placed
			e.fire("U-cancel-start")
			code, _, err := e.post("/cards/"+c.Key+"/cancel", url.Values{"cmd": {randID()}})
			if err == nil && code < 500 {
				e.observe("U-cancel-start")
			}
		}
	case !drain && inflight+len(idle) < target && r >= 55 && r < 65:
		e.newCard(len(cs))
	case len(answerable) > 0 && r < 55:
		c := pick(answerable)
		x := mrand.IntN(100)
		switch {
		case drain || x < 80 || prot(c):
			e.gate(c, "approve", false, false)
		case x < 86:
			e.gate(c, "approve", false, true) // a double click
		case x < 91:
			e.gate(c, "approve", true, false) // a stale tab
		case x < 95:
			e.gate(c, "send_back", false, false)
		default:
			// left alone on purpose: the gate times out
		}
	case len(blocked) > 0 && r < 80:
		c := pick(blocked)
		if mrand.IntN(100) < 85 || drain || prot(c) {
			e.post("/cards/"+c.Key+"/rerun", url.Values{"cmd": {randID()}})
		} else {
			to := []string{"backlog", c.Stage}[mrand.IntN(2)]
			e.move(c, to, "")
		}
	case len(freeRunning) > 0 && r < 85 && !drain:
		c := pick(freeRunning)
		e.post("/cards/"+c.Key+"/cancel", url.Values{"cmd": {randID()}})
	case len(freeAll) > 0 && r < 92 && !drain:
		c := pick(freeAll)
		to := columns[mrand.IntN(len(columns))]
		e.move(c, to, "the soak blocks it")
	case len(freeWaiting) > 0 && !drain: // approve and a move at the same moment
		c := pick(freeWaiting)
		e.fire("U-race")
		var wg sync.WaitGroup
		wg.Add(2)
		var gateCode, moveCode int
		go func() {
			defer wg.Done()
			gateCode = e.gate(c, "approve", false, false)
		}()
		go func() {
			defer wg.Done()
			moveCode, _ = e.move(c, "backlog", "")
		}()
		wg.Wait()
		if gateCode >= 400 || moveCode >= 400 { // observed: one of the two lost to the other (each is allowed alone), not merely that both were sent
			e.observe("U-race")
		}
	}
}

// load runs two owners.
func (e *Env) load(ctx context.Context, target int) {
	var wg sync.WaitGroup
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil && !e.stop.Load() {
				e.act(ctx, target, false)
				time.Sleep(time.Duration(150+mrand.IntN(250)) * time.Millisecond)
			}
		}()
	}
	// the generator supplies evidence for each run (the broker's job in production): it watches the runs that go on and the ones that have just finished, and writes what the gate asks of each
	wg.Add(1)
	go func() {
		defer wg.Done()
		seen := map[int64]bool{} // runs finish out of order: a cursor on the id would skip the slow ones for good
		for ctx.Err() == nil {   // also during the drain: it is the broker, not the owner
			rows, err := e.Pool.Query(ctx, `SELECT r.id, r.card_id, r.node_id FROM ao.runs r WHERE (r.status='running' OR (r.status='ok' AND r.ended_at > now() - interval '90 seconds')) AND r.node_id IN ('n3','n6','n7','n10','n13') ORDER BY r.id DESC LIMIT 3000`)
			if err == nil {
				type fin struct {
					id, card int64
					node     string
				}
				var fs []fin
				for rows.Next() {
					var f fin
					rows.Scan(&f.id, &f.card, &f.node)
					if !seen[f.id] {
						fs = append(fs, f)
					}
				}
				rows.Close()
				for _, f := range fs {
					seen[f.id] = true
					if mrand.IntN(100) < 95 { // sometimes nothing is written: the gate sends the card back (design 4.4 step 2)
						e.evidence(ctx, f.id, f.card, f.node)
					}
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()
	wg.Wait()
}

var drained = map[int64]int{}

// drainOnce is the owner's last pass: approve what waits, rerun what is blocked (a few times at most), place nothing.
func (e *Env) drainOnce(ctx context.Context) {
	cs, err := e.cards(ctx)
	if err != nil {
		return
	}
	for _, c := range cs {
		switch {
		case c.State == "waiting_gate":
			e.gate(c, "approve", false, false)
		case c.State == "blocked" && drained[c.ID] < 4:
			drained[c.ID]++
			e.post("/cards/"+c.Key+"/rerun", url.Values{"cmd": {randID()}})
		}
	}
	// the owner answers every question an agent is waiting on (a card parked by ask_owner waits for a person, and the drain is the owner finishing what is in flight)
	if qs, err := e.questions(ctx); err == nil {
		for _, q := range qs {
			e.answer(q, false)
		}
	}
}
