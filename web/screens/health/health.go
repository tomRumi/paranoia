// Package health is the factory's visibility (branch v1-a-visibility): the status page (/health, mockup route health) where every tile is one direct query or probe and says its source
// and time; the run page's Network section (core.SlotRun: hosts, bytes and refusals at both walls, from the egress proxy's own log, pkg/egress); and the card page's Evidence section
// (core.SlotCardMain: the product's own records, told apart from what an agent attached). Other screens add to the status page through core.SlotHealth (alerts: branch B).
package health

import (
	"bytes"
	"context"
	"embed"
	"html/template"
	"net/http"
	"strconv"
	"time"

	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/visitor"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

//go:embed health.css
var css []byte

// H holds the screens. Services are the readiness probes asked for the Services tile and box; Disk measures RunDir (the readiness probe's figure). Both empty: no reading, said so.
type H struct {
	core.Env
	Services []Service
	Disk     func(path string) (int, error)
	Boxes    BoxImages // the box images and their Build button (cmd/ao boxImages); nil: not built by this instance
	tpl      *template.Template
	cache    *probeCache
	rules    ruleCache
	check    func(ctx context.Context, q visitor.Q, runID int64, d proof.Declared, touched []string) (proof.Rule, error) // proof.Check; a test counts it
}

// Register adds the status page, its nav item, the run and card sections, the full-diff view and the stylesheet (web/README.md). e.Probes is the instance's readiness probes
// (ready.Probes, cmd/ao/ready.go); a wrong type is a wiring bug and panics at start.
func Register(e core.Env) *H {
	h := &H{Env: e, tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html")), cache: &probeCache{ttl: 30 * time.Second, timeout: 3 * time.Second}, check: proof.Check}
	if e.Probes != nil {
		p := e.Probes.(ready.Probes)
		h.Disk = p.DiskUsedPercent
		h.Services = []Service{{"egress proxy (squid)", p.SquidUp}, {"broker", p.BrokerUp}, {"memory service", p.MemoryUp}, {"vault", p.VaultUnsealed}}
	}
	m, a := e.Core.Mux, e.Core.Auth
	e.Core.Live("health", "/health")
	e.Core.Stylesheet("health", css)
	m.HandleFunc("GET /health", a(true, h.page))
	m.HandleFunc("GET /evidence/{id}/diff", a(true, h.diff))
	m.HandleFunc("GET /health/box-images", a(true, h.boxImagesBox))
	m.HandleFunc("POST /health/box-images/build", a(false, h.buildBoxImages))
	e.Core.AddSection(core.SectionDef{Slot: core.SlotRun, Order: 10, Name: "Network", Draw: h.runSection})
	e.Core.AddSection(core.SectionDef{Slot: core.SlotCardMain, Order: 10, Name: "Evidence", Draw: h.cardSection})
	return h
}

func (h *H) clock(t time.Time) string { return core.Stamp(t, true) }

func (h *H) render(name string, data any) (template.HTML, error) {
	var b bytes.Buffer
	if err := h.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return "", err
	}
	return template.HTML(b.String()), nil
}

type failedRun struct {
	ID                 int64
	Card, Reason, Tag  string
	At                 string
	Agent, Status, Why string
}

type healthPage struct {
	Dot, Summary string
	Tiles        []Tile
	Services     []svcState
	ServicesAt   string
	Failures     []failedRun
	Proxy        proxyBox
	Boxes        boxImagesView
	Sections     template.HTML // core.SlotHealth (alerts)
}

// read takes every reading of the page. The probes come from the cache; the queries are direct and cheap.
func (h *H) read(ctx context.Context, u *core.User) healthPage {
	now := h.clock(time.Now())
	svcs, at := h.cache.get(ctx, h.Services)
	p := healthPage{Services: svcs, ServicesAt: h.clock(at), Proxy: h.readProxyBox(ctx, h.proxyLog(ctx)), Boxes: h.boxImages(ctx, u)}
	p.Tiles = []Tile{h.servicesTile(svcs, p.ServicesAt), h.engineTile(ctx, now), h.cardsTile(ctx, now), h.runsTile(ctx, now), h.egressTile(ctx, now, p.Proxy.Log, p.Proxy.StrayN),
		h.diskTile(ctx, now), h.deployTile(ctx, now), h.templateImageTile(ctx, now), boxImagesTile(p.Boxes, now)}
	p.Dot, p.Summary = summary(p.Tiles)
	rows, err := h.DB.Query(ctx, `SELECT r.id, coalesce(p.prefix||'-'||c.no,''), coalesce(r.reason,''), coalesce(r.fail_tag,''), r.created_at, a.name, r.status FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id
		LEFT JOIN ao.cards c ON c.id=r.card_id LEFT JOIN ao.projects p ON p.id=c.project_id WHERE r.status IN ('failed','timeout','lost') AND r.created_at > now()-interval '24 hours' ORDER BY r.id DESC LIMIT 6`)
	if err == nil {
		for rows.Next() {
			var f failedRun
			var t time.Time
			if rows.Scan(&f.ID, &f.Card, &f.Reason, &f.Tag, &t, &f.Agent, &f.Status) == nil {
				f.At = h.clock(t)
				p.Failures = append(p.Failures, f)
			}
		}
		rows.Close()
	} else {
		p.Failures = []failedRun{{Why: "The failed runs cannot be read: " + oneLine(err.Error())}}
	}
	return p
}

func (h *H) page(w http.ResponseWriter, q *http.Request, u *core.User) { h.pageWith(w, q, u, nil) }

// pageWith draws the page; boxes, when set, is the Box images box as a refused Build left it (its words say why).
func (h *H) pageWith(w http.ResponseWriter, q *http.Request, u *core.User, boxes *boxImagesView) {
	p := h.read(q.Context(), u)
	status := 200
	if boxes != nil {
		p.Boxes, status = *boxes, http.StatusConflict
	}
	p.Sections = h.Core.Sections(q.Context(), core.SlotHealth, u, "")
	body, err := h.render("health_page", p)
	if err != nil {
		http.Error(w, "template error", 500)
		return
	}
	h.Core.Render(w, q, u, status, core.Page{Title: "Health", Crumbs: []core.Crumb{{Label: "Health"}}, Body: body})
}

func (h *H) runSection(ctx context.Context, _ *core.User, key string) (template.HTML, error) {
	x, err := h.loadRunEgress(ctx, key)
	if err != nil {
		return "", err
	}
	return h.render("run_egress", x)
}

func (h *H) cardSection(ctx context.Context, _ *core.User, key string) (template.HTML, error) {
	x, err := h.loadCardEvidence(ctx, key)
	if err != nil {
		return "", err
	}
	return h.render("card_evidence", x)
}

// diff serves the product's record of a card's changed files (evidence kind branch_diff) as plain text, with the run's own secrets taken out by the broker. Only that kind: an agent's text
// is never served from here. When the text cannot be cleaned (no run to ask for, or the broker does not answer), nothing of it is served.
func (h *H) diff(w http.ResponseWriter, q *http.Request, u *core.User) {
	id, err := strconv.ParseInt(q.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, q)
		return
	}
	var body string
	var run int64
	if h.DB.QueryRow(q.Context(), `SELECT coalesce(body,''), coalesce(run_id,0) FROM ao.evidence WHERE id=$1 AND kind='branch_diff'`, id).Scan(&body, &run) != nil {
		http.NotFound(w, q)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	out, err := h.clean(q.Context(), run, []string{body})
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(withheld + "\n"))
		return
	}
	w.Write([]byte(out[0]))
}
