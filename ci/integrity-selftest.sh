#!/usr/bin/env bash
# Proof that ci/integrity.sh fires: it runs the gate on fixture repositories built here and demands the exit code and the finding of each case.
# A gate that has never been seen to fail proves nothing (A10); this is the red half, the clean fixture and the real repository are the green half.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
unset $(git rev-parse --local-env-vars)   # a gate run from a git hook has GIT_DIR set; the fixture repositories must not inherit it (ci/gates/scratch-repo-env.sh)
fails=0
ok()  { echo "PASS  $*"; }
bad() { echo "FAIL  $*"; fails=$((fails + 1)); }
# gofn <name> <lines> : a Go function of exactly that many lines
gofn() { echo "func $1() {"; for i in $(seq 1 $(($2 - 2))); do echo "	_ = $i"; done; echo "}"; }
newrepo() { # builds the base commit; prints the directory
  local d; d=$(mktemp -d); cd "$d" || exit 2
  git init -q -b main . && git config user.email t@t && git config user.name t
  mkdir -p pkg/engine
  { echo "package engine"; gofn Grows 70; gofn Fixed 30; } > pkg/engine/a.go
  { echo "package engine"; for i in $(seq 1 590); do echo "var v$i = $i"; done; } > pkg/engine/big.go
  printf 'package engine\n\nfunc other() bool { return true }\n' > pkg/engine/other.go
  git add -A && git commit -q -m "base"
  echo "$d"
}
gate() { INTEGRITY_REPO=$1 INTEGRITY_BASE=${2:-HEAD~0} "$here/integrity.sh" 2>&1; }
expect_stop() { # name dir base pattern
  local out; out=$(gate "$2" "$3"); local rc=$?
  if [ $rc = 1 ] && echo "$out" | grep -q "STOP.*$4"; then ok "$1 -> STOP: $(echo "$out" | grep -m1 "STOP.*$4" | cut -c1-120)"; else bad "$1 (exit $rc, wanted 1 with '$4')"; echo "$out" | sed 's/^/      /' | tail -12; fi
}
expect_ok() {
  local out; out=$(gate "$2" "$3"); local rc=$?
  if [ $rc = 0 ] && echo "$out" | grep -q "integrity: ok"; then ok "$1 -> ok"; else bad "$1 (exit $rc, wanted 0)"; echo "$out" | sed 's/^/      /' | tail -12; fi
}

d=$(newrepo); b=$(git -C "$d" rev-parse HEAD)
expect_ok "an empty round" "$d" "$b"

# three fix commits on one function, and the same class twice
for n in 1 2 3; do
  awk -v n="$n" '/^func Fixed/{f=1} f&&/_ = 7/{sub(/_ = 7.*/,"_ = 7 + " n)} {print}' "$d/pkg/engine/a.go" > "$d/x" && mv "$d/x" "$d/pkg/engine/a.go"
  (cd "$d" && git add -A && git commit -q -m "fix: Fixed again ($n)" -m "Class: a stale claim acts")
done
expect_stop "three fix commits on one function" "$d" "$b" "function pkg/engine/a.go: Fixed"
expect_stop "the same class fixed twice" "$d" "$b" "a class was fixed twice"

# a function that grows past 80 lines
d=$(newrepo); b=$(git -C "$d" rev-parse HEAD)
{ echo "package engine"; gofn Grows 90; gofn Fixed 30; } > "$d/pkg/engine/a.go"; (cd "$d" && git add -A && git commit -q -m "feature")
expect_stop "a function grows past 80 lines" "$d" "$b" "function Grows"

# a function that grows but stays under 80, and a file that stays under 600: no stop
d=$(newrepo); b=$(git -C "$d" rev-parse HEAD)
{ echo "package engine"; gofn Grows 79; gofn Fixed 30; } > "$d/pkg/engine/a.go"; (cd "$d" && git add -A && git commit -q -m "feature")
expect_ok "growth under the limits" "$d" "$b"

# a function that is long already and does not grow is today's shape, not a stop
d=$(newrepo); { echo "package engine"; gofn Grows 120; } > "$d/pkg/engine/a.go"; (cd "$d" && git add -A && git commit -q -m "long")
b=$(git -C "$d" rev-parse HEAD); echo "// a comment" >> "$d/pkg/engine/other.go"; (cd "$d" && git add -A && git commit -q -m "feature")
expect_ok "a long function that did not grow" "$d" "$b"

# a file that grows past 600 lines
d=$(newrepo); b=$(git -C "$d" rev-parse HEAD)
for i in $(seq 1 20); do echo "var w$i = $i"; done >> "$d/pkg/engine/big.go"; (cd "$d" && git add -A && git commit -q -m "feature")
expect_stop "a file grows past 600 lines" "$d" "$b" "file pkg/engine/big.go"

# a rule written outside its owner
d=$(newrepo); b=$(git -C "$d" rev-parse HEAD)
printf 'package engine\n\nfunc exitTwo(code int) bool { return code == 2 && ExitCode == 2 }\n' >> "$d/pkg/engine/other.go"; (cd "$d" && git add -A && git commit -q -m "feature")
expect_stop "an exit code compared outside classify" "$d" "$b" "an exit code compared outside classify"

# what counts as a fix, and how often: subjects on one file
subjects() { # subject... : a repository with one commit per subject; sets d and b
  local s n=0; d=$(newrepo); b=$(git -C "$d" rev-parse HEAD)
  for s in "$@"; do n=$((n + 1)); echo "var s$n = $n" >> "$d/pkg/engine/other.go"; git -C "$d" commit -qam "$s"; done
}
subjects "PAR-1: one (review R-1)" "PAR-1: two (review R-2)" "PAR-1: three (tester R-3)"
expect_ok "one card sent back three times over the same file" "$d" "$b"
subjects "PAR-1: fix a" "PAR-2: fix b" "Fix c (PAR-3)"
expect_stop "three cards fix the same file" "$d" "$b" "file pkg/engine/other.go had 3"
subjects "fix: a" "fix: b" "fix: c"
expect_stop "three fixes with no card" "$d" "$b" "file pkg/engine/other.go had 3"
subjects "A row with fix buttons" "A bug from QA goes to Implement" "A finding is kept"
out=$(gate "$d" "$b")
echo "$out" | grep -q "fix commits in the round .*: 0$" && ok "a subject that only mentions a fix or a bug is no fix commit" || bad "a mention counted as a fix: $(echo "$out" | grep 'fix commits')"

# no base: reports, never fails
out=$(INTEGRITY_REPO=$d INTEGRITY_BASE= "$here/integrity.sh" 2>&1); rc=$?
[ $rc = 0 ] && echo "$out" | grep -q "no base ref" && ok "no base ref -> reports only" || bad "no base ref (exit $rc)"

[ $fails = 0 ] && echo "integrity selftest: ALL PASS" || { echo "integrity selftest: $fails FAILED"; exit 1; }
