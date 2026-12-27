#!/usr/bin/env bash
# M5.3 on the CI box (backlog M5.3, workspace moves between agents). Real podman, the CI user's tool image, a real bare repository:
#   fetch before a wake, bundle after an rw wake, ONE ref taken (main and a second branch of the agent do not move); the reviewer in its own copy reads the engineer's commit;
#   a conflict stops the wake and names the files; a hostile .git (hooks, fsmonitor, sshCommand, an alias, a symlink out) has no effect on the host, with a control that proves the plant is live;
#   a project without a repository needs no git; a Done card's workspaces go to trash/ and trash is wiped at 14 days, sooner on a nearly full disk (ao janitor). The gate ci/gates/no-host-git.sh holds the script to "git only in the helper container". `ao git init` is checked by building the binary.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
# the gitsync and workspace Go tests run in fast (go test ./..., with the git image: ci/checks.sh and the chain's fast step require it)
# the command: ao git init makes the repository once, and the reviewer-side prepare works on it through the script
go build -o bin/ ./cmd/... >/dev/null 2>&1
D=$(mktemp -d); trap 'rm -rf "$D"' EXIT; mkdir -p $D/src && echo hello > $D/src/a.txt
for i in 1 2; do AO_GIT_DIR=$D/git AO_GITSYNC_SCRIPT=$PWD/ops/git/gitsync.sh bin/ao git init demo --from $D/src >/dev/null 2>&1 && pass "ao git init, run $i" || fail "ao git init run $i"; done
[ "$(git --git-dir=$D/git/demo.git rev-list --count main 2>/dev/null)" = 1 ] && pass "the repository holds one first commit after two runs" || fail "ao git init is not idempotent"
[ "$(git --git-dir=$D/git/demo.git show main:a.txt 2>/dev/null)" = hello ] && pass "the first commit holds the files of the source" || fail "first commit content"
finish
