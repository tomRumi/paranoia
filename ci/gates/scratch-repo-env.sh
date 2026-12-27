#!/usr/bin/env bash
# A script that builds a scratch repository must not inherit git's environment. A gate run from a git hook has GIT_DIR (githooks(5)) in it; the self-tests below then re-initialised and committed to the
# REAL repository (2026-11-24). This runs each self-test with GIT_DIR and GIT_WORK_TREE aimed at a sentinel repository and demands that the sentinel's HEAD, refs and local config are unchanged.
set -euo pipefail; cd "$(dirname "$0")/../.."
src=$PWD; T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
unset $(git rev-parse --local-env-vars)
mkdir "$T/sentinel"; cd "$T/sentinel"
git init -q -b main . && git config user.email s@s && git config user.name s && git commit -q --allow-empty -m sentinel
snap() { git -C "$T/sentinel" rev-parse HEAD; git -C "$T/sentinel" for-each-ref; git -C "$T/sentinel" config --list --local; git -C "$T/sentinel" rev-list --all --count; }
want=$(snap)
for s in ci/gates/merge-gates-selftest.sh ci/gates/migration-compat-selftest.sh ci/integrity-selftest.sh "ci/gates/secrets-selftest.sh --stand-in"; do
  rc=0; ( cd "$src"; GIT_DIR=$T/sentinel/.git GIT_WORK_TREE=$T/sentinel bash $s ) > "$T/out" 2>&1 || rc=$?
  [ "$rc" = 0 ] || { echo "FAIL scratch-repo-env: $s exited $rc under GIT_DIR"; tail -15 "$T/out"; exit 1; }
  [ "$(snap)" = "$want" ] || { echo "FAIL scratch-repo-env: $s changed the repository GIT_DIR points at"; diff <(echo "$want") <(snap) || true; exit 1; }
  echo "ok   scratch-repo-env: $s left the GIT_DIR repository untouched"
done
