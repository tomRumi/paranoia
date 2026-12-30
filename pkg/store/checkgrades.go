package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

// CheckGrade is what one check of a Checks step last said about a criterion.
type CheckGrade struct {
	Run               int64
	Node, Name, Agent string
	Passed            bool
	Evidence          string
}

// CheckGrades are the grades, by criterion id, of the checks that stand beside the run: the checks of its Checks step, in its placement and round, on its commit, after the last
// run that wrote before it. Of each check the latest grade per criterion counts. Nil when the run is no check of a Checks step.
func CheckGrades(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, run int64) (map[string][]CheckGrade, error) {
	g, node, err := RunStep(ctx, q, run)
	if err != nil || g == nil {
		return nil, err
	}
	step := g.ChecksStepOf(node)
	if step == nil {
		return nil, nil
	}
	var ids []string
	names := map[string]string{}
	for _, n := range g.ChecksOf(step.ID) {
		ids = append(ids, n.ID)
		names[n.ID] = n.Cfg.Name
	}
	rows, err := q.Query(ctx, `SELECT r.id, r.node_id, a.name, coalesce(r.result->'criteria','null')
		FROM ao.runs me JOIN ao.runs r ON r.card_id=me.card_id AND r.node_id = ANY($2) AND coalesce(r.head_sha,'')=coalesce(me.head_sha,'')
			AND split_part(r.run_key,':',2)=split_part(me.run_key,':',2) AND split_part(r.run_key,':',3)=split_part(me.run_key,':',3) AND split_part(r.run_key,':',5)=split_part(me.run_key,':',5)
		JOIN ao.agents a ON a.id=r.agent_id
		WHERE me.id=$1 AND r.id > coalesce((SELECT max(w.id) FROM ao.runs w WHERE w.card_id=me.card_id AND w.mode='rw' AND w.id<me.id AND split_part(w.run_key,':',3)=split_part(me.run_key,':',3)),0)
		ORDER BY r.id`, run, ids)
	if err != nil {
		return nil, err
	}
	latest := map[string]map[string]CheckGrade{} // criterion, then check
	var k CheckGrade
	var raw []byte
	if _, err := pgx.ForEachRow(rows, []any{&k.Run, &k.Node, &k.Agent, &raw}, func() error {
		var typed []struct{ ID, Grade, Evidence string }
		json.Unmarshal(raw, &typed) // a result of another shape holds no grade
		for _, c := range typed {
			id := CriterionID(c.ID)
			if latest[id] == nil {
				latest[id] = map[string]CheckGrade{}
			}
			k.Name, k.Passed, k.Evidence = names[k.Node], c.Grade == "pass", c.Evidence
			latest[id][k.Node] = k
		}
		return nil
	}); err != nil {
		return nil, err
	}
	out := map[string][]CheckGrade{}
	for id, by := range latest {
		for _, check := range ids {
			if c, ok := by[check]; ok {
				out[id] = append(out[id], c)
			}
		}
	}
	return out, nil
}
