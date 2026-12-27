#!/usr/bin/env python3
# Proof of ci/engine/judge.py, the one judge of both mutation tables: PASS/FAIL lines like the item scripts. Run by ci/harness-proof/P0d-false-green.sh.
import os, re, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from judge import decide, verdict, why
bad = 0
def check(name, ok):
    global bad
    print(('PASS  ' if ok else 'FAIL  ') + name); bad += (not ok)
def seq(*answers):  # a run() that answers in turn and counts its calls
    calls = []
    def run():
        calls.append(1); return answers[min(len(calls), len(answers)) - 1]
    return run, calls

TIMEOUT = (1, 'panic: test timed out after 10m0s\n\trunning tests:\n\t\tTestWalk (10m0s)\nFAIL\texample/ci/engine/gate\t600.012s\nFAIL\n')
BUILD = (1, '# example/pkg/graph\npkg/graph/graph.go:10:2: undefined: x\nFAIL\texample/pkg/graph [build failed]\nFAIL\n')
ASSERT = (1, '--- FAIL: TestMoveTable (0.31s)\n    movetable_test.go:44: the move was accepted\nFAIL\nFAIL\texample/ci/engine/gate\t0.4s\n')
PANIC = (2, '--- FAIL: TestX (0.00s)\npanic: runtime error: index out of range [recovered]\nFAIL\n')

run, n = seq(TIMEOUT); v, _, _ = decide(run)
check('a mutant that only times out is not killed: undecided after one re-run (2 runs)', v == 'undecided' and len(n) == 2)
run, n = seq((124, 'timeout')); v, _, _ = decide(run)
check('a stage the script itself gave up on (rc 124) is undecided', v == 'undecided')
run, n = seq(BUILD); v, _, _ = decide(run)
check('a mutant that breaks the build is not a kill (BITES): undecided after one re-run', v == 'undecided' and len(n) == 2)
ENVLIST = (1, '--- FAIL: TestSecretsReachOnlyTheConnectorProcess (0.28s)\n    connector_test.go:216: the caller\'s environment reached the connector: "env: AO_REQUIRE_DB,AO_TEST_DSN,PATH"\nFAIL\n')
run, n = seq(ENVLIST); v, _, _ = decide(run)
check('an assertion that merely lists AO_TEST_DSN among the environment is a kill (found by M6.1)', v == 'fail' and len(n) == 1)
run, n = seq((1, '--- FAIL: TestX\n    dbtest.go:27: AO_TEST_DSN is not set, and the database is required here (ci/offbox/test.sh brings one; AO_ALLOW_NO_DB=1 skips the database tests)\nFAIL\n')); v, _, _ = decide(run, again=False)
check('a database test that cannot find its DSN is not a kill', v == 'undecided')
run, n = seq((1, 'psql: error: connection refused\nFAIL\n')); v, _, _ = decide(run)
check('a database that is down is not a kill', v == 'undecided')
run, n = seq(ASSERT); v, _, _ = decide(run)
check('a named test that fails on an assertion is a kill, decided at once (1 run)', v == 'fail' and len(n) == 1)
run, n = seq(PANIC); v, _, _ = decide(run)
check('a test that panics is a kill', v == 'fail' and len(n) == 1)
run, n = seq(TIMEOUT, ASSERT); v, _, _ = decide(run)
check('a timeout that fails on the re-run is a kill', v == 'fail' and len(n) == 2)
run, n = seq(TIMEOUT, (0, 'ok\n')); v, _, _ = decide(run)
check('a timeout that passes on the re-run is a survivor, not a kill', v == 'pass' and len(n) == 2)
run, n = seq((0, 'ok\n')); v, _, _ = decide(run)
check('exit 0 is a pass, run once', v == 'pass' and len(n) == 1)
run, n = seq(TIMEOUT); v, _, _ = decide(run, again=False)
check('again=False (mutate.py pool): undecided, run once, the caller re-runs it alone', v == 'undecided' and len(n) == 1)
check('an earlier failed test and then a timeout is still a kill (a test did fail)', verdict(1, '--- FAIL: TestA (1s)\npanic: test timed out after 10m0s\n') == 'fail')
OUT = '--- FAIL: TestWalk (599.00s)\n    walk_test.go:1: TestWalk ran out of time after 2000 of 3000 steps, nothing wrong found up to here\nFAIL\n'
run, n = seq((1, OUT)); v, rc, out = decide(run)
check('a walk that stopped itself for lack of time is undecided, after one re-run, and says timed out', v == 'undecided' and len(n) == 2 and why(rc, out) == 'timed out')
# the walk's episodes are subtests: only TestWalk itself may fail for lack of time, or its FAIL line would not be the one the judge drops
EPISODES = ('=== RUN   TestWalk/episodes/0\n    walk_test.go:1: TestWalk ran out of time after 2000 of 3000 steps, nothing wrong found up to here\n'
            '--- FAIL: TestWalk (599.00s)\n    --- PASS: TestWalk/episodes (598.00s)\n        --- PASS: TestWalk/episodes/0 (598.00s)\nFAIL\n')
check('a walk of subtests that ran out of time is undecided', verdict(1, EPISODES) == 'undecided')
check('a walk of subtests whose episode failed is a kill', verdict(1, EPISODES.replace('--- PASS: TestWalk/episodes/0', '--- FAIL: TestWalk/episodes/0')) == 'fail')
check('a walk out of time and another failed test is a kill', verdict(1, OUT + ASSERT[1]) == 'fail')
check('a walk that found a difference is a kill, also with time short', verdict(1, 'WALK FAILED in episode 0\n' + OUT) == 'fail')
check('a plain walk failure is a kill', verdict(1, '--- FAIL: TestWalk (1.00s)\nFAIL\n') == 'fail')
# both tables use this judge and keep no judge of their own
here = os.path.dirname(os.path.abspath(__file__))
for f in ('mutate.py', os.path.join('..', 'broker', 'mutants.py')):
    src = open(os.path.join(here, f)).read()
    check(f + ' judges through judge.decide / judge.verdict and has no judge of its own',
          re.search(r'^from judge import', src, re.M) is not None and 'def ran_and_failed' not in src and 'NOT_A_VERDICT =' not in src)
sys.exit(1 if bad else 0)
