// Package wfbind holds the rules a workflow version must pass for the projects that run it, read from their rows: Bind (slots, connector) and the board rule (no working
// card may sit in a stage the version lacks). The designer runs them on every save and bind, the seed before it makes a version of its own current. One rule, one place.
package wfbind

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/store"
)

// Querier is the pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Project is a project that runs a workflow, as Bind sees it: its filled env and server slots, and the connector it names (with its non-secret config).
type Project struct {
	ID        int64
	Slug      string
	Connector *string
	Config    map[string]any
	P         graph.Project
}

// Connector asks a project's connector a verb (the broker's admin client): binding asks it what it offers (design 4.2, 4.6), as placement does.
type Connector interface {
	Call(ctx context.Context, project, verb string, in any) ([]byte, error)
}

// Catalog lists the connectors installed on the broker, each with its manifest (the broker's admin client). The GUI only picks one of these; it never installs one.
type Catalog interface {
	Installed(ctx context.Context) ([]connector.Offered, error)
}

// Installed is c's listing in the domain's words (integrations.InstalledConnector), for a screen that offers the connectors and so never needs the connector package.
func Installed(ctx context.Context, c Catalog) ([]integrations.InstalledConnector, error) {
	all, err := c.Installed(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]integrations.InstalledConnector, 0, len(all))
	for _, o := range all {
		out = append(out, integrations.InstalledConnector{Name: o.Name, Verbs: o.Manifest.Verbs, ConfigKeys: o.Manifest.ConfigKeys, ConfigDefaults: o.Manifest.ConfigDefaults,
			PublishIsNoop: o.Manifest.PublishIsNoop, Provider: !o.ForProjects(), Err: o.Err})
	}
	return out, nil
}

// Offer is what a project's connector says it offers (its manifest), or why it could not be asked (Err). The caller asks: the designer the broker, the seed the executable.
type Offer struct {
	Verbs         []string `json:"verbs"`
	PublishIsNoop bool     `json:"publish_is_noop"`
	Err           string   `json:"-"`
}

const projectSQL = `SELECT p.id, p.slug, p.connector, p.connector_config, ` + store.ProjectHasEnvSQL + `, ` + store.ProjectSlotsSQL + `, ` + store.ProjectTargetsSQL + ` FROM ao.projects p WHERE ` + store.ListedProjectSQL + ` AND `

func scan(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var cfg, mcp, targets []byte
	var hasEnv bool
	if err := row.Scan(&p.ID, &p.Slug, &p.Connector, &cfg, &hasEnv, &mcp, &targets); err != nil {
		return p, err
	}
	json.Unmarshal(cfg, &p.Config)
	bt := graph.ParseBindTargets(targets)
	p.P = graph.Project{HasEnv: hasEnv, ServerSlots: environment.AnsweredBy(mcp, len(bt)), HasConnector: p.Connector != nil, Targets: bt}
	return p, nil
}

// Get reads one project by slug (pgx.ErrNoRows: none).
func Get(ctx context.Context, q Querier, slug string) (*Project, error) {
	p, err := scan(q.QueryRow(ctx, projectSQL+`slug=$1`, slug))
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// Bound lists the projects that run a workflow, by slug.
func Bound(ctx context.Context, q Querier, wid int64) ([]Project, error) {
	rows, err := q.Query(ctx, projectSQL+`workflow_id=$1 ORDER BY slug`, wid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Bind checks g against one project, with what its connector answered. A connector that was not or could not be asked is a finding: binding is never guessed. Each
// finding names the project.
func Bind(g *graph.Graph, p Project, o Offer) []graph.Finding {
	bp := p.P
	if p.Connector != nil {
		if o.Err != "" {
			return []graph.Finding{{Text: p.Slug + ": " + o.Err}}
		}
		bp.ConnectorVerbs, bp.PublishIsNoop = o.Verbs, o.PublishIsNoop
	}
	out := graph.BindCheck(g, bp)
	for i := range out {
		out[i].Text = p.Slug + ": " + out[i].Text
	}
	return out
}

// Check runs both rules for every project bound to the workflow wid: Bind, with ask's answer for a project that names a connector, and the board rule. It returns the
// findings and the projects it checked.
func Check(ctx context.Context, q Querier, g *graph.Graph, wid int64, ask func(Project) Offer) ([]graph.Finding, []Project, error) {
	ps, err := Bound(ctx, q, wid)
	if err != nil {
		return nil, nil, err
	}
	var out []graph.Finding
	for _, p := range ps {
		var o Offer
		if p.Connector != nil {
			o = ask(p)
		}
		out = append(out, Bind(g, p, o)...)
		cards, stages, err := CardsOutside(ctx, q, p.ID, g)
		if err != nil {
			return nil, nil, err
		}
		if len(cards) > 0 {
			out = append(out, graph.Finding{Text: p.Slug + ": " + OffBoard(cards, stages, "this version")})
		}
	}
	return out, ps, nil
}

// OffBoard says, in words, that working cards sit in stages a graph (what: its name) does not have.
func OffBoard(cards, stages []string, what string) string {
	return fmt.Sprintf("%s works in a stage %s does not have (%s). Move it to the Backlog or let it finish first.", strings.Join(cards, ", "), what, strings.Join(stages, ", "))
}

// CardsOutside lists the cards of the project that are working (not in the Backlog, not done) in a stage the graph lacks, and those stages. A blocked card is judged by the
// stage it was blocked in, which is where it goes back to.
func CardsOutside(ctx context.Context, q Querier, project int64, g *graph.Graph) (cards, stages []string, err error) {
	rows, err := q.Query(ctx, `SELECT p.prefix||'-'||c.no, c.state, c.stage_key, coalesce(c.blocked_from_stage,'') FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.project_id=$1 AND c.state NOT IN ('idle','done') ORDER BY c.no`, project)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	lost := map[string]bool{}
	for rows.Next() {
		var key, state, stage, from string
		if err := rows.Scan(&key, &state, &stage, &from); err != nil {
			return nil, nil, err
		}
		if state == "blocked" && from != "" {
			stage = from
		}
		if _, ok := g.StageByKey(stage); !ok {
			cards, lost[stage] = append(cards, key), true
		}
	}
	for s := range lost {
		stages = append(stages, s)
	}
	sort.Strings(stages)
	return cards, stages, rows.Err()
}

// AskProject asks the connector of the project slug what it offers (design 4.2, 4.6: asked, never guessed). A project that names no connector has nothing to ask (the zero
// Offer). Callers run it BEFORE any row lock is taken: the call goes to the broker and may take its time.
func AskProject(ctx context.Context, q Querier, c Connector, slug string) Offer {
	var conn *string
	if q.QueryRow(ctx, `SELECT connector FROM ao.projects WHERE slug=$1`, slug).Scan(&conn) != nil || conn == nil {
		return Offer{}
	}
	var o Offer
	if c == nil {
		o.Err = "this build cannot ask the project's connector what it offers, so the workflow cannot be checked against it"
	} else if raw, err := c.Call(ctx, slug, "manifest", nil); err != nil {
		o.Err = "the connector did not answer its manifest: " + err.Error()
	} else if err := json.Unmarshal(raw, &o); err != nil {
		o.Err = "the connector did not answer its manifest: " + err.Error()
	}
	return o
}

// Current reads the graph of the current version of the workflow with this slug (nil: the workflow has no saved version).
func Current(ctx context.Context, q Querier, slug string) (*graph.Graph, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT v.graph FROM ao.workflows w LEFT JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug=$1`, slug).Scan(&raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	return graph.Parse(raw)
}

// Status says whether the project can run the workflow it is bound to now: the findings of Bind against the current version of that workflow, with o the connector's answer
// (AskProject). Empty: bound. The project page shows it, and the settings save runs it before it lets the project run.
func Status(ctx context.Context, q Querier, slug string, o Offer) ([]graph.Finding, error) {
	p, err := Get(ctx, q, slug)
	if err != nil {
		return nil, err
	}
	var wf string
	if err := q.QueryRow(ctx, `SELECT w.slug FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.id=$1`, p.ID).Scan(&wf); err != nil {
		return nil, err
	}
	g, err := Current(ctx, q, wf)
	if err != nil {
		return nil, err
	}
	if g == nil {
		return []graph.Finding{{Text: p.Slug + ": the workflow " + wf + " has no saved version yet"}}, nil
	}
	fs := Bind(g, *p, o)
	ev, err := evidenceFinding(ctx, q, p, g)
	if err != nil {
		return nil, err
	}
	gl, err := GoalsGap(ctx, q, p.Slug)
	if err != nil {
		return nil, err
	}
	fs = append(fs, ev...)
	if gl != "" {
		fs = append(fs, graph.Finding{Code: graph.CodeGoals, Text: p.Slug + ": " + gl})
	}
	return fs, nil
}

// GoalsGap is the sentence of the project having no goals written, "" when it has some: every run starts from the goals (pkg/ready project_goals_empty refuses one without), so the turn-on, the
// project page and the plan page say it; a settings save of another field does not need them, so it is not refused for them.
func GoalsGap(ctx context.Context, q Querier, slug string) (string, error) {
	var goals string
	if err := q.QueryRow(ctx, `SELECT goals FROM ao.projects WHERE slug=$1`, slug).Scan(&goals); err != nil {
		return "", err
	}
	if strings.TrimSpace(goals) != "" {
		return "", nil
	}
	return graph.GoalsGapText, nil
}

// DeputyGap is the sentence of the deputy (the agent whose move role is deputy-owner) having no real provider while the project's other agents have one, "" when there is none. A provider that signs in with
// nothing (auth none: the placeholder, the test provider, harness fake) is no real one: the Done check is run by the deputy, and on it the deputy can look at nothing, so every check ends cannot_check and
// the owner is never told why. Every agent on such a provider is a rig in test, not a gap. An archived agent runs nothing and counts for neither side. The fix is the agent's own Settings tab.
func DeputyGap(ctx context.Context, q Querier) (string, error) {
	var deputyPlaceholder, otherReal bool
	if err := q.QueryRow(ctx, `SELECT coalesce(bool_or(a.move_role='deputy-owner' AND p.auth='none'), false), coalesce(bool_or(a.move_role<>'deputy-owner' AND p.auth<>'none'), false)
		FROM ao.agents a JOIN ao.agent_versions v ON v.id=a.current_version_id JOIN ao.providers p ON p.id=v.provider_id WHERE a.archived_at IS NULL`).Scan(&deputyPlaceholder, &otherReal); err != nil {
		return "", err
	}
	if deputyPlaceholder && otherReal {
		return "The deputy-owner, who checks each card when it reaches Done, has no real provider: it is on the placeholder, which cannot look at anything, so every Done check ends cannot_check. Give it a real provider on its Settings tab.", nil
	}
	return "", nil
}

// evidenceFinding is the one finding of a workflow that has a tester (an agent whose move role is tester: its pass is judged by the project's declared evidence kind, pkg/proof) on a project whose
// declaration can judge no pass. Without it the project reads ready and every tester's pass is refused (run e, 4.3). A workflow with no tester asks nothing.
func evidenceFinding(ctx context.Context, q Querier, p *Project, g *graph.Graph) ([]graph.Finding, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT coalesce(evidence,'{}'::jsonb) FROM ao.projects WHERE id=$1`, p.ID).Scan(&raw); err != nil {
		return nil, err
	}
	return evidenceOf(ctx, q, p.Slug, g, raw)
}

// EvidenceGap is the sentence (without the project's name) of the evidence finding of the project's workflow, "" when there is none: the plan page's way to the same check as Status.
func EvidenceGap(ctx context.Context, q Querier, slug string) (string, error) {
	p, err := Get(ctx, q, slug)
	if err != nil {
		return "", err
	}
	var wf string
	if err := q.QueryRow(ctx, `SELECT w.slug FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.id=$1`, p.ID).Scan(&wf); err != nil {
		return "", err
	}
	g, err := Current(ctx, q, wf)
	if err != nil || g == nil {
		return "", err
	}
	fs, err := evidenceFinding(ctx, q, p, g)
	if err != nil || len(fs) == 0 {
		return "", err
	}
	return strings.TrimPrefix(fs[0].Text, slug+": "), nil
}

// evidenceOf is the one check, for a project that exists (Status, the turn-on) and for one being created (ForNew): a workflow with a tester, and the declaration raw (the project's
// evidence column; empty for a project not made yet) that can judge no pass, is one finding in the sentence of pkg/proof.
func evidenceOf(ctx context.Context, q Querier, slug string, g *graph.Graph, raw []byte) ([]graph.Finding, error) {
	var names []string
	for _, a := range AgentsOf(g) {
		names = append(names, a.Agent)
	}
	var tester bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.agents WHERE name = ANY($1) AND move_role='tester')`, names).Scan(&tester); err != nil || !tester {
		return nil, err
	}
	if s := proof.Unjudgeable(proof.Parse(raw)); s != "" {
		return []graph.Finding{{Code: graph.CodeEvidenceKind, Text: slug + ": " + s}}, nil
	}
	return nil, nil
}

// ForNew is Status for a project that does not exist yet: whether the env it would get (the template's copy) has a digest, no server slots and no connector (the dialog sets neither).
func ForNew(ctx context.Context, q Querier, g *graph.Graph, slug string, hasEnv bool) ([]graph.Finding, error) {
	fs := Bind(g, Project{Slug: slug, P: graph.Project{HasEnv: hasEnv, ServerSlots: map[string]bool{}}}, Offer{})
	ev, err := evidenceOf(ctx, q, slug, g, nil) // a new project declares no evidence yet: a workflow with a tester is created stopped, as the turn-on would refuse it
	return append(fs, ev...), err
}

// AskInstalled is AskProject answered from the broker's list of installed connectors (one listing, shared and cached, instead of a call per project): the verbs the project's connector
// offers, with the publish_is_noop its own config sets. A connector that is not installed, or did not answer its manifest, is a finding in words (Err).
func AskInstalled(ctx context.Context, q Querier, c Catalog, slug string) Offer {
	var conn *string
	var raw []byte
	if q.QueryRow(ctx, `SELECT connector, connector_config FROM ao.projects WHERE slug=$1`, slug).Scan(&conn, &raw) != nil || conn == nil {
		return Offer{}
	}
	if c == nil {
		return Offer{Err: "this build cannot list the installed connectors, so the workflow cannot be checked against the project's connector"}
	}
	all, err := c.Installed(ctx)
	if err != nil {
		return Offer{Err: "the installed connectors could not be listed: " + err.Error()}
	}
	for _, e := range all {
		if e.Name != *conn {
			continue
		}
		if e.Err != "" {
			return Offer{Err: "the connector " + e.Name + " did not answer its manifest: " + e.Err}
		}
		o := Offer{Verbs: e.Manifest.Verbs, PublishIsNoop: e.Manifest.PublishIsNoop}
		var cfg map[string]any
		json.Unmarshal(raw, &cfg)
		if v, ok := cfg["publish_is_noop"].(bool); ok { // the connector reads this key of the config; so does binding
			o.PublishIsNoop = v
		}
		return o
	}
	return Offer{Err: "the connector " + *conn + " is not installed on the broker"}
}

// Cached remembers the last good listing for TTL: asking every installed connector its manifest starts a process each, and the settings page, the project page and a save all want it.
type Cached struct {
	From Catalog
	TTL  time.Duration
	mu   sync.Mutex
	at   time.Time
	list []connector.Offered
}

func (c *Cached) Installed(ctx context.Context) ([]connector.Offered, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.list != nil && time.Since(c.at) < c.TTL {
		return c.list, nil
	}
	l, err := c.From.Installed(ctx)
	if err != nil {
		return nil, err
	}
	if l == nil {
		l = []connector.Offered{}
	}
	c.list, c.at = l, time.Now()
	return l, nil
}
