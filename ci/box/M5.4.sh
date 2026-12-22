#!/usr/bin/env bash
# M5.4 root half, as root on the box: the gateway against the REAL target copy's MCP over HTTPS (backlog M5.4). The owner's config (AO_CONFIG_DIR, ci/owner.sh) names the server that fills a
# project's target slot, its URL and the secret refs of its credentials (vault path and field); they are READ from the vault (read only, by the broker's AppRole; the length is shown, never the value) and handed to ONE process by environment name; the test calls only
# read tools and never the dangerous one. A host on the never list (the real site) is refused.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
exec > >(tee /tmp/m54-box.log) 2>&1
OUT=/srv/ao_ci/data/out/M5.4; as ao_ci mkdir -p $OUT
TGT=$(owner_target); [ -n "$OWNER_CFG" ] || { echo "NOT RUN  M5.4 against the real target: $NO_OWNER_CFG"; finish; exit 0; }
MCPF=$OWNER_CFG/mcp/$TGT.json; [ -n "$TGT" ] && [ -f "$MCPF" ] && pass "the target is the server $TGT of the owner's config" || { fail "no owner project's target slot names an exported server"; finish; }
ref() { jq -r --arg n "$1" ".[] | select(.name==\$n) | .$2" "$OWNER_CFG/secret-refs.json"; }   # a secret ref's path or field, by its name
URL=$(jq -r '.url' $MCPF); CP=$(ref "$(jq -r '.rw_secret' $MCPF)" path); CF=$(ref "$(jq -r '.rw_secret' $MCPF)" field); UF=$(ref "$(jq -r '.user_secret' $MCPF)" field); MOUNT=${CP%%/*}; VPATH=${CP#*/}
host=$(printf '%s' "$URL" | sed -E 's#https?://([^/:]+).*#\1#')
if grep -qiFx -- "$host" /etc/ao_app/never-hosts 2>/dev/null; then fail "REFUSED: the target's host is on the never list (the real site)"; finish; fi
pass "the target's host is not on the never list"
bt=$(role_token broker); [ -n "$bt" ] && pass "AppRole token (ao-broker, read only)" || fail "approle token"
N=$(bao_read "$bt" $MOUNT $VPATH $UF); P=$(bao_read "$bt" $MOUNT $VPATH $CF); unset bt
[ -n "$N" ] && [ -n "$P" ] && pass "the target's credentials read from the vault (user ${#N}, password ${#P} characters; not shown)" || { fail "the vault entry is incomplete"; finish; }
export TARGET_MCP_URL="$URL" TARGET_MCP_USER="$N" TARGET_MCP_PASS="$P" AO_REQUIRE_TARGET=1; unset N P
( cd / && sudo --preserve-env=TARGET_MCP_URL,TARGET_MCP_USER,TARGET_MCP_PASS,AO_REQUIRE_TARGET -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) bash -c "cd $SRC && . ci/lib.sh && ci/stack up pg >/dev/null 2>&1 && export AO_TEST_DSN=\"host=\$PGSOCK user=ao_ci dbname=postgres\" && go test -count=1 -v -run TestTheGatewayReachesTheRealTargetMCP ./pkg/broker" ) 2>&1 | ci_tee $OUT/gateway-real.log | grep -E '^(--- |ok|FAIL|\s+target_test)' | sed 's/^/   /'
rc=${PIPESTATUS[0]}; [ "$rc" = 0 ] && pass "the gateway served tools/list and tools/call from the real target's MCP in ro, rw and rw with the dangerous flag" || fail "real target test exit $rc"
as ao_ci grep -q -- '--- PASS: TestTheGatewayReachesTheRealTargetMCP' $OUT/gateway-real.log && pass "the test passed (it was not skipped)" || fail "the real test did not pass"
leak=0; for v in "$TARGET_MCP_USER" "$TARGET_MCP_PASS"; do { secret_in "$v" -l /tmp/m54-box.log; ci_secret_in "$v" "-rl $OUT"; } 2>/dev/null | grep -q . && leak=1; done
[ $leak = 0 ] && pass "neither the target's user name nor the password appears in the output or the evidence" || fail "a target credential value is on disk or in output"
unset TARGET_MCP_USER TARGET_MCP_PASS
as ao_ci chmod -R a+rX $OUT 2>/dev/null
finish
