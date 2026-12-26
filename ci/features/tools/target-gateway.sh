#!/usr/bin/env bash
# M5.4 on the CI box (backlog M5.4, real target tools through the gateway). The target is an HTTPS MCP server behind HTTP Basic, reached by the BROKER's gateway; the run never has the credential.
#   tools/list and tools/call pass through a real TLS server whose answers come as a server-sent stream; ro shows read-class tools only; a tool the table has not seen starts as write; dangerous only
#   in rw with the env's flag; tool_calls rows complete (every call ends); the grant carries no credential; the servers of a run come from the slots its node lists (the project fills them);
#   a project's target server is seeded from its folder's mcp.json; and a RAW call from the run's own network to the target's host is refused at squid (a control proves the check can pass).
# The same gateway against the REAL target copy is the root half: ci/box/M5.4.sh (reads the target credentials from the vault; never here).
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ci/harness-proof/lib.sh   # (harness-proof/lib.sh defines its own pass/fail: sourced first, once)
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null 2>&1
out=$(go test -count=1 -v -run 'TestAGatewayReachesAnHTTPS|TestARunIsGrantedTheServersOfTheSlots|TestFactoryRefusals|TestTheGatewayReachesTheRealTarget' ./pkg/broker 2>&1; go test -count=1 -v -run 'TestAProjectsTarget' ./pkg/seed 2>&1; go test -count=1 -v ./pkg/ready 2>&1 | grep -E '^(--- FAIL|FAIL|ok)'); echo "$out" | grep -E '^(--- |ok|FAIL)' | sed 's/^/      /'
for n in TestAGatewayReachesAnHTTPSTargetBehindBasicAuthAndReadsItsStream TestARunIsGrantedTheServersOfTheSlotsItsNodeListsFromItsProject TestAProjectsTargetServerIsSeededFromItsMcpFile; do
  echo "$out" | grep -q -- "--- PASS: $n " && pass "$n" || { fail "$n did not pass or did not run"; echo "$out" | grep -vE '^(=== |--- PASS|PASS|ok)' | tail -n 12; }
done
echo "$out" | grep -q -- '--- SKIP: TestTheGatewayReachesTheRealTarget' && pass "the real-target test is skipped here on purpose: it needs the vault (ci/box/M5.4.sh)"
# the rest of pkg/broker (the gateway rules) is fast's (go test ./...); not run again here
# the wall: a RAW call to the target's host from the run's network is refused at squid; allowed, the same call works (so the refusal is the list, not a broken path)
# the target and the provider are the owner's (a checkout of the config repository): the server that fills a project's target slot, and the first provider
tgt=$(owner_target)
[ -n "$tgt" ] || { skip_owner "a raw call to the owner's target host is refused at squid (the rule for any host off the list is ci/features/broker/walls.sh's)"; finish; exit 0; }
host=$(jq -r '.url' "$OWNER_CFG/mcp/$tgt.json" | sed -E 's#https?://([^/:]+).*#\1#')
ci/stack need squid >/dev/null 2>&1
squid_allow provider "$(jq -r '.base_url' "$(ls "$OWNER_CFG"/providers/*/provider.json | head -n 1)" | sed -E 's#https?://([^/:]+).*#\1#')"   # the target's host is NOT on the list
mark=$(squid_mark)
code=$(podman run --rm --name aoci-m54-raw --network aoci-run-net -e https_proxy=http://egress:3128 localhost/aoci-env:1 curl -sS -m 10 -o /dev/null -w '%{http_code}' "https://$host/robots.txt" 2>&1 | tail -n 1)
squid_wait $mark "CONNECT $host:443 TCP_DENIED" && pass "a raw CONNECT to the target's host from the run's network is refused by squid (curl said: $code)" || fail "no TCP_DENIED for $host (curl said: $code)"
squid_allow provider "$host"; mark=$(squid_mark)
code=$(podman run --rm --name aoci-m54-raw2 --network aoci-run-net -e https_proxy=http://egress:3128 localhost/aoci-env:1 curl -sS -m 20 -o /dev/null -w '%{http_code}' "https://$host/robots.txt" 2>&1 | tail -n 1)
[ "$code" = 200 ] && pass "control: with the host on the list the same public GET works ($code), so the refusal above is the list" || fail "control: the host was on the list and the GET gave $code"
squid_allow provider
finish
