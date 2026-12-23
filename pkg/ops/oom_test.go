package ops

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Real lines of the box (kernel 7.0, 2026-12-22, the container id shortened): a kill at a container's own limit.
const (
	ctr          = "/user.slice/user-2008.slice/user@2008.service/user.slice/libpod-77513868.scope"
	containerCut = "oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=" + ctr + ",task_memcg=" + ctr + ",task=bash,pid=1028749,uid=2008"
	containerEnd = "Memory cgroup out of memory: Killed process 1028749 (bash) total-vm:264020kB, anon-rss:260276kB, file-rss:2904kB, shmem-rss:0kB, UID:2008 pgtables:560kB oom_score_adj:0"
)

// The whole box and a unit's limit were not seen on the box: these follow the real lines and the kernel's mm/oom_kill.c.
func boxKill(taskCgroup string) []string {
	return []string{"oom-kill:constraint=CONSTRAINT_NONE,nodemask=(null),cpuset=/,mems_allowed=0,global_oom,task_memcg=" + taskCgroup + ",task=ao,pid=42,uid=2001",
		"Out of memory: Killed process 42 (ao) total-vm:9kB, anon-rss:8kB, file-rss:0kB, shmem-rss:0kB, UID:2001 pgtables:1kB oom_score_adj:0"}
}

func limitKill(limit, taskCgroup string) []string {
	return []string{"oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=" + limit + ",task_memcg=" + taskCgroup + ",task=node,pid=7,uid=2001",
		"Memory cgroup out of memory: Killed process 7 (node) total-vm:9kB, anon-rss:8kB, file-rss:0kB, shmem-rss:0kB, UID:2001 pgtables:1kB oom_score_adj:0"}
}

// oomBox is a box whose counter and journal a test moves: kill adds kernel lines and counts that many kills.
type oomBox struct {
	t     *testing.T
	now   time.Time
	kills int
	lines []string // the journal; the cursor is a line's index
	err   error    // the journal's answer instead of lines
	out   string
	hang  bool
	cause Cause
}

func newOOMBox(t *testing.T) *oomBox {
	b := &oomBox{t: t, now: t0, lines: []string{"boot"}}
	b.cause = HostMemory{Meminfo: func() ([]byte, error) { return meminfo(8000000, 4000000), nil },
		Vmstat:  func() ([]byte, error) { return []byte("oom_kill " + strconv.Itoa(b.kills) + "\n"), nil },
		Journal: b.journal, Now: func() time.Time { return b.now }}.Cause()
	sig(t, b.cause) // the baseline
	return b
}

func (b *oomBox) journal(ctx context.Context, args []string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		b.t.Error("a journal read without its own time limit")
	}
	if b.hang {
		<-ctx.Done() // the journal does not answer: only its own limit ends this
		return nil, ctx.Err()
	}
	if b.err != nil || b.out != "" {
		return []byte(b.out), b.err
	}
	all := strings.Join(args, " ")
	from := len(b.lines) - 1
	if _, v, ok := strings.Cut(all, "--after-cursor="); ok {
		n, _ := strconv.Atoi(strings.Fields(v)[0])
		from = n + 1
	}
	if from >= len(b.lines) {
		return []byte("-- No entries --\n"), errors.New("exit status 1")
	}
	return []byte(strings.Join(b.lines[from:], "\n") + "\n-- cursor: " + strconv.Itoa(len(b.lines)-1) + "\n"), nil
}

func (b *oomBox) kill(n int, lines ...string) Signal {
	b.kills += n
	b.lines = append(b.lines, lines...)
	b.now = b.now.Add(time.Minute)
	return b.look()
}

// look is one round; host.memory comes back whatever the journal does.
func (b *oomBox) look() Signal {
	m := sig(b.t, b.cause)
	if m["host.memory"].Key == "" || m["host.oom"].Key == "" {
		b.t.Fatalf("a signal is missing: %+v", m)
	}
	return m["host.oom"]
}

func TestOOMKillAtAContainersLimitIsSilent(t *testing.T) {
	b := newOOMBox(t)
	for i := range 2 {
		if s := b.kill(1, "bash invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL), order=0, oom_score_adj=0", containerCut, containerEnd); s.Firing {
			t.Fatalf("kill %d: %q", i+1, s.Text)
		}
	}
}

func TestOOMKillsThatRaiseTheAlert(t *testing.T) {
	unit := "/system.slice/ao.service"
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"the whole box": {boxKill(unit), `"ao" in ao.service, the box was out of memory`},
		"the whole box, the victim in a container": {boxKill(ctr), `"ao" in libpod-77513868.scope, the box was out of memory`},
		"a unit's own limit":                       {limitKill(unit, unit), `"node" at the limit of ao.service`},
		"a unit's limit, the victim in a container": {limitKill("/system.slice/forgejo-runner.service", "/system.slice/forgejo-runner.service/libpod-ab12.scope"),
			`"node" at the limit of forgejo-runner.service`},
		"libpod inside the path only":  {limitKill("/x.slice/libpod-ab12.scope/inner.service", unit), "at the limit of inner.service"},
		"conmon's scope":               {limitKill("/user.slice/libpod-conmon-ab12.scope", unit), "at the limit of libpod-conmon-ab12.scope"},
		"a kill line with no summary":  {[]string{containerEnd}, "does not say which limit"},
		"a summary in another wording": {[]string{"oom-kill: something else", containerEnd}, "does not say which limit"},
		"a container and the box":      {append([]string{containerCut, containerEnd}, boxKill(unit)...), "the box was out of memory"},
	} {
		b := newOOMBox(t)
		n := 1
		if name == "a container and the box" {
			n = 2
		}
		if s := b.kill(n, c.lines...); !s.Firing || !strings.Contains(s.Text, c.want) || !strings.Contains(s.Text, "journalctl -k -g oom") {
			t.Errorf("%s: firing %v, %q, want %q", name, s.Firing, s.Text, c.want)
		}
	}
}

func TestOOMAlertsWhenTheJournalCannotExplain(t *testing.T) {
	for name, c := range map[string]struct {
		set   func(b *oomBox)
		lines []string
		want  string
	}{
		"no match": {func(*oomBox) {}, nil, "does not show every kill"},
		"too few":  {func(*oomBox) {}, []string{containerCut, containerEnd}, "does not show every kill"},
		"no rights": {func(b *oomBox) {
			b.out = "Hint: You are currently not seeing messages from other users and the system.\n"
		}, nil, "no right to read"},
		"timeout":       {func(b *oomBox) { b.hang = true }, nil, "did not answer in time"},
		"no journalctl": {func(b *oomBox) { b.err = errors.New("executable file not found") }, nil, "could not be read"},
	} {
		b := newOOMBox(t)
		c.set(b)
		if s := b.kill(2, c.lines...); !s.Firing || !strings.Contains(s.Text, c.want) || !strings.Contains(s.Text, "(2 since boot)") {
			t.Errorf("%s: firing %v, %q, want %q", name, s.Firing, s.Text, c.want)
		}
	}
}

func TestOOMContainerKillLeavesARealKillsHourAlone(t *testing.T) {
	b := newOOMBox(t)
	real := b.kill(1, boxKill("/system.slice/ao.service")...)
	start := b.now
	b.now = start.Add(30 * time.Minute)
	if s := b.kill(1, containerCut, containerEnd); !s.Firing || s.Text != real.Text {
		t.Errorf("a container's kill changed the alert: firing %v, %q, was %q", s.Firing, s.Text, real.Text)
	}
	b.now = start.Add(OOMHold)
	if s := b.look(); s.Firing {
		t.Errorf("a container's kill extended the hour: %q", s.Text)
	}
}

// The journal and the counter are read one after the other: a line that is there before its count is judged once, and not missed when the count arrives.
func TestOOMLineAheadOfTheCounter(t *testing.T) {
	b := newOOMBox(t)
	if s := b.kill(1, containerCut, containerEnd, containerCut, containerEnd); s.Firing {
		t.Fatalf("two container kills, one counted: %q", s.Text)
	}
	if s := b.kill(1); s.Firing {
		t.Fatalf("the count of a judged line: %q", s.Text)
	}
	if s := b.kill(1); !s.Firing {
		t.Error("a kill with no line was silent")
	}
}

// After a failed read the old lines are not used again, and the next round without a kill takes a new place.
func TestOOMAfterAFailedReadStartsAgain(t *testing.T) {
	b := newOOMBox(t)
	b.err = errors.New("broken")
	b.kill(1, containerCut, containerEnd)
	b.err = nil
	b.now = b.now.Add(2 * OOMHold)
	if s := b.look(); s.Firing {
		t.Fatalf("still firing: %q", s.Text)
	}
	if s := b.kill(1); !s.Firing {
		t.Error("an old line explained a new kill")
	}
	b.look()
	b.now = b.now.Add(2 * OOMHold)
	if s := b.kill(1, containerCut, containerEnd); s.Firing {
		t.Errorf("a container's kill after the journal came back: %q", s.Text)
	}
}
