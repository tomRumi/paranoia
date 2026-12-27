package deputy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/store"
)

// Unattended says whether the watcher may start a check on its own: the setting is on, or the deputy-owner's provider is not on an OAuth subscription.
func (c *Checks) Unattended(ctx context.Context) (bool, error) {
	var raw []byte
	err := c.DB.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key=$1`, Setting).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("the setting %s is missing; no check starts on its own without it", Setting)
	} else if err != nil {
		return false, err
	}
	var on bool
	if json.Unmarshal(raw, &on) != nil {
		return false, fmt.Errorf("the setting %s is not true or false", Setting)
	}
	if on {
		return true, nil
	}
	var auth string
	if err := c.DB.QueryRow(ctx, `SELECT pr.auth FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.name=$1`, Agent).Scan(&auth); err != nil {
		return false, fmt.Errorf("the provider of %s could not be read (%w); no check starts on its own without it", Agent, err)
	}
	return auth != "anthropic_oauth", nil
}

// Awaiting is the Done cards with no check in their current placement, oldest first, of the projects that have an environment (the others have one line and one alert each:
// SlotsOff). sinceOnly: only those done since the checks were installed (the watcher's own).
func (c *Checks) Awaiting(ctx context.Context, sinceOnly bool) ([]string, error) {
	rows, err := c.DB.Query(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
		WHERE c.state='done' AND p.archived_at IS NULL AND NOT (`+NoEnv+`) AND NOT EXISTS (SELECT 1 FROM ao.deputy_checks d WHERE d.card_id=c.id AND d.placement=c.placement_seq)
		AND (NOT $1 OR c.done_at >= (SELECT (value#>>'{}')::timestamptz FROM ao.settings WHERE key=$2)) ORDER BY c.done_at NULLS FIRST, c.id`, sinceOnly, Since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Queue asks for a check of a Done card in its current placement (by: the owner for Check now and Check all, 0: the watcher). The first is attempt 1; after a verdict other than pass
// the next attempt is queued (a new run, a new run key: a recorded verdict is never changed). A check queued or in flight, or a pass, queues nothing (false).
func (c *Checks) Queue(ctx context.Context, key string, by int64) (bool, error) {
	k, err := c.card(ctx, key)
	if err != nil {
		return false, err
	}
	if k.slotOff {
		return false, errors.New(OffLine(k.slug))
	}
	if by == 0 {
		by = c.actor(ctx, "system")
	}
	tag, err := c.DB.Exec(ctx, `INSERT INTO ao.deputy_checks(card_id, placement, attempt, started_by)
		SELECT $1, $2, coalesce(max(attempt),0)+1, $3 FROM ao.deputy_checks WHERE card_id=$1 AND placement=$2
		HAVING NOT bool_or(verdict IS NULL OR verdict='pass') OR count(*)=0
		ON CONFLICT DO NOTHING`, k.id, k.placement, by)
	if err != nil || tag.RowsAffected() == 1 {
		return err == nil, err
	}
	// the owner asks for a check the watcher queued and cannot start while unattended checks are off: it becomes the owner's, so Tick starts it
	tag, err = c.DB.Exec(ctx, `UPDATE ao.deputy_checks SET started_by=$3 WHERE card_id=$1 AND placement=$2 AND verdict IS NULL AND run_id IS NULL AND started_by<>$3`, k.id, k.placement, by)
	return err == nil && tag.RowsAffected() == 1, err
}

// Tick is one pass of the watcher: when unattended checks are allowed it queues the cards done since the checks were installed; then it starts queued checks, oldest first, while
// fewer than Cap are in flight (a check the system queued only while unattended checks are allowed; one the owner asked for always). While the factory is paused it starts none.
// It returns how many runs it started.
func (c *Checks) Tick(ctx context.Context) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.slotAlerts(ctx); err != nil {
		log.Printf("deputy: projects with no environment: %v", err)
	}
	if _, err := c.SettleClaims(ctx); err != nil {
		log.Printf("deputy: settle claims: %v", err)
	}
	auto, err := c.Unattended(ctx)
	if err != nil {
		log.Printf("deputy: %v", err)
	}
	if auto {
		keys, err := c.Awaiting(ctx, true)
		if err != nil {
			return 0, err
		}
		for _, k := range keys {
			if _, err := c.Queue(ctx, k, 0); err != nil {
				log.Printf("deputy: queue %s: %v", k, err)
			}
		}
	}
	if store.Paused(ctx, c.DB) {
		return 0, nil
	}
	limit := c.Cap
	if limit <= 0 {
		limit = 2
	}
	var inFlight int
	if err := c.DB.QueryRow(ctx, `SELECT count(*) FROM ao.deputy_checks d JOIN ao.runs r ON r.id=d.run_id WHERE d.verdict IS NULL AND r.status IN ('starting','running')`).Scan(&inFlight); err != nil {
		return 0, err
	}
	if inFlight >= limit {
		return 0, nil
	}
	todo, err := c.queued(ctx, auto)
	if err != nil {
		return 0, err
	}
	n, taken := 0, 0
	for _, x := range todo {
		if taken >= limit-inFlight {
			break
		}
		if x.repeated { // a check that waits out an overload takes no place from a newer one
			if wait, err := c.waitsOverload(ctx, x.uid, x.placement, x.attempt); err != nil {
				return n, err
			} else if wait {
				continue
			}
		}
		taken++
		if c.launch(ctx, x.id, x.key, x.attempt) {
			n++
		}
	}
	return n, nil
}

// Watch runs Tick every `every` until ctx ends.
func (c *Checks) Watch(ctx context.Context, every time.Duration) {
	for {
		if _, err := c.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("deputy: watcher: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Confirm is what a check needs from its environment before it starts, by code. A check runs read-only in its card's project environment (Q1 (a)): the walls give it what any ro
// run of the project gets (the hosts allowed in ro, the secrets marked in_ro, no dangerous tool), and its verdict comes back as the run's result, so it needs no write of its own.
// A web project's check also needs the browser and the project's host reachable by an ro run. "" when all hold.
func (c *Checks) Confirm(ctx context.Context, project int64) (string, error) {
	envID, err := c.R.Env(ctx, chat.Turn{Agent: Agent, Project: project})
	if err != nil {
		return err.Error(), nil
	}
	var name string
	var browser bool
	var egressRaw, evRaw []byte
	if err := c.DB.QueryRow(ctx, `SELECT e.name, ev.browser, ev.egress, (SELECT evidence FROM ao.projects WHERE id=$2)
		FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, envID, project).Scan(&name, &browser, &egressRaw, &evRaw); err != nil {
		return "", err
	}
	d := proof.Parse(evRaw)
	if d.Kind != "web" {
		return "", nil
	}
	var egress []struct {
		Host      string `json:"host"`
		AllowedIn string `json:"allowed_in"`
	}
	json.Unmarshal(egressRaw, &egress)
	var why []string
	if !browser {
		why = append(why, "it has no browser, so the live page cannot be opened")
	}
	h, ok := hostOf(d.URL), false
	for _, e := range egress {
		ok = ok || (strings.ToLower(e.Host) == h && e.AllowedIn != "rw")
	}
	if h == "" || !ok {
		why = append(why, fmt.Sprintf("its egress does not let a read-only run reach the project's host %q", h))
	}
	if len(why) == 0 {
		return "", nil
	}
	return fmt.Sprintf("The project's environment %s is not fit for a check: %s. The owner fixes it on the project's Environment tab.", name, strings.Join(why, "; ")), nil
}

var errNotQueued = errors.New("the check is not queued any more")

type queuedCheck struct {
	id        int64
	key       string
	attempt   int
	uid       string
	placement int
	repeated  bool // it waits for another run: the one before it ended on the model's limit
}

// queued are the open checks with no run that may start, oldest first; auto: also those the system queued.
func (c *Checks) queued(ctx context.Context, auto bool) ([]queuedCheck, error) {
	// a waiting check of an earlier placement of a card that is Done again stays where it is: it would run under the new placement's key
	rows, err := c.DB.Query(ctx, `SELECT d.id, p.prefix||'-'||k.no, d.attempt, k.uid::text, d.placement, d.attempt-1>`+lastRecorded+` FROM ao.deputy_checks d JOIN ao.cards k ON k.id=d.card_id JOIN ao.projects p ON p.id=k.project_id
		WHERE d.verdict IS NULL AND d.run_id IS NULL AND p.archived_at IS NULL AND NOT (`+NoEnv+`) AND ($1 OR d.started_by <> (SELECT id FROM ao.actors WHERE name='system')) AND (k.state<>'done' OR d.placement=k.placement_seq) ORDER BY d.id`,
		auto)
	if err != nil {
		return nil, err
	}
	var todo []queuedCheck
	for rows.Next() {
		var x queuedCheck
		if err := rows.Scan(&x.id, &x.key, &x.attempt, &x.uid, &x.placement, &x.repeated); err != nil {
			rows.Close()
			return nil, err
		}
		todo = append(todo, x)
	}
	rows.Close()
	return todo, rows.Err()
}

// launch starts one queued attempt: its env confirmed, its run inserted and followed. A check that cannot start is recorded cannot_check at once, in words.
func (c *Checks) launch(ctx context.Context, rowID int64, key string, attempt int) bool {
	provider, h, err := hold.OfAgent(ctx, c.DB, Agent)
	if err != nil || h.Holds(c.now()) { // the model's limit: the check stays queued, and the cards' rule holds it too (pkg/hold)
		if err == nil {
			err = hold.Seen(ctx, c.DB, provider, c.now())
		}
		if err != nil {
			log.Printf("deputy: the provider's limit, before %s: %v", key, err)
		}
		return false
	}
	k, err := c.card(ctx, key)
	if err != nil { // the card left Done while the check was queued
		c.settle(ctx, rowID, key, "cannot_check", "The check did not start: "+err.Error()+".", "", "system", false)
		return false
	}
	why, err := c.Confirm(ctx, k.project)
	if err != nil {
		log.Printf("deputy: confirm %s: %v", key, err)
		return false
	}
	if why != "" {
		c.settle(ctx, rowID, key, "cannot_check", "The check did not start. "+why, "", "system", false)
		return false
	}
	t := chat.Turn{Kind: "check", RunKey: RunKey(k.uid, k.placement, attempt), Agent: Agent, Project: k.project, Mode: "ro", Workspace: "check-" + k.uid,
		Message: c.checkMessage(ctx, k.project, key, k.title, k.placement, attempt)}
	link := func(db interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}, runID int64) error {
		tag, err := db.Exec(ctx, `UPDATE ao.deputy_checks SET run_id=$2 WHERE id=$1 AND run_id IS NULL AND verdict IS NULL`, rowID, runID)
		if err == nil && tag.RowsAffected() != 1 {
			err = errNotQueued
		}
		return err
	}
	if err := hold.Probe(ctx, c.DB, provider, hold.Backoff(ctx, c.DB), c.now()); err != nil {
		log.Printf("deputy: the provider's limit, before %s: %v", key, err)
		return false
	}
	var linkErr error
	runID, fresh, err := c.R.Insert(ctx, t, func(tx pgx.Tx, id int64) error { linkErr = link(tx, id); return linkErr })
	if linkErr != nil { // no run was made and the check stays queued: the next tick tries again
		log.Printf("deputy: link the check run of %s: %v", key, linkErr)
		return false
	}
	if err != nil {
		c.settle(ctx, rowID, key, "cannot_check", "The check run could not be made: "+err.Error()+".", "", "system", false)
		return false
	}
	if !fresh { // the run is there already. Linked by another start: that one follows it. Unlinked (left by the two writes of before): nobody does, so the check ends with what the run ended as
		if link(c.DB, runID) == nil {
			var status, reason string
			if err := c.DB.QueryRow(ctx, `SELECT status, coalesce(reason,'') FROM ao.runs WHERE id=$1`, runID).Scan(&status, &reason); err != nil {
				log.Printf("deputy: the unlinked check run of %s: %v", key, err)
				return false
			}
			c.finish(ctx, rowID, key, runID, status, reason)
		}
		return false
	}
	life := c.lifeCtx()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		o := c.R.Run(life, runID, t)
		if o.Status == "running" { // the app is stopping (Stop): Recover at the next start records it
			return
		}
		c.finish(life, rowID, key, runID, o.Status, o.Reason)
	}()
	return true
}

// finish records an ended check run: its typed result (submit_result, on the run's row) is its verdict, recorded as the run's own (Record: a pass rests on the product's reading, a
// web pass is a claim until the proxy log settles it); with no result, or one that is not a verdict, the check is cannot_check in words.
func (c *Checks) finish(ctx context.Context, rowID int64, key string, runID int64, status, reason string) {
	var raw []byte
	var limited bool
	c.DB.QueryRow(ctx, `SELECT result, status='failed' AND coalesce(exit_code,0)=12 FROM ao.runs WHERE id=$1`, runID).Scan(&raw, &limited)
	verdict, summary, evidence := ResultVerdict(raw)
	if verdict != "" {
		_, err := c.Record(ctx, Caller{RunID: runID, Kind: "check"}, key, verdict, summary, evidence)
		if err == nil {
			return
		}
		c.settle(ctx, rowID, key, "cannot_check", fmt.Sprintf("The check run's result was not recorded as a verdict: %v. %s", err, summary), evidence, "system", false)
		return
	}
	why := fmt.Sprintf("The check run ended %s without recording a verdict", status)
	if reason != "" {
		why += ": " + reason
	}
	if limited {
		again, err := c.again(ctx, rowID, key, runID)
		if err != nil {
			log.Printf("deputy: the check of %s after the model's limit: %v", key, err)
		}
		if again || err != nil {
			return
		}
		why = fmt.Sprintf("%d runs of this check in a row ended on the model's limit without a verdict; Check now starts a new count. %s", LimitRuns, why)
	}
	c.settle(ctx, rowID, key, "cannot_check", why+".", "", "system", false)
}

// ResultVerdict reads a check run's typed result (the broker's submit_result: verdict, summary, ruled_out) as the check's verdict, summary and evidence. could_not_finish is
// cannot_check; a result with no verdict is "" (no verdict). Any other word is passed on, and Record refuses it in words.
func ResultVerdict(raw []byte) (verdict, summary, evidence string) {
	var r struct {
		Verdict  string   `json:"verdict"`
		Summary  string   `json:"summary"`
		RuledOut []string `json:"ruled_out"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &r) != nil {
		return "", "", ""
	}
	verdict = strings.TrimSpace(r.Verdict)
	if verdict == "could_not_finish" {
		verdict = "cannot_check"
	}
	return verdict, strings.TrimSpace(r.Summary), strings.Join(r.RuledOut, "\n")
}

// Recover is the checks' clean-up at start, after the chat sweep: an attempt whose run is no longer live (lost at a restart, or ended while the app was down) is finished: its
// result, when it gave one, is its verdict; else it is cannot_check, with an alert. Queued attempts stay queued; a claimed pass is SettleClaims'.
func (c *Checks) Recover(ctx context.Context) (int, error) {
	rows, err := c.DB.Query(ctx, `SELECT d.id, p.prefix||'-'||k.no, r.id, r.status, coalesce(r.reason,'') FROM ao.deputy_checks d JOIN ao.runs r ON r.id=d.run_id JOIN ao.cards k ON k.id=d.card_id
		JOIN ao.projects p ON p.id=k.project_id WHERE d.verdict IS NULL AND d.claim IS NULL AND r.status NOT IN ('starting','running')`)
	if err != nil {
		return 0, err
	}
	type lost struct {
		id, run             int64
		key, status, reason string
	}
	var ls []lost
	for rows.Next() {
		var l lost
		if err := rows.Scan(&l.id, &l.key, &l.run, &l.status, &l.reason); err != nil {
			rows.Close()
			return 0, err
		}
		ls = append(ls, l)
	}
	rows.Close()
	for _, l := range ls {
		c.finish(ctx, l.id, l.key, l.run, l.status, l.reason+". Check now starts a new attempt")
	}
	return len(ls), rows.Err()
}

// OffLine is the one line a project with no environment gets, on the deputy pages and in its one alert: no card of it is queued and no per-card alert is raised.
func OffLine(project string) string {
	return fmt.Sprintf("Done checks are off for %s: it has no environment; give it one on the project's Environment tab", project)
}

// SlotsOff is the active projects with no environment (NoEnv), by slug; the system project has no cards and is not listed.
func (c *Checks) SlotsOff(ctx context.Context) ([]string, error) {
	rows, err := c.DB.Query(ctx, `SELECT slug FROM ao.projects p WHERE `+store.ListedProjectSQL+` AND `+NoEnv+` ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SlotAlertKey is the one alert of a project with no environment (the key keeps its old name, so an alert raised for an empty check slot before is resolved by the same rule).
func SlotAlertKey(project string) string { return "deputy-check-slot:" + project }

// slotAlerts raises one alert per project with no environment and resolves it once it has one.
func (c *Checks) slotAlerts(ctx context.Context) error {
	if c.Alerts == nil {
		return nil
	}
	off, err := c.SlotsOff(ctx)
	if err != nil {
		return err
	}
	isOff := map[string]bool{}
	for _, p := range off {
		isOff[p] = true
		var project int64
		if err := c.DB.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, p).Scan(&project); errors.Is(err, pgx.ErrNoRows) {
			continue // deleted since it was listed
		} else if err != nil {
			return err
		}
		if err := c.Alerts.Raise(ctx, project, SlotAlertKey(p), OffLine(p)+".", "deputy_check_slot"); err != nil {
			return err
		}
	}
	l, err := c.Alerts.List(ctx)
	if err != nil {
		return err
	}
	for _, a := range l {
		if p, ok := strings.CutPrefix(a.Key, SlotAlertKey("")); ok && a.Open() && !isOff[p] {
			c.Alerts.Resolve(ctx, a.Key)
		}
	}
	return nil
}

// checkMessage is the check run's own brief: the facts of the card, and what its project's evidence kind (pkg/proof) says "look" means. A files project (code with no screen) has no checkout
// of its branch and no repository host in a check run by design (the run is read-only, with deputy_tools only): its look is get_card, whose Change is the product's record of the changed files, and a
// pass rests on that read (reading). Saying it here keeps the run from hunting for the branch or a forge host and ending cannot_check on a card that can be judged.
func (c *Checks) checkMessage(ctx context.Context, project int64, key, title string, placement, attempt int) string {
	var raw []byte
	c.DB.QueryRow(ctx, `SELECT evidence FROM ao.projects WHERE id=$1`, project).Scan(&raw)
	head := fmt.Sprintf("Done check: card %s (%q) reached Done in placement %d (attempt %d). ", key, title, placement, attempt)
	look := "Look with your own eyes"
	if proof.Parse(raw).Kind == "files" {
		look = "This project's evidence is files (code, no screen), so there is no checkout of the card's branch and no repository host in this run, by design (/work, when it holds anything, is the project's base branch) and that is not a reason for cannot_check. Your look is get_card on " + key +
			": judge its acceptance criteria against its Change (the product's own record of the changed files, as published) and its evidence, then say what you read. When get_card shows the change cut, read every part of it with get_change (ChangeNote says how many): a pass needs all of them. cannot_check only if get_card shows no change or the criteria cannot be told from it"
	}
	return head + look + ", then give your verdict as this run's result with submit_result: verdict pass, fail or cannot_check; summary: what you looked at and saw; ruled_out: the pages opened and lines read. When this message starts with a line 'Working without source: ...', name that line in your summary."
}
