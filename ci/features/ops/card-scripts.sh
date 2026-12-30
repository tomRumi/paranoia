#!/usr/bin/env bash
# ops-backend, a card's own test scripts before the review (PAR-279). Two halves, per change.
# The job's command, `ci/merge-gates.sh scripts`, on a scratch repository with the real selector, chain and suite runner and a lock of its own: what a red script leaves at the end of the log, and that a
# script runs there as the release's full test runs it (a signal a login would deliver is ignored).
# The workflow file, on a scratch Forgejo with Actions and no runner (its own port, database and repositories, removed at the end): which pushes to a request into next get a run.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
SRC=$PWD; T=$(mktemp -d "${AO_CI_DATA:-/srv/ao_ci/data}"/cardscripts.XXXXXX); fpid=
cleanup() { [ -z "$fpid" ] || { kill "$fpid" 2>/dev/null; wait "$fpid" 2>/dev/null; }; chmod -R u+w "$T" 2>/dev/null; rm -rf "$T"; }; trap cleanup EXIT
echo "runner user: $(id -un)"

# ---------- the job's command
R=$T/job; mkdir -p $R/cmd/x $R/ci/engine/engd $R/ci/features/demo "$T/work" "$T/data"
( unset $(git rev-parse --local-env-vars); git init -q -b main $R )
g() { git -C $R -c user.name=scratch -c user.email=s@x.y "$@"; }
printf 'module scratch\n\ngo 1.21\n' > $R/go.mod
printf 'package main\n\nfunc main() {}\n' | tee $R/cmd/x/main.go > $R/ci/engine/engd/main.go
cp ci/merge-gates.sh ci/chain.sh ci/lock.sh ci/lib.sh ci/rm.sh ci/liveguard.sh ci/owner.sh $R/ci/; cp ci/features/features.py ci/features/run.sh $R/ci/features/
printf '#!/bin/sh\nexit 0\n' > $R/ci/stack; chmod +x $R/ci/stack
printf 'not_code:\nfeatures:\n  demo:\n    backend:\n      change:\n        - ci/features/demo/unset.sh\n        - ci/features/demo/noend.sh\n        - ci/features/demo/ok.sh\n        - ci/features/demo/long.sh\n        - ci/features/demo/int.sh\n' > $R/ci/features.yaml
echo bin/ > $R/.gitignore
g add -A; g commit -q -m base
script() { mkdir -p $R/ci/features/demo; { echo '#!/usr/bin/env bash'; echo 'set -uo pipefail'; cat; } > "$R/ci/features/demo/$1.sh"; chmod +x "$R/ci/features/demo/$1.sh"; }
# job BRANCH : the job's command on that branch of the scratch repository, its output in $T/BRANCH.log. INT starts at its default, as for a job of the runner: whatever ignores it below is the chain's.
job() { ( unset $(git rev-parse --local-env-vars); g checkout -q "$1" && cd $R && env --default-signal=INT MERGE_GATES_WORK="$T/work" MERGE_GATES_BASE=main AO_CI_DATA="$T/data" CI_LOCK_FILE="$T/lock" bash ci/merge-gates.sh scripts ) > "$T/$1.log" 2>&1; }
posted() { tail -n 200 "$1" | tail -c 10000 | tail -n 100 | tail -c 8000; }   # what ci/cardlog posts, then what the connector keeps of it
shown() { sed 's/^/      | /' "$1"; }   # indented: a PART or NOT RUN line of the scratch run is not one of this run

g checkout -q -b red
script unset <<'S'
echo "UNSET-BEFORE the fault"
echo "$NOBODY_SETS_THIS"
echo "ITEM RESULT: ALL PASS"
S
script noend <<'S'
printf 'NOEND-LAST words with no newline'; exit 1
S
script ok <<'S'
echo "GREEN-OUTPUT of a script that passes"; echo "ITEM RESULT: ALL PASS"
S
script long <<'S'
for i in $(seq 120); do echo "LONG line $i of a second red script, padded so that its output alone would fill what the card is shown ................"; done
echo "ITEM RESULT: 1 FAILED"; exit 1
S
g add -A; g commit -q -m red
job red; rc=$?
shown "$T/red.log"
[ $rc != 0 ] && pass "a red script makes the job's command exit $rc" || fail "the job's command exited 0 with three red scripts"
p=$(posted "$T/red.log")
for want in 'not green: ci/features/demo/unset.sh' 'UNSET-BEFORE the fault' 'NOBODY_SETS_THIS: unbound variable' 'not green: ci/features/demo/noend.sh' 'NOEND-LAST words' 'not green: ci/features/demo/long.sh' 'LONG line 120 '; do
  grep -qF -- "$want" <<<"$p" && pass "the posted end of the red log holds: $want" || fail "the posted end of the red log lacks: $want"
done

g checkout -q main; g checkout -q -b green
script ok <<'S'
echo "GREEN-OUTPUT of a script that passes"; echo "ITEM RESULT: ALL PASS"
S
g add -A; g commit -q -m green
job green; rc=$?
shown "$T/green.log"
[ $rc = 0 ] && grep -qF 'GREEN-OUTPUT of a script that passes' "$T/green.log" && pass "a green run shows the script's own output" || fail "green run: exit $rc, or without the script's output"

g checkout -q main; g checkout -q -b int
# the fault of PAR-220: a suite runs in the background of the release's full test, where INT stays ignored
script int <<'S'
d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
setsid -f bash -c 'echo $$ > "$1/pid"; exec sleep 30' _ "$d"
for _ in $(seq 50); do [ -s "$d/pid" ] && break; sleep 0.1; done
p=$(cat "$d/pid"); kill -INT "$p"; sleep 1
if [ -e "/proc/$p/stat" ] && ! grep -q ') Z ' "/proc/$p/stat"; then kill -KILL "$p"; echo "FAIL  INT did not stop the background process"; echo "ITEM RESULT: 1 FAILED"; exit 1; fi
echo "ITEM RESULT: ALL PASS"
S
g add -A; g commit -q -m int
out=$(cd $R && env --default-signal=INT ci/features/demo/int.sh 2>&1)
grep -qx 'ITEM RESULT: ALL PASS' <<<"$out" && pass "the planted script is green started from a shell" || fail "the planted script from a shell: $out"
job int; rc=$?
shown "$T/int.log"
[ $rc != 0 ] && grep -qF 'FAIL  INT did not stop the background process' "$T/int.log" && pass "the same script is red in the job's command: INT is ignored there, as in the release's full test" || fail "the planted INT script in the job's command: exit $rc"
[ -z "$(ls -A "$T/work")" ] && pass "the three runs left nothing in the work directory" || fail "left in the work directory: $(ls -A "$T/work")"

# ---------- the workflow file on a real Forgejo: which requests get a run
FJ=/usr/local/bin/forgejo; PW='Scratch-pw-0123456789'
[ -x $FJ ] || { fail "no $FJ (ops/forgejo/install.sh)"; finish; exit 1; }
PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'); U=http://127.0.0.1:$PORT
mkdir -p "$T/fj/data" "$T/fj/repos"
cat > "$T/fj/app.ini" <<CONF
APP_NAME = scratch
RUN_MODE = prod
WORK_PATH = $T/fj
[server]
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $PORT
ROOT_URL = $U/
DISABLE_SSH = true
OFFLINE_MODE = true
[database]
DB_TYPE = sqlite3
PATH = $T/fj/data/f.db
[repository]
ROOT = $T/fj/repos
[security]
INSTALL_LOCK = true
SECRET_KEY = $(openssl rand -hex 16)
INTERNAL_TOKEN = $($FJ generate secret INTERNAL_TOKEN)
[actions]
ENABLED = true
[service]
DISABLE_REGISTRATION = true
[log]
MODE = console
LEVEL = Error
CONF
F="$FJ --config $T/fj/app.ini --work-path $T/fj"
$F web > "$T/web.log" 2>&1 < /dev/null & fpid=$!
for _ in $(seq 60); do curl -fsS -m 2 -o /dev/null $U/api/v1/version 2>/dev/null && break; sleep 1; done
$F admin user create --admin --username scratch --password "$PW" --email a@x.y --must-change-password=false >"$T/user.log" 2>&1 || { fail "scratch Forgejo: user: $(tail -n 2 "$T/user.log" | cut -c1-200)"; finish; exit 1; }
api() { curl -s -u "scratch:$PW" -H 'Content-Type: application/json' -X "$1" ${3:+-d "$3"} "$U/api/v1$2"; }
api POST /user/repos '{"name":"r","default_branch":"main"}' >/dev/null
( unset $(git rev-parse --local-env-vars); git init -q -b main "$T/co" )
c() { git -C "$T/co" -c user.name=scratch -c user.email=s@x.y "$@"; }
push() { c -c "http.extraHeader=Authorization: Basic $(printf 'scratch:%s' "$PW" | base64 -w0)" push -q $U/scratch/r.git "$@"; }
# commit FILE : one more line in it, pushed to the branch that is checked out; prints the new head
commit() { mkdir -p "$T/co/$(dirname "$1")"; echo "# $RANDOM" >> "$T/co/$1"; c add -A; c commit -q -m "$1"; push HEAD >/dev/null 2>&1; c rev-parse HEAD; }
mkdir -p "$T/co/.forgejo/workflows"; cp "$SRC/.forgejo/workflows/card-scripts.yml" "$T/co/.forgejo/workflows/"
echo scratch > "$T/co/README"; c add -A; c commit -q -m base; push main main:next || { fail "scratch: main and next not pushed"; finish; exit 1; }
# request BRANCH FILE : a card branch from next with one change, and its request into next; prints the head
request() { c checkout -q -B "$1" main; local sha; sha=$(commit "$2"); api POST /repos/scratch/r/pulls "{\"head\":\"$1\",\"base\":\"next\",\"title\":\"$1\"}" | jq -e .number >/dev/null || echo "no request for $1" >&2; echo "$sha"; }
runs() { api GET "/repos/scratch/r/actions/runs?limit=50" | jq -r --arg s "$1" '[.workflow_runs[]? | select(.workflow_id == "card-scripts.yml" and .commit_sha == $s)] | length'; }
awaited() { local i; for i in $(seq 60); do [ "$(runs "$1")" -ge 1 ] 2>/dev/null && return 0; sleep 1; done; return 1; }
plain=$(request card/plain README)
runner=$(request card/runner ci/features/run.sh)
own=$(request card/own ci/features/demo/a.sh)
awaited "$own" && pass "a request into next that changes a script of a suite gets a run" || fail "no run for a request that changes a suite script: $(api GET /repos/scratch/r/actions/runs | cut -c1-300)"
sleep 10   # the two requests before it had their events first
[ "$(runs "$plain")" = 0 ] && pass "a request that changes no such file gets no run" || fail "runs for a request that changes no script: $(runs "$plain")"
[ "$(runs "$runner")" = 0 ] && pass "a request that changes only ci/features/run.sh gets no run" || fail "runs for a request that changes only run.sh: $(runs "$runner")"
# next gets a script of another card after this one branched: still no script of its own
c checkout -q -B next main; commit ci/features/demo/other.sh >/dev/null
late=$(request card/late README)
sleep 20
[ "$(runs "$late")" = 0 ] && pass "a request that changes no script gets no run when next got one after it branched" || fail "a run for a request with no script of its own: the filter compares with the tip of next"
c checkout -q card/own; later=$(commit README)
awaited "$later" && pass "a later push to that request that leaves the script alone gets a run again" || fail "no run for the later push: the filter compares with the last push, not with the base"
finish
