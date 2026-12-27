#!/usr/bin/env python3
# EG5: mutation of the transition code. Each mutant edits ONE rule of pkg/engine or pkg/graph in a SCRATCH COPY of the tree (never the tree itself), then the short suite
# runs; RED = the mutant is killed, GREEN = a survivor, which is a finding (add a test). A mutant that does not compile is reported as invalid, not as killed.
# usage (on the box, as ao_ci, CI Postgres up):  ci/engine/mutate.py [-j N] [--list] [mutant-id ...]
# The short suite, in the order that kills most mutants first: pkg/graph unit tests; the golden path; the random walk (2,000 steps); the invariant corruptions; the move
# table (short form); then pkg/engine's unit tests. The first red stage stops the run for that mutant.
# A survivor can be argued to be EQUIVALENT (no behaviour changes); that is only a claim until the independent reviewer agrees: the argument is printed in EQUIV below.
import os, shutil, subprocess, sys, time, concurrent.futures as cf
from judge import decide, why
SRC = os.path.abspath(os.path.join(os.path.dirname(__file__), '..', '..'))
WORK = '/srv/ao_ci/data/mutate'
# -parallel=2: the workers run their tests at once on one database, which has its connections to share
ENV = dict(os.environ, PATH='/usr/local/lib/paranoia/go/bin:' + os.environ['PATH'], GOPATH='/srv/ao_ci/gopath', GOFLAGS='-mod=vendor -parallel=2', GOPROXY='off', CGO_ENABLED='0',
           GOCACHE='/srv/ao_ci/gocache', AO_TEST_DSN=os.environ.get('AO_TEST_DSN', 'host=/srv/ao_ci/data/pgsock user=ao_ci dbname=postgres'), CI_FORM='short', WALK_STEPS='2000', WALK_EPISODE_STEPS='1000')
C, T, R, E, K, G = 'pkg/engine/commands.go', 'pkg/engine/transition.go', 'pkg/engine/run.go', 'pkg/engine/engine.go', 'pkg/engine/connector.go', 'pkg/graph/graph.go'
EV = 'pkg/evidence/evidence.go'
SUB = 'pkg/engine/subtasks.go'
CO = 'pkg/engine/condition.go'
L = 'pkg/engine/launch.go'
CARD = 'pkg/engine/card.go'
CL = 'pkg/engine/classify.go'
MV = 'pkg/engine/move.go'
DG = 'pkg/engine/delegated.go'
IMG = 'pkg/engine/imagerun.go'
LN, WS = 'pkg/launcher/step.go', 'web/core/server.go'
# id, file, old text (must occur), new text
M = [
 # --- the re-run on a changed image (PAR-54)
 ('rerun-image-twice', IMG, "AND h.action='card.rerun' AND h.after->>'image'=now.image_digest)", "AND false)"),
 ('rerun-on-an-image-that-lacked', IMG, "AND r.image_digest=now.image_digest)", "AND false)"),
 ('rerun-of-an-owner-stopped-card', IMG, 'if ownerStopped(tx, c) {', 'if false {'),
 ('rerun-of-any-block', IMG, 'WHERE ` + store.MissingProgramBlocked + ` AND', "WHERE c.state='blocked' AND"),
 ('rerun-past-a-waiting-decision', IMG, "AND d.status='waiting')", "AND false)"),
 # --- hand moves (design 4.4 / 4.9)
 ('move-to-same-column-allowed', MV, 'if from == to {\n\t\treturn "", contract.Refuse(409, "%s is already in %s", c.key(), name(g, to))\n\t}', 'if false {\n\t\treturn "", contract.Refuse(409, "%s is already in %s", c.key(), name(g, to))\n\t}'),
 ('moves-table-not-consulted', DG, 'if !g.CanMove(cmd.Role, from, to) {', 'if false {'),
 ('blocked-returns-anywhere', MV, 'if c.State != "blocked" || to == backlog || to == gateFrom {', 'if true {'),
 ('forward-move-skips-gates', DG, 'if to.Implicit || c.State == "idle" && !delegated(cmd) {', 'if true {'),
 ('gate-range-includes-target-stage', MV, 'if gi < fi || gi >= ti || gi >= firstAt {', 'if gi < fi || gi > ti || gi >= firstAt {'),
 ('gate-range-excludes-own-stage', MV, 'if gi < fi || gi >= ti || gi >= firstAt {', 'if gi <= fi || gi >= ti || gi >= firstAt {'),
 ('approval-of-another-placement-counts', MV, 'AND gate_node_id=$2 AND placement=$3 AND chosen=\'approve\' AND status=\'decided\')`, []any{c.ID, n.ID, c.Placement}', 'AND gate_node_id=$2 AND $3::int IS NOT NULL AND chosen=\'approve\' AND status=\'decided\')`, []any{c.ID, n.ID, c.Placement}'),
 ('block-needs-no-reason', MV, 'if cmd.Reason == "" {\n\t\t\treturn "", contract.ErrBlockedNeedsReason', 'if false {\n\t\t\treturn "", contract.ErrBlockedNeedsReason'),
 ('hand-move-keeps-old-approvals', MV, 'staleUnseen(tx, c.ID)\n\te.supersedeFrom(tx, c, g, toInfo.Node)', 'staleUnseen(tx, c.ID)'),
 ('hand-move-leaves-the-run', MV, '\te.endRunsOfCard(tx, c, "stopped", "", "card moved by hand")', ''),
 ('place-keeps-the-old-placement', MV, 'placement_seq=placement_seq+1, state=\'ready\', state_detail=\'Starting\'', 'placement_seq=placement_seq, state=\'ready\', state_detail=\'Starting\''),
 ('place-keeps-old-rounds', MV, "stage_key=$4, rounds='{}', attempts=0,", 'stage_key=$4, attempts=0,'),
 ('place-keeps-old-approvals', MV, '\tc.Placement++\n\te.supersedeFrom(tx, c, g, si.Node)', '\tc.Placement++'),
 ('move-leaves-no-history-row', MV, '\t\trec(to, fmt.Sprintf("moved %s to the backlog", from))\n', ''),
 ('moves-from-backlog-leave-no-history', MV, '\t\trec(to, fmt.Sprintf("moved %s to %s", name(g, from), name(g, to)))\n\t\treturn "placed in "', '\t\treturn "placed in "'),
 # --- gate decisions
 ('a-member-passes-a-gate', DG, '\t\tif !cmd.Decider {\n\t\t\treturn contract.Refuse(403, "only the owner can approve,', '\t\tif false {\n\t\t\treturn contract.Refuse(403, "only the owner can approve,'),
 ('approve-at-any-state', C, 'if c.WFV == 0 || c.State != "waiting_gate" || c.Node != cmd.Node ||', 'if c.WFV == 0 || c.Node != cmd.Node ||'),
 ('approve-at-any-node', C, 'if c.WFV == 0 || c.State != "waiting_gate" || c.Node != cmd.Node ||', 'if c.WFV == 0 || c.State != "waiting_gate" ||'),
 ('stale-placement-accepted', C, '(cmd.Placement != 0 && cmd.Placement != c.Placement) ||', ''),
 ('send-back-needs-no-reason', C, 'if cmd.Kind == "send_back" && cmd.Reason == "" && cmd.Option == "" {', 'if false {'),
 ('cancel-without-a-run', C, '\tif n == 0 {\n\t\treturn false\n\t}\n\ttx.X(`UPDATE ao.runs SET cancel_requested_at=now()', '\tif false {\n\t\treturn false\n\t}\n\ttx.X(`UPDATE ao.runs SET cancel_requested_at=now()'),
 ('rerun-anywhere', C, 'if c.State != "blocked" || (cmd.Node != "" && cmd.Node != c.Node) {', 'if false {'),
 ('rerun-ignores-the-node', C, 'if c.State != "blocked" || (cmd.Node != "" && cmd.Node != c.Node) {', 'if c.State != "blocked" {'),
 ('command-lock-not-taken', C, '`SELECT id FROM ao.cards WHERE id=$1 FOR UPDATE`, cmd.Card)', '`SELECT id FROM ao.cards WHERE id=$1`, cmd.Card)'),
 ('dropped-command-id-reprocessed', C, 'if status == "dropped" {', 'if false {'),
 ('decide-continue-keeps-the-count', C, '\t\te.restart(tx, c, count)\n', '\t\t_ = count\n'),
 ('cancel-leaves-the-card-running', C, '\te.blockCard(tx, c, "OWNER", "Cancelled by "+who, false)', '\ttx.X(`UPDATE ao.cards SET state_detail=$2 WHERE id=$1`, c.ID, "Cancelled by "+who)'),
 # --- transitions
 ('wip-limit-off-by-one', T, 'if held+ahead >= limit {', 'if held+ahead > limit {'),
 ('wip-never-released-on-leaving', T, '} else if c.WipHeld {\n\t\ttx.X(`UPDATE ao.cards SET wip_held=false WHERE id=$1`, c.ID)', '} else if false && c.WipHeld {\n\t\ttx.X(`UPDATE ao.cards SET wip_held=false WHERE id=$1`, c.ID)'),
 ('wip-not-released-at-done', T, '\t\tif c.WipHeld {\n\t\t\te.wakeWip(tx, c.Project)\n\t\t}\n\t\te.wakeParent(tx, c)', '\t\te.wakeParent(tx, c)'),
 ('done-ignores-an-open-decision', T, 'if did != 0 || total == 0 || open != "" {', 'if total == 0 || open != "" {'),
 ('done-ignores-unpassed-criteria', T, 'if did != 0 || total == 0 || open != "" {', 'if did != 0 {'),
 ('done-hold-is-not-an-owner-wait', T, "state='waiting_gate', state_detail=$3, due_at=NULL, waiting_since=coalesce(waiting_since, now()), gate_seq=gate_seq+1", "state='ready', state_detail=$3, due_at=now()+interval '1 second', waiting_since=coalesce(waiting_since, now()), gate_seq=gate_seq+1"),
 ('done-keeps-wip', T, 'done_at=now(), wip_held=false, blocked_tag=NULL WHERE id=$1`, c.ID, st.Key, n.ID)', 'done_at=now(), blocked_tag=NULL WHERE id=$1`, c.ID, st.Key, n.ID)'),
 ('backlog-keeps-wip', T, '	wipRel := "wip_held=false"', '	wipRel := "wip_held=wip_held"'),
 ('reentering-a-stage-keeps-the-approvals', T, '\ttx.X(`UPDATE ao.cards SET stage_key=$2 WHERE id=$1`, c.ID, st.Key)\n\tc.Stage = st.Key\n\te.supersedeFrom(tx, c, g, n.ID)', '\ttx.X(`UPDATE ao.cards SET stage_key=$2 WHERE id=$1`, c.ID, st.Key)\n\tc.Stage = st.Key'),
 ('supersede-too-few-gates', G, 'for _, e := range g.Out(x) {\n\t\t\tif !e.Counted() {\n\t\t\t\twalk(e.To)', 'for _, e := range g.Out(x) {\n\t\t\tif e.Kind == Next {\n\t\t\t\twalk(e.To)'),
 ('supersede-only-the-targets-own-stage', T, 'if gates := g.GatesFrom(node); len(gates) > 0 {', 'var gates []string\n\tfor _, x := range g.GatesFrom(node) {\n\t\tif g.StageOf(x) == g.StageOf(node) {\n\t\t\tgates = append(gates, x)\n\t\t}\n\t}\n\tif len(gates) > 0 {'),
 ('counted-edge-keeps-the-approvals', T, '\t\te.supersedeFrom(tx, c, g, ed.To)\n\t\tc.Rounds[k]++', '\t\tc.Rounds[k]++'),
 ('block-keeps-the-run', T, 'func (e *eng) blockCard(tx Tx, c *card, tag, reason string, failureNotice bool) {\n\te.endRunsOfCard(tx, c, "lost", tag, reason)', 'func (e *eng) blockCard(tx Tx, c *card, tag, reason string, failureNotice bool) {'),
 ('ending-runs-wakes-nobody', T, '\te.wakeSlots(tx)\n\ttx.After(func() { e.stopRemove(container) })', '\ttx.After(func() { e.stopRemove(container) })'),
 ('round-cap-off-by-one', T, 'if c.RoundsMax > 0 && c.Rounds[k] > c.RoundsMax {', 'if c.RoundsMax > 0 && c.Rounds[k] >= c.RoundsMax {'),
 ('rounds-not-counted', T, 'if ed.Counted() {\n\t\tstaleUnseen(tx, c.ID)\n', 'if false && ed.Counted() {\n\t\tstaleUnseen(tx, c.ID)\n'),
 ('gate-evidence-not-checked', T, 'if n.Cfg.Gate == "none" || e.d.Evidence == nil {\n\t\treturn nil\n\t}\n\tmissing, err', 'if true {\n\t\treturn nil\n\t}\n\tmissing, err'),
 ('approval-leaves-no-decision', T, '\tif e.d.Notify != nil {\n\t\tvar offered []byte', '\tif false && e.d.Notify != nil {\n\t\tvar offered []byte'),
 ('approval-leaves-the-inbox-item-open', T, '\t\te.d.Notify.ResolveInbox(tx.ctx, tx.Tx, "gate:"+c.gateKey(n.ID), chosen)\n\t}\n\te.hist(tx, by, "gate", action, c, run, summary)', '\t}\n\te.hist(tx, by, "gate", action, c, run, summary)'),
 ('approval-leaves-no-history', T, '\te.hist(tx, by, "gate", action, c, run, summary)\n\treturn nil', '\treturn nil'),
 ('owner-gate-asks-nobody', T, '\tif e.d.Notify != nil {\n\t\tif _, err := e.d.Notify.Inbox(tx.ctx, tx.Tx, contract.InboxItem{Key: "gate:" + c.gateKey(n.ID), Kind: "approval"', '\tif false && e.d.Notify != nil {\n\t\tif _, err := e.d.Notify.Inbox(tx.ctx, tx.Tx, contract.InboxItem{Key: "gate:" + c.gateKey(n.ID), Kind: "approval"'),
 ('agent-fail-verdict-approves', T, 'case "send_back", "bug", "fail":\n\t\treturn e.doSendBack(tx, c, g, n, 0, r.summary, r.run)', 'case "send_back", "bug", "fail":\n\t\treturn e.approve(tx, c, g, n, 0, r.summary, r.run)'),
 ('unknown-verdict-approves', T, '\te.block(tx, c, "AGENT", fmt.Sprintf("Gate %q got the verdict %q, which is not approve, send_back or escalate.", n.Cfg.Name, r.v))\n\treturn nil', '\treturn e.approve(tx, c, g, n, 0, r.v, r.run)'),
 ('condition-reads-the-oldest-result', CO, "AND run_key LIKE ANY($3) ORDER BY id DESC LIMIT 1`", "AND run_key LIKE ANY($3) ORDER BY id ASC LIMIT 1`"),
 ('condition-reads-another-placements-result', CO, 'fmt.Sprintf("card:%s:p%d:%s:%%", c.UID, c.Placement, s), ', 'fmt.Sprintf("card:%s:p%%:%s:%%", c.UID, s), '),
 ('condition-reads-another-steps-result', CO, 'fmt.Sprintf("card:%s:p%d:%s:%%", c.UID, c.Placement, s), ', 'fmt.Sprintf("card:%s:p%d:%%", c.UID, c.Placement), '),
 ('outside-call-keeps-the-claims-hold', E, "claimed_until = clock_timestamp() + $2::interval WHERE", "claimed_until = CASE WHEN $2::interval IS NULL THEN now() ELSE claimed_until END WHERE"),
 ('gate-uses-the-oldest-verdict', T, "AND run_key LIKE $2 ORDER BY id DESC LIMIT 1`", "AND run_key LIKE $2 ORDER BY id ASC LIMIT 1`"),
 ('gate-uses-another-placements-verdict', T, 'fmt.Sprintf("card:%s:p%d:%s:%%", c.UID, c.Placement, node)).Scan(&id, &v, &s)', 'fmt.Sprintf("card:%s:p%%:%s:%%", c.UID, node)).Scan(&id, &v, &s)'),
 ('enter-does-not-count-gate-visits', T, "due_at=now(), waiting_since=NULL, updated_at=now(), gate_seq=gate_seq+$3 WHERE id=$1`,\n\t\tc.ID, to, map[bool]int{true: 1}[gate]", "due_at=now(), waiting_since=NULL, updated_at=now(), gate_seq=gate_seq+$3 WHERE id=$1`,\n\t\tc.ID, to, 0*map[bool]int{true: 1}[gate]"),
 ('stage-lags-the-position', T, "stage_key=coalesce(NULLIF($4,''), stage_key), ", ""),
 # --- runs (design 4.5)
 ('slot-limit-off-by-one', R, 'if global+ahead >= maxG || proj+own >= c.MaxAgents {', 'if global+ahead > maxG || proj+own > c.MaxAgents {'),
 ('project-slot-limit-ignored', R, 'if global+ahead >= maxG || proj+own >= c.MaxAgents {', 'if global+ahead >= maxG || own < 0 {'),
 ('higher-priority-keeps-no-agent-slot', R, 'if global+ahead >= maxG || proj+own >= c.MaxAgents {', 'if global+0*ahead >= maxG || proj+0*own >= c.MaxAgents {'),
 ('higher-priority-keeps-no-stage-place', T, 'if held+ahead >= limit {', 'if held+0*ahead >= limit {'),
 ('project-keeps-more-slots-than-it-has', 'pkg/engine/priority.go', 'coalesce(sum(least(n, greatest(room,0))),0)', 'coalesce(sum(n),0)'),
 ('claim-ignores-priority', E, 'ORDER BY `+PriorityRank+` DESC, ', 'ORDER BY '),
 ('pause-switch-ignored', R, 'if !c.Active || settingBool(tx, "paused") {', 'if !c.Active {'),
 ('cap-card-text-ignores-the-report', CL, 'return stopped("stopped", "AGENT", "stopped at a cap", capWords(st.Report))', 'return stopped("stopped", "AGENT", "stopped at a cap", capWords(nil))'),
 ('nudge-without-limit', R, "\treturn seriesCount(tx, c.ID, \"run.nudge\", runKey) == 0\n", "\treturn true\n"),
 ('nudge-is-not-carried-to-the-agent', L, "\tcase nudged != nil:\n\t\ts.Message = nudgeText\n\t\tif *nudged != \"\" {\n\t\t\ts.Message = *nudged\n\t\t}\n", ""),
 ('exit-15-passes-as-success', CL, 'return stopped("stopped", "AGENT", "stopped at a cap", capWords(st.Report))', 'return outcome{end: &ending{"ok", "", ""}, exit: true, then: thenAdvance, verdict: "pass"}'),
 ('no-result-counts-as-success', CL, 'len(st.Result) == 0 || json.Unmarshal(st.Result, &res) != nil || res.Verdict == ""', 'json.Unmarshal(st.Result, &res) != nil && false'),
 ('could-not-finish-goes-on', CL, 'case res.Verdict == graph.CouldNotFinish:', 'case false && res.Verdict == graph.CouldNotFinish:'),
 ('retries-off-by-one', R, 'return seriesCount(tx, c.ID, "run.retry", r.Key) < retriesOf(n)', 'return seriesCount(tx, c.ID, "run.retry", r.Key)+1 < retriesOf(n)'),
 ('provider-wait-blocks-instead', R, '\t\tback := time.Duration(setting(tx, "backoff_minutes", 5)) * time.Minute\n\t\te.wait(tx, c, "waiting_provider"', '\t\tback := time.Duration(setting(tx, "backoff_minutes", 5)) * time.Minute\n\t\te.block(tx, c, "INFRA", "rate limit")\n\t\t_ = back\n\t\treturn nil\n\t\te.wait(tx, c, "waiting_provider"'),
 ('oom-is-retried', CL, 'case code == 13 || ((code == 137 || code == 143) && !st.OOMKilled):', 'case code == 13 || (code == 137 || code == 143):'),
 ('vanished-container-is-fine', CL, '\tcase !st.Exists:\n', '\tcase false:\n'),
 ('exit-table-unknown-exit-succeeds', CL, '\treturn stopped("failed", "INFRA", fmt.Sprintf("unknown exit %d", code), fmt.Sprintf("The harness ended with exit %d, which is not in the exit table.", code))', '\treturn outcome{end: &ending{"ok", "", ""}, exit: true, then: thenAdvance, verdict: "pass"}'),
 ('run-attempts-not-counted', R, '`SELECT count(*)+1 FROM ao.runs WHERE card_id=$1 AND run_key LIKE $2`, []any{c.ID, prefix + "%"}', '`SELECT count(*)+1 FROM ao.runs WHERE card_id=$1 AND run_key LIKE $2 AND false`, []any{c.ID, prefix + "%"}'),
 ('run-key-ignores-the-round', R, 'prefix := fmt.Sprintf("card:%s:p%d:%s:g%d:a", c.UID, c.Placement, n.ID, round)', 'prefix := fmt.Sprintf("card:%s:p%d:%s:g%d:a", c.UID, c.Placement, n.ID, 0*round)'),
 ('claim-gives-up-one-attempt-late', E, 'if c.Attempts >= e.cfg.MaxAttempts {', 'if c.Attempts > e.cfg.MaxAttempts {'),
 ('fence-skipped-in-the-transition', E, '`SELECT id FROM ao.cards WHERE id=$1 AND attempts=$2 AND claimed_until IS NOT DISTINCT FROM $3 AND state IN `+actionable+` FOR UPDATE`', '`SELECT id FROM ao.cards WHERE id=$1 AND $2::int IS NOT NULL AND $3::timestamptz IS NOT NULL AND state IN `+actionable+` FOR UPDATE`'),
 ('fence-is-the-counter-alone', E, 'AND attempts=$2 AND claimed_until IS NOT DISTINCT FROM $3 AND state IN `+actionable', 'AND attempts=$2 AND $3::timestamptz IS NOT NULL AND state IN `+actionable'),
 ('transition-rollback-forgotten', E, '\t\treturn true, err\n\t}\n\tif err := ptx.Commit(ctx); err != nil {', '\t\tptx.Commit(ctx)\n\t\treturn true, err\n\t}\n\tif err := ptx.Commit(ctx); err != nil {'),
 # --- connector (design 4.6)
 ('publish-without-effect-check', K, '\tif err := e.callConnector(ctx, slug, "effect_check", map[string]any{"key": key}, &pub); err != nil {\n\t\treturn pub, err\n\t}', '\tpub.State = "not_applied"'),
 ('unknown-publish-state-publishes-again', K, '\tif pub.State == "not_applied" {\n\t\tvar done published', '\tif pub.State == "unknown" {\n\t\tpub.State = "not_applied"\n\t}\n\tif pub.State == "not_applied" {\n\t\tvar done published'),
 ('stale-point-published-on', K, '\t\tif !e.ensureFreshRestorePoint(tx, c, n) {', '\t\tif false && !e.ensureFreshRestorePoint(tx, c, n) {'),
 ('connector-check-not-enforced', K, '\t\t\tif !chk.OK {', '\t\t\tif false {'),
 ('publish-again-key-never-new', K, '\tif again > 0 {\n\t\tkey += fmt.Sprintf(":again%d", again)', '\tif false {\n\t\tkey += fmt.Sprintf(":again%d", again)'),
 ('live-check-fail-asks-nobody', T, 'if ed.To == graph.ToBlocked && ed.Decision == "restore" {', 'if false && ed.To == graph.ToBlocked && ed.Decision == "restore" {'),
 ('unknown-publish-skips-the-live-check', K, '\t\t\tif lc := liveCheckAfter(g, n); lc != nil {', '\t\t\tif lc := liveCheckAfter(g, n); false && lc != nil {'),
 ('live-check-words-left-off-the-decision', K, '\tif saw != "" {\n\t\tmsg = saw', '\tif false {\n\t\tmsg = saw'),
 ('restore-open-to-members', DG, 'case "approve", "send_back", "decide", "answer", "restore", ', 'case "approve", "send_back", "decide", "answer", '),
 ('restore-ignores-the-chosen-point', K, 'if cond, ok := RestorePointKinds[chosen]; ok {', 'if cond, ok := RestorePointKinds[chosen]; false && ok {'),
 ('restore-point-not-verified', K, '\tif !v.Verified || rp.ID == "" {', '\tif false {'),
 ('restore-point-not-taken-before-implement', R, 'if ac.RestorePoint && c.Connector != nil && !e.ensureRestorePoint(tx, c, c.restoreKey(n.ID), "step "+ac.Name) {', 'if false && ac.RestorePoint && c.Connector != nil && !e.ensureRestorePoint(tx, c, c.restoreKey(n.ID), "step "+ac.Name) {'),
 ('publish-gate-takes-no-restore-point', T, 'if gc.Gate != "none" && c.Connector != nil && gateNeedsRestorePoint(n) &&', 'if false && gc.Gate != "none" && c.Connector != nil && gateNeedsRestorePoint(n) &&'),
 ('publish-done-without-recording', K, 'func (e *eng) afterPublish(tx Tx, c *card, g *graph.Graph, n *graph.Node, key, how string) error {\n\ttx.X(`UPDATE ao.effects SET status=\'done\', ended_at=now() WHERE key=$1`, key)', 'func (e *eng) afterPublish(tx Tx, c *card, g *graph.Graph, n *graph.Node, key, how string) error {'),
 # --- pkg/graph
 ('graph-moves-always-allowed', G, 'func (g *Graph) CanMove(role, from, to string) bool {\n\tfor _, m := range g.Moves[role] {', 'func (g *Graph) CanMove(role, from, to string) bool {\n\tif true {\n\t\treturn true\n\t}\n\tfor _, m := range g.Moves[role] {'),
 ('graph-moves-ignore-the-role', G, 'for _, m := range g.Moves[role] {\n\t\tif m[0] == from && m[1] == to {', 'for _, ms := range g.Moves {\n\t\tfor _, m := range ms {\n\t\t\tif m[0] == from && m[1] == to {\n\t\t\t\treturn true\n\t\t\t}\n\t\t}\n\t}\n\tfor _, m := range g.Moves[role] {\n\t\tif m[0] == from && m[1] == to {'),
 ('graph-moves-match-only-the-target', G, 'if m[0] == from && m[1] == to {\n\t\t\treturn true\n\t\t}\n\t}\n\treturn false\n}\n\n// RoundKey', 'if m[1] == to {\n\t\t\treturn true\n\t\t}\n\t}\n\treturn false\n}\n\n// RoundKey'),
 ('graph-loop-edges-not-counted', G, 'func (e Edge) Counted() bool { return e.Kind == Back || e.Loop }', 'func (e Edge) Counted() bool { return e.Kind == Back }'),
 ('graph-board-order-done-first', G, 'work = append(work, done...)\n\treturn append(work, StageInfo{Key: bk.Key', 'work = append(done, work...)\n\treturn append(work, StageInfo{Key: bk.Key'),
 ('graph-stage-of-ignores-back-edges', G, 'if e.From == id && e.Kind != Policy && e.Kind != Back && !e.Loop {\n\t\t\tg.walkStages(e.To, cur)', 'if e.From == id && e.Kind != Policy {\n\t\t\tg.walkStages(e.To, cur)'),
 # --- found alive by the independent check of the second fix round (slice1b-check, finding 5), and the fixes of that round
 ('superseded-approval-counts', MV, "AND placement=$3 AND chosen='approve' AND status='decided')`, []any{c.ID, n.ID, c.Placement}", "AND placement=$3 AND chosen='approve' AND status IN ('decided','superseded'))`, []any{c.ID, n.ID, c.Placement}"),
 ('ended-run-leaves-container', T, '\ttx.After(func() { e.stopRemove(container) })\n}', '\t_ = container\n}'),
 ('launch-starts-for-an-ended-run', L, '\tif cur != "starting" {\n\t\treturn "", nil\n\t}', '\tif false {\n\t\treturn "", nil\n\t}'),
 ('created-container-removed-instead-of-started', L, '\tif st.Exists && st.Status == "created" {\n\t\terr = e.d.Launcher.Resume(ctx, spec.Name)', '\tif false {\n\t\terr = e.d.Launcher.Resume(ctx, spec.Name)'),
 ('lease-a-third-of-bound', E, "return e.cfg.TxTimeout + pauseFor(attempt)", "return e.cfg.TxTimeout/3 + pauseFor(attempt)"),
 ('no-waitdelay', LN, "\t\tcmd.WaitDelay = time.Second\n\t}\n\treturn cmd", "\t}\n\treturn cmd"),
 ('web-member-moves-as-owner', WS, 'if u.Role == "owner" {\n\t\treturn "owner"', 'if u.Role != "viewer" {\n\t\treturn "owner"'),
 ('web-member-decides', WS, 'func (u *User) CanDecide() bool { return u.Role == "owner" }', 'func (u *User) CanDecide() bool { return u.Role != "viewer" }'),
 ('inspect-error-blocks-the-card', R, 'tx.X(`UPDATE ao.cards SET state_detail=$2, due_at=now()+$3::interval WHERE id=$1`, c.ID, podmanWaiting(asked), secs(podmanRetry))', 'return asked'),
 ('launch-inspect-error-burns-attempts', L, 'return "", &podmanUnknown{err} // not knowing', 'return "", err // not knowing'),
 ('exists-failure-reads-as-missing', LN, "\t\tcase rc != 0:\n\t\t\treturn contract.ContainerState{}, fmt.Errorf(\"podman container exists %s: exit %d\", name, rc)", "\t\tcase rc != 0:\n\t\t\treturn contract.ContainerState{}, nil"),
 ('unknown-state-is-guessed-exited', LN, "\tdefault:\n\t\treturn contract.ContainerState{}, fmt.Errorf(\"podman inspect %s: a state this engine does not know: %q\", name, f[0])", "\tdefault:\n\t\tst.Status = \"exited\""),
 ('shutdown-counts-against-the-card', E, "if (infra(terr) || ctx.Err() != nil) && !naive.On(\"refund\") {", "if infra(terr) && !naive.On(\"refund\") {"),
 ('health-blocked-count-is-zero', E, "count(*) FILTER (WHERE state='blocked') FROM ao.cards`)", "count(*) FILTER (WHERE false) FROM ao.cards`)"),
 ('second-rounds-question-reuses-the-key', T, ':%s:q%d", c.UID, c.Placement, node, c.totalRounds(), verb, asked+1)', ':%s:q%d", c.UID, c.Placement, node, c.totalRounds(), verb, asked*0+1)'),
 ('backlog-keeps-done-at', T, "restore_key=NULL, done_at=NULL WHERE id=$1\n\t\tRETURNING", "restore_key=NULL WHERE id=$1\n\t\tRETURNING"),
 # --- one rule for outside calls, retries that count retries (consolidation)
 ('provider-wait-spends-a-retry', R, "FROM ao.history h JOIN ao.runs q ON q.id=h.run_id WHERE h.action=$3 AND q.card_id=$1", "FROM ao.runs q LEFT JOIN ao.history h ON false WHERE q.status IN ('failed','ok') AND $3::text IS NOT NULL AND q.card_id=$1"),
 ('outside-call-made-with-the-row-locked', E, '\t\te.hook(pctx, x, "before_commit", c)\n\t\tif ask = c.ask; ask == nil {', '\t\te.hook(pctx, x, "before_commit", c)\n\t\tif c.ask != nil {\n\t\t\tc.ask.do(pctx)\n\t\t}\n\t\tif ask = c.ask; ask == nil {'),
 ('container-removed-before-the-commit', T, '\ttx.After(func() { e.stopRemove(container) })\n}', '\te.stopRemove(container)\n\tvar title string\n\ttx.Q1(`SELECT c.title FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.id=$1`, []any{id}, &title)\n\te.hook(tx.ctx, tx, "after_remove", &card{Title: title})\n}'),
 ('wip-count-without-the-project-lock', T, 'tx.Q1(`SELECT wip_limit FROM ao.projects WHERE id=$1 FOR UPDATE`', 'tx.Q1(`SELECT wip_limit FROM ao.projects WHERE id=$1`'),
 ('exit-gates-of-the-stage-left-ignored', MV, "\t\tti = fi + 1 // a move to a work stage needs", "\t\tti = fi // a move to a work stage needs"),
 ('move-to-done-checks-only-the-exit-gates', MV, "si.Kind != \"done\" && ti > fi+1 && !every {", "si.Kind != \"\" && ti > fi+1 && !every {"),
 # --- the gate fix round (2026-11-08): whose evidence counts, the owner's answer, the engine's lock order, outside calls that panic, the look and the commit, two containers
 ('evidence-of-the-whole-card-counts', EV, "s = scope{sql: `r.run_key LIKE 'card:' || (SELECT uid::text FROM ao.cards WHERE id=$1) || ':p' || (SELECT placement_seq FROM ao.cards WHERE id=$1) || ':%'`}", "s = scope{sql: `r.card_id = $1`}"),
 ('reviewers-own-evidence-from-any-run', EV, "return scope{sql: `r.agent_id = (SELECT agent_id FROM ao.runs WHERE id=$2) AND ` + fmt.Sprintf(placementOf, \"r.run_key\") + ` = (SELECT ` + fmt.Sprintf(placementOf, \"run_key\") + ` FROM ao.runs WHERE id=$2)`, args: []any{approver}}, true", "return scope{sql: `r.card_id = $1`}, true"),
 ('reviewers-own-evidence-from-another-agent', EV, "`r.agent_id = (SELECT agent_id FROM ao.runs WHERE id=$2) AND ` + fmt.Sprintf(placementOf", "`r.card_id = $1 AND ` + fmt.Sprintf(placementOf"),
 ('reviewers-own-evidence-from-another-placement', EV, "` = (SELECT ` + fmt.Sprintf(placementOf, \"run_key\") + ` FROM ao.runs WHERE id=$2)`", "` IS NOT NULL`"),
 ('approval-without-the-second-look', T, 'if missing := e.evidenceMissing(ctx, tx, c, n, r.run); len(missing) > 0 {', 'if missing := e.evidenceMissing(ctx, tx, c, n, r.run); false && len(missing) > 0 {'),
 # --- subtasks (slice 5, T-WIP): the children in position order, the parent waits for all of them, a Done child wakes its parent
 ('subtasks-placed-by-id-not-by-position', SUB, "ORDER BY child_position, id FOR UPDATE", "ORDER BY id FOR UPDATE"),
 ('parent-done-before-the-last-child', SUB, "if done == total {", "if done >= 0 {"),
 ('parent-does-not-wait-for-its-children', T, "if e.holdForChildren(tx, c, g, to) {", "if false && e.holdForChildren(tx, c, g, to) {"),
 ('a-done-child-does-not-wake-its-parent', T, "\t\te.wakeParent(tx, c)\n", ""),
 ('approval-of-the-agents-own-work-passes', T, 'if e.didTheWork(tx, c, r.run) {', 'if false && e.didTheWork(tx, c, r.run) {'),
 ('own-work-check-ignores-the-agent', T, 'w.agent_id=(SELECT agent_id FROM ao.runs WHERE id=$3)`, []any{c.ID', 'w.agent_id=w.agent_id AND $3>0`, []any{c.ID'),
 ('refused-approval-leaves-no-decision', T, '"refused_no_evidence", "rejected", why,', '"refused_no_evidence", "waiting", why,'),
 ('answer-reaches-the-card-while-it-still-runs', C, '\tif c.State != "waiting_owner" { // the question is open', '\tif false { // the question is open'),
 ('answer-is-said-again-by-a-later-run', L, "WHERE r.id=$1 AND NOT EXISTS (SELECT 1 FROM ao.runs z WHERE z.card_id=q.card_id AND z.agent_id=q.agent_id AND z.id>q.id AND z.id<r.id AND z.started_at IS NOT NULL))", "WHERE r.id=$1)"),
 ('answer-is-lost-when-the-run-before-never-started', L, "WHERE r.id=$1 AND NOT EXISTS (SELECT 1 FROM ao.runs z WHERE z.card_id=q.card_id AND z.agent_id=q.agent_id AND z.id>q.id AND z.id<r.id AND z.started_at IS NOT NULL))", "WHERE r.id=$1 AND q.id=(SELECT max(z.id) FROM ao.runs z WHERE z.card_id=r.card_id AND z.id<r.id))"),
 ('answer-crosses-into-another-placement', L, " AND substring(q.run_key from '^card:[^:]+:p[0-9]+:')=substring(r.run_key from '^card:[^:]+:p[0-9]+:')\n", "\n"),
 ('answer-is-not-carried-to-the-agent', L, '\tcase answer != nil:\n\t\ts.Message = *answer\n', ''),
 ('wake-inside-the-transaction', T, '\ttx.Wake(func(ctx context.Context) {\n\t\te.pool.Exec(ctx, `UPDATE ao.cards SET due_at=now() WHERE id IN (SELECT id FROM ao.cards WHERE `+where+` ORDER BY id FOR UPDATE)`, args...)', '\ttx.X(`UPDATE ao.cards SET due_at=now() WHERE id IN (SELECT id FROM ao.cards WHERE `+where+` ORDER BY id FOR UPDATE)`, args...)\n\ttx.Wake(func(ctx context.Context) {'),
 ('deadlock-is-the-cards-fault', E, ' || strings.HasPrefix(pe.Code, "40")', ''),
 ('command-is-not-applied-again-after-a-deadlock', C, 'if res, err = e.applyOnce(ctx, pool, cmd); !infra(err) || ctx.Err() != nil {', 'if res, err = e.applyOnce(ctx, pool, cmd); true {'),
 ('a-panic-in-an-outside-call-ends-the-process', E, 'cerr := guard(func() (err error) { res, err = ask.do(cctx); return })', 'res, cerr := ask.do(cctx)'),
 ('readiness-check-that-is-gone-is-called', L, 'if l.phase == "ready" && e.d.Ready == nil {', 'if false {'),
 ('launch-does-not-clear-the-way', L, '\tif err := e.clearTheWay(ctx, l); err != nil {\n\t\treturn "", err\n\t}\n', ''),
 ('launch-does-not-wait-for-a-start-in-flight', L, '\tif l.settle > 0 {', '\tif false && l.settle > 0 {'),
]
EXTRA = {  # races and crashes only the adversarial suite (real processes, a fault hook that forces the interleaving) can see; run these with -j 1: the suite owns its ports
    'command-lock-not-taken': 'go build -o bin/ao ./cmd/ao && go build -o bin/engd ./ci/engine/engd && ci/engine/suite.sh a14',
    'wip-count-without-the-project-lock': 'go build -o bin/ao ./cmd/ao && go build -o bin/engd ./ci/engine/engd && ci/engine/suite.sh a16',
    'container-removed-before-the-commit': 'go build -o bin/ao ./cmd/ao && go build -o bin/engd ./ci/engine/engd && A5_FAULTS=\'[{"point":"after_remove","match":"a5","do":"kill_backend","once":true}]\' ci/engine/suite.sh a5',
}
# Survivors that are claimed to change no behaviour. Printed with the result; only a claim until the independent reviewer agrees.
EQUIV = {
 'place-keeps-old-approvals': 'the approvals of an older placement are keyed by that placement (decisions.placement) and never count for the new one; voiding them at placement changes no answer, only their status label',
 'reentering-a-stage-keeps-the-approvals': 'the stage tick finds approvals of later gates only on a card that came back, and every way back already voided them: a counted edge, a hand move and a new placement all call supersedeFrom; the stage tick\'s own call is redundant (a candidate for removal at the next consolidation, which would void the frozen runs)',
 'gate-uses-another-placements-verdict': 'pkg/graph/validate.go (precedesOnEveryPath, the negative case "agent gate consuming a node a card can skip") refuses every workflow in which a card that enters the gate\'s stage, however it got there (placed, hand-moved, sent back), can reach an agent gate without running the node it consumes; so in a valid graph the consumed node has a run in the CURRENT placement before the gate is ticked, and ORDER BY id DESC picks it whichever placements the pattern searches. Without the rule the mutant approved on an old placement (targeted check N-equivalence); with it no reachable state tells them apart',
}

def sh(cmd, cwd, env=ENV, timeout=900):
    try:
        r = subprocess.run(cmd, shell=True, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout)
        return r.returncode, r.stdout + r.stderr
    except subprocess.TimeoutExpired:
        return 124, 'timeout'

STAGES = [
 ('pkg/graph', 'go test -count=1 -failfast ./pkg/graph'),
 ('launcher and web units', 'go test -count=1 -failfast ./pkg/launcher ./web/core'),
 ('golden path', "go test -count=1 -failfast -run 'TestGoldenPathToDone|TestDoneCard' ./ci/engine/gate"),
 ('random walk', "go test -count=1 -failfast -run 'TestWalk' -timeout 600s ./ci/engine/gate"),
 ('invariants', "go test -count=1 -failfast -run 'TestGalleryIsHealthy|TestEveryInvariantCanFail' ./ci/engine/gate"),
 ('findings of the reviews', "go test -count=1 -failfast -run 'TestPodman|TestHealthReports|TestASecond|TestShutdown|TestBacklogToBuild|TestAMoved|TestACreated|TestARunPast|TestALaunchFor|TestNoCardRowIsHeld|TestTheLease|TestABugLoop|TestApproval|TestAnAgentGate|TestAnUnknown|TestARestore|TestAStale|TestAFresh|TestTheConnectorCheck|TestAFailedLive|TestACrash|TestAPublishWhose|TestARestorePointIs|TestALostRestore|TestOutsideKeys|TheBuildGate|TestAReviewerThatRead|TestTheBuildGateWants|TestEvidenceOf|TestTheOwnerAnswers|TestAnAnswerWhile|TestAMovedCardTakes|TestACommandNever|TestAPanicIn|TestARunWritten|TestAReRun|TestAHandMoveToDone|TestABackward|TestABackEdge|TestAnApprovalFromTheAgent|TestAParentWaits|TestACardWithoutSubtasks' -timeout 600s ./ci/engine/gate"),
 ('move table', "go test -count=1 -failfast -run 'TestMoveTable' -timeout 900s ./ci/engine/gate"),
 ('pkg/engine units', 'go test -count=1 -failfast -timeout 600s ./pkg/engine'),
]

# A stage that stopped is a KILL only when a named test failed (ci/engine/judge.py, shared with ci/broker/mutants.py). A timeout, a build that fails, a database that is down make `go test`
# exit non-zero too: such a stage is UNDECIDED, run again alone after the pool, and if it still gives no verdict the mutant is reported UNDECIDED, which is red, never a kill.
def run_mutant(worker, m):
    mid, f, old, new = m
    wd = os.path.join(WORK, f'w{worker}')
    path = os.path.join(wd, f)
    orig = open(os.path.join(SRC, f)).read()
    if old not in orig:
        return mid, 'STALE', f'pattern not found in {f}', 0
    t0 = time.time()
    open(path, 'w').write(orig.replace(old, new, 1))
    try:
        rc, out = sh('go build ./pkg/... ./ci/engine/... 2>&1', wd)
        if rc:
            return mid, 'INVALID', 'does not compile: ' + out.strip().splitlines()[0][:120], int(time.time() - t0)
        for name, cmd in STAGES:
            v, rc, out = decide(lambda: sh(cmd, wd), again=False)   # an undecided stage is run again alone by main(), not beside the other workers
            if v == 'undecided':
                return mid, 'UNDECIDED', f'{name}: {why(rc, out)}', int(time.time() - t0)
            if v == 'fail':
                first = next((l for l in out.splitlines() if l.startswith('--- FAIL') or 'panic:' in l or 'WALK FAILED' in l or l.strip().startswith('movetable_test.go') or l.strip().startswith('invariants_test.go')), out.strip().splitlines()[-1] if out.strip() else '')
                return mid, 'KILLED', f'{name}: {first.strip()[:110]}', int(time.time() - t0)
        if mid in EXTRA:
            rc, out = sh(EXTRA[mid], wd, timeout=1500)
            if rc:
                fails = [l for l in out.splitlines() if l.startswith('FAIL')]
                if not fails:  # the suite did not run to a verdict (a build, a database, a script error): that is not a kill
                    return mid, 'INVALID', 'the adversarial suite did not run: ' + (out.strip().splitlines()[-1] if out.strip() else '')[:100], int(time.time() - t0)
                return mid, 'KILLED', 'adversarial suite: ' + fails[0][:110], int(time.time() - t0)
        return mid, 'SURVIVED', 'the whole short suite stayed green', int(time.time() - t0)
    finally:
        open(path, 'w').write(orig)

def main():
    args = sys.argv[1:]
    jobs = 3
    if '-j' in args:
        i = args.index('-j'); jobs = int(args[i + 1]); del args[i:i + 2]
    sample = None
    if '--sample' in args:
        i = args.index('--sample'); sample = int(args[i + 1]); del args[i:i + 2]
    if '--list' in args:
        for m in M: print(m[0])
        print(len(M), 'mutants'); return 0
    only = set(args)
    todo = [m for m in M if not only or m[0] in only]
    if sample:
        todo = todo[::sample]
    os.makedirs(WORK, exist_ok=True)
    for w in range(jobs):
        d = os.path.join(WORK, f'w{w}')
        shutil.rmtree(d, ignore_errors=True)
        shutil.copytree(SRC, d, ignore=shutil.ignore_patterns('.git', 'bin'), symlinks=True)
    rc, out = sh("go test -count=1 -run 'TestGoldenPathToDone' ./ci/engine/gate && go test -count=1 -run 'TestMoveTable' ./ci/engine/gate 2>&1 | tail -3", os.path.join(WORK, 'w0'))
    print('control (unmutated copy): rc', rc, out.strip().splitlines()[-1][:120] if out.strip() else '', flush=True)
    if rc: return 2
    res = []
    with cf.ThreadPoolExecutor(jobs) as ex:
        free = list(range(jobs)); futs = {}
        import queue
        q = queue.Queue()
        for w in range(jobs): q.put(w)
        def job(m):
            w = q.get()
            try: return run_mutant(w, m)
            finally: q.put(w)
        for r in ex.map(job, todo):
            res.append(r); print(f'{r[1]:9} {r[0]}: {r[2]} ({r[3]}s)', flush=True)
    for k, r in enumerate(res):   # the undecided ones, run again ALONE (a slow box was counted as a kill; judge.py)
        if r[1] == 'UNDECIDED':
            m = next(x for x in todo if x[0] == r[0]); res[k] = r2 = run_mutant(0, m)
            print(f'{r2[1]:9} {r2[0]}: {r2[2]} ({r2[3]}s) [run again alone]', flush=True)
    kill = sum(1 for r in res if r[1] == 'KILLED'); surv = [r for r in res if r[1] == 'SURVIVED']; bad = [r for r in res if r[1] in ('STALE', 'INVALID', 'UNDECIDED')]
    print(f'MUTATION SCORE: {kill} killed of {len(res)} ({len(surv)} survived, {len(bad)} invalid, stale or undecided)')
    for r in surv: print('  survivor:', r[0], '| claimed equivalent:', EQUIV.get(r[0], 'no'))
    for r in bad: print('  broken mutant:', r[0], r[2])
    return 1 if surv or bad else 0

if __name__ == "__main__": sys.exit(main())
