package engine

// The launch of a run (design 4.5 "ready" and "wake"): the second tick of a card whose run row is written. It proves the run ready in a call of its own, makes the container exist and
// run in another, and marks the run running with the answer, with no card row held while podman works. The same three steps for every outside call (design 4.3).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/ready"
)

// nudgeText is what the agent is told when its last turn ended with no result submitted (design 5.5, M5.2): an event fact, naming the tool, not a how-to.
const nudgeText = "Your last turn ended and no result was submitted (the factory tool submit_result). The card cannot move until one is: submit your verdict and a one-sentence summary."

// podmanRetry is how soon a card whose podman did not answer is looked at again.
const podmanRetry = 5 * time.Second

func podmanWaiting(err error) string {
	m := err.Error()
	if len(m) > 160 {
		m = cut.At(m, 160)
	}
	return "Podman does not answer (" + m + "): the run is left alone and asked about again."
}

// podmanUnknown: the launch could not learn whether the container exists. It must not start another one, and it is not the card's fault.
type podmanUnknown struct{ err error }

func (p *podmanUnknown) Error() string { return p.err.Error() }

// launching is what a start needs, read once: the run, its container name and the spec podman is given.
type launching struct {
	runID  int64
	kind   string
	phase  string        // ready: not proven yet, work: the container may start
	settle time.Duration // > 0: an earlier run of the card was ended by someone else (a cancel, a move, a block) in its work phase before it was known to have started, so its start may still be on its way: wait this long
	spec   contract.WakeSpec
	beside []string      // on a Checks step: its checks, whose live runs of this round keep their containers
	found  *ready.Report // what stopped this launch from going on, when something did: a readiness finding (notReady is what it does to the card)
}

// How a launch got its container.
const (
	started  = "started"  // this launch ran or resumed it
	attached = "attached" // it already ran: a crash after the start, or another launch got there first
)

// launchTick is the tick of a 'starting' card (design 4.5, "wake"): its run is written, its container is not started. It asks for one outside call that makes the
// container exist and run (ensureContainer) and marks the run running with the answer. The RUN ROW owns the container, not the launch that started it: the name finds
// it again after a crash, and after the call the row says whose it is ('starting' = ours, 'running' = another launch got there first, ended = nobody's, removed).
// The hook "after_start" in markRunning is the window the adversarial suite attacks: the container runs, the row still says starting.
func (e *eng) launchTick(x Tx, c *card, node string, beside []string) {
	l := launching{beside: beside}
	if !e.readLaunch(x, c.ID, node, &l) { // the card says starting and no run is: the node starts a fresh one
		x.X(`UPDATE ao.cards SET state='ready', due_at=now() WHERE id=$1`, c.ID)
		return
	}
	if l.settle > 0 { // see clearTheWay: the card's earlier start may still be on its way, and two containers must not share the agent's files
		x.X(`UPDATE ao.cards SET due_at=now()+$2::interval, state_detail=$3 WHERE id=$1`, c.ID, secs(l.settle), "Waiting for the stopped run's container to be gone before the next one starts")
		return
	}
	if l.found != nil { // the run's image is not one image (readLaunch): the same finding as a readiness check's
		e.notReadyAt(x, c, &l, *l.found)
		return
	}
	if l.phase == "ready" && e.d.Ready == nil { // written for a readiness check this engine does not have (it restarted with the walls off): ready by definition, the work container starts
		x.X(`UPDATE ao.runs SET phase='work' WHERE id=$1 AND status='starting'`, l.runID)
		l.phase = "work"
	}
	if l.phase == "ready" {
		c.ask = e.readyCall(&l)
		return
	}
	how := ""
	c.ask = &call{
		do: func(ctx context.Context) (any, error) {
			var err error
			how, err = e.ensureContainer(ctx, &l)
			return nil, err
		},
		apply: func(x Tx, c *card, _ any, err error) error {
			if err == nil && l.found != nil {
				e.notReadyAt(x, c, &l, *l.found)
				return nil
			}
			if err != nil || how == "" {
				return err
			}
			return e.markRunning(x, c, &l, how)
		},
		done: func() {
			if how == started {
				e.disownIfEnded(&l)
			}
		},
	}
}

func (e *eng) readLaunch(x Tx, card int64, node string, l *launching) bool {
	s := &l.spec
	var imageRef, digest string
	var continued bool
	var settle float64
	err := x.QueryRow(x.ctx, `SELECT r.id, r.run_key, r.container_name, ev.image_ref, r.image_digest, h.path, r.mode, p.slug, p.prefix||'-'||c.no, c.uid::text, c.title, a.name, coalesce(r.node_id,''), r.kind, r.phase,
			EXISTS (SELECT 1 FROM ao.runs q WHERE q.card_id=r.card_id AND q.agent_id=r.agent_id AND q.id<r.id AND q.started_at IS NOT NULL),
			coalesce(extract(epoch FROM (SELECT max(q.ended_at) FROM ao.runs q WHERE q.card_id=r.card_id AND q.id<>r.id AND q.phase='work' AND q.started_at IS NULL AND q.status IN ('cancelled','stopped','lost') AND q.ended_at IS NOT NULL) + $2::interval - now()), 0)
		FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id
		JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.harness_versions h ON h.id=r.harness_version_id JOIN ao.agents a ON a.id=r.agent_id
		WHERE r.card_id=$1 AND r.status='starting' AND r.node_id=$3 ORDER BY r.id DESC LIMIT 1`, card, secs(e.cfg.StartGrace), node).
		Scan(&l.runID, &s.RunKey, &s.Name, &imageRef, &digest, &s.Harness, &s.Mode, &s.Project, &s.CardKey, &s.CardUID, &s.CardTitle, &s.Agent, &s.Node, &l.kind, &l.phase, &continued, &settle)
	if err == pgx.ErrNoRows {
		return false
	} else if err != nil {
		panic(err)
	}
	// The agent's session on this card goes on after a retry, a Re-run, a send-back round or an answer: every run of the agent after the first that started is a `deliver` (design 4.5,
	// 5.5; the launcher keeps the agent's directory, and its /state holds the session). The first wake of a session is a `start`.
	img, perr := contract.PinnedImage(imageRef, digest)
	if perr != nil { // a reference and a digest of two images: the run is not started from either; it is a configuration problem, Blocked with the words (never the reference's digest over the column's)
		l.found = &ready.Report{}
		l.found.Add(ready.Problem{Code: "image_mismatch", Class: ready.Configuration, Text: "The environment's image cannot be used: " + perr.Error() + ". Pin the image again on the environment's page, then Re-run."})
	}
	s.Image, s.Verb, s.Instance = img, "start", e.cfg.Instance
	if continued {
		s.Verb = "deliver"
	}
	answer, nudged := e.wakeWords(x, l.runID)
	switch {
	case answer != nil:
		s.Message = *answer
	case nudged != nil:
		s.Message = nudgeText
		if *nudged != "" {
			s.Message = *nudged
		}
	}
	s.Nudge = answer == nil && nudged != nil
	l.settle = time.Duration(settle * float64(time.Second))
	return true
}

// wakeWords is what the run is woken with, when its session was left waiting: the owner's answer to the question the agent parked on, or the words of its one nudge (the history row's own
// text, or nothing when the standard request for a result is meant). Both belong to the SESSION's last run before this one: the same card, agent, node and placement, with no run of the agent started in
// between (so an answer is delivered once, by the first run that starts after it). That run is found ONCE (prev) and both are read from it; the rule is written here and nowhere else.
func (e *eng) wakeWords(x Tx, runID int64) (answer, nudged *string) {
	if err := x.QueryRow(x.ctx, `WITH prev AS (
			SELECT q.id FROM ao.runs r JOIN ao.runs q ON q.card_id=r.card_id AND q.agent_id=r.agent_id AND q.node_id IS NOT DISTINCT FROM r.node_id AND q.id<r.id
			 AND substring(q.run_key from '^card:[^:]+:p[0-9]+:')=substring(r.run_key from '^card:[^:]+:p[0-9]+:')
			WHERE r.id=$1 AND NOT EXISTS (SELECT 1 FROM ao.runs z WHERE z.card_id=q.card_id AND z.agent_id=q.agent_id AND z.id>q.id AND z.id<r.id AND z.started_at IS NOT NULL))
		SELECT (SELECT i.answer FROM ao.inbox_items i JOIN ao.runs q ON q.id=i.run_id WHERE i.kind='question' AND i.status='resolved' AND q.status='parked' AND q.id IN (SELECT id FROM prev) ORDER BY i.id DESC LIMIT 1),
		       (SELECT coalesce(h.after->>'text','') FROM ao.history h WHERE h.action='run.nudge' AND h.run_id IN (SELECT id FROM prev) LIMIT 1)`, runID).Scan(&answer, &nudged); err != nil {
		panic(err)
	}
	return
}

// ensureContainer makes the run's container exist and run. It returns "" when there is nothing to mark (the run ended while this launch prepared).
func (e *eng) ensureContainer(ctx context.Context, l *launching) (string, error) {
	if err := e.prepare(ctx, l); err != nil || l.found != nil {
		return "", err
	}
	spec := l.spec
	st, err := e.d.Launcher.Inspect(ctx, spec.Name) // the name is the lock: a crash after start finds the container here
	if err != nil {
		return "", &podmanUnknown{err} // not knowing is not a reason to start a second container, nor to burn the card's attempts
	}
	switch {
	case st.Exists && st.Status == "created":
		// Created and not (yet) started: `podman run` was cut short between the two, or it is still starting. Either way the container is STARTED, never removed and
		// made again: starting what is already starting or running does nothing, so this cannot start a run twice.
	case st.Exists && !naive.On("reattach"): // A10: the name is not a lock
		return attached, nil
	}
	var cur string // one more look at the run right before anything is started: it may have ended (cancel, move, block) or been adopted while this launch prepared
	if err := e.pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE id=$1`, l.runID).Scan(&cur); err != nil {
		return "", err
	}
	if cur != "starting" {
		return "", nil
	}
	if err := e.clearTheWay(ctx, l); err != nil {
		return "", err
	}
	// the commit the run is given, written before it can act (PAR-174: what a review or a test has seen)
	if _, err := e.pool.Exec(ctx, `UPDATE ao.runs SET head_sha=NULLIF($2,'') WHERE id=$1 AND status='starting'`, l.runID, spec.Head); err != nil {
		return "", err
	}
	if st.Exists && st.Status == "created" {
		err = e.d.Launcher.Resume(ctx, spec.Name)
	} else {
		err = e.d.Launcher.Start(ctx, spec)
	}
	if err != nil {
		return "", fmt.Errorf("start: %w", err)
	}
	if naive.On("plant_double_start") { // soak plant: the same run is started a second time
		e.d.Launcher.Remove(ctx, spec.Name)
		e.d.Launcher.Start(ctx, spec)
	}
	return started, nil
}

// clearTheWay removes the containers of the card's EARLIER runs before this run's container starts: the agent's /work and /state belong to the card for its whole life (design 6.1), so
// two containers of one card are two agents writing the same files. An earlier run's container is left behind when its removal failed (podman hung), or comes into being late when its
// start was still in flight at the cancel (readLaunch makes the launch wait for that, by the start's own bound). A container this cannot clear is a reason not to start, never to start
// anyway. The containers asked about are those of this card's other runs. The one kind that stays is the live run of another check of the same Checks step and round (l.beside).
func (e *eng) clearTheWay(ctx context.Context, l *launching) error {
	inv, err := e.d.Launcher.Inventory(ctx)
	if err != nil {
		return &podmanUnknown{err}
	}
	rows, err := e.pool.Query(ctx, `SELECT q.container_name FROM ao.runs q, ao.runs me WHERE me.id=$1 AND q.card_id=me.card_id AND q.id<>me.id
		AND NOT (q.status IN ('starting','running') AND coalesce(q.node_id = ANY($2), false) AND q.node_id<>me.node_id
			AND split_part(q.run_key,':',3)=split_part(me.run_key,':',3) AND split_part(q.run_key,':',5)=split_part(me.run_key,':',5))`, l.runID, l.beside)
	if err != nil {
		return err
	}
	earlier := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		earlier[n] = true
	}
	rows.Close()
	for _, ci := range inv {
		if !earlier[ci.Name] {
			continue
		}
		if err := e.d.Launcher.Stop(ctx, ci.Name, 5*time.Second); err != nil {
			return &podmanUnknown{err}
		}
		if err := e.d.Launcher.Remove(ctx, ci.Name); err != nil {
			return &podmanUnknown{err}
		}
	}
	return nil
}

// markRunning flips the run and the card to running and records how the container was got. A run that is no longer starting is not ours to flip.
func (e *eng) markRunning(x Tx, c *card, l *launching, how string) error {
	if x.X(`UPDATE ao.runs SET status='running', started_at=now() WHERE id=$1 AND status='starting'`, l.runID).RowsAffected() == 0 {
		return nil
	}
	g := e.cardGraph(x.ctx, x, c)
	node := l.spec.Node
	if n := g.Node(node); n != nil {
		node = n.Cfg.Name
	}
	if how == attached {
		e.hist(x, 0, "run", "run.reattach", c, l.runID, "re-attached to "+l.spec.Name)
	} else {
		e.hist(x, 0, "run", "run.started", c, l.runID, fmt.Sprintf("%s started R-%d: %s", l.spec.Agent, l.runID, node))
	}
	e.hook(x.ctx, x, "after_start", c)
	e.hook(x.ctx, x, "before_commit", c)
	x.X(`UPDATE ao.cards SET state='running', state_detail=$3, due_at=now()+$2::interval, attempts=0, claimed_until=NULL, last_error=NULL, updated_at=now() WHERE id=$1`,
		c.ID, secs(e.cfg.RunPoll), chip("Running", l.kind, l.spec.Agent, node))
	return nil
}

// disownIfEnded removes a container this launch started when the run it was started for ended while podman ran: it belongs to nobody now.
func (e *eng) disownIfEnded(l *launching) {
	var status string
	ctx, cancel := context.WithTimeout(context.Background(), e.cfg.TxTimeout)
	defer cancel()
	if err := e.pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE id=$1`, l.runID).Scan(&status); err != nil {
		return // the janitor removes the container of an ended run
	}
	if status == "starting" || (status == "running" && !naive.On("owner")) { // A10: "no longer starting" is read as "nobody's"
		return
	}
	e.afterCommit(&after{removals: []func(){func() { e.stopRemove(l.spec.Name) }}})
}

// readyCall is the first of a run's two launch calls (design 4.5 "ready", 10.1): the run is prepared, then proven ready before any work container exists. It is a call of its
// own, with the bound of its own, because it starts a short container and may ask the provider and the servers. What it finds is a ready.Report; a launcher that cannot even
// prepare because a thing it needs is down says so as a ready.ProblemError, and a check that could not be run at all is itself an environment problem (it comes back by itself),
// never an attempt burned against the card.
func (e *eng) readyCall(l *launching) *call {
	return &call{
		bound: e.cfg.ReadyBound, // its own bound, as a connector call has: a first check is slower than a transition, and a check cut off here failed the first run of a fresh install (real run 3)
		do: func(ctx context.Context) (any, error) {
			if err := e.prepare(ctx, l); err != nil || l.found != nil {
				return nil, err
			}
			rep, err := e.d.Ready.Ready(ctx, l.spec)
			switch {
			case err != nil:
				l.found = &ready.Report{}
				l.found.Add(ready.Problem{Code: "check_failed", Class: ready.Environment, Text: "The readiness check could not be run (" + cut.Keep(err.Error()) + "). It is asked again by itself."})
			case len(rep.Problems) > 0:
				l.found = &rep
			case !rep.Ready:
				l.found = &ready.Report{}
				l.found.Add(ready.Problem{Code: "not_ready", Class: ready.Configuration, Text: "The readiness check says not ready and names no problem."})
			}
			return nil, nil
		},
		apply: func(x Tx, c *card, _ any, err error) error {
			if err != nil {
				return err
			}
			if l.found != nil {
				e.notReadyAt(x, c, l, *l.found)
				return nil
			}
			x.X(`UPDATE ao.runs SET phase='work' WHERE id=$1 AND status='starting'`, l.runID)
			x.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, c.ID) // the next tick starts the container
			return nil
		},
	}
}

// prepare asks the launcher to prepare the run, in both launch calls. A thing the launcher needs being down (the broker did not open the socket) is a finding and not an error: it
// comes back as a ready.ProblemError and is recorded in l.found, to be handled like any other finding of the check; any other failure is the call's error.
func (e *eng) prepare(ctx context.Context, l *launching) error {
	spec, err := e.d.Launcher.Prepare(ctx, l.spec)
	var pe *ready.ProblemError
	if errors.As(err, &pe) {
		l.found = &ready.Report{}
		l.found.Add(pe.Problem)
		return nil
	}
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	l.spec = spec
	return nil
}

// NotReadyBlockAfter is how many runs in a row of one step may end not ready, over at least Config.NotReadyBlockSpan, before the card is Blocked (notReady): an environment problem that does not go away is not waited
// for for good. With the growing pause of readyPause it is a matter of minutes.
const NotReadyBlockAfter = 4

// notReady is what a readiness finding does to the card (design 10.1). A configuration problem Blocks it INFRA with the words (Re-run follows the fix). An environment problem
// ends the run, which releases its slot, and the card waits in words and is looked at again by itself; the attempt is not spent, and the pause grows with each run in a row that was
// not ready (readyPause). When the provider is the cause (429, 529, 5xx) the card waits as waiting_provider and its chip names the provider and the time. A step that was not ready
// NotReadyBlockAfter times in a row is Blocked like a configuration problem, in words that say how often and what, so it reaches the Inbox: it is not waiting for something that
// comes back by itself.
func (e *eng) notReady(x Tx, c *card, l *launching, rep ready.Report) {
	var words []string
	provider, retry := "", time.Duration(0)
	for _, p := range rep.Problems {
		words = append(words, p.Text)
		if p.Class == ready.Environment && p.Provider != "" && provider == "" {
			provider, retry = p.Provider, p.RetryIn
		}
	}
	why := strings.Join(words, " ")
	if rep.Worst() == ready.Configuration { // block writes the history row (card.blocked) with these words
		e.block(x, c, "INFRA", why)
		e.recordFix(x, c, rep)
		return
	}
	e.endRun(x, l.runID, l.spec.Name, "failed", "INFRA", why, nil)
	// a provider that is busy comes back by itself, with its own wait; a short outage too (the streak must also be NotReadyBlockSpan old); block writes the one history row
	if n, age := e.notReadyStreak(x, c, l.runID); n >= NotReadyBlockAfter && age >= e.cfg.NotReadyBlockSpan && provider == "" {
		e.block(x, c, "INFRA", fmt.Sprintf("This step could not start %d times in a row, so the card is stopped here. %s Fix that, then press Re-run.", n, sentenceEnd(why)))
		e.recordFix(x, c, rep)
		return
	}
	e.hist(x, 0, "run", "run.not_ready", c, l.runID, why)
	if provider != "" {
		if retry <= 0 {
			retry = time.Duration(setting(x, "backoff_minutes", 5)) * time.Minute
		}
		e.wait(x, c, "waiting_provider", fmt.Sprintf("Provider waiting: %s, retry at %s", provider, time.Now().Add(retry).Format("15:04")), retry)
		return
	}
	e.wait(x, c, "waiting_infra", why, e.readyPause(x, c, l.runID))
}

// sentenceEnd is s with a full stop at its end, unless it ends a sentence already.
func sentenceEnd(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}

// notReadyInARow is how many runs of this card at the step of run ended not ready in a row: since its last run that started work and since the card was last Blocked (a Re-run begins the
// count again).
func (e *eng) notReadyInARow(x Tx, c *card, run int64) int {
	n, _ := e.notReadyStreak(x, c, run)
	return n
}

// recordFix records the page that fixes a stop with the block (block clears the one before it): the one link the card, its board tile and the run page share. No finding names one: none.
func (e *eng) recordFix(x Tx, c *card, rep ready.Report) {
	if fix := rep.FixOf(); fix != nil {
		e.blockedFix(x, c, *fix)
	}
}

func (e *eng) blockedFix(x Tx, c *card, fix ready.Fix) {
	x.X(`UPDATE ao.cards SET blocked_fix=jsonb_build_object('href',$2::text,'label',$3::text) WHERE id=$1`, c.ID, fix.Href, fix.Label)
}

// notReadyStreak is notReadyInARow and how old its first run is.
func (e *eng) notReadyStreak(x Tx, c *card, run int64) (n int, age time.Duration) {
	var secs float64
	x.Q1(`SELECT count(*), coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8 FROM ao.runs WHERE card_id=$1 AND node_id=(SELECT node_id FROM ao.runs WHERE id=$2) AND status='failed' AND fail_tag='INFRA' AND started_at IS NULL
		AND id > coalesce((SELECT max(id) FROM ao.runs WHERE card_id=$1 AND started_at IS NOT NULL), 0)
		AND created_at > coalesce((SELECT max(at) FROM ao.history WHERE card_id=$1 AND action='card.blocked'), '-infinity')`, []any{c.ID, run}, &n, &secs)
	return n, time.Duration(secs * float64(time.Second))
}

// readyPause is how long a card waits before its environment is asked about again: ReadyRetry after the first run in a row that was not ready, doubled for each further one, at most
// the setting backoff_minutes. "In a row": notReadyInARow. A problem that lasts (a proxy that stays down, an environment that cannot reach its provider) would otherwise make a run, a
// network and a container every few seconds for as long as it lasts (seen on 2026-11-12).
func (e *eng) readyPause(x Tx, c *card, run int64) time.Duration {
	n := e.notReadyInARow(x, c, run)
	limit := time.Duration(setting(x, "backoff_minutes", 5)) * time.Minute
	d := e.cfg.ReadyRetry
	for i := 1; i < n && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}
