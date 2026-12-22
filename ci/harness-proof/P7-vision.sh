#!/usr/bin/env bash
# M0.6 proof 7: does a screenshot reach a vision model? Pi + a free vision model on OpenRouter + Playwright MCP. The page draws ZEBRA-4417 on a canvas: the text is NOT in the DOM snapshot,
# so only pixels can give the answer.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
: "${PROVIDER_API_KEY:?}"
squid_allow openrouter.ai mcphost
EXE=/opt/pw-browsers/chromium_headless_shell-1247/chrome-headless-shell-linux64/chrome-headless-shell
PW="{\"mcp\":[{\"name\":\"playwright\",\"command\":\"sh\",\"args\":[\"-c\",\"cd /outbox && exec /usr/local/bin/playwright-mcp --headless --isolated --executable-path $EXE --proxy-server http://egress:3128 --output-dir /outbox/browser --file-paths absolute\"]}]}"
got=0; runs=0
for m in nvidia/nemotron-3.5-super-vl:free; do
  runs=$((runs+1)); n=p7r$runs; R=$(mkrun $n)
  role_json $R pi openai "$m" https://openrouter.ai/api/v1 "$(jq -c '. + {images:true,max_turns:12}' <<<"$PW")"
  inbox_msg $R PRF-1 "Open http://mcphost:8080/page.html with the browser tool, take a screenshot of the page, and tell me exactly what text is drawn inside the red box. Answer with that text only."
  RUN_TIMEOUT=300 wake $n rw $PIDIR --browser --secret PROVIDER_API_KEY -- /opt/harness/run start /inbox/msg.json; sleep 2
  echo "   run $runs: model=$m exit=$RC peak RAM=${PEAK_MIB} MiB"; jq -c '{turns,tool_calls,input_tokens,output_tokens}' $R/outbox/result.json 2>/dev/null | sed 's/^/   result.json: /'
  head -c 300 $R/outbox/turn-*.txt 2>/dev/null | sed 's/^/   answer: /'; echo
  ls $R/outbox/browser/*.png >/dev/null 2>&1 && echo "   screenshots taken: $(ls $R/outbox/browser/*.png | wc -l)"
  grep -q 'ZEBRA-4417\|4417' $R/outbox/turn-*.txt 2>/dev/null && got=1
  grep -rl 'ZEBRA' $R/outbox/browser/*.yml 2>/dev/null | head -n 1 | sed 's/^/   (DOM snapshot mentions ZEBRA, so this would NOT prove vision): /'
done
if [ $got = 1 ]; then pass "a screenshot reached a vision model: $m read ZEBRA-4417 from pixels (canvas text, absent from the DOM snapshot)"
else echo "   NOT PROVED: the vision model did not return the drawn text. Rule then: --image-responses omit and fact-based checks (overflow, bounding boxes, text)."; fail "vision not proved with $m in $runs run(s)"; fi
finish
