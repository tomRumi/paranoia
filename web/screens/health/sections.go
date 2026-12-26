package health

import (
	"context"
	"crypto/md5"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/egress"
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/visitor"
)

// The run page's "Network" section and the card page's "Evidence" section: the product's own records, never a transcript.

type hostRow struct {
	Host                string
	Requests, Refused   int
	BytesOut, BytesIn   string // "-": the proxy's line carried no sizes
	FirstSeen, LastSeen string
}

type refusalRow struct {
	At, Wall, What, Why string
}

type runEgress struct {
	ID       int64
	Networks []string // "aonet-… (octet 7), from 10:02:11 to 10:09:40", one per network the run held
	NetBad   bool     // a network of the ended run has no recorded end
	Gaps     []gapRow // stretches of the proxy's log lost while the run held a network: its requests then are not known
	Hosts    []hostRow
	Refusals []refusalRow
	Withheld string // the refusals could not be cleaned of the run's secrets: none is shown
	Capped   bool
	Read     string // when the proxy's log was last read, or why it was not
	ReadBad  bool
}

func (h *H) loadRunEgress(ctx context.Context, key string) (*runEgress, error) {
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("run %q", key)
	}
	x := &runEgress{ID: id}
	var live bool
	if err := h.DB.QueryRow(ctx, `SELECT status IN ('starting','running') FROM ao.runs WHERE id=$1`, id).Scan(&live); err != nil {
		return nil, err
	}
	rows, err := h.DB.Query(ctx, `SELECT network, octet, net_from, net_to FROM ao.run_networks WHERE run_id=$1 ORDER BY net_from`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var net string
		var oct int
		var from time.Time
		var to *time.Time
		if err := rows.Scan(&net, &oct, &from, &to); err != nil {
			rows.Close()
			return nil, err
		}
		s := fmt.Sprintf("%s (octet %d), from %s", net, oct, h.clock(from))
		switch {
		case to != nil:
			s += " to " + h.clock(*to)
		case live:
			s += ", still there"
		default:
			s += ", end not recorded: its lines after the run ended may be counted for it until the next run on the octet"
			x.NetBad = true
		}
		x.Networks = append(x.Networks, s)
	}
	rows.Close()
	// the proxy's log lost while the run held a network (a recreated proxy container): its requests then are not known, so the run never reads as quiet
	rows, err = h.DB.Query(ctx, `SELECT DISTINCT g.gap_from, g.gap_to FROM ao.egress_gaps g JOIN ao.run_networks n ON n.run_id=$1
		AND g.gap_from < coalesce(n.net_to, now()) AND g.gap_to > n.net_from WHERE g.squid=$2 ORDER BY g.gap_from`, id, h.Squid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f, t time.Time
		if err := rows.Scan(&f, &t); err != nil {
			rows.Close()
			return nil, err
		}
		x.Gaps = append(x.Gaps, gapRow{h.clock(f), h.clock(t)})
	}
	rows.Close()
	if len(x.Networks) == 0 {
		x.Networks = []string{"No network was recorded for this run (it started before the product recorded networks, or never reached its walls): its proxy lines cannot be told apart."}
	}
	rows, err = h.DB.Query(ctx, `SELECT host, sum(requests)::int, sum(refused)::int, sum(bytes_out), sum(bytes_in), min(first_seen), max(last_seen) FROM ao.egress_hosts WHERE run_id=$1
		GROUP BY host ORDER BY sum(refused) DESC, sum(requests) DESC LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r hostRow
		var out, in *int64
		var f, l time.Time
		if err := rows.Scan(&r.Host, &r.Requests, &r.Refused, &out, &in, &f, &l); err != nil {
			rows.Close()
			return nil, err
		}
		r.BytesOut, r.BytesIn, r.FirstSeen, r.LastSeen = size(out), size(in), h.clock(f), h.clock(l)
		x.Hosts = append(x.Hosts, r)
	}
	rows.Close()
	// both walls in one list: the proxy's refused requests and the broker's refused tool calls
	rows, err = h.DB.Query(ctx, `SELECT at, wall, what, why FROM (
		  SELECT at, 'egress proxy' AS wall, method||' '||target AS what, result AS why FROM ao.egress_refusals WHERE run_id=$1
		  UNION ALL SELECT at, 'broker', server||' · '||tool, coalesce(refusal,'') FROM ao.tool_calls WHERE run_id=$1 AND `+contract.AgentRefusedSQL+`) t ORDER BY at LIMIT $2`, id, 2*egress.RefusalCap)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r refusalRow
		var at time.Time
		if err := rows.Scan(&at, &r.Wall, &r.What, &r.Why); err != nil {
			rows.Close()
			return nil, err
		}
		r.At = h.clock(at)
		x.Refusals = append(x.Refusals, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// a refused request's path and the broker's refusal text are the run's own words: its secrets are taken out, or nothing is shown
	texts := make([]string, 0, 2*len(x.Refusals))
	for _, r := range x.Refusals {
		texts = append(texts, r.What, r.Why)
	}
	if out, err := h.clean(ctx, id, texts); err != nil {
		x.Refusals, x.Withheld = nil, withheld
	} else {
		for i := range x.Refusals {
			x.Refusals[i].What, x.Refusals[i].Why = out[2*i], out[2*i+1]
		}
	}
	var counted int
	h.DB.QueryRow(ctx, `SELECT coalesce(sum(refused),0) FROM ao.egress_hosts WHERE run_id=$1`, id).Scan(&counted)
	x.Capped = counted > egress.RefusalCap
	pl := h.proxyLog(ctx)
	x.Read, x.ReadBad = pl.Text, pl.Dot != ""
	return x, nil
}

func size(p *int64) string {
	if p == nil {
		return "-"
	}
	n := float64(*p)
	for _, u := range []string{"B", "KB", "MB", "GB"} {
		if n < 1024 || u == "GB" {
			if u == "B" {
				return fmt.Sprintf("%d B", *p)
			}
			return fmt.Sprintf("%.1f %s", n, u)
		}
		n /= 1024
	}
	return ""
}

type evRow struct {
	ID                   int64
	Kind, Title, By, Run string
	Product              bool // made by the system actor: the product's own record
	Summary              string
	Link, LinkText       string
	At                   string
}

// checkRow is one command of run_check: Paranoia ran it and saw how it ended (ao.run_checks).
type checkRow struct {
	ID                          int64
	Command, Output, Ended, Run string
	At                          string
	OK                          bool
}

type runNet struct {
	ID                       int64
	Agent                    string
	Hosts, Requests, Refused int
	Broker                   int
}

type cardEvidence struct {
	Key      string
	Kind     string // the project's declared evidence kind, in words
	Check    string // the rule applied now to the latest run with a result
	CheckRun int64
	Missing  []string
	Product  []evRow
	Agent    []evRow
	Checks   []checkRow // the newest commands
	Older    []checkRow // every one before them, folded
	Runs     []runNet
}

// kindWords says in the owner's words what counts as proof for the project: the kind it chose, or that none is chosen and where to choose.
func kindWords(kind string) string {
	if kind == "" {
		return "not chosen yet, so no tester's pass is accepted. Choose what proves a change works in the project's Settings, under Evidence"
	}
	return proof.Describe(kind)
}

// CheckCount is all the commands the card holds, folded ones included.
func (x cardEvidence) CheckCount() int { return len(x.Checks) + len(x.Older) }

const checksUnfolded = 12

// loadRunChecks fills x.Checks and x.Older; ended is the newest command with exit code 0, which can change what the rule says of an ended run.
func (h *H) loadRunChecks(ctx context.Context, cardID int64, x *cardEvidence) (ended int64, err error) {
	rows, err := h.DB.Query(ctx, `SELECT id, run_id, command, state, exit_code, coalesce(output,''), coalesce(why,''), created_at FROM ao.run_checks WHERE card_id=$1 ORDER BY id DESC`, cardID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var r checkRow
		var run int64
		var state, why string
		var exit *int
		var at time.Time
		if err := rows.Scan(&r.ID, &run, &r.Command, &state, &exit, &r.Output, &why, &at); err != nil {
			return 0, err
		}
		r.Run, r.At = "R-"+strconv.FormatInt(run, 10), h.clock(at)
		switch {
		case exit != nil:
			r.Ended, r.OK = "exit code "+strconv.Itoa(*exit), *exit == 0
		case state == contract.RunCheckUnfinished:
			r.Ended = "no exit code"
			r.Output = strings.TrimSpace(why + "\n" + r.Output)
		default:
			r.Ended = "running"
		}
		if r.OK {
			ended = max(ended, r.ID)
		}
		if len(x.Checks) < checksUnfolded {
			x.Checks = append(x.Checks, r)
		} else {
			x.Older = append(x.Older, r)
		}
	}
	return ended, rows.Err()
}

// applyRule applies the rule to the latest run that recorded a result (the tester's verdict goes through submit_result), once per ended run and state of the card's records.
func (h *H) applyRule(ctx context.Context, x *cardEvidence, cardID int64, raw []byte, latest, ended int64) {
	d := proof.Parse(raw)
	var live bool
	if h.DB.QueryRow(ctx, `SELECT id, status IN ('starting','running') FROM ao.runs WHERE card_id=$1 AND result IS NOT NULL ORDER BY id DESC LIMIT 1`, cardID).Scan(&x.CheckRun, &live) == nil {
		var touched []string
		var out []byte
		if h.DB.QueryRow(ctx, `SELECT output FROM ao.effects WHERE card_id=$1 AND kind='publish' AND status='done' ORDER BY started_at DESC LIMIT 1`, cardID).Scan(&out) == nil {
			touched = visitor.Touched(out)
		}
		ck := fmt.Sprintf("%d|%x|%s|%d|%d", x.CheckRun, md5.Sum(raw), strings.Join(touched, "\x00"), latest, ended)
		rule, err := h.rules.get(ck, !live, func() (proof.Rule, error) { return h.check(ctx, h.DB, x.CheckRun, d, touched) })
		switch {
		case err != nil:
			x.Check = "The rule could not be applied: " + oneLine(err.Error())
		case len(rule.Missing) == 0:
			x.Check = "complete: the product's record of the run shows what the project's kind of proof needs"
		default:
			x.Check, x.Missing = "not complete: the product's record of the run does not show", rule.Missing
		}
	}
}

func (h *H) loadCardEvidence(ctx context.Context, key string) (*cardEvidence, error) {
	x := &cardEvidence{Key: key}
	var cardID int64
	var raw []byte
	if err := h.DB.QueryRow(ctx, `SELECT c.id, coalesce(p.evidence,'{}'::jsonb) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key).Scan(&cardID, &raw); err != nil {
		return nil, err
	}
	x.Kind = kindWords(proof.Parse(raw).Kind)
	rows, err := h.DB.Query(ctx, `SELECT e.id, e.kind, coalesce(e.title,''), a.name, a.kind='system', coalesce(e.run_id,0), f.n, coalesce(f.files,'{}'), coalesce(e.url,''),
		coalesce(ar.sha256,''), coalesce(ar.file_name,''), e.created_at, max(e.id) OVER ()
		FROM ao.evidence e JOIN ao.actors a ON a.id=e.created_by LEFT JOIN ao.artifacts ar ON ar.id=e.artifact_id LEFT JOIN ao.evidence_files f ON f.evidence_id=e.id
		WHERE e.card_id=$1 ORDER BY e.id DESC LIMIT 40`, cardID)
	if err != nil {
		return nil, err
	}
	var latest int64
	for rows.Next() {
		var r evRow
		var run int64
		var n *int
		var files []string
		var url, sha, file string
		var at time.Time
		if err := rows.Scan(&r.ID, &r.Kind, &r.Title, &r.By, &r.Product, &run, &n, &files, &url, &sha, &file, &at, &latest); err != nil {
			rows.Close()
			return nil, err
		}
		r.At = h.clock(at)
		if run > 0 {
			r.Run = "R-" + strconv.FormatInt(run, 10)
		}
		switch {
		case r.Kind == "branch_diff":
			// the file list kept when the record was written, already cleaned of the run's secrets (cmd/ao recordFiles): the page neither loads the diff nor asks the broker
			r.Summary = "file list not recorded: the broker could not clean it when the run was prepared; the full diff shows the files"
			if n != nil {
				r.Summary = filesSummary(*n, files)
			}
			r.Link, r.LinkText = fmt.Sprintf("/evidence/%d/diff", r.ID), "full diff"
		case sha != "":
			r.Link, r.LinkText = "/artifacts/"+sha, file
		case url != "":
			r.Link, r.LinkText = url, url
		}
		if r.Product {
			x.Product = append(x.Product, r)
		} else {
			x.Agent = append(x.Agent, r)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ended, err := h.loadRunChecks(ctx, cardID, x)
	if err != nil {
		return nil, err
	}
	h.applyRule(ctx, x, cardID, raw, latest, ended)
	rows, err = h.DB.Query(ctx, `SELECT r.id, a.name, (SELECT count(DISTINCT host) FROM ao.egress_hosts WHERE run_id=r.id), (SELECT coalesce(sum(requests),0) FROM ao.egress_hosts WHERE run_id=r.id),
		(SELECT coalesce(sum(refused),0) FROM ao.egress_hosts WHERE run_id=r.id), (SELECT count(*) FROM ao.tool_calls WHERE run_id=r.id AND `+contract.AgentRefusedSQL+`)
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 12`, cardID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r runNet
		if err := rows.Scan(&r.ID, &r.Agent, &r.Hosts, &r.Requests, &r.Refused, &r.Broker); err != nil {
			rows.Close()
			return nil, err
		}
		x.Runs = append(x.Runs, r)
	}
	rows.Close()
	return x, rows.Err()
}

// ruleCache keeps the rule's answer for an ended run: its records no longer change, except by new evidence on the card (part of the key), so a page view does not re-apply it.
type ruleCache struct {
	mu sync.Mutex
	m  map[string]proof.Rule
}

func (c *ruleCache) get(key string, keep bool, f func() (proof.Rule, error)) (proof.Rule, error) {
	c.mu.Lock()
	r, ok := c.m[key]
	c.mu.Unlock()
	if ok {
		return r, nil
	}
	r, err := f()
	if err != nil || !keep {
		return r, err
	}
	c.mu.Lock()
	if c.m == nil || len(c.m) > 500 {
		c.m = map[string]proof.Rule{}
	}
	c.m[key] = r
	c.mu.Unlock()
	return r, nil
}

// filesSummary names the changed files of a recorded diff ("3 files: a.go, b.go, c.md"), or the record's own sentence when it is not a diff (n 0: files holds its first line).
func filesSummary(n int, files []string) string {
	if n == 0 {
		if len(files) == 0 {
			return ""
		}
		return oneLine(files[0])
	}
	s := fmt.Sprintf("%d %s: %s", n, plural(n, "file"), strings.Join(files[:min(len(files), 6)], ", "))
	if n > 6 {
		s += ", …"
	}
	return s
}
