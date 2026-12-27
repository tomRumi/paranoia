#!/usr/bin/env bash
# PAR-30: a run that fills the disk is stopped and no other one is. Real containers write into the box's 256 MB tmpfs, which is kept for disk-full tests.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export XDG_RUNTIME_DIR=/run/user/$(id -u) AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg images >/dev/null 2>&1
out=$(AO_DISK_SMALL=${AO_DISK_SMALL:-/srv/ao_ci/tmpfs} go test -count=1 -v -run TestARealContainerOnASmallDisk ./pkg/diskguard 2>&1)
if grep -q -- '^--- PASS: TestARealContainerOnASmallDisk' <<<"$out"; then
  pass "on a small disk the run that filled it was stopped, with its files kept, and the other kept running"
else
  fail "disk-full on a real container"; tail -n 30 <<<"$out"
fi
finish
