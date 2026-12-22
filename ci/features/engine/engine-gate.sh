#!/usr/bin/env bash
# EG: the Engine gate (backlog "Engine gate", design 4.10). The proof that card movement and gates hold, kept as a permanent gate.
#   short form (ci/run.sh EG, every commit):  CI_FORM unset      about 5 minutes
#   full form  (ci/run-all, nightly):         CI_FORM=full       the walk's 100,000 steps, every mutant, the move table with all eight senders, the chaos smoke and the plants
# (a step name makes its log file name, slashes turned into underscores: with a slash in it the log could not be opened and the step failed without running; it did, for the full mutation run)
# NOT in either form: the 4 h soak (ci/engine/chaos.sh 4h --floor 20 --detach: it must not hold ci.lock) and the 50-run flake rule (ci/engine/flake.sh): both are run by hand
# on the revision the gate exits on, and by the nightly at a small N.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
FORM=${CI_FORM:-short}; export CI_FORM=$FORM
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null
LOG=/srv/ao_ci/data/eg; mkdir -p $LOG
t() { local name=$1; shift; local f="$LOG/last-${name//\//_}.log"; if "$@" > "$f" 2>&1; then pass "$name ($(grep -E '^(ok|PASS)' "$f" | head -n 1 | cut -c1-100))"; else fail "$name"; grep -E 'FAIL|WALK FAILED|REPLAY|broken|mismatch|rule' "$f" | head -n 12 | sed 's/^/      /'; fi; }
# EG1 (invariants) and EG2 (the move table) are tests of ./ci/engine/gate that fast runs (go test ./...): not run twice in the short form. The full form runs the move table with all eight senders (CI_FORM=full is read by the test).
if [ "$FORM" = full ]; then
  t "EG2 move table, all senders: every cell against the independent rules" go test -timeout 30m -v -run 'TestMoveTable' ./ci/engine/gate
  grep -h "MOVE TABLE" $LOG/last-EG2*.log 2>/dev/null | head -n 1 | cut -c1-300 | sed 's/^ */      /'
fi
if [ "$FORM" = full ]; then STEPS=100000; else STEPS=3000; fi
t "EG3 random walk: $STEPS steps against the reference model, every invariant after each step" env WALK_STEPS=$STEPS WALK_EPISODE_STEPS=1000 WALK_SEED=$(date +%j) go test -count=1 -timeout 3h -v -run 'TestWalk$' ./ci/engine/gate
grep -h "WALK: \|GAPS" $LOG/last-EG3*.log 2>/dev/null | head -n 2 | sed 's/^ */      /'
if [ "$FORM" = full ]; then
  t "EG5 mutation: every mutant of the engine and the graph is killed" python3 ci/engine/mutate.py -j 3
else
  t "EG5 mutation (a sample of 6 mutants; the full set runs nightly)" python3 ci/engine/mutate.py -j 3 --sample 14
fi
if [ "$FORM" = full ]; then
  t "EG4 chaos smoke (10 min)" ci/engine/chaos.sh 10m --scale 12
  t "EG4 plants: a planted defect in each check makes the soak fail" ci/engine/chaos-plants.sh
else
  t "EG4 chaos smoke (60 s)" ci/engine/chaos.sh 60s --scale 40 --tag eg-short
fi
t "EG4 leftovers: a soak clears its own tag's orphan engines and refuses a live one" ci/engine/leftovers-test.sh
finish
