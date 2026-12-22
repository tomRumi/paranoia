#!/usr/bin/env bash
# ci/chain.sh NAME TREE STEPFILE : the one runner of a box chain (many steps, one job). It takes ci/lock.sh ONCE for the whole chain (CI_JOB=chain-NAME, CI_MAX = the steps' maxima summed + 120 s), so a
# second chain waits for the first one to end and names it (lock.sh prints the holder); steps of two chains never interleave. 13 Nov: hand-written chain scripts took the lock per step, two chains
# interleaved their steps, and each step's `ci/stack up` rebuilt the shared stack and stand-ins under the other chain's next step. Every step runs from TREE (a tree of its own: never /srv/ao_ci/src, which
# another worker syncs into at any time), with a log per step in $CHAIN_DATA/chain-NAME/<step>.log and ONE file, $CHAIN_DATA/chain-NAME/done, written at the end with one line per step.
# The done file is written on EVERY end of the chain (trap EXIT): all steps done, a failed or timed-out step (its own line), or a stop (last line `STOPPED at <step> by <signal>`).
# The chain stops at the FIRST red `pass` step: each step after it gets the line `name SKIPPED after <step> red` and runs nothing. The red-first steps (`fail:`) are the proofs before the passes and never stop it.
# GOCACHE is AO_JOB_GOCACHE when the caller has one of its own (ci/merge-gates.sh removes it with its job), as ci/lib.sh does; else the shared one.
# STEPFILE `select`: the steps are made from the change (ci/features/features.py steps; the gates first, then fast, then the feature suites the changed files need).
# STEPFILE, one step per line, fields separated by | (blank lines and # lines are skipped):
#     step-name|max seconds|expect|command
#   expect `pass`            : the step must exit 0. Line: `name rc=N OK|RED | last line of its log`.
#   expect `fail:PAT[~~PAT]` : a red-first step: it must exit non-zero AND its log must hold a line matching each PAT (grep -E). One line per PAT: `name:PAT RED-OK | <that line> <= <the assertion FAIL before it>`,
#                              or `NOT-RUN` (the log holds neither a PASS nor a FAIL line of that test: the step never reached it, e.g. a stop or a setup failure), or `NOT-RED` (the test ran and passed). Never a pass.
# Started from a shell as ao_ci (as root it refuses), chain.sh starts itself as the transient user unit chain-NAME and returns at once (output in $CHAIN_DATA/chain-NAME.out); started inside a service it runs there.
# The command runs as `bash -eo pipefail -c "$CHAIN_ENV; cd TREE; command"` (fail-fast: a failing command inside a step ends that step with its own error and exit code, so `ci/stack up; ci/features/x/y.sh` can no
# longer carry on after a failed stack up; a failing command in an if/&&/|| list does not abort, as in `gofmt -l . | grep . && exit 1; go vet ./...`); CHAIN_ENV defaults to the box's Go environment.
set -uo pipefail
go_env='export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOPATH=/srv/ao_ci/gopath GOFLAGS=-mod=vendor GOPROXY=off CGO_ENABLED=0 GOCACHE=${AO_JOB_GOCACHE:-/srv/ao_ci/gocache} AO_TEST_DSN="host=/srv/ao_ci/data/pgsock user=ao_ci dbname=postgres"'   # the box's Go environment: CHAIN_ENV's default
# The Go cache's cap (gocap in ci/lib.sh, the one place; ci/modtest.sh calls it too): once per chain, before the lock is taken (a subshell: lib.sh's environment stays out of the chain).
if [ "${1:-}" != --run ]; then
  [ $# = 3 ] && { [ -f "$3" ] || [ "$3" = select ]; } || { echo "usage: ci/chain.sh NAME TREE STEPFILE|select" >&2; exit 2; }
  if [ "$3" = select ]; then   # the steps the change needs (ci/features.yaml): TREE's files changed against CI_BASE (default main), written beside the chain's data; the done file names the file
    sf=${CHAIN_DATA:-/srv/ao_ci/data}/chain-$1.steps
    ( cd "$2" && python3 -I ci/features/features.py steps "${CI_BASE:-main}" ) > "$sf" || { echo "ci/chain.sh: the selector failed (ci/features/features.py steps)" >&2; exit 2; }
    set -- "$1" "$2" "$sf"; sed -n 2p "$sf"
  fi
  [ "$(id -u)" != 0 ] || { echo "ci/chain.sh: started as root. A chain runs as ao_ci: its steps use the ao_ci stack (ci/stack need -> systemd-run --user), which root has no user bus for (13 Nov, chain-fn-r6b: fast died with \"Failed to connect to user scope bus\"). Start it as ao_ci (ssh to the box as ao_ci)." >&2; exit 2; }
  name=$1; tree=$(cd "$2" && pwd) || exit 2; steps=$(cd "$(dirname "$3")" && pwd)/$(basename "$3")
  case $tree in /srv/ao_ci/src|/srv/ao_ci/src/*) echo "ci/chain.sh: $tree is the gate's tree; a chain runs from a tree of its own" >&2; exit 2;; esac
  case $name in ""|*[!A-Za-z0-9._-]*) echo "ci/chain.sh: the chain name is letters, digits, . _ - only" >&2; exit 2;; esac
  sum=120; while IFS='|' read -r n s _; do case $n in ""|\#*) continue;; esac; sum=$((sum + s)); done < "$steps"
  here=$(cd "$(dirname "$0")" && pwd)
  export CI_LOCK_WAIT=${CI_LOCK_WAIT:-21600} CI_MAX=${sum}s CI_JOB=chain-$name
  cg=$(sed -n 's/^0:://p' /proc/self/cgroup)
  case $cg in *.service) ( . "$here/lib.sh" && gocap "${CHAIN_ENV:-$go_env}" ); exec "$here/lock.sh" "$here/chain.sh" --run "$name" "$tree" "$steps";; esac
  # Started from a shell (ssh): the chain is a transient unit of its own, started at once (--no-block: the unit is READY only when it holds the lock) and tied to nothing of the caller. 13 Nov: under lock.sh's
  # own `systemd-run --pipe --wait` the run was tied to the caller's shell, and the close of the ssh session that started the chain stopped it ("STOPPED ... from outside") twice. The unit's stop stops all of it
  # (KillMode control-group); RuntimeMaxSec (from READY on, i.e. once the lock is held) bounds it as lock.sh's unit does. Inside the unit lock.sh sees a service and starts no second one.
  out=${CHAIN_DATA:-/srv/ao_ci/data}/chain-$name.out; sd=(systemd-run --user --quiet --no-block --collect --unit=chain-$name --same-dir -p TimeoutStopSec=2min -p Type=notify -p NotifyAccess=all -p TimeoutStartSec=infinity -p RuntimeMaxSec=${sum}s -p StandardOutput=append:$out -p StandardError=append:$out)
  for v in CHAIN_DATA CHAIN_ENV CI_LOCK_FILE CI_LOCK_WAIT CI_MAX CI_JOB; do [ -n "${!v:-}" ] && sd+=("--setenv=$v"); done
  "${sd[@]}" "$here/chain.sh" "$name" "$tree" "$steps" || exit
  echo "chain-$name started as a unit of its own; done file ${CHAIN_DATA:-/srv/ao_ci/data}/chain-$name/done, output $out"; exit 0
fi
shift; name=$1; tree=$2; steps=$3
D=${CHAIN_DATA:-/srv/ao_ci/data}/chain-$name; mkdir -p "$D"; rm -f "$D"/*
CHAIN_ENV=${CHAIN_ENV:-$go_env}
: > "$D/done.tmp"
# The one end of a chain, whatever ends it (all steps done, a stop, an error in this script): the done file is written here and nowhere else. A stop (TERM, INT, HUP: lock.sh passes systemd's on) kills the running step
# and leaves the line `STOPPED at <step> by <signal>`; a step that fails or times out has its own line (rc=1 RED, rc=124).
cur=; sig=; tp=; red=   # red: the first pass-step that went red; every step after it is SKIPPED (a failed chain does not burn the box)
end() { [ -n "$sig" ] && echo "STOPPED at ${cur:-start} by $sig" >> "$D/done.tmp"; mv "$D/done.tmp" "$D/done"; }
trap end EXIT
for s in TERM INT HUP; do trap "sig=$s; [ -n \"\$tp\" ] && kill -TERM \$tp 2>/dev/null" $s; done
while IFS='|' read -r n secs expect cmd; do
  case $n in ""|\#*) continue;; esac
  [ -n "$sig" ] && exit 143
  [ -n "$red" ] && { echo "$n SKIPPED after $red red" >> "$D/done.tmp"; continue; }
  cur=$n; echo "== $n $(date -u +%FT%TZ) tree=$tree" > "$D/$n.log"
  timeout "$secs" bash -eo pipefail -c "$CHAIN_ENV; cd '$tree'; $cmd" >> "$D/$n.log" 2>&1 & tp=$!; [ -n "$sig" ] && kill -TERM $tp 2>/dev/null   # a stop that came before tp was set
  rc=; while [ -z "$rc" ]; do wait $tp; r=$?; kill -0 $tp 2>/dev/null || rc=$r; done; tp=
  echo "$n rc=$rc end $(date -u +%FT%TZ)" >> "$D/$n.log"
  [ -n "$sig" ] && exit 143
  last=$(grep -v -E '^(\S+ rc=[0-9]+ end |$)' "$D/$n.log" | tail -n 1 | cut -c1-200)
  case $expect in
  pass) [ $rc = 0 ] && v=OK || { v=RED; red=$n; }; echo "$n rc=$rc $v | $last" >> "$D/done.tmp";;
  fail:*)
    pats=${expect#fail:}
    while [ -n "$pats" ]; do
      p=${pats%%~~*}; case $pats in *~~*) pats=${pats#*~~};; *) pats=;; esac
      hit=$(awk -v p="$p" '/^ +FAIL /{a=$0} $0 ~ p && !/^== /{print $0 "  <=  " a; exit}' "$D/$n.log" | cut -c1-300)
      # the test's own name: the pattern without its `FAIL  ` lead; a log with neither its PASS nor its FAIL line never ran it
      nm=$(printf '%s' "$p" | sed -E 's/^\^( \*)?FAIL  //')
      if [ $rc != 0 ] && [ -n "$hit" ]; then echo "$n:$p rc=$rc RED-OK | $hit" >> "$D/done.tmp"
      elif ! grep -Eq "(PASS|FAIL)  $nm" "$D/$n.log"; then echo "$n:$p rc=$rc NOT-RUN | $last" >> "$D/done.tmp"
      else echo "$n:$p rc=$rc NOT-RED | $last" >> "$D/done.tmp"; fi
    done;;
  *) echo "$n rc=$rc BAD-STEPFILE (expect '$expect')" >> "$D/done.tmp";;
  esac
done < "$steps"
