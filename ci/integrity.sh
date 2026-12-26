#!/usr/bin/env bash
# Code integrity gate (docs/factory-app-run/code-integrity.md, section 2): where fixes pile up and where code only grows, read from git and from the source.
# usage: ci/integrity.sh [--selftest]      env: INTEGRITY_BASE=<ref> (else the ref in ci/integrity-base; else report only), INTEGRITY_REPO=<dir> (default: this repo)
# The round is BASE..HEAD. Everything is reported; only what grew past a limit since BASE FAILS (exit 1), so the shape of today is not a false stop:
#   hot function, hot file     3 or more separate fixes of the round touched it                                               -> STOP
#   a class fixed twice        two separate fixes of the round state the same "Class:" line (code-integrity.md section 1)     -> STOP
#   function over 80 lines     longer than 80 and longer than it was at BASE (a new function counts from 0)                    -> STOP
#   file over 600 lines        longer than 600 and longer than it was at BASE                                                  -> STOP
#   a rule in more places      a rule with one owner (the table below) is written outside its owner more often than at BASE    -> STOP
#   net growth                 lines of non-test code added minus removed since BASE                                           -> report
# A fix commit is one whose subject starts with "fix" (after the card's key, if any) or names a review or tester run ("review R-12"); a word in the text of a feature is none. The fix commits of one card
# (the last PAR- key of the subject) are ONE fix, so a card sent back again and again is not three. These are triggers for a look, not targets: the answer to a STOP is to
# restructure the code or to write down why its shape is right and move ci/integrity-base forward (the orchestrator does that at a slice end).
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
if [ "${1:-}" = "--selftest" ]; then exec "$here/integrity-selftest.sh"; fi
cd "${INTEGRITY_REPO:-$here/..}" || exit 2
FIX='^[0-9a-f]+ (PAR-[0-9]+:? *)?fix(es|ed)?([^a-z]|$)|(^|[^a-z])(review|tester) R-[0-9]+'
# no git history = nothing measured: a FAILURE, never a skip that reads as a pass (Fable review 2026-11-14, finding 1); run it in a clone, as ci/tracked-files.sh is
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || { echo "integrity: FAILED: this copy has no git history (a synced copy has no .git), so nothing was measured; run it in a clone"; exit 1; }
out=$(mktemp); trap 'rm -f "$out" "$out.fix"' EXIT
say() { echo "integrity: $*" >> "$out"; }
halt() { echo "integrity: STOP $*" >> "$out"; }

# the Go source that counts: not tests, not vendor, not CI drivers
src_files() { git ls-files -- 'pkg/*.go' 'cmd/*.go' 'web/*.go' | grep -v '_test\.go$'; }
# "name length" for each function of the Go file on stdin (portable awk)
funcs() { awk '/^func /{n=$0; sub(/^func (\([^)]*\) )?/,"",n); sub(/[(\[].*/,"",n); s=NR} /^}/{ if (s) { print n, NR-s+1; s=0 } }'; }

say "functions over 80 lines now (longest 10):"
for f in $(src_files); do funcs < "$f" | awk -v f="$f" '$2>80{print $2 "  " f ": " $1}'; done | sort -rn | head -10 | sed 's/^/integrity:   /' >> "$out"
say "files over 600 lines now:"
for f in $(src_files); do n=$(wc -l < "$f" | tr -d " "); [ "$n" -gt 600 ] && echo "integrity:   $f: $n"; done >> "$out"

base=${INTEGRITY_BASE:-}
[ -n "$base" ] || { [ -f ci/integrity-base ] && base=$(head -n 1 ci/integrity-base); }
if [ -z "$base" ] || ! git rev-parse -q --verify "$base^{commit}" >/dev/null 2>&1; then
  say "no base ref (INTEGRITY_BASE or ci/integrity-base): the facts of HEAD only, nothing can have grown"
else
  # --- growth past the limits
  for f in $(src_files); do
    now=$(wc -l < "$f" | tr -d " "); was=$(git show "$base:$f" 2>/dev/null | wc -l | tr -d " ")
    [ "$now" -gt 600 ] && [ "$now" -gt "$was" ] && halt "file $f is $now lines (limit 600) and was $was at $base"
    old=$(git show "$base:$f" 2>/dev/null | funcs)
    funcs < "$f" | awk '$2>80' | while read -r name len; do
      was=$(echo "$old" | awk -v n="$name" '$1==n{print $2}' | head -1)
      [ "$len" -gt "${was:-0}" ] && halt "function $name in $f is $len lines (limit 80) and was ${was:-0} at $base"
    done
  done >> "$out"

  # --- fix commits of the round: hot functions, hot files, a class fixed twice
  fixes=$(git log --format='%H %s' "$base..HEAD" | grep -Ei "$FIX" | cut -d' ' -f1)
  say "fix commits in the round $base..HEAD: $(echo "$fixes" | grep -c .)"
  for c in $fixes; do
    card=$(git log -1 --format=%s "$c" | grep -oE 'PAR-[0-9]+' | tail -n 1); card=${card:-$c}
    {
    git show -U0 --format= "$c" -- '*.go' ':(exclude)*_test.go' ':(exclude)vendor/*' ':(exclude)ci/*' | awk '
      /^diff --git/{ file=$4; sub(/^b\//,"",file); print "F|" file; next }
      /^@@/{ fn=$0; if (sub(/^@@[^@]*@@ ?/,"",fn) && fn ~ /^func /) { sub(/^func (\([^)]*\) )?/,"",fn); sub(/[(\[].*/,"",fn); print "M|" file ": " fn } }' | sort -u
    git log -1 --format=%B "$c" | sed -n 's/^Class: *//p' | head -1 | tr 'A-Z' 'a-z' | sed 's/[^a-z0-9]\{1,\}/ /g' | awk 'NF{print "C|" $0}'
    } | sed "s/^/$card\t/"
  done | sort -u | cut -f2- > "$out.fix"
  sort "$out.fix" | uniq -c | sort -rn | while read -r n kind_what; do
    kind=${kind_what%%|*}; what=${kind_what#*|}
    case $kind in
      F) k=file;; M) k=function;; *) continue;;
    esac
    if [ "$n" -ge 3 ]; then halt "$k $what had $n fix commits in the round (limit 2)"; elif [ "$n" -eq 2 ]; then say "  watch: $k $what had 2 fix commits"; fi
  done >> "$out"
  sort "$out.fix" | grep '^C|' | uniq -d | while read -r l; do halt "a class was fixed twice in the round: ${l#C|}"; done >> "$out"

  # --- one rule, one owner: how often a rule is written outside the file that owns it, now and at BASE
  say "rules with one owner, written elsewhere (now / at $base):"
  while IFS='|' read -r name pat owner; do
    now=$(git grep -hE -e "$pat" -- 'pkg/engine/*.go' ':(exclude)*_test.go' ":(exclude)$owner" | wc -l)
    was=$(git grep -hE -e "$pat" "$base" -- 'pkg/engine/*.go' ':(exclude)*_test.go' ":(exclude)$owner" | wc -l)
    say "  $name: $now / $was"
    [ "$now" -gt "$was" ] && halt "rule '$name' is written in more places than at $base ($now > $was)"
  done >> "$out" <<'RULES'
a run's ending written outside endRun|slot_pool=NULL, ended_at|pkg/engine/transition.go
a card Blocked outside block|SET state='blocked'|pkg/engine/transition.go
an exit code compared outside classify|ExitCode ==|pkg/engine/classify.go
the retry budget read outside retryLeft|retriesOf\(|pkg/engine/run.go
RULES

  # --- net growth of non-test code
  git diff --numstat "$base" HEAD -- 'pkg/*.go' 'cmd/*.go' 'web/*.go' ':(exclude)*_test.go' | awk -v b="$base" '{a+=$1; d+=$2} END{printf "integrity: net growth of non-test code since %s: +%d -%d = %+d lines\n", b, a, d, a-d}' >> "$out"
fi
cat "$out"
if grep -q '^integrity: STOP' "$out"; then echo "integrity: FAILED: restructure what grew, or write down why its shape is right and move ci/integrity-base"; exit 1; fi
echo "integrity: ok"
