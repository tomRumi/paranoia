#!/usr/bin/env bash
# ci/gates/migration-compat.sh in a scratch repository, seen from a card's branch and from the pull request to main: what each of the two is refused and accepted.
set -euo pipefail; cd "$(dirname "$0")/../.."
unset $(git rev-parse --local-env-vars) MIGRATION_BASE MIGRATION_SETTLED   # a git hook's GIT_DIR must not reach the scratch repository; the cases set the two themselves
src=$PWD; T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; cd "$T"
git init -q -b main . && git config user.email t@t && git config user.name t
mkdir -p ci/gates ops/git migrations
cp "$src/ci/gates/migration-compat.sh" ci/gates/; cp "$src/ops/git/gitsync.sh" ops/git/
save() { git add -A && git commit -q -m "$1"; }
mig() { echo 'SELECT 1;' > "migrations/$1.sql"; }
mig 0001_a; save base; git update-ref refs/remotes/origin/main HEAD
git checkout -q -b next; mig 0002_b; save published; git update-ref refs/remotes/origin/next HEAD
want() { # NAME RC PATTERN [VAR=VALUE...]
  local name=$1 rc=$2 pat=$3 got=0 out; shift 3
  out=$(env "$@" bash ci/gates/migration-compat.sh 2>&1) || got=$?
  [ "$got" = "$rc" ] && grep -q -- "$pat" <<<"$out" || { echo "FAIL migration-compat-selftest ($name): exit $got, wanted $rc with '$pat'"; sed 's/^/      /' <<<"$out"; exit 1; }
}
# a card's branch: a bare number of its own new file is refused
git checkout -q -b card; mig 0003_c; echo 'the lines of 0003' > note.md; save card
want "a card names its own new migration by its bare number" 1 'note.md.*0003'
# another card publishes while this one waits for its CI: MIGRATION_BASE holds the judgement to the base the branch has
git checkout -q next; mig 0004_d; save other; git update-ref refs/remotes/origin/next HEAD
git checkout -q card; echo 'the lines of 0003_c' > note.md; save named
want "the base has moved past the card's number" 1 'above the highest'
want "MIGRATION_BASE: the base the branch holds" 0 'migration-compat ok' MIGRATION_BASE="$(git merge-base HEAD origin/next)"
# the pull request from next to main: main alone is there, and the same bare line passes, because no number of the bundle changes any more
git checkout -q -b bundle next; echo 'the lines of 0002' > note.md; save bundle
git update-ref -d refs/remotes/origin/next
want "the same line, taken for a card's" 1 'note.md.*0002'
want "a bare number on the bundle" 0 'migration-compat ok' MIGRATION_SETTLED=1
mig 0004_e
want "two migrations with one number on the bundle" 1 'share a number' MIGRATION_SETTLED=1
rm migrations/0004_e.sql; git update-ref refs/remotes/origin/main HEAD; mig 0003_late
want "a number below main's highest on the bundle" 1 'above the highest' MIGRATION_SETTLED=1
echo "migration-compat-selftest ok"
