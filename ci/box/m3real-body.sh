# sourced by ci/box/M3.2.sh and ci/box/M3.3.sh (root halves): read the two provider keys from the real vault (READ ONLY, by length never shown), hand them by environment name to ONE process (ci/real/M3real.sh
# as ao_ci, under the slice-3 lock, niced), which gives them to a stand-in vault; then check that neither key is in any output or run directory. Needs boxlib-body.sh sourced first and $OUT set.
m3real() { # SECTION
  local section=$1 bt OR CC rc
  as ao_ci bash -c "cd $SRC && . ci/lib.sh && go build -o bin/ ./cmd/... && ci/harness-proof/stage.sh >/dev/null && ci/stack up pg images wall >/dev/null 2>&1 && echo stack-ok" 2>&1 | tail -n 3 | sed 's/^/   /'
  bt=$(role_token broker); [ -n "$bt" ] && pass "AppRole token (ao-broker, read only)" || fail "approle token"
  OR=$(bao_read "$bt" agent_orchestrator providers/openrouter api_key); CC=$(bao_read "$bt" agent_orchestrator providers/anthropic oauth_token)
  [ -n "$OR" ] && pass "OpenRouter key read (${#OR} chars, not shown)" || fail "no openrouter key"
  [ -n "$CC" ] && pass "Claude token read (${#CC} chars, not shown)" || fail "no claude token"
  local U0 U1; usage() { curl -s -H @<(printf 'Authorization: Bearer %s' "$OR") https://openrouter.ai/api/v1/key | jq -c '.data|{usage,limit,limit_remaining}'; }
  echo "OpenRouter key before: $(usage)"; U0=$(usage | jq -r .usage)
  export FAKE_VAULT_OR="$OR" FAKE_VAULT_CC="$CC"
  ( cd / && sudo --preserve-env=FAKE_VAULT_OR,FAKE_VAULT_CC -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) SECTION=$section TRO_HARNESS="${TRO_HARNESS:-alternate}" PI_MODEL="${PI_MODEL:-cohere/north-mini-code:free}" bash -c "cd $SRC && flock /srv/ao_ci/s3.lock nice -n 10 ci/real/M3real.sh" ) 2>&1 | ci_tee $OUT/item-$section.txt | sed 's/^/   /'
  rc=${PIPESTATUS[0]}; [ "$rc" = 0 ] && pass "M3real $section ran green" || fail "M3real $section exit $rc"
  unset FAKE_VAULT_OR FAKE_VAULT_CC
  echo "OpenRouter key after: $(usage)"; U1=$(usage | jq -r .usage); echo "   cost on OpenRouter: $(python3 -c "print(round($U1-$U0,6))") USD (counter lags a few seconds)"
  local leak=0 v; for v in "$OR" "$CC"; do { secret_in "$v" -l /tmp/m3real-box.log; ci_secret_in "$v" "-rl $OUT /srv/ao_ci/data/m3real"; } 2>/dev/null | grep -q . && leak=1; done
  [ $leak = 0 ] && pass "neither provider key appears in the output or in the instance's run directories" || fail "a real credential value is on disk or in output"
}
