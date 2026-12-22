#!/bin/bash
# root: ci/modtest.sh WORKTREE PKG [RUN]: copy the worktree for ao_ci and run one package's tests against the CI postgres, under the CI lock.
# Each call gets its own copy (two reviewers once shared one fixed path and one removed the other's copy mid-test, 2026-11-23); the copy is removed on exit.
set -u; W=$1; P=$2; RUN=${3:-.}; SRC=$(mktemp -d /srv/ao_ci/data/modtest.XXXXXX); trap 'rm -rf "$SRC"' EXIT
rsync -a --exclude .git $W/ $SRC/ && chown -R ao_ci:ao_ci $SRC
cd / && sudo -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/2008 P=$P RUN=$RUN SRC=$SRC bash -c '
cd "$SRC" && . ci/lib.sh && . ops/pins.txt
gocap   # the shared Go cache is capped before the lock is taken (27 Nov: modtest alone let it reach 20 GB); gocap is in ci/lib.sh
ci/lock.sh bash -c "ci/stack need pg >/dev/null && AO_TEST_DSN=\"host=/srv/ao_ci/data/pgsock user=ao_ci dbname=postgres\" go test $P -run \"$RUN\" -count=1 2>&1 | tail -25"'
