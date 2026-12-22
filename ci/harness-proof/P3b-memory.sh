#!/usr/bin/env bash
# M0.6 proof 3b, on the PRODUCT path: the real hms (built at the pin, 127.0.0.1:18766) under the real Pi (the Claude CLI half is NOT RUN, see below), reached the way a run reaches it: role.json names
# http://127.0.0.1:8900/mcp/project_memory, the run's socket forwarder takes it to the broker's gateway, the gateway presents the token its mount's template names for this run (the architect's own staged token of the
# project, D2) and calls hms, which resolves the project from that token. (Memory-rag's squid path and bridge are gone; no run took them.)
# Asserted for each harness, from the stand-in model's record: the tool descriptions reach the model as long as hms lists them; the note this run wrote with learn comes back from recall in a later request, labelled
# `unverified, by architect` (the run token's learn_status and the name it carries; hms's own label, there is no footer); the calls name no project (the token does). Fake model, no cost, no secret.
# Run under ci/run.sh or the box's runp (the CI lock).
set -uo pipefail; cd "$(dirname "$0")/../.."
DB=ao_ci_p3b; PORT=8416; RD=/srv/ao_ci/data/p3b; INST=ao-ci-p3b; NETFIRST=201; NETLAST=210; VPORT=8217; REC=/srv/ao_ci/data/walllm/rec.jsonl; HM=/srv/ao_ci/hms
. ci/prod/m3lib.sh; trap 'rm -f $HM/tokens/ao-p3b-probe.json; m3_cleanup' EXIT
export M3_MEMORY=1; m3_boot pi
echo "== P3b.0 what hms itself lists (from the host, a probe token of a throwaway project, written the way the broker writes a token file)"
PROBE=$(openssl rand -hex 24); dig=$(printf '%s' "$PROBE" | sha256sum | cut -d' ' -f1)
( umask 137; printf '{"version":1,"project":"ao-p3b-probe","tokens":{"%s":{"write":true,"verify":false,"learn_status":"unverified","name":"p3b-probe"}}}\n' "$dig" > $HM/tokens/ao-p3b-probe.json )
export MCPTOK_PROBE=$PROBE; srv=$(python3 -I ci/harness-proof/mcp_tools.py http://127.0.0.1:18766/mcp MCPTOK_PROBE 2>&1); echo "   $srv" | cut -c1-300
echo "$srv" | grep -q '"recall"' && echo "$srv" | grep -q '"learn"' && pass "hms lists recall and learn" || fail "hms list failed: $srv"
echo "NOT RUN  P3b claude on the product path: the CLI takes only anthropic providers, whose base_url the broker pings from the host and the CLI uses from the run network; no CI address serves both (decision 2026-11-09). The CLI's handling of recall results is checked on a real transcript in the M5.6 probe."
for h in pi; do
  echo "== P3b $h: recall, learn, recall through the broker's gateway"
  prov=fake-llm; model=fake-model; ctl() { llm memory ok project_memory:$tag; }
  c=$(post -d "provider=$prov&model=$model&harness=$h&effort=low&max_turns=30&max_output_tokens=4096" $BASE/agents/architect/config); [ "$c" = 303 ] && pass "$h: the architect is set to $h on the stand-in model (Setup page)" || fail "$h: config gave $c"
  tag=RUN-$(date +%s)$h; : > $REC; ctl
  K=$(newcard "P3b $h memory" "Use the memory tools. $tag"); [ -n "$K" ] && pass "$h: a new card $K" || { fail "$h: no card"; continue; }
  place $K refinement >/dev/null
  R=; for i in $(seq 1 60); do R=$(lastrun $K id); [ -n "$R" ] && [ "$(q "select status from ao.runs where id=$R")" != running ] && [ "$(q "select status from ao.runs where id=$R")" != starting ] && break; sleep 2; done
  q "select kind||' '||left(text,160) from ao.log_lines where run_id=$R and kind in ('err','sys') order by seq desc limit 6" | sed "s/^/   log: /"
  post -d "to=backlog&cmd=p3b-tidy-$K" $BASE/cards/$K/move >/dev/null
  echo "   run $R: $(q "select status||' '||coalesce(reason,'') from ao.runs where id=$R")"
  N=$(q "select container_name from ao.runs where id=$R"); jq -e '.harness=="'$h'" and ([.mcp[].name]|index("project_memory"))' $RD/runs/$N/config/role.json >/dev/null && pass "$h: role.json: harness $h, project_memory through the forwarder (no bearer, no squid path)" || fail "$h: role.json"
  [ "$(q "select count(*) from ao.tool_calls where run_id=$R and server='project_memory' and status='ok'")" -ge 3 ] 2>/dev/null && pass "$h: the gateway logged the memory calls" || echo "   (tool_calls rows: $(q "select tool||':'||status from ao.tool_calls where run_id=$R" | tr '\n' ' '))"
  python3 -I - "$srv" "$REC" <<'PY' && pass "$h: tool descriptions reach the model at full length (equal to hms's own list)" || fail "$h: a description was cut or the model saw no memory tool"
import json,sys
srv=json.loads(sys.argv[1]); seen={}
for l in open(sys.argv[2]):
    r=json.loads(l)
    if r["path"].startswith("/v1/messages") or r["path"].startswith("/v1/chat"):
        for t in (r["body"] or {}).get("tools") or []:
            n=t.get("name") or (t.get("function") or {}).get("name") or ""; d=t.get("description") or (t.get("function") or {}).get("description") or ""
            for k in ("recall","learn"):
                if "project_memory" in n and n.endswith(k): seen[k]=len(d)
        if seen: break
bad=[k for k in ("recall","learn") if not seen.get(k) or seen.get(k)!=srv.get(k)]
print("   lengths seen/listed:", {k:(seen.get(k),srv.get(k)) for k in ("recall","learn")}); sys.exit(1 if bad else 0)
PY
  blob=$(jq -r 'select(.path|test("^/v1/(messages|chat)"))|tostring' $REC)
  cp $REC $RD/rec-$h.jsonl; [ -d /srv/ao_ci/data/out/M0.6 ] && cp $REC /srv/ao_ci/data/out/M0.6/P3b-$h-record.jsonl 2>/dev/null
  grep -o "proof note[^\\]\{0,60\}" <<<"$blob" | head -n 3 | sed "s/^/   $h model saw: /"
  grep -qE "\[memory [^]]*#[0-9a-f]+ unverified, by architect\] M0.6 proof note $tag: MAGIC=4217" <<<"$blob" && pass "$h: the note this run wrote with learn ($tag) came back from recall in a later request, labelled unverified and by the architect (its own staged token): round trip through the gateway" || fail "$h: this run's note did not come back from recall, or not labelled unverified by the architect"
done
finish
