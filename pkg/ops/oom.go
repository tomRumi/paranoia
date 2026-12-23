package ops

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The kernel's counter of out-of-memory kills is one for the whole box, also for a kill at a container's own limit. So the counter is only the trigger, and the kernel's lines in
// the journal say which kill it was. Only a kill at a container's limit is silent; whatever cannot be read or recognised raises the alert.

const (
	journalLimit = 5 * time.Second // one journalctl; two reads, the wait and a new cursor stay under the Watch's 20 s
	journalLag   = time.Second     // the wait before the second read, when the journal is behind the counter
)

var (
	// oom_memcg is the cgroup whose limit was hit (none when the box ran out); task_memcg is where the killed process was.
	oomSummary = regexp.MustCompile(`^oom-kill:constraint=(\w+),.*?(?:,oom_memcg=([^,]*))?,task_memcg=([^,]*),task=.*,pid=(\d+),uid=\d+$`)
	oomKilled  = regexp.MustCompile(`Killed process (\d+) \((.*)\)`)
	// A container's own cgroup, at the END of the path: a unit or a cgroup under it that only holds "libpod" somewhere is not one.
	containerScope = regexp.MustCompile(`/libpod-[0-9a-f]+\.scope$`)
)

// oomLog is where the kernel log was read to.
type oomLog struct {
	cursor string // "": no place to read from, so the next kill cannot be explained
	ahead  int64  // kill lines already judged that the counter had not reached yet
}

// mark takes the newest kernel line as the place to read from.
func (l *oomLog) mark(ctx context.Context, h HostMemory) {
	l.cursor, l.ahead = "", 0
	if _, c, err := h.kernelLines(ctx, "-n", "1"); err == nil {
		l.cursor = c
	}
}

// judge explains the counter's growth by the kill lines after the cursor. alert names the kills that are not a container's own limit; why says what the journal did not explain.
func (l *oomLog) judge(ctx context.Context, h HostMemory, grown int64) (alert []string, why string) {
	need := grown - l.ahead
	if l.cursor == "" {
		l.ahead = 0
		return nil, "the kernel log could not be read"
	}
	var lines []string
	var cursor string
	var err error
	for try := 0; ; try++ {
		lines, cursor, err = h.kernelLines(ctx, "--after-cursor="+l.cursor, "--grep=oom-kill:|Killed process")
		if err != nil || try > 0 || countKills(lines) >= need {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(journalLag):
		}
	}
	if err != nil {
		l.cursor, l.ahead = "", 0 // old lines must not explain a later kill
		return nil, "the kernel log could not be read (" + clip(err.Error(), 160) + ")"
	}
	summaries := map[string][]string{}
	var kills int64
	for _, line := range lines {
		if m := oomSummary.FindStringSubmatch(line); m != nil {
			summaries[m[4]] = m
			continue
		}
		k := oomKilled.FindStringSubmatch(line)
		if k == nil {
			continue
		}
		kills++
		s := summaries[k[1]]
		delete(summaries, k[1])
		var name string
		switch {
		case s == nil:
			why = "the kernel log does not say which limit a kill hit"
			name = fmt.Sprintf("%q", clip(k[2], 40))
		case s[1] == "CONSTRAINT_MEMCG" && containerScope.MatchString(s[2]):
			continue
		case s[2] != "":
			name = fmt.Sprintf("%q at the limit of %s", clip(k[2], 40), unitOf(s[2]))
		default:
			name = fmt.Sprintf("%q in %s, the box was out of memory", clip(k[2], 40), unitOf(s[3]))
		}
		if len(alert) < 5 && !slices.Contains(alert, name) {
			alert = append(alert, name)
		}
	}
	if kills < need {
		why = "the kernel log does not show every kill"
		l.cursor, l.ahead = "", 0 // a line that comes late must not explain a later kill
		return alert, why
	}
	l.ahead = kills - need
	if cursor != "" {
		l.cursor = cursor
	}
	return alert, why
}

func countKills(lines []string) (n int64) {
	for _, l := range lines {
		if oomKilled.MatchString(l) {
			n++
		}
	}
	return n
}

// unitOf is the last unit in a cgroup path (the path itself when it holds none).
func unitOf(cgroup string) string {
	parts := strings.Split(cgroup, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if strings.HasSuffix(parts[i], ".service") || strings.HasSuffix(parts[i], ".scope") || strings.HasSuffix(parts[i], ".slice") {
			return clip(parts[i], 100)
		}
	}
	return clip(cgroup, 100)
}

// kernelLines runs journalctl on the kernel's lines. It returns their messages and the cursor of the last one ("" when none matched).
func (h HostMemory) kernelLines(ctx context.Context, args ...string) (lines []string, cursor string, err error) {
	run := h.Journal
	if run == nil {
		run = func(ctx context.Context, a []string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, "journalctl", a...)
			cmd.WaitDelay = time.Second
			return cmd.CombinedOutput()
		}
	}
	c, cancel := context.WithTimeout(ctx, journalLimit)
	defer cancel()
	out, err := run(c, append([]string{"_TRANSPORT=kernel", "-o", "cat", "--show-cursor", "--no-pager"}, args...))
	text := string(out)
	switch {
	case c.Err() != nil:
		return nil, "", errors.New("journalctl did not answer in time")
	case strings.Contains(text, "not seeing messages from other users") || strings.Contains(text, "insufficient permissions") || strings.Contains(text, "No journal files were"):
		return nil, "", errors.New("no right to read the journal")
	// journalctl --grep ends with 1 when no line matches.
	case err != nil && !strings.Contains(text, "-- No entries --"):
		return nil, "", fmt.Errorf("journalctl: %w", err)
	}
	for _, l := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(l, "-- cursor: "); ok {
			cursor = strings.TrimSpace(v)
		} else {
			lines = append(lines, l)
		}
	}
	return lines, cursor, nil
}
