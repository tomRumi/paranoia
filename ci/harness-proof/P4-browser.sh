#!/usr/bin/env bash
# M0.6 proof 4: Playwright MCP 0.0.83 by stdio inside the env under design 6.2 flags + the browser seccomp profile, driven by a scripted fake model through Pi and the CLI. No cost.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
squid_allow provider mcphost
export PROVIDER_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)" ANTHROPIC_API_KEY="FAKEKEY-CANARY-$(openssl rand -hex 8)"
EXE=/opt/pw-browsers/chromium_headless_shell-1247/chrome-headless-shell-linux64/chrome-headless-shell
PW="{\"mcp\":[{\"name\":\"playwright\",\"command\":\"sh\",\"args\":[\"-c\",\"cd /outbox && exec /usr/local/bin/playwright-mcp --headless --isolated --executable-path $EXE --proxy-server http://egress:3128 --output-dir /outbox/browser --file-paths absolute\"]}]}"
png_w() { python3 -I -c "import struct,sys;d=open(sys.argv[1],'rb').read(24);print(struct.unpack('>II',d[16:24])[0])" "$1" 2>/dev/null; }
one() { # name harness mode
  local n=$1 h=$2 mode=$3 R sec hd
  R=$(mkrun $n); inbox_msg $R PRF-1 "Open the test page and take screenshots at three widths."; fake_ctl browser
  if [ $h = pi ]; then role_json $R pi anthropic claude-haiku-4-5 http://provider:18200 "$PW"; hd=$PIDIR; sec=PROVIDER_API_KEY; else role_json $R claude anthropic claude-haiku-4-5 http://provider:18200 "$PW"; hd=$CCDIR; sec=ANTHROPIC_API_KEY; fi
  jq -c '. + {max_turns:30}' $R/config/role.json > $R/config/r2 && mv $R/config/r2 $R/config/role.json
  local mark; mark=$(squid_mark)
  RUN_TIMEOUT=240 wake $n $mode $hd --browser --secret $sec -- /opt/harness/run start /inbox/msg.json
  echo "   [$h/$mode] exit=$RC peak RAM=${PEAK_MIB} MiB (limit 1g)"
  [ $RC = 0 ] && pass "$h/$mode: run ended 0" || { fail "$h/$mode: exit $RC"; tail -n 3 $R/outbox/pi-err.txt $R/outbox/claude-err.txt 2>/dev/null | sed 's/^/      /'; }
  local ws; ws=$(for f in $R/outbox/browser/*.png; do [ -s "$f" ] && png_w "$f"; done 2>/dev/null | sort -n | tr '\n' ' ')
  [ "$ws" = "390 768 1280 " ] && pass "$h/$mode: three screenshots in /outbox/browser with widths $ws(px), written in $mode mode ($(ls -l $R/outbox/browser/*.png | awk '{print $5}' | tr '\n' ' ')bytes)" || { fail "$h/$mode: screenshots wrong, widths '$ws'"; ls $R/outbox/browser 2>&1 | head -n 6 | sed 's/^/      /'; }
  sleep 2   # squid logs to stdout with a short delay
  local ev; ev=$R/outbox/pi-events.jsonl; [ $h = claude ] && ev=$R/outbox/claude-stream.jsonl
  grep -q 'ERR_TUNNEL_CONNECTION_FAILED' $ev && pass "$h/$mode: the denied host failed closed in the browser (net::ERR_TUNNEL_CONNECTION_FAILED)" || fail "$h/$mode: no tunnel error for the denied host"
  squid_wait $mark 'CONNECT denied.example.invalid:443 TCP_DENIED' && pass "$h/$mode: squid logged CONNECT denied.example.invalid:443 TCP_DENIED (403, or aborted by the client)" || fail "$h/$mode: no TCP_DENIED line"
  squid_wait $mark 'mcphost' && pass "$h/$mode: the allowed host mcphost was reached through squid" || fail "$h/$mode: no squid line for mcphost"
  local last; if [ $h = pi ]; then last=$(jq -rs '[.[]|select(.type=="message_end" and .message.role=="toolResult")]|last|.message.content|map(.text//"")|join("")' $ev); else last=$(jq -rs '[.[]|select(.type=="user")|.message.content[]?|select(.type=="tool_result")]|last|.content|if type=="array" then map(.text//"")|join("") else . end' $ev); fi
  local cap; cap=$(echo "$last" | grep -o 'CapEff:[[:space:]]*[0-9a-f]*' | head -n 1 | tr -d '[:space:]'); local nsb; nsb=$(echo "$last" | grep -A1 'SANDBOX-FLAG-COUNT' | tail -n 1 | tr -dc '0-9')
  echo "   in the container at the end of the run: $cap ; processes with --no-sandbox: ${nsb:-?}"
  [ "$cap" = CapEff:0000000000000000 ] && pass "$h/$mode: CapEff 0 (cap-drop ALL holds with the browser running)" || fail "$h/$mode: CapEff not 0 ($cap)"
  [ "${nsb:-x}" = 0 ] && pass "$h/$mode: no process runs with --no-sandbox (Chromium's own sandbox on, seccomp profile = default plus chroot)" || fail "$h/$mode: sandbox flag count '${nsb:-}'"
  grep -c "playwright" $ev | sed "s/^/   [$h\/$mode] lines mentioning playwright tools in events: /"
  recq -r 'select(.path|test("^/v1/messages"))|.body.tools|map(.name)|map(select(test("browser_")))|join(",")' | head -n 1 | sed "s/^/   [$h] browser tool names seen by the model: /" | cut -c1-260
  recq -r 'select(.path|test("^/v1/messages"))|.len' | head -n 1 | sed "s/^/   [$h] first request bytes with the browser tools: /"
}
echo "== P4.0 the env has no way out except squid"
podman run --rm --network aoci-run-net localhost/aoci-env:1 sh -c 'getent hosts example.com >/dev/null && echo DNS-WORKS || echo no-dns; curl -sS -m 5 -o /dev/null http://example.com 2>&1 | tail -n 1' 2>&1 | sed 's/^/   /' | head -n 3
podman run --rm --network aoci-run-net localhost/aoci-env:1 sh -c 'getent hosts example.com >/dev/null' && fail "name resolution works inside the internal network" || pass "no name resolution and no direct route from the run network (browser without proxy fails: net::ERR_NAME_NOT_RESOLVED class)"
for spec in "p4a pi rw" "p4b pi ro" "p4c claude rw"; do set -- $spec; echo "== P4 $2 in $3 mode"; one $1 $2 $3; done
finish
