package deputy_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// longChange makes the card's published record 40,000 bytes and more, with accents and one line longer than a part; tail is put after it.
func (f *fixture) longChange(t *testing.T, tail string) string {
	t.Helper()
	body := "diff --git a/x b/x\n" + strings.Repeat("+é\n", 3000) + "+" + strings.Repeat("ő", 9000) + "\n" + strings.Repeat("+line\n", 2000) + "+END" + tail
	if _, err := f.pool.Exec(context.Background(), `UPDATE ao.evidence SET body=$1 WHERE kind='branch_diff'`, body); err != nil {
		t.Fatal(err)
	}
	return body
}

// readPart is the broker's row of the run's get_change call; args is the JSON the agent sent.
func (f *fixture) readPart(t *testing.T, sp contract.WakeSpec, args string, isErr bool) {
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, is_error, args_redacted) VALUES ($1,'deputy_tools','get_change','read',true,CASE WHEN $3 THEN 'error' ELSE 'ok' END,$3,$2)`,
		f.runOf(sp.RunKey), args, isErr); err != nil {
		t.Error(err)
	}
}

// parts reads the whole change through get_change, as the run would.
func (f *fixture) parts(t *testing.T, sp contract.WakeSpec, key string) (out []string) {
	for no, of := 1, 1; no <= of; no++ {
		s, err := f.tools.Call(context.Background(), f.runOf(sp.RunKey), "get_change", fmt.Sprintf(`{"card":"%s","part":%d}`, key, no))
		if err != nil {
			t.Error(err)
			return
		}
		head, body, _ := strings.Cut(s, "\n")
		words := strings.Fields(head) // part N of M
		if len(words) != 4 || words[1] != strconv.Itoa(no) {
			t.Errorf("head %q", head)
			return
		}
		of, _ = strconv.Atoi(words[3])
		out = append(out, body)
	}
	return out
}

func TestACheckRunReadsALongChangeWholeInParts(t *testing.T) {
	f := newFixture(t)
	key := f.key()
	body := f.longChange(t, "")
	if len(body) < 40000 {
		t.Fatalf("the change is only %d bytes", len(body))
	}
	var got []string
	var card string
	var refused []error
	f.agent.onStart = func(sp contract.WakeSpec) {
		run := f.runOf(sp.RunKey)
		card, _ = f.tools.Call(context.Background(), run, "get_card", `{"card":"`+key+`"}`)
		got = f.parts(t, sp, key)
		for _, no := range []string{"0", "99", "1.5"} {
			_, err := f.tools.Call(context.Background(), run, "get_change", `{"card":"`+key+`","part":`+no+`}`)
			refused = append(refused, err)
		}
		if _, err := f.tools.Call(context.Background(), run, "get_change", `{"card":"`+key+`","part":2.0}`); err != nil {
			t.Errorf("part 2.0: %v", err)
		}
		f.submit(sp, "fail")
	}
	f.checks.Tick(context.Background())
	f.checks.Wait()
	if strings.Join(got, "") != body {
		t.Errorf("the %d parts do not join to the record", len(got))
	}
	for i, p := range got {
		if len(p) > 12000 {
			t.Errorf("part %d is %d bytes", i+1, len(p))
		}
	}
	for i, err := range refused {
		if err == nil {
			t.Errorf("a part that is none was served (%d)", i)
		}
	}
	if !strings.Contains(card, "get_change") {
		t.Errorf("get_card does not say how to read the rest")
	}
}

func TestAFilesPassOnALongChangeNeedsEveryPart(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.longChange(t, "")
	n := 0
	f.agent.onStart = func(sp contract.WakeSpec) { n = len(f.parts(t, sp, key)); f.submit(sp, "fail") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	if n < 4 {
		t.Fatalf("%d parts", n)
	}
	// a new attempt each time: the run reads get_card and every part but the second, then what `second` does instead of it
	attempt := func(second func(sp contract.WakeSpec, args string)) (string, string) {
		f.agent.onStart = func(sp contract.WakeSpec) {
			f.read(t, sp, key)
			for no := 1; no <= n; no++ {
				args := fmt.Sprintf(`{"card":"%s","part":%d}`, key, no)
				if no == 2 {
					second(sp, args)
				} else {
					f.readPart(t, sp, args, false)
				}
			}
			f.submit(sp, "pass")
		}
		f.checks.Queue(ctx, key, f.owner())
		f.checks.Tick(ctx)
		f.checks.Wait()
		v, sum, _ := f.latest(key)
		return v, sum
	}
	missing := fmt.Sprintf("did not read part 2 of %d", n)
	for name, second := range map[string]func(contract.WakeSpec, string){
		"left out": func(contract.WakeSpec, string) {},
		"an error": func(sp contract.WakeSpec, args string) { f.readPart(t, sp, args, true) },
		"another card": func(sp contract.WakeSpec, _ string) {
			f.readPart(t, sp, `{"card":"`+f.keyOf(99)+`","part":2}`, false)
		},
		"before the record": func(sp contract.WakeSpec, args string) {
			f.readPart(t, sp, args, false)
			f.exec(t, `UPDATE ao.tool_calls SET at=now()-interval '1 hour' WHERE tool='get_change' AND args_redacted->>'part'='2'`)
		},
	} {
		if v, sum := attempt(second); v != "cannot_check" || !strings.Contains(sum, missing) {
			t.Errorf("part 2 %s: %s %q", name, v, sum)
		}
	}
	if v, sum := attempt(func(sp contract.WakeSpec, _ string) { f.readPart(t, sp, `{"card":"`+key+`","part":2.0}`, false) }); v != "pass" {
		t.Fatalf("every part read: %s %q", v, sum)
	}
}

// The product's own record stops at 200,000 bytes (ops/git/gitsync.sh): reading all of such a record is reading part of the change.
func TestNoPassRestsOnACappedRecord(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.longChange(t, "\n[cut: this record holds the first 200000 bytes of the change; the branch holds all of it]")
	f.agent.onStart = func(sp contract.WakeSpec) { f.read(t, sp, key); f.parts(t, sp, key); f.submit(sp, "pass") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	if v, sum, _ := f.latest(key); v != "cannot_check" || !strings.Contains(sum, "200000") {
		t.Fatalf("a capped record: %s %q", v, sum)
	}
}
