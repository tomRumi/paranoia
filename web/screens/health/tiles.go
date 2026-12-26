package health

import (
	"agent_orchestrator/pkg/cut"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
)

// Tile is one reading on the status page. Every tile says where its number comes from and when it was read; a tile whose source did not answer says so in words and is never green.
type Tile struct {
	Key, Icon, Label string
	Val, Sub         string
	Dot              string // "" ok, "w" look, "b" failed or unreadable, "n" no reading (not configured)
	Source, At       string
	Href             string
	Oob              bool // drawn out of band: the answer of a poll that replaces this tile on the page (htmx hx-swap-oob)
}

func (t Tile) Ok() bool { return t.Dot == "" }

// Service is one thing the factory depends on, asked by its readiness probe (pkg/ready, wired in cmd/ao/ready.go). Probe nil: this instance has none configured.
type Service struct {
	Name  string
	Probe func(ctx context.Context) error
}

// svcState is one service's last answer.
type svcState struct {
	Name, Dot, Text string
}

// probeCache asks the services at most every ttl, each with a short timeout and all at once, so a page view costs nothing and a hung service does not hang the page.
type probeCache struct {
	mu      sync.Mutex
	at      time.Time
	res     []svcState
	ttl     time.Duration
	timeout time.Duration
}

func (c *probeCache) get(ctx context.Context, svcs []Service) ([]svcState, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.res != nil && time.Since(c.at) < c.ttl {
		return c.res, c.at
	}
	out := make([]svcState, len(svcs))
	var wg sync.WaitGroup
	for i, s := range svcs {
		if s.Probe == nil {
			out[i] = svcState{s.Name, "n", "not configured on this instance"}
			continue
		}
		wg.Add(1)
		go func(i int, s Service) {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.Probe(pctx) }()
			select {
			case err := <-done:
				if err != nil {
					out[i] = svcState{s.Name, "b", "does not answer: " + oneLine(err.Error())}
				} else {
					out[i] = svcState{s.Name, "", "answered"}
				}
			case <-pctx.Done():
				out[i] = svcState{s.Name, "b", fmt.Sprintf("no answer within %s", c.timeout)}
			}
		}(i, s)
	}
	wg.Wait()
	c.res, c.at = out, time.Now()
	return out, c.at
}

func oneLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 160 {
		s = cut.At(s, 160) + "…"
	}
	return s
}

// The tiles, each from one direct query or probe.

// loopDead is the loop age past which the engine is taken as stopped (it passes every few seconds).
const loopDead = 60

func (h *H) engineTile(ctx context.Context, now string) Tile {
	t := Tile{Key: "engine", Icon: "pulse", Label: "Engine loop", Source: "the engine's health, as /healthz reports it", At: now, Href: "/board"}
	if h.Core.Engine == nil {
		t.Val, t.Sub, t.Dot = "none", "This process runs no engine (AO_ENGINE=0).", "n"
		return t
	}
	var e contract.Health
	b, _ := json.Marshal(h.Core.Engine(ctx))
	if err := json.Unmarshal(b, &e); err != nil {
		t.Val, t.Sub, t.Dot = "?", "The engine's health cannot be read: "+err.Error(), "b"
		return t
	}
	t.Val = fmt.Sprintf("%.1f s", e.LoopAgeSeconds)
	t.Sub = fmt.Sprintf("since the last pass; most overdue %.0f s; %d active, %d blocked", e.MaxOverdueSecs, e.Active, e.Blocked)
	switch {
	case e.LastError != "":
		t.Dot, t.Sub = "b", t.Sub+"; last error: "+oneLine(e.LastError)
	case e.LoopAgeSeconds > loopDead:
		t.Dot, t.Sub = "b", fmt.Sprintf("The engine loop has not passed for %.0f s: nothing moves. ", e.LoopAgeSeconds)+t.Sub
	case e.MaxOverdueSecs > 300:
		t.Dot = "w"
	case e.Blocked > 0:
		t.Dot = "w"
	}
	return t
}

func (h *H) cardsTile(ctx context.Context, now string) Tile {
	t := Tile{Key: "cards", Icon: "layers", Label: "Cards per stage", Source: "ao.cards, not done", At: now, Href: "/board"}
	rows, err := h.DB.Query(ctx, `SELECT stage_key, count(*), count(*) FILTER (WHERE state='blocked') FROM ao.cards WHERE state<>'done' AND backlog_list<>'closed' GROUP BY stage_key ORDER BY count(*) DESC`)
	if err != nil {
		return unread(t, err)
	}
	defer rows.Close()
	var total, blocked int
	var parts []string
	for rows.Next() {
		var st string
		var n, b int
		if err := rows.Scan(&st, &n, &b); err != nil {
			return unread(t, err)
		}
		total, blocked = total+n, blocked+b
		parts = append(parts, fmt.Sprintf("%s %d", st, n))
	}
	if err := rows.Err(); err != nil {
		return unread(t, err)
	}
	t.Val = fmt.Sprint(total)
	t.Sub = strings.Join(parts, ", ")
	if total == 0 {
		t.Sub = "No open card."
	}
	if blocked > 0 {
		t.Dot, t.Sub = "w", t.Sub+fmt.Sprintf("; %d blocked", blocked)
	}
	return t
}

func (h *H) runsTile(ctx context.Context, now string) Tile {
	t := Tile{Key: "runs", Icon: "play", Label: "Runs", Source: "ao.runs: live now, failed since 00:00 UTC", At: now, Href: "/runs"}
	var live, failed, agent, infra int
	err := h.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('starting','running')),
		count(*) FILTER (WHERE status IN ('failed','timeout','lost') AND created_at >= date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),
		count(*) FILTER (WHERE status IN ('failed','timeout','lost') AND fail_tag='AGENT' AND created_at >= date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),
		count(*) FILTER (WHERE status IN ('failed','timeout','lost') AND fail_tag='INFRA' AND created_at >= date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')
		FROM ao.runs`).Scan(&live, &failed, &agent, &infra)
	if err != nil {
		return unread(t, err)
	}
	t.Val = fmt.Sprintf("%d live", live)
	t.Sub = fmt.Sprintf("%d failed today (%d agent, %d INFRA)", failed, agent, infra)
	if failed > 0 {
		t.Dot = "w"
	}
	return t
}

// window is the day the egress counts cover, in words: egress_hosts keeps a row per run, UTC day and host (pkg/egress), so the tile, its unattributed count and the status page's
// list all read the UTC day (today), never a rolling 24 h over day rows.
const window = "today (since 00:00 UTC)"

// strayWords is what an unattributed request is, in an owner's words, and whether to act: the tile and the Proxy log box both say it. Rows with run 0 and build 0 in ao.egress_hosts are the
// lines whose source address no run's network and no image build's network held when they were made (pkg/egress storeLine).
const strayWords = "requests the proxy saw from no agent run and no image build, so no agent made them; nothing to do unless a host listed under Unattributed is one you do not know"

// today is that day in SQL.
const today = "(now() AT TIME ZONE 'UTC')::date"

// liveQuiet is how long a run may be live before no request from it today is worth a look: every run reaches at least its model provider through the proxy.
const liveQuiet = 5 * time.Minute

// egressTile is the wall seen from its own log: what went out today, what was refused, what belongs to no run, and what the reader took and skipped. A log not read lately is a failed
// reading, not a quiet day; a log read but with nothing parsed, or live runs with no request, is worth a look.
func (h *H) egressTile(ctx context.Context, now string, pl proxyLog, stray int) Tile {
	t := Tile{Key: "egress", Icon: "wall", Label: "Egress today", Source: "the egress proxy's log (ao.egress_hosts, " + window + ")", At: now, Href: "#proxy-log"}
	if pl.Dot == "n" {
		t.Val, t.Sub, t.Dot = "not configured", pl.Text, "n"
		return t
	}
	var req, ref int
	var top []string
	rows, err := h.DB.Query(ctx, `SELECT host, sum(requests)::int, sum(refused)::int FROM ao.egress_hosts WHERE day=`+today+` AND run_id<>0 GROUP BY host ORDER BY sum(requests) DESC`)
	if err != nil {
		return unread(t, err)
	}
	defer rows.Close()
	for rows.Next() {
		var host string
		var n, r int
		if err := rows.Scan(&host, &n, &r); err != nil {
			return unread(t, err)
		}
		req, ref = req+n, ref+r
		if len(top) < 3 {
			top = append(top, host)
		}
	}
	if err := rows.Err(); err != nil {
		return unread(t, err)
	}
	var liveLong int
	if err := h.DB.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE status IN ('starting','running') AND created_at < now()-make_interval(secs => $1)`, liveQuiet.Seconds()).Scan(&liveLong); err != nil {
		return unread(t, err)
	}
	t.Val = fmt.Sprintf("%d refused", ref)
	t.Sub = fmt.Sprintf("%d requests", req)
	if len(top) > 0 {
		t.Sub += "; top: " + strings.Join(top, ", ")
	}
	if stray > 0 {
		t.Dot, t.Sub = "w", t.Sub+fmt.Sprintf("; %d unattributed (%s)", stray, strayWords)
	}
	if d := pl.drift(); d != "" {
		t.Dot, t.Sub = "w", t.Sub+"; "+d
	}
	if liveLong > 0 && req == 0 {
		t.Dot, t.Sub = "w", t.Sub+fmt.Sprintf("; %d %s live for over %s and no request today", liveLong, plural(liveLong, "run"), liveQuiet)
	}
	t.Sub += fmt.Sprintf("; log: %d %s taken, %d skipped", pl.Lines, plural(int(pl.Lines), "line"), pl.Skipped)
	if pl.Dot == "b" {
		t.Dot, t.Sub = "b", pl.Text+" "+t.Sub
		if pl.ReadAt == nil {
			t.Val = "no reading"
		}
	}
	if pl.ReadAt != nil {
		t.At = h.clock(*pl.ReadAt)
		t.Source += ", log read"
	}
	return t
}

func (h *H) diskTile(ctx context.Context, now string) Tile {
	t := Tile{Key: "disk", Icon: "disk", Label: "Disk", Source: "readiness probe on the runs' directory", At: now}
	if h.Disk == nil {
		t.Val, t.Sub, t.Dot = "?", "Disk usage is not measured on this instance.", "n"
		return t
	}
	used, err := h.Disk(h.RunDir)
	if err != nil {
		return unread(t, err)
	}
	stop := 90
	var raw []byte
	if h.DB.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='disk_stop_pct'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &stop)
	}
	t.Val = fmt.Sprintf("%d%%", used)
	t.Sub = fmt.Sprintf("used; no run starts at %d%%", stop)
	switch {
	case used >= stop:
		t.Dot = "b"
	case used >= stop-10:
		t.Dot = "w"
	}
	return t
}

func (h *H) servicesTile(svcs []svcState, at string) Tile {
	t := Tile{Key: "services", Icon: "pulse", Label: "Services", Source: "readiness probes (squid, broker, memory, vault), cached 30 s", At: at}
	up, asked := 0, 0
	var down []string
	for _, s := range svcs {
		if s.Dot == "n" {
			continue
		}
		asked++
		if s.Dot == "" {
			up++
		} else {
			down = append(down, s.Name)
		}
	}
	t.Val = fmt.Sprintf("%d/%d", up, asked)
	switch {
	case asked == 0:
		t.Dot, t.Sub = "n", "No service is configured to be asked."
	case len(down) > 0:
		t.Dot, t.Sub = "b", "Not answering: "+strings.Join(down, ", ")
	default:
		t.Sub = "All answered"
	}
	return t
}

func (h *H) deployTile(ctx context.Context, now string) Tile {
	t := Tile{Key: "deploy", Icon: "up2", Label: "Running revision", Source: "this binary's build and the database's schema", At: now}
	var schema int
	if err := h.DB.QueryRow(ctx, `SELECT coalesce(max(version),0) FROM ao.schema_version`).Scan(&schema); err != nil {
		return unread(t, err)
	}
	t.Val = h.Core.Revision
	if t.Val == "" {
		t.Val, t.Dot = "unknown", "w"
	}
	if len(t.Val) > 12 {
		t.Val = t.Val[:12]
	}
	t.Sub = fmt.Sprintf("schema %d (binary knows %d)", schema, h.Core.SchemaTop)
	if schema != h.Core.SchemaTop {
		t.Dot = "w"
	}
	return t
}

// templateImageTile is the template environment's image (design v3 M4 §7) as its check found it (ao.image_checks, read from the image itself): it has what the installed
// harnesses need, or it lacks some, in which case only the fake harness runs on a new project's first image until the install's runtime build (`ao image template-build`,
// queued in the background) is pinned; this tile is where that build's progress and failure are seen. Never checked: said so, nothing judged.
func (h *H) templateImageTile(ctx context.Context, now string) Tile {
	t := Tile{Key: "template-image", Icon: "box", Label: "Template image", Source: "the template environment's image, its check and its stack builds", At: now}
	var ref string
	var checked bool
	var missing []string
	if err := h.DB.QueryRow(ctx, `SELECT ev.image_ref, ic.digest IS NOT NULL, coalesce(ic.missing,'{}') FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id
		LEFT JOIN ao.image_checks ic ON ic.digest=ev.image_digest WHERE e.kind='template'`).Scan(&ref, &checked, &missing); err != nil {
		return unread(t, err)
	}
	switch {
	case !checked:
		t.Val, t.Sub = "not checked", ref+": not checked for what the harnesses need; nothing is refused on it. `ao image template-build` checks it."
		return t
	case len(missing) == 0:
		t.Val, t.Sub = "ready", ref+": has what the harnesses need; real harnesses run in a new project's first image"
		return t
	}
	t.Dot, t.Val = "w", "not built"
	wait := ref + " has no " + strings.Join(missing, ", ") + ": fake harness only until the runtime image is built. "
	var id int64
	var status, reason string
	var started time.Time
	err := h.DB.QueryRow(ctx, `SELECT id, status, coalesce(reason,''), started_at FROM ao.project_image_builds WHERE project_id IS NULL ORDER BY id DESC LIMIT 1`).Scan(&id, &status, &reason, &started)
	switch {
	case err != nil:
		t.Sub = wait + "No build of it is queued: `ao image template-build` queues one."
	case status == "running":
		t.Val, t.Sub = "building", wait+fmt.Sprintf("Build %d started %s.", id, h.clock(started))
	default:
		t.Val, t.Sub = "build "+status, wait+fmt.Sprintf("Build %d: %s. `ao image template-build --again` queues another.", id, oneLine(reason))
	}
	return t
}

func unread(t Tile, err error) Tile {
	t.Val, t.Dot, t.Sub = "no reading", "b", "Could not be read: "+oneLine(err.Error())
	return t
}

// summary is the line at the top: what needs a look, in words, or that every reading is fine. A tile with nothing to ask (not configured here) is named, never counted as answered.
func summary(tiles []Tile) (string, string) {
	var bad, look, none []string
	for _, t := range tiles {
		switch t.Dot {
		case "b":
			bad = append(bad, t.Label)
		case "w":
			look = append(look, t.Label)
		case "n":
			none = append(none, t.Label)
		}
	}
	sort.Strings(bad)
	tail := list(" Worth a look: ", look) + list(" Not asked (not configured here): ", none)
	switch {
	case len(bad) > 0:
		return "b", "No good reading from: " + strings.Join(bad, ", ") + "." + tail
	case len(look) > 0:
		return "w", "Every configured source answered." + tail
	case len(none) > 0:
		return "", "Every configured source answered and nothing needs you." + tail
	}
	return "", "Every source answered and nothing needs you."
}

func list(head string, xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return head + strings.Join(xs, ", ") + "."
}
