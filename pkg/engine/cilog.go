package engine

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/cut"
)

// What an engineer is given of the failed jobs' logs, all jobs together, and of a reason why one could not be read.
const logLines, logBytes, reasonChars = 100, 8000, 4000

// logWait is how long a log that cannot be read is tried again, from its first failure, before the engineer goes on without it.
const logWait = 2 * time.Minute

// red makes the look a red one and fetches the failed jobs' logs. Why one could not be read is kept in l.unread, and the app's log gets it whole.
func (e *eng) red(ctx context.Context, slug, cardKey string, l *ciLook) {
	l.kind = lookRed
	said := func(why string) string {
		why = cut.Short(why, reasonChars)
		if why != l.unread {
			log.Printf("engine: %s: the CI log of %.12s could not be read: %s", cardKey, l.ci.SHA, why)
		}
		l.unread = why
		return why
	}
	if err := e.callConnector(ctx, slug, "ci_log", map[string]any{"card": cardKey, "sha": l.ci.SHA}, &l.log); err != nil {
		why := said(err.Error())
		l.log = connector.CILog{}
		for _, r := range l.ci.Runs {
			if r.State == "failure" {
				l.log.Jobs = append(l.log.Jobs, connector.CIJob{Name: r.Workflow, URL: r.URL, Unread: why})
			}
		}
		if len(l.log.Jobs) == 0 {
			l.log.Jobs = []connector.CIJob{{Name: "CI", URL: l.ci.URL, Unread: why}}
		}
		return
	}
	for i, j := range l.log.Jobs {
		if j.Unread != "" {
			l.log.Jobs[i].Unread = said(j.Unread)
		}
	}
}

// awaitLog reports whether a log that cannot be read is still to be waited for. The first failure's time is kept with the waiting step's effect, so a restart does not start it again.
func (e *eng) awaitLog(x Tx, key, sha string) (wait bool) {
	x.Q1(`UPDATE ao.effects SET output=coalesce(output,'{}') || CASE WHEN output->>'unread_sha'=$2 THEN '{}'::jsonb ELSE jsonb_build_object('unread_sha',$2::text,'unread_since',now()) END
		WHERE key=$1 RETURNING now() - (output->>'unread_since')::timestamptz < $3::interval`, []any{key, sha, secs(logWait)}, &wait)
	return wait
}

// redBody is the evidence of a red CI: every failed job by name and link, each with the end of its log or why there is none.
func redBody(l ciLook) string {
	jobs := l.log.Jobs
	if len(jobs) == 0 { // a connector that answers check, url and log alone
		jobs = []connector.CIJob{{Name: l.log.Check, URL: l.log.URL, Log: l.log.Log}}
	}
	logs := make([]string, len(jobs))
	for i, j := range jobs {
		logs[i] = j.Log
	}
	tails := shareLogs(logs)
	var b strings.Builder
	fmt.Fprintf(&b, "Commit: %s\n\n%s%s\n", l.ci.SHA, l.ci.runs(), l.ci.Detail)
	said := map[string]bool{}
	for i, j := range jobs {
		fmt.Fprintf(&b, "\nFailing check: %s\nLink: %s\n", j.Name, cmp.Or(j.URL, l.ci.URL))
		switch {
		case tails[i] != "":
			fmt.Fprintf(&b, "The end of this job's log:\n%s\n", tails[i])
		case j.Unread != "" && said[j.Unread]:
			b.WriteString("Its log could not be read, for the same reason as above.\n")
		case j.Unread != "":
			said[j.Unread] = true
			fmt.Fprintf(&b, "Its log could not be read: %s\n", j.Unread)
		case j.Note != "":
			b.WriteString(j.Note + "\n")
		case strings.TrimSpace(j.Log) != "":
			b.WriteString("Its log does not fit beside the others: open the link.\n")
		default:
			b.WriteString("This job posts no log.\n")
		}
	}
	return b.String()
}

// shareLogs keeps the end of each log within logLines lines and logBytes bytes together. The short ones go first and what they leave is shared by the longer ones.
func shareLogs(logs []string) []string {
	out, order := make([]string, len(logs)), []int{}
	for i, s := range logs {
		// no NUL (the database takes none) and no terminal escapes
		s = strings.ToValidUTF8(ansiRe.ReplaceAllString(strings.ReplaceAll(s, "\x00", ""), ""), "�")
		if out[i] = strings.TrimRight(strings.ReplaceAll(s, "\r", ""), "\n"); out[i] != "" {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(len(out[a]), len(out[b])) })
	lines, bytes := logLines, logBytes
	for n, i := range order {
		left := len(order) - n
		out[i] = tailOf(out[i], lines/left, bytes/left)
		if out[i] != "" {
			lines, bytes = lines-strings.Count(out[i], "\n")-1, bytes-len(out[i])
		}
	}
	return out
}

// tailOf is the last lines of s, at most bytes long.
func tailOf(s string, lines, bytes int) string {
	if lines == 0 || bytes == 0 {
		return ""
	}
	all := strings.Split(s, "\n")
	s = strings.Join(all[max(len(all)-lines, 0):], "\n")
	if len(s) > bytes {
		s = strings.ToValidUTF8(s[len(s)-bytes:], "")
	}
	return s
}
