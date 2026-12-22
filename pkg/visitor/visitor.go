// Package visitor is the one rule for "the tester has seen the site as a visitor sees it". A tester's `pass` on a project that declares the evidence kind `web` (pkg/proof) is accepted only
// on what the product measures itself, never on the order or the arguments of the agent's browser calls (those are agent-writable harness lines, and a rule on them refused a real pass twice):
//   - at least two screenshots stored as real images (an evidence row of kind screenshot whose file the importer stored: not empty, and its bytes are an image, evidence.Typed);
//   - the target's own `health` (connector verb, design 4.6), measured when the pass is submitted (pkg/broker/result.go); around a publish the connector guard compares it before and after
//     (pkg/connector/guard.go).
//
// How the tester looks (phone and desktop width, the console, the requests) is advice in its ready.md (Brief); a width that matters belongs in the card's acceptance criteria.
// The broker applies the rule in submit_result (pkg/broker/result.go); the card page shows the stored screenshots (web/screens/work). The words of a refusal say what is missing.
package visitor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/evidence"
)

// Q is the part of a pgx pool or transaction the check needs.
type Q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Touched reads the pages the card touched out of the output of its publish effect ({"url": ...}, and "touched" when the connector lists more).
func Touched(output []byte) []string {
	var m map[string]any
	if json.Unmarshal(output, &m) != nil {
		return nil
	}
	var out []string
	if u, _ := m["url"].(string); u != "" {
		out = append(out, u)
	}
	if arr, ok := m["touched"].([]any); ok {
		for _, x := range arr {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// Brief is what a tester of a site project is told in its ready.md: the site, the pages to look at, and how a visitor looks (advice), so the run does not learn the rule from a refusal.
func Brief(site string, pages []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Visitor check (this project has a website, %s): your pass needs two screenshots of the page, and the broker looks at the site itself when you submit and refuses a pass on a site that is not healthy.\n", site)
	if len(pages) > 0 {
		b.WriteString("Pages to look at: " + strings.Join(pages, ", ") + ".\n")
	} else {
		b.WriteString("Pages to look at: the page(s) this card changed on that site (any page of the site if none is named).\n")
	}
	b.WriteString("Advice: look at each page as a visitor does, at a phone width and at a desktop width (browser_resize, browser_navigate, browser_take_screenshot), read the console and the requests (browser_console_messages, browser_network_requests), and use the page's main function once. " +
		"Copy two screenshots into /outbox/evidence/ and attach them with attach_evidence kind screenshot and that path. " +
		"A console error or a failed request (4xx/5xx) to the site's own files means the page does not work for a visitor: report bug or fail, do not pass.\n")
	return b.String()
}

// normPage makes two spellings of one page equal: host, path without a trailing slash, query.
func normPage(raw string) (host, key string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", ""
	}
	p := strings.TrimRight(u.Path, "/")
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return strings.ToLower(u.Hostname()), strings.ToLower(u.Hostname()) + p
}

// SameSite says whether a page is on the site's host.
func SameSite(raw, site string) bool { return sameHost(raw, site) }

func sameHost(raw, site string) bool {
	h, _ := normPage(raw)
	s, _ := normPage(site)
	return h != "" && h == s
}

// Settled is a tool call of a run that ended ok; evidence.SettledCalls reads them (the files rule reads the same record).
type Settled = evidence.Settled

// SettledCalls: see evidence.SettledCalls.
func SettledCalls(lines []string) []Settled { return evidence.SettledCalls(lines) }

// Missing returns, in words, what the run has not shown yet (nil: the visitor evidence is complete): two stored screenshot images.
func Missing(ctx context.Context, q Q, runID int64) ([]string, error) {
	var missing []string
	// The screenshots as stored files: an evidence row of this run whose file the importer stored. It stores a screenshot only if its bytes are an image (evidence.Typed), the same fact the gate reads.
	er, err := q.Query(ctx, `SELECT count(DISTINCT e.artifact_id) FILTER (WHERE a.mime = ANY($2)), count(*) FILTER (WHERE e.artifact_id IS NULL AND e.outbox_path IS NOT NULL), coalesce(string_agg(e.body, ' ') FILTER (WHERE e.artifact_id IS NULL AND e.outbox_path IS NULL AND e.body LIKE '%[the file was not imported:%'), '')
		FROM ao.evidence e LEFT JOIN ao.artifacts a ON a.id=e.artifact_id WHERE e.run_id=$1 AND e.kind='screenshot'`, runID, evidence.Typed["screenshot"].Mimes)
	if err != nil {
		return nil, err
	}
	var images, waiting int
	var refused string
	if er.Next() {
		if err := er.Scan(&images, &waiting, &refused); err != nil {
			er.Close()
			return nil, err
		}
	}
	er.Close()
	if images < 2 {
		why := "attach two screenshots (one per width) with attach_evidence kind screenshot and a path under evidence/ to a real image file"
		if waiting > 0 {
			why += "; " + strconv.Itoa(waiting) + " attached file(s) are not stored yet, so call submit_result again in a few seconds"
		}
		if refused != "" {
			why += "; " + refused
		}
		missing = append(missing, fmt.Sprintf("%d stored screenshot image(s), 2 needed: %s", images, why))
	}
	return missing, nil
}
