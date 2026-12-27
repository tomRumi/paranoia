package store

import (
	"context"
	"fmt"
)

// ReportStatsSet is the ONE SQL for what a run did, as the harness's own report says it (its result.json: turns, tokens, model calls and the model that answered; ReportStop is why it stopped): the SET fragment of an UPDATE of ao.runs whose
// parameter $n is the report as JSON. The report is a file the agent could write, so a value of the wrong type or size is not stored (the column keeps what it had) and the run ends all the
// same. A card run (pkg/engine endRun) and a chat or check run (pkg/chat) both end through it, so a run's page counts the same for each.
func ReportStatsSet(n int) string {
	// the model that answered joins what the run already holds in resolved_models (the subagent model, set when it was rendered)
	answered := fmt.Sprintf("resolved_models=CASE WHEN jsonb_typeof($%d::jsonb->'answered_model')='string' THEN coalesce(resolved_models,'{}'::jsonb) || jsonb_build_object('answered', left($%d::jsonb->>'answered_model', 200)) ELSE resolved_models END", n, n)
	return answered + ", " + fmt.Sprintf("turns=coalesce(%s, turns), input_tokens=coalesce(%s, input_tokens), output_tokens=coalesce(%s, output_tokens), cache_tokens=coalesce(%s, cache_tokens), model_calls=coalesce(%s, model_calls)",
		reportStat(n, "turns", 1e6), reportStat(n, "input_tokens", 1e12), reportStat(n, "output_tokens", 1e12), reportStat(n, "cache_tokens", 1e12), reportStat(n, "model_calls", 1e9))
}

// ReportStop is the SQL for why the harness says it stopped (a string of at most 40 characters), else NULL; the report is parameter $n.
func ReportStop(n int) string {
	return fmt.Sprintf("CASE WHEN jsonb_typeof($%d::jsonb->'stop_reason')='string' THEN left($%d::jsonb->>'stop_reason', 40) END", n, n)
}

// reportStat is the SQL for one count of the report: the number if it is a number between 0 and max, else NULL.
func reportStat(n int, key string, max float64) string {
	v := fmt.Sprintf("($%d::jsonb->'%s')", n, key)
	return fmt.Sprintf("CASE WHEN jsonb_typeof(%s)='number' AND (%s #>> '{}')::numeric BETWEEN 0 AND %.0f THEN floor((%s #>> '{}')::numeric)::bigint END", v, v, max, v)
}

// RecordReport writes a run's report on its row once the run has ended (a chat or check run: pkg/chat); a nil report records nothing.
func RecordReport(ctx context.Context, q Execer, run int64, report []byte) error {
	if len(report) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `UPDATE ao.runs SET `+ReportStatsSet(2)+`, stop_reason=`+ReportStop(2)+` WHERE id=$1 AND log_deleted_at IS NULL`, run, report)
	return err
}
