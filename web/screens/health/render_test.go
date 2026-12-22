package health

import (
	"context"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/web/core"
)

// The pages from fixture readings, with no database: what the owner sees, checked for the promises (every tile says its source and time, a failed reading is never green, refused
// rows are marked, unknown sizes are "-", nothing of a query string). With AO_RENDER_OUT set, the HTML is also written there for a look in a browser.
func fixtureH(t *testing.T) *H {
	t.Helper()
	return &H{tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))}
}

func TestTheStatusPageFromFixtureReadings(t *testing.T) {
	h := fixtureH(t)
	svcs := []svcState{{"egress proxy (squid)", "", "answered"}, {"broker", "", "answered"}, {"memory", "b", "does not answer: dial tcp 127.0.0.1:8400: connection refused"}, {"vault", "n", "not configured on this instance"}}
	tiles := []Tile{h.servicesTile(svcs, "Nov 12, 10:00:00"),
		{Key: "engine", Icon: "pulse", Label: "Engine loop", Val: "1.2 s", Sub: "since the last pass; most overdue 0 s; 3 active, 0 blocked", Source: "the engine's health, as /healthz reports it", At: "Nov 12, 10:00:01"},
		{Key: "cards", Icon: "layers", Label: "Cards per stage", Val: "5", Sub: "build 3, review 2; 1 blocked", Dot: "w", Source: "ao.cards, not done", At: "Nov 12, 10:00:01"},
		{Key: "runs", Icon: "play", Label: "Runs", Val: "2 live", Sub: "1 failed today (0 agent, 1 INFRA)", Dot: "w", Source: "ao.runs: live now, failed since 00:00 UTC", At: "Nov 12, 10:00:01"},
		{Key: "egress", Icon: "wall", Label: "Egress today", Val: "14 refused", Sub: "212 requests; top: openrouter.ai, api.anthropic.com, site.example", Source: "the egress proxy's log (ao.egress_hosts, since 00:00 UTC), log read", At: "Nov 12, 09:59:40"},
		unread(Tile{Key: "disk", Icon: "disk", Label: "Disk", Source: "readiness probe on the runs' directory /srv/ao_app/runs", At: "Nov 12, 10:00:01"}, os.ErrPermission),
		{Key: "deploy", Icon: "up2", Label: "Running revision", Val: "897239b", Sub: "schema 100 (binary knows 100)", Source: "this binary's build and the database's schema", At: "Nov 12, 10:00:01"}}
	p := healthPage{Tiles: tiles, Services: svcs, ServicesAt: "Nov 12, 10:00:00", Failures: []failedRun{{ID: 41, Card: "STG-7", Reason: "the provider answered 529 three times", Tag: "INFRA", At: "Nov 12, 08:10:00", Agent: "engineer", Status: "failed"}},
		Sections: `<div class="box" id="alerts"><div class="box-h">Alerts (branch B's section)</div></div>`}
	p.Dot, p.Summary = summary(p.Tiles)
	html, err := h.render("health_page", p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)
	if strings.Count(s, `class="health-src"`) != len(tiles) {
		t.Errorf("not every tile states its source and time")
	}
	for _, want := range []string{`data-tile="disk" data-dot="b"`, "Could not be read: permission denied", `data-tile="services" data-dot="b"`, "Not answering: memory", "No good reading from: Disk, Services.", `id="alerts"`, "R-41 engineer, STG-7"} {
		if !strings.Contains(s, want) {
			t.Errorf("the status page lacks %q", want)
		}
	}
	write(t, "health.html", "Health", s)
}

func TestTheRunsNetworkSectionFromFixtureReadings(t *testing.T) {
	h := fixtureH(t)
	x := &runEgress{ID: 42, Networks: []string{"aonet-ao-card-3f2-p1-n3-g0-a1 (octet 7), from Nov 12, 09:41:02 to Nov 12, 09:58:40"}, Read: "Proxy log read Nov 12, 09:59:40.",
		Hosts: []hostRow{{Host: "denied.example.invalid", Requests: 2, Refused: 2, BytesOut: "-", BytesIn: "-", FirstSeen: "Nov 12, 09:44:10", LastSeen: "Nov 12, 09:50:01"},
			{Host: "openrouter.ai", Requests: 37, BytesOut: "212.4 KB", BytesIn: "1.8 MB", FirstSeen: "Nov 12, 09:41:05", LastSeen: "Nov 12, 09:58:30"},
			{Host: "site.example", Requests: 18, BytesOut: "9.1 KB", BytesIn: "640.2 KB", FirstSeen: "Nov 12, 09:45:00", LastSeen: "Nov 12, 09:47:12"}},
		Refusals: []refusalRow{{At: "Nov 12, 09:44:10", Wall: "egress proxy", What: "CONNECT denied.example.invalid:443", Why: "TCP_DENIED/403"},
			{At: "Nov 12, 09:46:00", Wall: "broker", What: "site · delete_post", Why: "tool not in this run's set"}}}
	html, err := h.render("run_egress", x)
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)
	for _, want := range []string{`<tr class="health-refused" data-host="denied.example.invalid">`, `<td class="num">-</td>`, `data-wall="egress proxy"`, `data-wall="broker"`, "1.8 MB"} {
		if !strings.Contains(s, want) {
			t.Errorf("the run section lacks %q", want)
		}
	}
	if strings.Contains(s, `<tr class="health-refused" data-host="openrouter.ai">`) {
		t.Error("a host with no refusal is marked refused")
	}
	write(t, "run.html", "R-42", `<div class="doc">`+s+`</div>`)
}

func TestTheCardsEvidenceSectionFromFixtureReadings(t *testing.T) {
	h := fixtureH(t)
	x := &cardEvidence{Key: "STG-7", Kind: "web: a page a visitor uses (screenshots stored as images, the site's own health)", CheckRun: 44, Check: "not complete: the product's record of the run does not show",
		Missing: []string{"0 stored screenshot image(s), 2 needed"},
		Product: []evRow{{ID: 9, Kind: "branch_diff", Title: "Changed files: the card branch against main (recorded by the product)", Product: true, Run: "R-43", Summary: filesSummary(2, []string{"a.go", "style.css"}), Link: "/evidence/9/diff", LinkText: "full diff"}},
		Agent:   []evRow{{ID: 10, Kind: "screenshot", Title: "home at 1280", By: "tester", Run: "R-44", At: "Nov 12, 09:47:00", Link: "/artifacts/ab", LinkText: "home-1280.png"}},
		Runs:    []runNet{{ID: 44, Agent: "tester", Hosts: 3, Requests: 57, Refused: 2, Broker: 1}, {ID: 43, Agent: "engineer", Hosts: 1, Requests: 30}}}
	html, err := h.render("card_evidence", x)
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)
	for _, want := range []string{"Recorded by the product", "Attached by an agent", `data-by="product"`, `data-by="agent"`, "2 files: a.go, style.css", "attached by tester in R-44", "blocked at the network wall: 2 · tool calls refused: 1", "applied now to R-44"} {
		if !strings.Contains(s, want) {
			t.Errorf("the card section lacks %q", want)
		}
	}
	// the missing lines are the proof rule's words to the agent ("run ... in your shell"): labelled as such, so the owner does not read them as orders (UX review of PR #77)
	if l, m := strings.Index(s, `id="evidence-check-told"`), strings.Index(s, "0 stored screenshot"); l < 0 || l > m || !strings.Contains(s[l:m], "What the agent is told") {
		t.Errorf("the proof rule's lines to the agent are not labelled (label %d, line %d)", l, m)
	}
	write(t, "card.html", "STG-7", `<div class="doc">`+s+`</div>`)
}

// A run whose network window overlaps a stretch of the proxy's log that was lost never reads as quiet: the gap is said, not "no request".
func TestALogGapReachesTheRunPage(t *testing.T) {
	h := fixtureH(t)
	x := &runEgress{ID: 43, Networks: []string{"aonet-x (octet 7), from Nov 12, 09:00:00 to Nov 12, 09:30:00"}, Read: "Proxy log read Nov 12, 09:59:40.",
		Gaps: []gapRow{{From: "Nov 12, 09:10:00", To: "Nov 12, 09:20:00"}}}
	html, err := h.render("run_egress", x)
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)
	if strings.Contains(s, "No request of this run") || !strings.Contains(s, "proxy log gap from Nov 12, 09:10:00 to Nov 12, 09:20:00: requests in that time are not known") {
		t.Errorf("a run with a log gap:\n%s", s)
	}
}

// The egress tile's counts and the unattributed list cover the same window, and both say which: the UTC day (egress_hosts is kept per UTC day).
func TestTheTileAndTheUnattributedListShareTheirWindow(t *testing.T) {
	h := fixtureH(t)
	tl := h.egressTile(context.Background(), "now", proxyLog{Dot: "n"}, 0)
	p := healthPage{Proxy: proxyBox{Log: proxyLog{Text: "Proxy log read."}, Stray: []strayRow{{Host: "stray.test", Requests: 1}}}}
	html, err := h.render("health_page", p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tl.Source, window) || !strings.Contains(string(html), "Unattributed, "+window) {
		t.Errorf("tile source %q; the list's header in:\n%s", tl.Source, html)
	}
}

func TestNothingIsGreenWithoutAReading(t *testing.T) {
	if d, _ := summary([]Tile{{Label: "a"}, {Label: "b", Dot: "n"}}); d != "" {
		t.Errorf("a tile with no reading is not a failure, but it is not counted green either: got %q", d)
	}
	if got := (&H{}).servicesTile([]svcState{{"vault", "n", "not configured"}}, ""); got.Dot != "n" || got.Val != "0/0" {
		t.Errorf("services with none asked = %+v", got)
	}
	if got := unread(Tile{}, os.ErrClosed); got.Dot != "b" || got.Val != "no reading" {
		t.Errorf("an unread tile = %+v", got)
	}
}

func write(t *testing.T, name, title, body string) {
	dir := os.Getenv("AO_RENDER_OUT")
	if dir == "" {
		return
	}
	for _, f := range []string{"../../static/app.css", "health.css"} { // beside the page, so any static server shows it
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o644)
	}
	page := `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + title + `</title><link rel="stylesheet" href="app.css"><link rel="stylesheet" href="health.css"></head><body><main class="main" style="overflow:auto">` + body + `</main></body></html>`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An engine whose loop has not passed for minutes is dead, not "worth a look"; and the summary never says every source answered while a tile had nothing to ask: it names them.
func TestADeadEngineIsRedAndTheSummaryNamesWhatWasNotAsked(t *testing.T) {
	h := fixtureH(t)
	h.Core = core.New(nil, 1)
	h.Core.Engine = func(context.Context) any { return contract.Health{LoopAgeSeconds: 600} }
	if tl := h.engineTile(context.Background(), "now"); tl.Dot != "b" {
		t.Errorf("an engine loop 600 s old: tile %+v", tl)
	}
	dot, sum := summary([]Tile{{Label: "Engine loop"}, {Label: "Disk", Dot: "n"}, {Label: "Cards per stage", Dot: "w"}})
	if dot == "" || strings.Contains(sum, "Every source answered") || !strings.Contains(sum, "Disk") {
		t.Errorf("summary with a tile never asked: %q %q", dot, sum)
	}
	if _, sum := summary([]Tile{{Label: "Engine loop"}, {Label: "Disk", Dot: "n"}}); strings.Contains(sum, "Every source answered") || !strings.Contains(sum, "Disk") {
		t.Errorf("summary with a tile never asked and nothing else: %q", sum)
	}
}

// c15: the Health page's clock is UTC, labeled, like every other page.
func TestTheHealthClockIsUTCAndLabeled(t *testing.T) {
	h := &H{}
	if got := h.clock(time.Date(2026, 11, 22, 12, 6, 5, 0, time.FixedZone("CET", 3600))); got != "Nov 22, 11:06:05 UTC" {
		t.Errorf("clock: %q", got)
	}
}

// Bundle U item 7: the unattributed count says in plain words what it is and whether to act, in the tile and in the Proxy log box (one sentence), with the numbers kept.
func TestUnattributedSaysWhatItIsAndWhetherToAct(t *testing.T) {
	h := fixtureH(t)
	html, err := h.render("health_page", healthPage{Proxy: proxyBox{Log: proxyLog{Text: "Proxy log read."}, Stray: []strayRow{{Host: "stray.test", Requests: 3}}}})
	if err != nil || !strings.Contains(string(html), "no agent made them") {
		t.Errorf("the box does not say it: %v\n%s", err, html)
	}
}
