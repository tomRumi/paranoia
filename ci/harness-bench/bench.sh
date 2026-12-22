#!/usr/bin/env bash
# ci/harness-bench/bench.sh "pi claude" [pi-model] : S2b's T1, T3 and T4, three runs each per harness (backlog M3.1), through run.sh. Harnesses are ALTERNATED run by run (Pi on a free OpenRouter route,
# the CLI on Haiku) so that neither provider's limit is the one that stops the bench. A run that ends with a PROVIDER failure (exit 11, 12, 13: the free route rate-limited us, the login, the harness) is
# infra, not the agent's: it is reported on its own line and repeated once after a pause, and does not count as a miss. Pass: at least 2 of 3 per task and harness. Prints the numbers as they come and a
# table at the end. Each harness's key must be in the environment (see run.sh). Exit 0 whatever the numbers are: the numbers are the result; the verdict is the reader's.
set -uo pipefail; cd "$(dirname "$0")/../.."
HS=${1:?\"pi claude\"}; PM=${2:-}; export BENCH_OUT=${BENCH_OUT:-/srv/ao_ci/data/bench/results-$(date +%Y%m%dT%H%M%S).jsonl}
mkdir -p "$(dirname "$BENCH_OUT")"; : > "$BENCH_OUT"; runs=0; infra=0
# a paid route: BENCH_SPEND_STOP=<usd> stops the bench before the next run once the key's usage counter has grown by that much since the start (the counter lags a few seconds; one run costs cents)
usage() { curl -s -H @<(printf 'Authorization: Bearer %s' "${PROVIDER_API_KEY:-}") https://openrouter.ai/api/v1/key | jq -r '.data.usage // 0'; }
U0=0; [ -n "${BENCH_SPEND_STOP:-}" ] && U0=$(usage)
spent() { python3 -c "print(round($(usage) - $U0, 4))"; }
for T in ${BENCH_TASKS:-t1 t3 t4}; do
  for N in $(seq 1 ${BENCH_RUNS:-3}); do
    for H in $HS; do
      M=""; [ "$H" = pi ] && M=$PM
      if [ -n "${BENCH_SPEND_STOP:-}" ] && [ "$H" = pi ] && python3 -c "import sys;sys.exit(0 if $(spent) >= $BENCH_SPEND_STOP else 1)"; then echo "STOP: the key's usage grew by $(spent) USD since the start (limit $BENCH_SPEND_STOP): no more Pi runs"; STOPPED=1; continue; fi
      for try in 1 2; do
        runs=$((runs+1)); line=$(ci/harness-bench/run.sh $H $T $N $M | tail -n 1); echo "$line"
        if echo "$line" | jq -e '.infra == true' >/dev/null 2>&1; then infra=$((infra+1)); echo "   (infra: a provider failure, not the agent's; pausing 60 s before the repeat)"; [ $try = 1 ] && { sleep 60; continue; }; fi
        break
      done
    done
  done
done
echo "== $runs real-model runs ($infra of them ended in a provider failure)${BENCH_SPEND_STOP:+; spend on the OpenRouter key since the start: $(spent) USD (stop at $BENCH_SPEND_STOP)}${STOPPED:+; STOPPED at the spend limit}"
jq -s -r 'map(select(.infra != true)) | group_by([.harness,.task])[] | "\(.[0].harness) \(.[0].model) \(.[0].task): passed \(map(select(.passed))|length) of \(length)  checks \(map(.checks)|join(" "))  median turns \(map(.turns // 0)|sort|.[(length/2|floor)])  median wall \(map(.wall_s)|sort|.[(length/2|floor)]) s"' "$BENCH_OUT"
echo "results: $BENCH_OUT"
