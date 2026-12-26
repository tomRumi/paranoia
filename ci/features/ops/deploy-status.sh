#!/usr/bin/env bash
# ops-backend: what the Update Paranoia page says after a deploy (ops/autodeploy.sh deploy_text, from ops/deploy.sh's exit and its notes), without a box.
#   These are the words used when deploy.sh left none of its own (ops/outcome.sh; ci/features/ops/update-outcome.sh reads those).
#   exit 0 healthy; 1 failed, and nobody looked what runs, so it is not claimed; 3 stopped before any change ("nothing was deployed; the proxy step failed: <reason>", never
#   "failed its deploy" or "runs again"); 4 the new revision runs, a part did not follow. The reason is the step's own last line (ops/deploy.sh stop_reason), without bash's
#   "<file>: line N:" prefix. Found 2026-12-16: the first deploy of 2.1.29 stopped at the proxy step and the page said "failed its deploy; the previous revision runs again".
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
fn() { awk -v f="$1() {" 'index($0, f) == 1 { print; if (/}$/) exit; on = 1; next } on { print } on && /^}/ { exit }' "$2"; }   # one function's text, as the script has it
eval "$(fn deploy_text ops/autodeploy.sh)"; eval "$(fn stop_reason ops/outcome.sh)"
type deploy_text >/dev/null 2>&1 && type stop_reason >/dev/null 2>&1 || { fail "ops/autodeploy.sh has no deploy_text or ops/outcome.sh no stop_reason"; finish; exit; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; ST=$T; tip=ceb366bc0000000000000000000000000000000; ver=2.1.29; dep=e81d5736a275645ecca305f4a7434fa16d0d4ea7
r=$(printf 'RESULT squid_unit=same\n/usr/local/lib/paranoia/ceb366bc/ops/squid/install.sh: line 9: IMG_SQUID: pins missing\n' | stop_reason)
[ "$r" = "IMG_SQUID: pins missing" ] && pass "stop_reason: the step's own words ($r)" || fail "stop_reason: '$r'"
echo "nothing was deployed; the proxy step failed: $r" > $ST/notes; t=$(deploy_text 3)
[ "$t" = "main ceb366b (2.1.29): nothing was deployed; the proxy step failed: IMG_SQUID: pins missing. e81d573 runs on, unchanged." ] && pass "exit 3: $t" || fail "exit 3: $t"
: > $ST/notes; t=$(deploy_text 1); [ "$t" = "main ceb366b (2.1.29) failed its deploy (exit 1). What runs now was not checked: see the Health page and journalctl -u paranoia-autodeploy." ] && pass "exit 1: $t" || fail "exit 1: $t"
t=$(deploy_text 0); [ "$t" = "main ceb366b (2.1.29) runs on production, healthy." ] && pass "exit 0: $t" || fail "exit 0: $t"
echo "ops/install-ntfy.sh did not finish: that part keeps its previous release" > $ST/notes; t=$(deploy_text 0)
[ "$t" = "main ceb366b (2.1.29) runs on production, healthy. ops/install-ntfy.sh did not finish: that part keeps its previous release" ] && pass "exit 0 with a note: the note is on the page" || fail "exit 0 with a note: $t"
echo "the egress proxy does not serve its release" > $ST/notes; t=$(deploy_text 4)
[ "$t" = "main ceb366b (2.1.29) runs on production, but: the egress proxy does not serve its release" ] && pass "exit 4: $t" || fail "exit 4: $t"
l=$(grep -E '^[a-z]+=\$\(bash "\$R/ops/squid/refresh.sh" \$APP_U ' ops/deploy.sh)
grep -q 'exit 3' <<<"$l" && grep -q 'stop_reason' <<<"$l" && pass "ops/deploy.sh stops at the proxy step with exit 3 and the step's reason" || fail "ops/deploy.sh's proxy step: $l"
finish
