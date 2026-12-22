#!/usr/bin/env bash
# M0.6 acceptance, as root on the box: harnesses, key path (slice-0 form: key from OpenBao as environment), real MCP, browser, vision.
# $PROOFS (optional) = space separated subset, e.g. "P1 P2". Real keys are read through the ao-broker AppRole and handed to ONE process each, by environment name, never on a command line.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
exec > >(tee /tmp/m06-box.log) 2>&1
OUT=/srv/ao_ci/data/out/M0.6; as ao_ci mkdir -p $OUT
want() { [ -z "${PROOFS// }" ] && return 0; case " $PROOFS " in *" $1 "*) return 0;; esac; return 1; }
runp() { # script-name [ENVNAME...]  : run ci/harness-proof/<name>.sh (or the owner's projects/*/<name>.sh, ci/owner.sh) as ao_ci under the CI lock, from the CI tree; the named variables (already exported here) travel by environment only
  local p=$1; shift; local f=ci/harness-proof/$p.sh; [ -f $REL/$f ] || f=$(ls ${OWNER_CFG:-/nonexistent}/projects/*/$p.sh 2>/dev/null | head -n 1); local pres="HOME_UNUSED"; for v in "$@"; do pres="$pres,$v"; done
  ( cd / && sudo --preserve-env=$pres -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) bash -c "cd $SRC && $f" ) 2>&1 | ci_tee $OUT/$p.txt | sed 's/^/   /'
  [ "${PIPESTATUS[0]}" = 0 ] && pass "$p: all its checks passed" || fail "$p: some checks failed (see above)"
}
echo "== 0. stage the harness trees and start the test stack (as ao_ci)"
as ao_ci bash -c "cd $SRC && bash -c 'ci/harness-proof/stage.sh && ci/stack up'" 2>&1 | tail -n 4 | sed 's/^/   /'
bt=$(role_token broker); wt=$(role_token writer); [ -n "$bt" ] && [ -n "$wt" ] && pass "AppRole tokens (ao-broker read, ao-secret-writer write)" || fail "approle tokens"
OR_KEY=$(bao_read "$bt" agent_orchestrator providers/openrouter api_key); CC_TOKEN=$(bao_read "$bt" agent_orchestrator providers/anthropic oauth_token)
[ -n "$OR_KEY" ] && pass "OpenRouter key read from agent_orchestrator/providers/openrouter (${#OR_KEY} chars, not shown)" || fail "no openrouter key"
[ -n "$CC_TOKEN" ] && pass "Claude token read from agent_orchestrator/providers/anthropic (${#CC_TOKEN} chars, not shown)" || fail "no claude token"
usage() { curl -s -H @<(printf 'Authorization: Bearer %s' "$OR_KEY") https://openrouter.ai/api/v1/key | jq -c '.data|{usage,limit,limit_remaining,is_free_tier}'; }
echo "OpenRouter key usage before: $(usage)"; U0=$(usage | jq -r .usage)

export MCPTOK_MEM="" PROVIDER_API_KEY="$OR_KEY" CLAUDE_CODE_OAUTH_TOKEN="$CC_TOKEN"
echo "== fake provider proofs (no cost)"
want P1  && { echo "-- P1 Pi on the fake";               PROVIDER_API_KEY= CLAUDE_CODE_OAUTH_TOKEN= MCPTOK_MEM= runp P1-pi-fake; }
want P2  && { echo "-- P2 Claude CLI on the fake";        PROVIDER_API_KEY= CLAUDE_CODE_OAUTH_TOKEN= MCPTOK_MEM= runp P2-claude-fake; }
want P3  && { echo "-- P3 MCP over HTTP under both";      PROVIDER_API_KEY= CLAUDE_CODE_OAUTH_TOKEN= MCPTOK_MEM= runp P3-mcp-fake; }
want P3c && { echo "-- P3c MCP over HTTPS under both";    PROVIDER_API_KEY= CLAUDE_CODE_OAUTH_TOKEN= MCPTOK_MEM= runp P3c-mcp-tls; }
want P3b && { echo "-- P3b hms on the product path (launcher, forwarder, gateway, CI hms)"; PROVIDER_API_KEY= CLAUDE_CODE_OAUTH_TOKEN= runp P3b-memory; }
want P4  && { echo "-- P4 Playwright MCP + Chromium under the walls"; PROVIDER_API_KEY= CLAUDE_CODE_OAUTH_TOKEN= MCPTOK_MEM= runp P4-browser; }
# project-specific proofs live with the owner's project: projects/<slug>/box-proof.sh of the owner's config (names and fields are read there, never here)
[ -n "$OWNER_CFG" ] || echo "NOT RUN  the owner's project proofs (P8): $NO_OWNER_CFG"
for pp in ${OWNER_CFG:+$OWNER_CFG/projects/*/box-proof.sh}; do [ -f "$pp" ] && . "$pp"; done
echo "== real model proofs (spend rule: free models; Max minimal)"
want P5  && { echo "-- P5 Pi on a free OpenRouter model"; CLAUDE_CODE_OAUTH_TOKEN= MCPTOK_MEM= runp P5-pi-real PROVIDER_API_KEY; }
want P7  && { echo "-- P7 vision: free VL model reads pixels"; CLAUDE_CODE_OAUTH_TOKEN= MCPTOK_MEM= runp P7-vision PROVIDER_API_KEY; }
want P6  && { echo "-- P6 CLI on Max (haiku then sonnet)"; PROVIDER_API_KEY= MCPTOK_MEM= runp P6-claude-max CLAUDE_CODE_OAUTH_TOKEN; }
echo "OpenRouter key usage after: $(usage)"; U1=$(usage | jq -r .usage); echo "   cost of this whole box run on OpenRouter: $(python3 -c "print(round($U1-$U0,6))") USD (key usage counter, lags a few seconds)"
echo "== no secret in any output or run directory"
leak=0; for v in "$OR_KEY" "$CC_TOKEN" "${SEED_SECRET_VALUES:-}"; do [ -n "$v" ] || continue; w=$({ secret_in "$v" -l /tmp/m06-box.log; ci_secret_in "$v" "-rl $OUT /srv/ao_ci/data/runs /srv/ao_ci/data/fake /srv/ao_ci/data/squid"; } 2>/dev/null | head -n 3 | tr '\n' ' '); [ -z "$w" ] || { leak=1; echo "   FOUND in: $w"; }; done
[ $leak = 0 ] && pass "neither the OpenRouter key nor the Claude token appears in the output, any run directory, the fake's record or the squid files" || fail "a real credential value is on disk or in output (see above)"
pat="$(printf 'sk-an%s' t-)|$(printf 'sk-or-%s' v1)"; { as ao_ci grep -rEn "$pat" $OUT; grep -En "$pat" /tmp/m06-box.log; } 2>/dev/null | head -n 2 | grep . && fail "key-shaped text in the output" || pass "no provider-key-shaped pattern in the output"
as ao_ci chmod -R a+rX $OUT 2>/dev/null
finish
