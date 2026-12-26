#!/usr/bin/env bash
# ops-backend, PAR-26: an update that cannot work is refused before anything is changed, in words that say "nothing was deployed" and what to do. Above all a release without the memory
# service on an install that has it connected (2026-12-25: the update stopped half way at ops/memory/install.sh). The real ops/deploy.sh and ops/install.sh on the stand-in box of
# update-rig.sh; "nothing changed" is the installed files with their bytes and the database's schema and rows.
# Run: testdb bash ci/features/ops/update-refusals.sh
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/features/ops/lib/update-rig.sh
rig_new refusals; mkrel old 1 healthy hms; mkrel new 2 healthy nohms breaking
RIG_MEMORY=yes; export RIG_MEMORY
rig_deploy old; [ $RC = 0 ] && pass "a version is deployed with the memory service connected" || { fail "first deploy: exit $RC"; show; finish; }
files=$(rig_snapshot); data=$(rig_data)
WHY="the memory service is connected on this install, and this release carries no memory service ($T/rel-new/bin/hms is missing or not executable). Build the release with it: HMS_REPO=<checkout of harness-memory> ops/release-build.sh <out dir>"
unchanged() {
  [ "$(rig_snapshot)" = "$files" ] && pass "$1: programs, trees, scripts, connectors, settings files and units are as before" || { fail "$1: the install changed"; diff <(echo "$files") <(rig_snapshot) | sed 's/^/      /'; }
  [ "$(rig_data)" = "$data" ] && pass "$1: the schema version and the data are as before" || fail "$1: the database changed"
}

echo "== 1. ops/deploy.sh"
rig_deploy new
[ $RC = 3 ] && [[ $OUT == *"$WHY"* ]] && grep -q 'nothing was deployed' <<<"$OUT" && pass "refused with exit 3: $(said | cut -c1-90)..." || { fail "not refused: exit $RC"; show; }
unchanged deploy
[ "$(status_field state)" = failed ] && [[ $(status_field text) == *"$WHY"* ]] && grep -q 'nothing was deployed' <<<"$(status_field text)" && pass "the Update page's status file says the same" || fail "status: $(status_field text)"

echo "== 2. ops/install.sh, the upgrade by hand"
rm -f $RIG/state/deploy/status.json
rig_install new
[ $RC = 3 ] && [[ $OUT == *"$WHY"* ]] && grep -q 'Nothing was deployed' <<<"$OUT" && pass "refused with exit 3" || { fail "not refused: exit $RC"; show; }
unchanged install

echo "== 3. the other stops before a change say it too"
mv $RIG/etc/never-hosts $RIG/etc/never-hosts.away; rig_deploy new
[ $RC = 3 ] && grep -q 'never-hosts is missing' <<<"$OUT" && grep -q 'nothing was deployed' <<<"$(said)" && pass "no never list: exit 3, nothing was deployed" || { fail "never list: exit $RC"; show; }
mv $RIG/etc/never-hosts.away $RIG/etc/never-hosts
mkrel withhms 3 healthy hms breaking; RIG_SQUID_SAYS="IMG_SQUID: pins missing" rig_deploy withhms
[ $RC = 3 ] && grep -q 'nothing was deployed; the proxy step failed: IMG_SQUID: pins missing' <<<"$(said)" && pass "the proxy step: exit 3, its reason, nothing was deployed" || { fail "proxy: exit $RC"; show; }
unchanged "the other stops"
finish
