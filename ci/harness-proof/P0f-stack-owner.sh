#!/usr/bin/env bash
# M0.6 proof 0f: the shared stack has ONE owner, and its `up` is idempotent. Slice-end 2026-11-11 was red four times from the same design: every item called `ci/services.sh up`, which removed and
# recreated the shared containers (the fake provider, the proxies, the stand-in model, Postgres) while another lane was in the middle of a run on them (M5.6 lost its model, M2.5, the lane races).
#   1. two `ci/stack up` with unchanged inputs leave every container as it is: the same ids, the same inputs label (seen red on the old `up`: fake, mcp and all five wall containers changed id).
#   2. when an input changed (the code in ci/fake) the owner recreates the part that mounts it, once; a second `up` on the changed input leaves it.
#   3. an item cannot do it: with another item attached to the part, a changed input is REFUSED in words by the owner, `ci/stack need` creates nothing, and `ci/services.sh up` called directly refuses.
#   4. nothing but ci/services.sh creates or removes a shared container: ci/gates/stack-owner.sh.
# What changes infrastructure here runs on an instance of its own, `probe-p0f` (ci/services.sh: the same owner functions as the real parts, its own container, no network): the shared stack is used by the
# other lanes of a run-all while this runs, and a recreate of its fake under them is exactly what the owner (rightly) refuses. Only part 1 (an up that must change nothing) also looks at the shared stack.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
export XDG_RUNTIME_DIR=/run/user/$(id -u)
ids() { podman ps -a --filter label=ao.instance=ci --format '{{.Names}}={{.ID}}' | grep -E '^aoci-(pg|squid|fake|mcp|fakehost|wall-)' | sort | tr '\n' ' '; }
labels() { podman ps -a --filter label=ao.instance=ci --format '{{.Names}}' | grep -E '^aoci-(pg|squid|fake|mcp|fakehost|wall-)' | sort | while read -r n; do echo "$n=$(podman inspect -f '{{index .Config.Labels "ao.inputs"}}' $n)"; done | tr '\n' ' '; }
P=probe-p0f; C=aoci-probe-p0f; pid() { podman inspect -f '{{.ID}}' $C; }; lab() { podman inspect -f '{{index .Config.Labels "ao.inputs"}}' $C; }
T=$(mktemp -d); X=""; trap '[ -z "$X" ] || kill $X 2>/dev/null; rm -f /srv/ao_ci/stack-attach/$P.$X; ci/stack down '$P' >/dev/null 2>&1; rm -rf $T' EXIT
echo "== 1. two ups on unchanged inputs change nothing"
ci/stack up >/dev/null 2>&1 || fail "the stack did not come up"
a=$(ids); la=$(labels); ci/stack up >/dev/null 2>&1; b=$(ids); ci/stack up >/dev/null 2>&1; c=$(ids)
[ -n "$a" ] && [ "$a" = "$b" ] && [ "$b" = "$c" ] && pass "three ups: the same container ids ($(echo "$a" | wc -w) containers)" || { fail "an up recreated a container"; echo "   first : $a"; echo "   second: $b"; echo "   third : $c"; }
[ -n "$la" ] && ! grep -q '=\( \|$\)' < <(echo "$la") && [ "$la" = "$(labels)" ] && pass "every shared container carries its inputs label, unchanged" || fail "a container has no inputs label, or it changed: $la"
echo "== 1b. the same on an instance of one's own: three ups, one container"
ci/stack up $P >/dev/null 2>&1 || fail "the probe did not come up"
a=$(pid); la=$(lab); ci/stack up $P >/dev/null 2>&1; b=$(pid); ci/stack up $P >/dev/null 2>&1; c=$(pid)
[ -n "$a" ] && [ -n "$la" ] && [ "$a" = "$b" ] && [ "$b" = "$c" ] && [ "$la" = "$(lab)" ] && pass "three ups of the probe: the same container id and inputs label" || fail "an up recreated the probe, or it has no inputs label (ids $a $b $c)"
echo "== 2. an input changes: recreated once, then left alone"
mkdir -p $T/s1/ci $T/s2/ci; cp -r ci/fake $T/s1/ci/fake; echo '# P0f: a changed input' >> $T/s1/ci/fake/fake_provider.py
id0=$(pid); l0=$(lab)
STACK_SRC=$T/s1 ci/stack up $P >/dev/null 2>&1
id1=$(pid); l1=$(lab)
[ "$id0" != "$id1" ] && [ "$l0" != "$l1" ] && pass "ci/fake changed: the probe (it mounts it) was recreated, with a new inputs label" || fail "a changed input did not recreate (probe $id0 -> $id1, label $l0 -> $l1)"
STACK_SRC=$T/s1 ci/stack up $P >/dev/null 2>&1; [ "$id1" = "$(pid)" ] && pass "a second up on the changed input leaves it alone" || fail "the second up recreated the probe"
echo "== 3. another item is attached: the owner refuses, an item creates nothing"
cp -r ci/fake $T/s2/ci/fake; echo '# P0f: another change' >> $T/s2/ci/fake/fake_provider.py
sleep 300 & X=$!; mkdir -p /srv/ao_ci/stack-attach; awk "{print \$22}" /proc/$X/stat > /srv/ao_ci/stack-attach/$P.$X   # a live item of another lane (its pid and start time), attached to the probe
idA=$(pid)
out=$(STACK_SRC=$T/s2 ci/stack up $P 2>&1); rc=$?
{ [ $rc != 0 ] && echo "$out" | grep -q 'REFUSED' && [ "$idA" = "$(pid)" ]; } && pass "ci/stack up with a changed input and an item attached: refused in words, the container is untouched (rc $rc)" || fail "the owner recreated a container under an attached item, or did not say so (rc $rc): $out"
out=$(STACK_SRC=$T/s2 ci/stack need $P 2>&1); rc=$?
{ [ $rc != 0 ] && echo "$out" | grep -q 'never creates or recreates' && [ "$idA" = "$(pid)" ]; } && pass "ci/stack need on inputs that are not the running ones: fails in words, creates nothing (rc $rc)" || fail "need created, or did not refuse in words (rc $rc): $out"
out=$(ci/services.sh up $P 2>&1); rc=$?
{ [ $rc = 2 ] && echo "$out" | grep -q 'only its owner' && [ "$idA" = "$(pid)" ]; } && pass "ci/services.sh up called directly (what the items used to do): refused (rc $rc)" || fail "ci/services.sh up ran for a non-owner (rc $rc): $out"
out=$(ci/services.sh down $P 2>&1); rc=$?
{ [ $rc = 2 ] && podman container exists $C; } && pass "ci/services.sh down called directly: refused too" || fail "ci/services.sh down ran for a non-owner (rc $rc): $out"
kill $X 2>/dev/null; wait $X 2>/dev/null; rm -f /srv/ao_ci/stack-attach/$P.$X; X=""
out=$(STACK_SRC=$T/s2 ci/stack up $P 2>&1); rc=$?
{ [ $rc = 0 ] && [ "$idA" != "$(pid)" ]; } && pass "the attached item ended: the owner now recreates (a dead item holds nothing)" || fail "the owner did not recreate after the item ended (rc $rc): $out"
echo "== 4. no other path creates or removes a shared container"
ci/gates/stack-owner.sh >/dev/null 2>&1 && pass "ci/gates/stack-owner.sh: only ci/services.sh creates or removes a shared container, and only ci/stack calls its up/down" || { fail "stack-owner gate"; ci/gates/stack-owner.sh 2>&1 | tail -n 5; }
finish
