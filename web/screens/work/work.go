// Package work is the Work area of the app: the board, the card page and the Inbox (backlog M1.3). Screens own their read queries;
// writes go through pkg/store (new card, comments, attachments) and pkg/engine (every move and every gate decision).
package work

import (
	"agent_orchestrator/pkg/cut"
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Deps are what the screens need.
type Deps struct {
	Core  *core.Server
	DB    *pgxpool.Pool
	Eng   engine.Engine
	Cards *store.Cards
}

// W holds the screens.
type W struct {
	Deps
	tpl     *template.Template
	reduced graph.Reduced
	gmu     sync.Mutex
	graphs  map[int64]*graph.Graph
}

// Register adds the routes of the Work area to the shell's mux.
func Register(d Deps) *W {
	w := &W{Deps: d, graphs: map[int64]*graph.Graph{}}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	m, a := d.Core.Mux, d.Core.Auth
	d.Core.Live("inbox", "/inbox")
	d.Core.Live("board", "/board")
	d.Core.Live("decisions", "/decisions")
	m.HandleFunc("GET /board", a(true, w.boardIndex))
	m.HandleFunc("GET /board/{slug}", a(true, w.boardPage))
	m.HandleFunc("POST /board/{slug}/move", a(false, w.boardMove))
	m.HandleFunc("GET /board/{slug}/closed", a(true, w.closedPage))
	m.HandleFunc("GET /events", a(false, w.events))
	m.HandleFunc("GET /cards/new", a(false, w.newCardDialog))
	m.HandleFunc("GET /menu/projects", a(false, w.projMenu))
	m.HandleFunc("POST /cards", a(false, w.newCard))
	m.HandleFunc("GET /card/{key}", a(true, w.cardPage))
	m.HandleFunc("POST /cards/{key}/move", a(false, w.cardMove))
	m.HandleFunc("POST /cards/{key}/gate", a(false, w.cardGate))
	m.HandleFunc("POST /cards/{key}/rerun", a(false, w.cardCmd("rerun")))
	m.HandleFunc("POST /cards/{key}/cancel", a(false, w.cardCmd("cancel")))
	m.HandleFunc("POST /cards/{key}/restore", a(false, w.cardRestore))
	m.HandleFunc("POST /cards/{key}/publish-unreviewed", a(false, w.cardPublishUnreviewed))
	m.HandleFunc("POST /cards/{key}/start-anyway", a(false, w.cardStartAnyway))
	m.HandleFunc("POST /cards/{key}/comment", a(false, w.cardComment))
	m.HandleFunc("POST /cards/{key}/edit", a(false, w.cardEdit))
	m.HandleFunc("POST /cards/{key}/tags", a(false, w.cardTags))
	m.HandleFunc("POST /cards/{key}/priority", a(false, w.cardPriority))
	m.HandleFunc("POST /cards/{key}/steps", a(false, w.cardSteps))
	m.HandleFunc("POST /cards/{key}/criteria", a(false, w.cardCriteria))
	m.HandleFunc("POST /cards/{key}/close", a(false, w.cardClose))
	m.HandleFunc("POST /cards/{key}/reopen", a(false, w.cardReopen))
	m.HandleFunc("GET /decisions", a(true, w.decisionsPage))
	m.HandleFunc("GET /inbox", a(true, w.inboxPage))
	m.HandleFunc("GET /inbox/{id}", a(true, w.inboxPage))
	m.HandleFunc("POST /inbox/{id}/gate", a(false, w.inboxGate))
	m.HandleFunc("POST /inbox/{id}/rerun", a(false, w.inboxRerun))
	m.HandleFunc("POST /inbox/{id}/decide", a(false, w.inboxDecide))
	m.HandleFunc("POST /inbox/{id}/answer", a(false, w.inboxAnswer))
	m.HandleFunc("POST /inbox/{id}/archive", a(false, w.inboxArchive))
	m.HandleFunc("GET /artifacts/{sha}", a(false, w.artifact))
	return w
}

func (w *W) render(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := w.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}

func randID() string { b := make([]byte, 8); rand.Read(b); return hex.EncodeToString(b) }

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "Now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func (w *W) clock(t time.Time) string { return core.Stamp(t, false) }

// graphByID loads and caches a workflow version (immutable).
func (w *W) graphByID(r *http.Request, id int64) (*graph.Graph, error) {
	w.gmu.Lock()
	g := w.graphs[id]
	w.gmu.Unlock()
	if g != nil {
		return g, nil
	}
	var b []byte
	if err := w.DB.QueryRow(r.Context(), `SELECT graph FROM ao.workflow_versions WHERE id=$1`, id).Scan(&b); err != nil {
		return nil, err
	}
	g, err := graph.Parse(b)
	if err != nil {
		return nil, err
	}
	w.gmu.Lock()
	w.graphs[id] = g
	w.gmu.Unlock()
	return g, nil
}

type projectRow struct {
	ID     int64
	Slug   string
	Prefix string
	WFV    int64
}

func (w *W) projects(r *http.Request) []projectRow {
	ps, err := store.ListedProjects(r.Context(), w.DB)
	if err != nil {
		return nil
	}
	out := make([]projectRow, 0, len(ps))
	for _, p := range ps {
		out = append(out, projectRow{ID: p.ID, Slug: p.Slug, Prefix: p.Prefix, WFV: p.WorkflowVersionID})
	}
	return out
}

func (w *W) project(r *http.Request, slug string) (*projectRow, bool) {
	for _, p := range w.projects(r) {
		if p.Slug == slug {
			return &p, true
		}
	}
	return nil, false
}

// apply runs one engine command for the signed-in user. cmd is the client's idempotency id (a hidden field) or "".
func (w *W) apply(r *http.Request, u *core.User, c contract.Command, cmd string) (contract.Result, error) {
	if cmd == "" {
		cmd = randID()
	}
	if len(cmd) > 120 {
		cmd = cut.At(cmd, 120)
	}
	c.ID = fmt.Sprintf("ui:%d:%s", u.ID, cmd)
	c.By, c.Role, c.Decider = contract.ActorID(u.ID), u.MoveRole(), u.CanDecide()
	if c.Round == 0 {
		c.Round = -1
	}
	return engine.Apply(r.Context(), w.Eng, w.DB, c)
}

// cardRef turns PREFIX-n into the card id and its project.
func (w *W) cardRef(r *http.Request, key string) (id int64, project int64, ok bool) {
	i := strings.LastIndexByte(key, '-')
	if i < 0 {
		return
	}
	err := w.DB.QueryRow(r.Context(), `SELECT c.id, c.project_id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix=$1 AND c.no=$2::int`, key[:i], key[i+1:]).Scan(&id, &project)
	return id, project, err == nil
}

func notFound(wr http.ResponseWriter) { http.Error(wr, "not found", http.StatusNotFound) }
