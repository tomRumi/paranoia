package report

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
)

// Querier is the database, or a transaction on it.
type Querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// Load reads the rows of [from, to) with a fixed number of queries and computes the report.
func Load(ctx context.Context, q Querier, from, to time.Time) (*Report, error) {
	d := Data{Versions: map[int64]Version{}}
	if err := d.loadCards(ctx, q, from, to); err != nil {
		return nil, err
	}
	ids := make([]int64, len(d.Cards))
	for i, c := range d.Cards {
		ids[i] = c.ID
	}
	if err := d.loadRuns(ctx, q, from, to, ids); err != nil {
		return nil, err
	}
	if err := d.loadHistory(ctx, q, ids); err != nil {
		return nil, err
	}
	if err := d.loadWaits(ctx, q, from, to, ids); err != nil {
		return nil, err
	}
	if err := d.loadVersions(ctx, q); err != nil {
		return nil, err
	}
	return Compute(d, from, to), nil
}

// cards whose time or send-backs can fall in the period: at a step now, or touched since it began
func (d *Data) loadCards(ctx context.Context, q Querier, from, to time.Time) error {
	return each(ctx, q, func(rows pgx.Rows) error {
		var c Card
		if err := rows.Scan(&c.ID, &c.Key, &c.State, &c.Version, &c.Project); err != nil {
			return err
		}
		d.Cards = append(d.Cards, c)
		return nil
	}, `SELECT c.id, p.prefix || '-' || c.no, c.state, coalesce(c.workflow_version_id,0), p.slug FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.created_at < $2 AND (c.state NOT IN ('idle','done')
		OR c.id IN (SELECT card_id FROM ao.history WHERE at >= $1 AND card_id IS NOT NULL)
		OR c.id IN (SELECT card_id FROM ao.runs WHERE card_id IS NOT NULL AND (created_at >= $1 OR ended_at >= $1)))
		ORDER BY c.id`, from, to)
}

// runs of the period, runs that were working in it, and every run of those cards up to its end (their workflow version) and the first after it (when a block ended)
func (d *Data) loadRuns(ctx context.Context, q Querier, from, to time.Time, ids []int64) error {
	return each(ctx, q, func(rows pgx.Rows) error {
		var r RunRow
		var started, ended *time.Time
		if err := rows.Scan(&r.ID, &r.Card, &r.Version, &r.Agent, &r.Kind, &r.Node, &r.Status, &r.AgentName, &r.Model, &r.Reason, &r.Harness, &r.Attempt, &r.PrevFailed,
			&r.Created, &started, &ended, &r.Calls, &r.In, &r.Out, &r.Cached); err != nil {
			return err
		}
		r.Started, r.Ended = deref(started), deref(ended)
		d.Runs = append(d.Runs, r)
		return nil
	}, `SELECT r.id, coalesce(r.card_id,0), coalesce(r.workflow_version_id,0), r.agent_id, r.kind, coalesce(r.node_id,''), r.status, a.name, r.model, coalesce(r.reason,''),
		coalesce(h.name || ' ' || h.version, ''), r.attempt, coalesce(b.status IN ('failed','timeout','lost','stopped','cancelled'), false),
		r.created_at, r.started_at, r.ended_at, coalesce(r.model_calls,0), coalesce(r.input_tokens,0), coalesce(r.output_tokens,0), coalesce(r.cache_tokens,0)
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id
		LEFT JOIN ao.harness_versions h ON h.id=r.harness_version_id
		LEFT JOIN ao.runs b ON r.attempt > 1 AND b.run_key = regexp_replace(r.run_key, ':a[0-9]+$', ':a' || (r.attempt-1))
		WHERE (r.card_id = ANY($2) OR r.created_at >= $1 OR r.ended_at >= $1 OR (r.ended_at IS NULL AND r.started_at IS NOT NULL))
			AND (r.created_at < $3 OR r.id IN (SELECT min(id) FROM ao.runs WHERE card_id = ANY($2) AND created_at >= $3 GROUP BY card_id))
		ORDER BY r.id`, from, ids, to)
}

// the rows that move, block, free or send back those cards
func (d *Data) loadHistory(ctx context.Context, q Querier, ids []int64) error {
	return each(ctx, q, func(rows pgx.Rows) error {
		var h HistRow
		if err := rows.Scan(&h.Card, &h.Action, &h.At, &h.Stage, &h.Node, &h.Back, &h.Summary, &h.GateNode, &h.Version,
			&h.ActorKind, &h.ActorName, &h.RunAgent, &h.SaidBy, &h.SaidVerdict, &h.Said); err != nil {
			return err
		}
		d.History = append(d.History, h)
		return nil
	}, `SELECT h.card_id, h.action, h.at, coalesce(h.after->>'stage',''), coalesce(h.after->>'node',''), coalesce(h.after->>'back',''), h.summary,
		CASE WHEN h.action='gate.sent_back' AND h.after->>'node' IS NULL
			THEN coalesce((SELECT d.gate_node_id FROM ao.decisions d WHERE d.card_id=h.card_id AND d.created_at=h.at AND d.chosen='send_back' LIMIT 1), '') ELSE '' END,
		coalesce((h.after->>'wfv')::bigint,0), coalesce(x.kind,''), coalesce(x.name,''),
		coalesce((SELECT a.name FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id WHERE r.id=h.run_id),''), coalesce(s.name,''), coalesce(s.verdict,''), coalesce(s.summary,'')
		FROM ao.history h LEFT JOIN ao.actors x ON x.id=h.actor_id
		LEFT JOIN LATERAL (SELECT a.name, r.result->>'verdict' AS verdict, r.result->>'summary' AS summary FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id
			WHERE h.action='card.routed' AND r.card_id=h.card_id AND r.status='ok' AND r.result IS NOT NULL AND r.ended_at <= h.at ORDER BY r.ended_at DESC, r.id DESC LIMIT 1) s ON true
		WHERE h.card_id = ANY($1) AND h.action IN ('card.placed','card.enter','card.moved','card.backlog','card.done','card.blocked','card.rerun','card.answered',
			'card.unblocked','card.routed','card.waits_children','gate.sent_back','gate.evidence_missing','connector.sent_back','publish.unseen')
		ORDER BY h.id`, ids)
}

// open and answered things a person was asked about those cards
func (d *Data) loadWaits(ctx context.Context, q Querier, from, to time.Time, ids []int64) error {
	return each(ctx, q, func(rows pgx.Rows) error {
		var w Wait
		var end *time.Time
		if err := rows.Scan(&w.Card, &w.From, &end); err != nil {
			return err
		}
		w.To = deref(end)
		d.Waits = append(d.Waits, w)
		return nil
	}, `SELECT card_id, created_at, resolved_at FROM ao.inbox_items WHERE card_id = ANY($1) AND kind IN ('approval','question','decision','failure')
			AND (resolved_at IS NULL AND status='open' OR resolved_at > $2) AND created_at < $3
		UNION ALL SELECT card_id, created_at, decided_at FROM ao.decisions WHERE card_id = ANY($1)
			AND (status='waiting' AND decided_at IS NULL OR decided_at > $2) AND created_at < $3`, ids, from, to)
}

// the workflow versions the cards and runs name
func (d *Data) loadVersions(ctx context.Context, q Querier) error {
	var versions []int64
	for _, c := range d.Cards {
		versions = append(versions, c.Version)
	}
	for _, r := range d.Runs {
		versions = append(versions, r.Version)
	}
	for _, h := range d.History {
		versions = append(versions, h.Version)
	}
	return each(ctx, q, func(rows pgx.Rows) error {
		var id int64
		var v Version
		var raw []byte
		if err := rows.Scan(&id, &v.Workflow, &v.Name, &raw); err != nil {
			return err
		}
		v.Graph, _ = graph.Parse(raw) // a graph this release cannot read names no steps
		d.Versions[id] = v
		return nil
	}, `SELECT v.id, v.workflow_id, coalesce(p.slug || ': ', '') || w.name, v.graph FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id
		LEFT JOIN ao.projects p ON p.id=w.project_id WHERE v.id = ANY($1)`, versions)
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func each(ctx context.Context, q Querier, scan func(pgx.Rows) error, sql string, args ...any) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
