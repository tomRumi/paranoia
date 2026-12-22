#!/usr/bin/env bash
# ops-backend, v3 M2: the shell logic of the product install, without root, a box or a VM (the install itself is proven on a fresh VM: the acceptance journeys, ci/acceptance/README.md).
#   1. part_choice (ops/instance.sh): a given choice wins, then the recorded one, then a part that is there, then the profile's default
#   2. profile_rule (ops/instance.sh): an instance has none; the CI user or an install from before (app.env) is devbox; a fresh box is product
#   3. prebuilt_ok (ops/release-recv.sh): a prebuilt tree passes only when its REVISION is the commit and bin/ is exactly bin/SHA256SUMS (a changed, extra or missing file is refused)
#   4. ops/install.sh refuses, before it writes anything: devbox -> product, a CI key without --profile devbox, devbox without a key, --profile on an instance. Run on a copy of
#      ops/ whose /etc/ao_app is a temp dir and whose release check says main (as P0h does for deploy.sh), with `id` a stand-in that says whether ao_ci exists.
#   5. every timer ops/install.sh enables (itself or by the ops/install-*.sh steps it runs, which ops/deploy.sh runs too) is enabled only at its first install (a rerun leaves an
#      operator's choice)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
fn() { awk -v f="$1() {" 'index($0, f) == 1 { print; if (/}$/) exit; on = 1; next } on { print } on && /^}/ { exit }' "$2"; }   # one function's text, as the script has it (one line, or up to its closing brace)
for f in part_choice:ops/instance.sh profile_rule:ops/instance.sh prebuilt_ok:ops/release-recv.sh; do eval "$(fn ${f%%:*} ${f#*:})"; done

echo "== 1. part_choice <recorded> <given> <present> <default>"
while read -r rec giv pres dflt want why; do
  got=$(part_choice "${rec#-}" "${giv#-}" "$pres" "$dflt")
  [ "$got" = "$want" ] && pass "$why: $got" || fail "$why: got $got, want $want"
done <<'EOF'
- - no no no a fresh product box: the default (Ollama no)
- - no yes yes a fresh dev box: the default (Ollama yes)
- yes no no yes given yes on a fresh box
no - yes yes no recorded no stays, though the part is there and the default is yes
yes no yes no no given no wins over the recorded yes (the part is left installed, not used)
- - yes no yes not recorded, there: it counts as chosen (an install never removes a part)
EOF

echo "== 2. profile_rule"
mkdir -p $T/bin $T/etc; ETC=$T/etc
printf '#!/bin/sh\n[ "$1" = ao_ci ] && [ -n "${STUB_CI:-}" ] && exit 0\n[ "$1" = ao_ci ] && exit 1\nexec /usr/bin/id "$@"\n' > $T/bin/id; chmod +x $T/bin/id
OPATH=$PATH; PATH=$T/bin:$PATH
N=x; [ -z "$(profile_rule)" ] && pass "an instance has no profile" || fail "instance: $(profile_rule)"
N=""; [ "$(profile_rule)" = product ] && pass "a fresh box (no ao_ci, no app.env): product" || fail "fresh box: $(profile_rule)"
[ "$(STUB_CI=1 profile_rule)" = devbox ] && pass "a box with the CI user ao_ci: devbox" || fail "ao_ci: $(STUB_CI=1 profile_rule)"
touch $T/etc/app.env; [ "$(profile_rule)" = devbox ] && pass "an install from before the profile (it has an app.env): devbox, as it was" || fail "app.env: $(profile_rule)"
PATH=$OPATH

echo "== 3. prebuilt_ok"
P=$T/tree; mkdir -p $P/bin; echo abc > $P/REVISION; printf 'one\n' > $P/bin/ao; printf 'two\n' > $P/bin/hms
sums() { (cd $P/bin && sha256sum ao hms > SHA256SUMS); }
sums; out=$(prebuilt_ok $P abc) && pass "matching bin/ passes: $out" || fail "matching bin/ refused: $out"
out=$(prebuilt_ok $P abd); [ $? != 0 ] && grep -q "REVISION is not abd" <<<"$out" && pass "another commit's tree is refused" || fail "wrong REVISION passed: $out"
printf 'evil\n' > $P/bin/ao; out=$(prebuilt_ok $P abc); [ $? != 0 ] && grep -q 'not what bin/SHA256SUMS lists' <<<"$out" && pass "a changed binary is refused" || fail "changed binary passed: $out"
printf 'one\n' > $P/bin/ao; printf 'x\n' > $P/bin/extra; out=$(prebuilt_ok $P abc); [ $? != 0 ] && grep -q 'extra is not in SHA256SUMS' <<<"$out" && pass "a file SHA256SUMS does not list is refused" || fail "extra file passed: $out"
rm $P/bin/extra $P/bin/hms; out=$(prebuilt_ok $P abc); [ $? != 0 ] && pass "a listed file that is missing is refused" || fail "missing file passed: $out"

echo "== 4. ops/install.sh refuses before it writes (a copy of ops/: /etc/ao_app is $T/etc2, the release check says main)"
mkdir -p $T/rel/ops $T/etc2; cp -R ops/. $T/rel/ops/; printf 'main_release_or_refuse() { return 0; }\n' > $T/rel/ops/main-only.sh; echo abc > $T/rel/REVISION
sed -i "s#ETC=/etc/ao_app #ETC=$T/etc2 #" $T/rel/ops/instance.sh; grep -q "ETC=$T/etc2 " $T/rel/ops/instance.sh && pass "the copy's production /etc/ao_app is the temp dir" || fail "the copy still names /etc/ao_app"
key="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq3m6k1n3m0Sxv1H0pV1Yx3jX5o1m9m5qC2JQxQ8b6b test"
run() { PATH=$T/bin:$OPATH bash $T/rel/ops/install.sh "$@" > $T/out 2>&1; echo $?; }
rc=$(STUB_CI=1 run --profile product); [ "$rc" = 1 ] && grep -q 'REFUSED: this box is a dev box' $T/out && pass "devbox -> product on a box with ao_ci: refused (exit 1)" || fail "devbox -> product: exit $rc: $(cat $T/out)"
printf 'AO_PROFILE=devbox\n' > $T/etc2/instance.env
rc=$(run --profile product); [ "$rc" = 1 ] && grep -q 'AO_PROFILE=devbox' $T/out && pass "devbox -> product with AO_PROFILE=devbox recorded: refused" || fail "recorded devbox -> product: exit $rc: $(cat $T/out)"
rm $T/etc2/instance.env
rc=$(run --profile product "$key"); [ "$rc" = 2 ] && grep -q 'only the devbox profile has a CI user' $T/out && pass "a CI key on a product install: refused (exit 2)" || fail "key on product: exit $rc: $(cat $T/out)"
rc=$(run --profile devbox); [ "$rc" = 2 ] && grep -q '^usage:' $T/out && pass "--profile devbox without the CI key: usage (exit 2)" || fail "devbox without key: exit $rc: $(cat $T/out)"
rc=$(run --instance t9 --profile product); [ "$rc" = 2 ] && grep -q "production's" $T/out && pass "--profile on an instance: refused (exit 2)" || fail "instance with --profile: exit $rc: $(cat $T/out)"
rc=$(run --ollama maybe); [ "$rc" = 2 ] && pass "--ollama takes yes or no" || fail "--ollama maybe: exit $rc"
rc=$(run --memory maybe); [ "$rc" = 2 ] && pass "--memory takes yes or no" || fail "--memory maybe: exit $rc"
rc=$(run --instance t9 --memory yes); [ "$rc" = 2 ] && grep -q "production's" $T/out && pass "--memory on an instance: refused (exit 2)" || fail "instance with --memory: exit $rc: $(cat $T/out)"
# the memory service is not chosen by default (owner, 2026-12-17: Paranoia works without it): part_choice with nothing recorded, given or there is "no", and then no address is written
[ "$(part_choice "" "" no no)" = no ] && pass "memory: nothing recorded, given or there -> no" || fail "memory default: $(part_choice "" "" no no)"
grep -q 'mem=""' ops/instance.sh && grep -q '\[ "$MEMORY" != yes \] || mem=' ops/instance.sh && pass "env_files writes the memory address only with AO_MEMORY=yes" || fail "env_files writes AO_MEMORY_URL unconditionally"
[ -z "$(ls -A $T/etc2)" ] && pass "and nothing was written to the copy's /etc/ao_app" || fail "written: $(ls -A $T/etc2)"

echo "== 5. timers: enabled only at their first install"
I=$(cat ops/install.sh ops/install-*.sh)   # the install and the steps it shares with ops/deploy.sh
n=$(grep -c 'enable --now [a-z-]*\.timer' <<<"$I"); g=$(grep -cE '\[ "\$first" = no \] \|\| (asu [a-z_]* '"'"'systemctl --user|systemctl) enable --now [a-z-]*\.timer' <<<"$I")   # a user's timer or a root one
[ "$n" -ge 1 ] && [ "$n" = "$g" ] && pass "$n timer enables in ops/install.sh, each behind its first-install test" || fail "$n timer enables, $g guarded"
grep -q 'disable --now ao-ci.timer' <<<"$I" && grep -q 'ao-ci.timer' <<<"$I" && pass "ops/install.sh stops, disables and removes an enabled ao-ci.timer (the nightly is a Forgejo workflow)" || fail "ops/install.sh does not retire an enabled ao-ci.timer"
echo "== 6. the CI cleanup timer (ci/cleanup.sh must not depend on the nightly switch)"
U=ops/units/ao-ci-cleanup
[ -f $U.service ] && [ -f $U.timer ] && grep -q '^ExecStart=/srv/ao_ci/src/ci/lock.sh /srv/ao_ci/src/ci/cleanup.sh$' $U.service && grep -q '^Type=oneshot$' $U.service && pass "ao-ci-cleanup.service: a oneshot that runs ci/cleanup.sh under the CI lock" || fail "ao-ci-cleanup.service missing or not a lock.sh oneshot"
[ -f $U.timer ] && grep -q '^OnCalendar=daily$' $U.timer && grep -q '^Persistent=true$' $U.timer && grep -q '^RandomizedDelaySec=' $U.timer && pass "ao-ci-cleanup.timer: daily, persistent, randomized" || fail "ao-ci-cleanup.timer missing or not daily/persistent/randomized"
grep -q 'for u in ao-ci.service ao-ci-slice.service ao-ci-cleanup.service ao-ci-cleanup.timer;' <<<"$I" && grep -q "enable --now ao-ci-cleanup.timer" <<<"$I" && pass "ops/install.sh installs both units and enables the timer" || fail "ops/install.sh does not install/enable ao-ci-cleanup"
finish
