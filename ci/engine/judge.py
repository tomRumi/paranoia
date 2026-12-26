# The one judge of a mutant run, for both mutation tables (ci/engine/mutate.py: the engine; ci/broker/mutants.py: the secret rules). A mutant is KILLED only when a named test FAILED:
# `go test` printed `--- FAIL`, or the walk printed WALK FAILED, or a test panicked. Everything else that makes `go test` exit non-zero says nothing about the mutant: a timeout (a slow box
# looked like a kill: the gate package took 893 s beside another run), a build that does not compile, a database that is down, a missing tool. Such a run is UNDECIDED: it is run again once
# (alone: mutants.py runs one at a time; mutate.py runs its undecided ones after the pool, one at a time) and, if it is still not a verdict, reported in words and RED, never as a kill.
# The markers are the infrastructure's own wording: a bare 'AO_TEST_DSN' also appears in an assertion that lists the environment (connector-keeps-the-brokers-environment was undecided for it).
# (verification review 2026-11-11, A2; backlog: "a suite that didn't run isn't a kill".)
NOT_A_VERDICT = ('[build failed]', '[setup failed]', 'AO_TEST_DSN is not set', 'connection refused', 'No space left', 'the database system', 'no such file or directory', 'too many clients',
                 'could not connect', 'failed to connect', 'server closed the connection', 'terminating connection', 'sorry, too many')

def verdict(rc, out):
    """'pass' (exit 0), 'fail' (a test failed) or 'undecided' (non-zero, but no test failed: see above)."""
    if rc == 0:
        return 'pass'
    if rc == 124 or any(x in out for x in NOT_A_VERDICT):
        return 'undecided'
    if 'TestWalk ran out of time' in out:   # the walk stopped itself: its own FAIL line is no verdict, any other failure still is
        out = out.replace('--- FAIL: TestWalk ', '')
    if '--- FAIL' in out or 'WALK FAILED' in out or ('panic:' in out and 'panic: test timed out' not in out):
        return 'fail'
    return 'undecided'

def decide(run, again=True):
    """run() -> (rc, out). Returns (verdict, rc, out); an undecided run is run once more when `again`."""
    rc, out = run()
    v = verdict(rc, out)
    if v == 'undecided' and again:
        rc, out = run()
        v = verdict(rc, out)
    return v, rc, out

def why(rc, out):
    """An undecided run, in words."""
    if rc == 124 or 'panic: test timed out' in out or 'TestWalk ran out of time' in out:
        return 'timed out'
    if '[build failed]' in out or 'build failed' in out:
        return 'the build failed'
    last = out.strip().splitlines()[-1] if out.strip() else ''
    return f'no test ran to a verdict (rc {rc}): {last[:100]}'
