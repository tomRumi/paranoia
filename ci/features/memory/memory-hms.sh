#!/usr/bin/env bash
# M4.1 on the CI box (backlog M4.1, memory through the broker, seeded; since M7.0 the memory is hms): the Go tests against a REAL hms (pkg/memory: tokens, staged notes, isolation between namespaces; pkg/broker: the
# mounts, the run's own token, the secret-by-value refusal, the tool list in ro and rw; pkg/ready, pkg/render), then the seed command end to end with the real broker, the CI hms (18766) and a stand-in vault: every
# namespace more than zero, the same on a second run, the three memory servers as ordinary rows with a templated credential and one token per agent per project, the token files digests only.
# The box's own hms is not part of CI at all.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
DB=ao_ci_m41; RD=/srv/ao_ci/data/m41; VPORT=8216; . ci/prod/m4lib.sh; trap m4_down EXIT
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg hms >/dev/null 2>&1
export AO_TEST_HMS_BIN=$HM/bin/hms AO_REQUIRE_MEMORY=1   # the Go tests start an hms of their own from this binary (the one built at the pin); with AO_REQUIRE_MEMORY=1 a missing binary is a failure, not a skip
out=$(go test -count=1 -v ./pkg/memory ./web/screens/memory ./pkg/provision ./pkg/ready ./pkg/render 2>&1; go test -count=1 -v -run 'TestARunOfOneProject|TestAMemoryMount|TestAProjectGets|TestASecretIsFound|TestACallWith|TestGateway|TestReady' ./pkg/broker 2>&1); echo "$out" | grep -E '^(--- |ok|FAIL)' | sed 's/^/      /'
echo "$out" | grep -qE '^(FAIL|--- FAIL)' && { fail "tests"; echo "$out" | grep -vE '^(=== |--- PASS|PASS|ok)' | tail -n 30; } || pass "the memory, provisioning, readiness, render and broker tests are green ($(echo "$out" | grep -c '^--- PASS') tests)"
for t in TestProjectsOnARealHMS TestTokensOfEachScope TestTheTokenFile TestAnEditedSeedLineRetiresItsOldNote TestAMemoryMountPresentsOnlyTheRunsOwnTokensAndTools TestAProjectGetsOneStagedTokenPerAgentNamedForIt TestASecretIsFoundByItsValueHoweverTheJSONWritesIt TestARunWithItsMemoryIsReady TestReadyMdNamesTheMemoryMountsAndTheSkills TestEveryAgentHasItsOwnTokenInEveryProject TestStagedNotesAreListedWithTheirWriterAndVerifyAndRetireLeaveAHistoryRow TestAListCutAtTheCapSaysSo; do
  echo "$out" | grep -q -- "--- PASS: $t" && pass "$t" || fail "$t did not pass or did not run"
done
m4_up
for pass_n in 1 2; do
  seedout=$(bin/ao memory seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" 2>&1); rc=$?; echo "$seedout" | sed 's/^/      /'
  [ $rc = 0 ] && pass "ao memory seed, run $pass_n, exit 0" || fail "ao memory seed, run $pass_n exit $rc"
  for ns in ao-shared ao-a-architect ao-a-engineer ao-a-reviewer ao-a-tester ao-p-check ao-p-demo ao-p-second; do
    n=$(echo "$seedout" | awk -v ns="$ns" '$2==ns{print $(NF-1)}')
    [ -n "$n" ] && [ "$n" -gt 0 ] && pass "run $pass_n: namespace $ns holds $n active notes" || fail "run $pass_n: namespace $ns holds ${n:-nothing}"
  done
  [ $pass_n = 1 ] && first="$seedout"
done
[ "$(echo "$first" | grep -E '^namespace' | awk '{print $2, $(NF-1)}')" = "$(echo "$seedout" | grep -E '^namespace' | awk '{print $2, $(NF-1)}')" ] && pass "the second run holds the same counts: seeding twice adds nothing" || fail "the counts changed between the two runs"
# memory is three ordinary mcp_servers rows (migration 0101): http, a templated credential (project and agent in it), a tool list, handed to every run, and the gateway refuses what carries a run's own secret
n=$(q "select count(*) from ao.mcp_servers where name in ('project_memory','agent_memory','shared_memory') and transport='http' and url like 'http://127.0.0.1:18766/%' and cred_path is not null and cred_field is not null and all_runs and keeps and rw_secret_ref_id is null and ro_secret_ref_id is null")
[ "$n" = 3 ] && pass "the three memory servers are rows of mcp_servers (shown in Setup): the CI hms, a templated credential, every run, keeps-what-it-is-sent, no fixed secret" || fail "mcp_servers rows: $n of 3 as they should be"
[ "$(q "select string_agg(name||'='||cred_path||'#'||cred_field||'#'||array_to_string(tools,','), ' ' order by name) from ao.mcp_servers where name like '%_memory'")" = "agent_memory=agent_orchestrator/memory/ao-a-{agent}#agent#recall,learn,retire project_memory=agent_orchestrator/memory/ao-p-{project}#run.{agent}#recall,learn shared_memory=agent_orchestrator/memory/ao-shared#read#recall" ] && pass "the credential templates and the tool lists are the design's (project: run.{agent}, recall+learn; notebook: agent, +retire; shared: read, recall only)" || fail "templates or tools: $(q "select string_agg(name||'='||cred_path||'#'||cred_field||'#'||array_to_string(tools,','), ' ' order by name) from ao.mcp_servers where name like '%_memory'")"
[ "$(q "select count(*) from ao.mcp_tools t join ao.mcp_servers s on s.id=t.server_id where s.name like '%_memory' and t.class<>'read'")" = 0 ] && pass "every tool of the memory mounts is classed read (a note changes no outside system and lands unverified)" || fail "a memory tool is not read"
# per-agent tokens (D2): the template of EVERY (project, agent) and of every agent's notebook and the shared space names a secret_refs row that exists, and a project holds the owner's token plus one per agent
miss=$(q "select count(*) from ao.projects p cross join ao.agents a where a.archived_at is null and not exists (select 1 from ao.secret_refs r where r.bao_path=replace((select cred_path from ao.mcp_servers where name='project_memory'),'{project}',p.slug) and r.bao_field=replace((select cred_field from ao.mcp_servers where name='project_memory'),'{agent}',a.name))")
[ "$miss" = 0 ] && pass "every agent of every project ($(q "select count(*) from ao.projects") projects x $(q "select count(*) from ao.agents where archived_at is null") agents) has the token its template names (secret_refs row run.<agent>)" || fail "$miss (project, agent) pairs have no token row"
miss=$(q "select count(*) from ao.agents a where a.archived_at is null and not exists (select 1 from ao.secret_refs r where r.bao_path='agent_orchestrator/memory/ao-a-'||a.name and r.bao_field='agent')")
[ "$miss" = 0 ] && pass "every agent has its notebook token" || fail "$miss agents have no notebook token"
[ "$(q "select count(*) from ao.secret_refs where bao_path='agent_orchestrator/memory/ao-shared' and bao_field in ('admin','read')")" = 2 ] && pass "the shared space holds the owner's token and a read token" || fail "ao-shared tokens"
[ "$(q "select count(*) from ao.secret_refs where bao_path like 'agent_orchestrator/memory/ao-p-%' and bao_field='run'")" = 0 ] && pass "no shared project run token is left (one per agent, never one for all)" || fail "a shared run token row is left"
for p in $(q "select slug from ao.projects"); do
  n=$(q "select count(*) from ao.secret_refs where bao_path='agent_orchestrator/memory/ao-p-$p'"); w=$(( 1 + $(q "select count(*) from ao.agents where archived_at is null") ))
  [ "$n" = "$w" ] && pass "project $p: $n token rows (the owner's and one per agent)" || fail "project $p: $n token rows, want $w"
done
# hms's side: a token file per namespace, mode 0640, digests only (64 hex), each project's file naming one staged token per agent and the owner's
for ns in ao-shared ao-a-architect ao-p-demo; do
  f=$HMS_TOKENS/$ns.json; [ "$(stat -c %a $f 2>/dev/null)" = 640 ] && pass "$ns: token file mode 640" || fail "$ns: token file missing or mode $(stat -c %a $f 2>/dev/null)"
done
want=$( (echo owner; q "select name from ao.agents where archived_at is null") | sort | paste -sd' ')
python3 - $HMS_TOKENS/ao-p-demo.json "$want" <<'PY' && pass "ao-p-demo's token file: version 1, project ao-p-demo, sha256 digests as keys, names the owner + every agent in ao.agents ($want), the owner verifies and no agent does" || fail "ao-p-demo's token file"
import json, re, sys
d = json.load(open(sys.argv[1]))
assert d["version"] == 1 and d["project"] == "ao-p-demo", d.get("project")
assert all(re.fullmatch(r"[0-9a-f]{64}", k) for k in d["tokens"])
names = sorted(v["name"] for v in d["tokens"].values())
assert names == sorted(sys.argv[2].split()), (names, sys.argv[2])
assert [v["name"] for v in d["tokens"].values() if v.get("verify")] == ["owner"]
assert all(v.get("learn_status") == "unverified" for v in d["tokens"].values() if v["name"] != "owner")
PY
# no token value anywhere on disk or in the logs of this instance
leaks=0; for f in $RD/broker.log $RD/vault.log; do grep -Eq '[0-9a-f]{48}' $f && leaks=1; done; [ $leaks = 0 ] && pass "no 48-hex token appears in the broker or vault log" || fail "a token-shaped value is in a log"
echo "      token files of the CI hms: $(ls $HMS_TOKENS | grep -c '^ao-')"
finish
