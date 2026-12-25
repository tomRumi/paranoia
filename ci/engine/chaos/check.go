package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/ci/engine/invariants"
)

// The external checker. It reads the database, podman and HTTP and nothing else: no engine package, no engine state. Three kinds of finding:
//
//	stall         a card that sits with nothing running, nothing due and no one asked, longer than a bound derived from the design's own timers (cited below)
//	false report  a surface (board, card page, Inbox, SSE stream, /healthz) that says something the database or podman contradicts
//	double work   a container name created twice (podman's event stream), a publish called twice for one key
//
// No check has a tolerance window. Where a comparison needs a moment in which nothing changed, it takes the database before and after the HTTP call and judges only the cards that
// are identical in both (a lie persists; a race does not). The only durations are the design's: Safety 5 s and TxTimeout 15 s (4.1), the 30 s re-check (4.7), the lease (4.1).

// stallBound: a due card is claimed within one poll (Safety) unless every worker is inside a step, and a step ends within TxTimeout (4.1: "loop, every 5 s and on NOTIFY ... one
// transaction, with a timeout (15 s by default)"). The clock does not run while Postgres is unreachable, no engine is alive, a lock the injector holds is in effect, and for the
// recovery that follows (graceAfter).
const stallBound = Safety + TxTimeout

type snapCard struct {
	ID                       int64
	Key, State, Detail, Node string
	Stage                    string
	Placement                int
	Due, Lease               *time.Time
	Now                      time.Time
	WipHeld                  bool
	Hist                     int64 // the card's newest history row: a card that went somewhere and came back (blocked, re-run, blocked again with the same words) is not the same card
}

func (c snapCard) sig() string {
	return fmt.Sprintf("%s|%s|%s|%s|%d|%v|%d", c.State, c.Detail, c.Node, c.Stage, c.Placement, c.WipHeld, c.Hist)
}

func (e *Env) snapshot(ctx context.Context) (map[string]snapCard, error) {
	rows, err := e.Pool.Query(ctx, `SELECT c.id, p.prefix||'-'||c.no, c.state, c.state_detail, coalesce(c.engine_node,''), c.stage_key, c.placement_seq, c.due_at, c.claimed_until, now(), c.wip_held, coalesce((SELECT max(h.id) FROM ao.history h WHERE h.card_id=c.id),0)
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='sw'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]snapCard{}
	for rows.Next() {
		var c snapCard
		if err := rows.Scan(&c.ID, &c.Key, &c.State, &c.Detail, &c.Node, &c.Stage, &c.Placement, &c.Due, &c.Lease, &c.Now, &c.WipHeld, &c.Hist); err != nil {
			return nil, err
		}
		m[c.Key] = c
	}
	return m, rows.Err()
}

// expectedColumn: where the board shows a card (design 4.7 / the mockup: Blocked and Backlog are columns by state, the rest by stage).
func expectedColumn(c snapCard) string {
	switch c.State {
	case "idle":
		return "backlog"
	case "blocked":
		return "blocked"
	}
	return c.Stage
}

var (
	reSection = regexp.MustCompile(`(?s)<section class="bcol[^"]*" data-col="([^"]+)"(.*?)</section>`)
	reArticle = regexp.MustCompile(`(?s)<article class="cd[^"]*" data-card="([A-Z]+-\d+)"(.*?)</article>`)
	reLive    = regexp.MustCompile(`(?s)data-working="?(\d+)|(\d+) agents? working`)
	reOption  = regexp.MustCompile(`<option value="([^"]+)" selected>`)
	reItem    = regexp.MustCompile(`data-item="(\d+)"`)
	reTag     = regexp.MustCompile(`(?s)<[^>]*>`) // what a person reads on a card is its text, not its attributes: a reason that sits only in a tooltip (title="...") is not shown
)

// quote: what a card on the board shows, on one line, for a finding to quote.
func quote(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if len(t) > 220 {
		t = t[:220] + "..."
	}
	return t
}

type boardCard struct {
	Col  string
	Live bool
	Text string
}

func parseBoard(h string) (map[string]boardCard, int) {
	out := map[string]boardCard{}
	for _, s := range reSection.FindAllStringSubmatch(h, -1) {
		for _, a := range reArticle.FindAllStringSubmatch(s[2], -1) {
			out[a[1]] = boardCard{Col: s[1], Live: strings.Contains(a[2], `class="live"`), Text: html.UnescapeString(reTag.ReplaceAllString(a[2], " "))}
		}
	}
	working := -1
	if m := regexp.MustCompile(`(\d+) agents? working`).FindStringSubmatch(h); m != nil {
		fmt.Sscan(m[1], &working)
	}
	return out, working
}

func (e *Env) anyPort() (int, bool) {
	l := e.liveEngines()
	if len(l) == 0 {
		return 0, false
	}
	return l[rand.IntN(len(l))].port, true
}

// compareBoard judges a rendering of the board (the page, or the first event of the SSE stream) against two database snapshots taken around it.
func (e *Env) compareBoard(surface string, a map[string]snapCard, bc map[string]boardCard, working int, b map[string]snapCard) {
	runA, runB := map[string]bool{}, map[string]bool{}
	for k, c := range a {
		if c.State == "running" {
			runA[k] = true
		}
	}
	for k, c := range b {
		if c.State == "running" {
			runB[k] = true
		}
	}
	if working >= 0 && fmt.Sprint(sortedKeys(runA)) == fmt.Sprint(sortedKeys(runB)) && working != len(runA) && !e.chipFlips(working) {
		e.find("false report", "%s: the chip says %d agents working, the database has %d running cards", surface, working, len(runA))
	}
	for key, ca := range a {
		cb, ok := b[key]
		if !ok || ca.sig() != cb.sig() {
			continue // this card changed while we looked: no judgement
		}
		got, shown := bc[key]
		if !shown {
			e.find("false report", "%s: %s (%s) is not on the board at all", surface, key, ca.State)
			continue
		}
		if want := expectedColumn(ca); got.Col != want && !(want == "done" && got.Col == "done") {
			e.find("false report", "%s: %s is shown in column %q, the database has it %s in %q (the card shows: %s)", surface, key, got.Col, ca.State, want, quote(got.Text))
		}
		if got.Live != (ca.State == "running") {
			e.find("false report", "%s: %s is shown %s, the database says %s", surface, key, map[bool]string{true: "running", false: "not running"}[got.Live], ca.State)
		}
		if ca.Detail != "" && ca.State != "idle" && ca.State != "done" && !strings.Contains(got.Text, ca.Detail) {
			e.find("false report", "%s: %s is %s with the reason %q and the board does not say it (the card shows: %s)", surface, key, ca.State, ca.Detail, quote(got.Text))
		}
	}
}

func (e *Env) checkBoard(ctx context.Context) {
	a, err := e.snapshot(ctx)
	if err != nil {
		return
	}
	port, ok := e.anyPort()
	if !ok {
		return
	}
	body, err := e.get(fmt.Sprintf("http://127.0.0.1:%d/board/sw", port))
	if err != nil {
		return
	}
	b, err := e.snapshot(ctx)
	if err != nil {
		return
	}
	bc, working := parseBoard(body)
	e.compareBoard("board", a, bc, working, b)
}

// checkSSE reads the first event of the board stream, which is the current state of every card (events.go: "a new connection starts with the current state").
func (e *Env) checkSSE(ctx context.Context) {
	a, err := e.snapshot(ctx)
	if err != nil {
		return
	}
	port, ok := e.anyPort()
	if !ok {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(rctx, "GET", fmt.Sprintf("http://127.0.0.1:%d/events?board=sw&scope=all", port), nil)
	cl := *e.client
	cl.Timeout = 0
	resp, err := cl.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var data []string
	for sc.Scan() {
		l := sc.Text()
		if strings.HasPrefix(l, "data: ") {
			data = append(data, strings.TrimPrefix(l, "data: "))
		}
		if l == "" && len(data) > 0 {
			break
		}
	}
	if len(data) == 0 {
		return
	}
	b, err := e.snapshot(ctx)
	if err != nil {
		return
	}
	bc, working := parseBoard(strings.Join(data, "\n"))
	e.compareBoard("SSE stream", a, bc, working, b)
}

func (e *Env) checkCardPages(ctx context.Context) {
	a, err := e.snapshot(ctx)
	if err != nil {
		return
	}
	// A page is judged for one card of every state there is, then for random others: a lie about a state that few cards are in (Blocked) must not depend on luck.
	var keys []string
	for k := range a {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	rand.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	seen, picked, rest := map[string]bool{}, []string{}, []string{}
	for _, k := range keys {
		if st := a[k].State; !seen[st] && len(picked) < 6 {
			seen[st] = true
			picked = append(picked, k)
		} else {
			rest = append(rest, k)
		}
	}
	for len(picked) < 6 && len(rest) > 0 {
		picked, rest = append(picked, rest[0]), rest[1:]
	}
	keys = picked
	for _, key := range keys {
		port, ok := e.anyPort()
		if !ok {
			return
		}
		body, err := e.get(fmt.Sprintf("http://127.0.0.1:%d/card/%s", port, key))
		if err != nil {
			continue
		}
		b, err := e.snapshot(ctx)
		if err != nil {
			return
		}
		ca, cb := a[key], b[key]
		if ca.sig() != cb.sig() {
			continue
		}
		live := strings.Contains(body, `id="live-banner"`)
		if live != (ca.State == "running") {
			e.find("false report", "card page of %s: %s, the database says %s", key, map[bool]string{true: "shows the card running", false: "does not show it running"}[live], ca.State)
		}
		// the controls the page offers are the ones the card's state allows: Re-run exactly when the card is blocked, Cancel exactly while it runs, and approve and send back never
		// for a card that waits at no gate (the converse is not asked: an agent gate that escalated waits for the owner and the page may or may not offer the buttons by role)
		for _, ctl := range []struct {
			id        string
			want      bool
			onlyIfHas bool
		}{{`id="gate-approve-`, ca.State == "waiting_gate", true}, {`id="rerun"`, ca.State == "blocked", false}, {`id="cancel"`, ca.State == "running", false}} {
			if has := strings.Contains(body, ctl.id); has != ctl.want && (has || !ctl.onlyIfHas) {
				e.find("false report", "card page of %s: %s the control %s, the database has the card %s", key, map[bool]string{true: "offers", false: "does not offer"}[has], ctl.id, ca.State)
			}
		}
		if m := reOption.FindStringSubmatch(body); m != nil && m[1] != expectedColumn(ca) {
			at := reOption.FindStringIndex(body)[0]
			e.find("false report", "card page of %s: the stage select says %q, the database has it %s in %q (the page around it: %s)", key, m[1], ca.State, expectedColumn(ca), quote(body[max(0, at-300):min(len(body), at+80)]))
		}
	}
}

func (e *Env) openItems(ctx context.Context) (map[string]bool, error) {
	rows, err := e.Pool.Query(ctx, `SELECT id FROM ao.inbox_items WHERE status='open' AND kind<>'notice'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]bool{}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		m[fmt.Sprint(id)] = true
	}
	return m, rows.Err()
}

func (e *Env) checkInbox(ctx context.Context) {
	a, err := e.openItems(ctx)
	if err != nil {
		return
	}
	port, ok := e.anyPort()
	if !ok {
		return
	}
	body, err := e.get(fmt.Sprintf("http://127.0.0.1:%d/inbox", port))
	if err != nil {
		return
	}
	b, err := e.openItems(ctx)
	if err != nil {
		return
	}
	shown := map[string]bool{}
	for _, m := range reItem.FindAllStringSubmatch(body, -1) {
		shown[m[1]] = true
	}
	// An item open before AND after the page was made was open while it was made (an item that closes never opens again): it must be on the page, however much else changed meanwhile.
	// (Insisting on an unchanged set, as this check once did, meant it could almost never decide under a load that answers items every second.)
	for id := range a {
		if b[id] && !shown[id] {
			e.find("false report", "Inbox: the open item %s is not shown", id)
		}
	}
	if fmt.Sprint(sortedKeys(a)) != fmt.Sprint(sortedKeys(b)) {
		return // the set changed while we looked: the other direction needs a moment in which nothing changed
	}
	for id := range shown {
		if !a[id] {
			e.find("false report", "Inbox: the item %s is shown as open and the database has it closed", id)
		}
	}
}

func sortedKeys(m map[string]bool) []string {
	var o []string
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}

func (e *Env) dbCounts(ctx context.Context) (active, blocked int, err error) {
	err = e.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state NOT IN ('idle','done','blocked')), count(*) FILTER (WHERE state='blocked') FROM ao.cards`).Scan(&active, &blocked)
	return
}

// checkHealth: each live engine's /healthz is compared with the database (counts, in a quiet moment), and a loop older than 60 s is a finding (design 4.1: "a tick older than 60 s is a crit").
func (e *Env) checkHealth(ctx context.Context) {
	for _, g := range e.liveEngines() {
		var h struct {
			OK     bool `json:"ok"`
			Engine struct {
				Loop    float64 `json:"loop_age_s"`
				Overdue float64 `json:"max_overdue_s"`
				Active  int     `json:"active"`
				Blocked int     `json:"blocked"`
			} `json:"engine"`
		}
		// a lie persists, a race does not: look in a quiet moment (the counts of the database equal before, between and after two answers) and require two equal wrong answers
		decided := false
		for try := 0; try < 25 && !decided; try++ {
			a1, b1, err := e.dbCounts(ctx)
			if err != nil {
				return
			}
			body1, err1 := e.get(fmt.Sprintf("http://127.0.0.1:%d/healthz", g.port))
			a2, b2, _ := e.dbCounts(ctx)
			body2, err2 := e.get(fmt.Sprintf("http://127.0.0.1:%d/healthz", g.port))
			a3, b3, _ := e.dbCounts(ctx)
			if err1 != nil || err2 != nil {
				break
			}
			var h1, h2 struct {
				OK     bool `json:"ok"`
				Engine struct {
					Loop, Overdue   float64
					Active, Blocked int
				} `json:"engine"`
			}
			if json.Unmarshal([]byte(body1), &h1) != nil || json.Unmarshal([]byte(body2), &h2) != nil {
				e.find("false report", "/healthz of engine %d is not JSON", g.i)
				break
			}
			json.Unmarshal([]byte(body2), &h)
			if a1 == a2 && a2 == a3 && b1 == b2 && b2 == b3 {
				decided = true
				if h1.OK && h1.Engine.Active == h2.Engine.Active && h1.Engine.Blocked == h2.Engine.Blocked && (h1.Engine.Active != a1 || h1.Engine.Blocked != b1) {
					e.find("false report", "/healthz of engine %d says %d active and %d blocked, the database has %d and %d", g.i, h1.Engine.Active, h1.Engine.Blocked, a1, b1)
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		// the engine's own overdue figure must show an overdue card: a card due for over 60 s (design 4.1: a tick older than 60 s is critical) with no impairment to explain it
		var over float64
		if e.Pool.QueryRow(ctx, `SELECT coalesce(extract(epoch FROM max(now() - coalesce(greatest(due_at, claimed_until), due_at))) FILTER (WHERE due_at <= now() - interval '60 seconds'),0) FROM ao.cards WHERE state IN ('ready','starting','running','waiting_wip','waiting_slot','waiting_infra','waiting_provider','waiting_research')`).Scan(&over) == nil && over > 60 {
			now := time.Now()
			if effective := time.Duration(over*float64(time.Second)) - e.impaired(now.Add(-time.Duration(over*float64(time.Second))), now); effective > 60*time.Second && h.OK && h.Engine.Loop < 60 {
				e.find("false report", "/healthz of engine %d reports a live loop (age %.1f s) while a card has been due for %.0f s: the loop is not doing its work", g.i, h.Engine.Loop, over)
			}
		}
		if h.Engine.Loop > 60 && e.impaired(time.Now().Add(-time.Duration(h.Engine.Loop*float64(time.Second))), time.Now()) < time.Duration(h.Engine.Loop*float64(time.Second))/2 {
			e.find("stall", "the loop of engine %d is %.0f s old (design 4.1: older than 60 s is critical) and no impairment explains it", g.i, h.Engine.Loop)
		}
	}
}

// checkStalls: every card that should be claimed is claimed within the bound (the table in the file comment). due_at is when the engine must look again; a lease pushes it out.
func (e *Env) checkStalls(ctx context.Context) {
	rows, err := e.Pool.Query(ctx, `SELECT p.prefix||'-'||c.no, c.state, coalesce(c.engine_node,''), c.due_at, c.claimed_until, now() FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.state IN ('ready','starting','running','waiting_wip','waiting_slot','waiting_infra','waiting_provider','waiting_gate','waiting_children','waiting_research')`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var key, st, node string
		var due, lease *time.Time
		var now time.Time
		rows.Scan(&key, &st, &node, &due, &lease, &now)
		if due == nil {
			continue
		}
		at := *due
		if lease != nil && lease.After(at) {
			at = *lease
		}
		if now.Sub(at) <= stallBound {
			continue
		}
		if over := now.Sub(at) - e.impaired(at, now); over > stallBound {
			// a stall lasts: the same card with the same due time must be overdue at two samples in a row (a hiccup of a starved box is claimed in between)
			k := key + "|" + at.Format(time.RFC3339Nano)
			stallSeen.Lock()
			prev := stallSeen.m[k]
			stallSeen.m[k] = now
			stallSeen.Unlock()
			if prev.IsZero() {
				continue
			}
			e.find("stall", "%s is %s at %s, was due %s ago and nothing has looked at it (bound %s: one poll plus one step)", key, st, node, now.Sub(at).Round(time.Second), stallBound)
		}
	}
}

var stallSeen = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

var absent = map[string]time.Time{}
var createdSince = map[string]time.Time{}

// checkContainers: a card shown running whose container is not in podman, and a container stuck in created, must be noticed by the engine within the same bound
// (RunPoll 1 s + Safety 5 s + TxTimeout 15 s; a created container is replaced after StartGrace = TxTimeout + 5 s, 4.5).
func (e *Env) checkContainers(ctx context.Context) {
	have := e.runContainers()
	if have == nil {
		return
	}
	rows, err := e.Pool.Query(ctx, `SELECT container_name, status FROM ao.runs WHERE status IN ('starting','running')`)
	if err != nil {
		return
	}
	live := map[string]string{}
	for rows.Next() {
		var n, s string
		rows.Scan(&n, &s)
		live[n] = s
	}
	rows.Close()
	now := time.Now()
	for n, s := range live {
		if s != "running" {
			continue
		}
		if st := have[n]; st == "" {
			if _, ok := absent[n]; !ok {
				absent[n] = now
			}
			if over := now.Sub(absent[n]) - e.impaired(absent[n], now); over > time.Second+stallBound {
				e.find("false report", "run %s is running in the database and in the board, and podman has no such container for %s", n, over.Round(time.Second))
			}
		} else {
			delete(absent, n)
		}
	}
	for n := range absent {
		if _, ok := live[n]; !ok {
			delete(absent, n)
		}
	}
	for n, st := range have {
		if st != "created" {
			delete(createdSince, n)
			continue
		}
		if _, ok := createdSince[n]; !ok {
			createdSince[n] = now
		}
		if over := now.Sub(createdSince[n]) - e.impaired(createdSince[n], now); over > TxTimeout+5*time.Second+stallBound {
			e.find("stall", "container %s has been in state created for %s: it will never run and nobody replaced it", n, over.Round(time.Second))
		}
	}
}

func (e *Env) checkInvariants(ctx context.Context) {
	vs, err := invariants.Check(ctx, e.Pool, &e.GS)
	if err != nil {
		return
	}
	for _, v := range vs {
		e.find("invariant", "%s", v.String())
	}
}

func (e *Env) checkDoubleWork() {
	decoys := map[string]int{}
	if f, err := os.Open(filepath.Join(e.RunDir, "decoys.log")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			decoys[strings.TrimSpace(sc.Text())]++
		}
		f.Close()
	}
	for n, c := range e.events.doubles() {
		if c > 1 { // a decoy is created and never started, so it adds no start
			_ = decoys
			e.find("double work", "container %s was started %d times (podman events); a run starts once", n, c)
		}
	}
	files, _ := filepath.Glob(filepath.Join(e.RunDir, "connector", "pub-*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		fs := strings.Fields(string(b))
		if len(fs) > 1 && fs[0] != "1" {
			e.find("double work", "publish was called %s times for the key %s", fs[0], fs[1])
		}
	}
}

// checker runs the checks on a timer.
func (e *Env) checker(ctx context.Context) {
	t := time.NewTicker(e.CheckEvery)
	defer t.Stop()
	fast := time.NewTicker(4 * time.Second)
	defer fast.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-fast.C:
			if e.pgOK() && time.Since(e.Start) > 2*time.Minute && !e.stop.Load() {
				var n int
				if e.Pool.QueryRow(ctx, `SELECT count(*) FROM ao.cards WHERE state NOT IN ('idle','done')`).Scan(&n) == nil {
					e.flight.Lock()
					if e.flight.n == 0 || n < e.flight.min {
						e.flight.min = n
					}
					e.flight.n++
					e.flight.sum += n
					e.flight.Unlock()
				}
			}
			if e.pgOK() {
				e.checkStalls(ctx)
				e.checkContainers(ctx)
				e.checkInbox(ctx) // every 4 s: an item stays open only as long as its gate waits, which is seconds under this load
			}
		case <-t.C:
			if !e.pgOK() {
				continue
			}
			e.round(ctx)
		}
	}
}

func (e *Env) round(ctx context.Context) {
	e.checkInvariants(ctx)
	e.checkBoard(ctx)
	e.checkSSE(ctx)
	e.checkCardPages(ctx)
	e.checkInbox(ctx)
	e.checkHealth(ctx)
	e.checkDoubleWork()
}

// finalChecks: once more at the end, and: every card is in a place that is stable.
func (e *Env) finalChecks(ctx context.Context) {
	time.Sleep(2 * time.Second)
	e.round(ctx)
	e.checkStalls(ctx)
	rows, err := e.Pool.Query(ctx, `SELECT p.prefix||'-'||c.no, c.state, coalesce(c.engine_node,''), c.state_detail FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.state NOT IN ('idle','done','blocked') AND NOT (c.state='waiting_wip' AND NOT EXISTS (SELECT 1 FROM ao.cards h WHERE h.wip_held AND h.state NOT IN ('blocked','waiting_gate')))`)
	if err == nil {
		for rows.Next() {
			var key, st, node, d string
			rows.Scan(&key, &st, &node, &d)
			e.find("stall", "at the end the card %s is still %s at %s (%s): every card must reach a stable place", key, st, node, d)
		}
		rows.Close()
	}
	// where every card ended, and why: the reasons are the engine's own words
	if rows, err := e.Pool.Query(ctx, `SELECT state, left(state_detail, 90), count(*) FROM ao.cards WHERE project_id=(SELECT id FROM ao.projects WHERE slug='sw') GROUP BY 1, 2 ORDER BY 3 DESC`); err == nil {
		for rows.Next() {
			var st, d string
			var n int
			rows.Scan(&st, &d, &n)
			e.logf("END STATE %3d x %-13s %s", n, st, d)
		}
		rows.Close()
	}
	// outcomes of the deadline faults, counted from the database (T-deadline: the deadline really ended a run)
	var n int
	if e.Pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE status='timeout'`).Scan(&n) == nil {
		for i := 0; i < n; i++ {
			e.fire("T-run-deadline")
			e.observe("T-run-deadline")
		}
	}
	if e.Pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE reason='rate limit or overload'`).Scan(&n) == nil {
		for i := 0; i < n; i++ {
			e.fire("T-provider-backoff")
			e.observe("T-provider-backoff")
		}
	}
	var _ pgx.Tx
}

// chipFlips: the number of running cards changes from one moment to the next on a busy board. A chip is only a lie when it is wrong AGAIN, at a quiet moment, on a fresh
// fetch of the page: the second look must show the same wrong number with the same running cards before and after it.
func (e *Env) chipFlips(wrong int) bool {
	port, ok := e.anyPort()
	if !ok {
		return true
	}
	ctx := context.Background()
	a, err := e.snapshot(ctx)
	if err != nil {
		return true
	}
	body, err := e.get(fmt.Sprintf("http://127.0.0.1:%d/board/sw", port))
	if err != nil {
		return true
	}
	b, err := e.snapshot(ctx)
	if err != nil {
		return true
	}
	_, w2 := parseBoard(body)
	n := func(m map[string]snapCard) []string {
		s := map[string]bool{}
		for k, c := range m {
			if c.State == "running" {
				s[k] = true
			}
		}
		return sortedKeys(s)
	}
	return !(w2 == wrong && fmt.Sprint(n(a)) == fmt.Sprint(n(b)) && len(n(a)) != wrong)
}
