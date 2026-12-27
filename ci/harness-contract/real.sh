#!/usr/bin/env bash
# ci/harness-contract/real.sh pi|claude : the harness contract (design 8.1) for a REAL harness tree, every verb, in a real container with the walls' flags, against the fake provider. The fake
# harness has its own run.sh (fake.json); this one proves the glue of Pi and the Claude CLI: the exit table (11, 12, 13, 15 for a turn cap, a soft deadline, the proxy's cap and a context stop,
# 143), the final report of a cap, events.jsonl translated WHILE the agent runs, role.md plus ready.md as system text, the key only as environment, the session verbs, export, `ready`.
# T-CAP (backlog M3.1) is the cap part of this file; the native skills proof (design v3 M4 §6.2) is skills.sh, run at its end. No model is called and nothing costs. Needs the stack of ci/services.sh and the staged trees (ci/harness-proof/stage.sh).
set -uo pipefail; . "$(dirname "$0")/../harness-proof/lib.sh"
H=${1:?usage: real.sh pi|claude}; squid_allow provider
case $H in
  pi)     DIR=$PIDIR; KEYVAR=PROVIDER_API_KEY; WIRE=openai;    BASE=http://provider:18200/v1; MODEL=fake-model;;
  claude) DIR=$CCDIR; KEYVAR=ANTHROPIC_API_KEY; WIRE=anthropic; BASE=http://provider:18200;    MODEL=claude-haiku-4-5;;
  *) echo "usage: real.sh pi|claude"; exit 2;;
esac
export $KEYVAR="FAKEKEY-CANARY-$(openssl rand -hex 8)"
ROLE_MARK="ROLE-MARKER-$(openssl rand -hex 3)"; READY_MARK="READY-MARKER-$(openssl rand -hex 3)"
# hgo NAME SCENARIO MODE VERB [role-merge-json] [extra wake flags...] : one wake; sets RC and R
hgo() {
  local n=$1 sc=$2 mode=$3 verb=$4 merge=${5:-\{\}}; R=$(mkrun $n)
  role_json $R $H $WIRE $MODEL $BASE "$merge"; printf '%s\n\nYour instructions.\n' "# Role $ROLE_MARK" > $R/config/role.md; printf '# What you have\n%s\n' "$READY_MARK" > $R/inbox/ready.md
  inbox_msg $R PRF-1 "Read /work/facts.txt with your tools."; fake_ctl $sc $mode
  wake $n rw $DIR --secret $KEYVAR "${@:6}" -- /opt/harness/run $verb /inbox/msg.json; }
echo "== $H: ready, start, deliver, export, end, unknown verb"
R=$(mkrun hr1); role_json $R $H $WIRE $MODEL $BASE; wake hr1 rw $DIR -- /opt/harness/run ready; [ $RC = 0 ] && grep -q '"ready": *true' $R/outbox/ready.json && grep -q 'no broker socket' $R/outbox/ready.json && pass "ready with no broker socket: exit 0, ready.json says ready and says what it could not check" || fail "ready ($RC): $(cat $R/outbox/ready.json 2>/dev/null)"
R=$(mkrun hr2); role_json $R $H $WIRE $MODEL $BASE; wake hr2 rw $DIR --env FACTORY_BROKER=1 -- /opt/harness/run ready
[ $RC = 1 ] && jq -e '.problems[0]|(.code=="broker_down" and .class=="environment")' $R/outbox/ready.json >/dev/null && pass "ready with a broker that has no socket: exit 1, an ENVIRONMENT problem (it comes back by itself)" || fail "ready without socket ($RC): $(cat $R/outbox/ready.json 2>/dev/null)"
R=$(mkrun hr3); role_json $R $H $WIRE $MODEL $BASE; wake hr3 ro $DIR --env FACTORY_MODE=rw -- /opt/harness/run ready
[ $RC = 1 ] && jq -e '.problems[]|select(.code=="workdir_mode" and .class=="configuration")' $R/outbox/ready.json >/dev/null && pass "ready: a work directory mounted read-only in a read-write run is a CONFIGURATION problem" || fail "ready workdir mode ($RC): $(cat $R/outbox/ready.json 2>/dev/null)"
R=$(mkrun hr4); role_json $R $H $WIRE $MODEL $BASE; wake hr4 ro $DIR --env FACTORY_MODE=ro -- /opt/harness/run ready
[ $RC = 0 ] && grep -q '"ready": *true' $R/outbox/ready.json && pass "ready: a read-only work directory in a run told ro is ready (a chat that reads code, PAR-221)" || fail "ready ro ($RC): $(cat $R/outbox/ready.json 2>/dev/null)"
hgo hs1 oneshell ok start; [ $RC = 0 ] && pass "start: exit 0" || { fail "start exit $RC"; tail -n 3 $R/outbox/*err*.txt 2>/dev/null | sed 's/^/      /'; }
for k in session model turns input_tokens output_tokens model_calls tool_calls stop_reason exit summary; do jq -e "has(\"$k\")" $R/outbox/result.json >/dev/null 2>&1 && : || fail "result.json lacks $k"; done; pass "result.json has the contract's keys"
ls $R/outbox/turn-*.txt >/dev/null 2>&1 && [ -s "$(ls $R/outbox/turn-*.txt | head -n 1)" ] && pass "turn-<ts>.txt holds the answer" || fail "no turn file"
hgo hp1 parts ok start; t=$(ls $R/outbox/turn-*.txt 2>/dev/null | head -n 1)
[ $RC = 0 ] && grep -q FIRST-PART "$t" && grep -q LAST-PART "$t" && pass "text, a tool call, text: the turn file holds the whole answer" || fail "an answer in two parts: exit $RC, turn file: $(head -c 300 "$t" 2>/dev/null)"
R=$RUNS/hs1
[ -s $R/state/session ] && pass "/state/session holds the session id" || fail "no session id"
# the contract's event kinds are the product's own table (pkg/runlog kinds, the one definition), read from it: a second list here missed sys and err (the start line's kind)
KINDS=$(sed -n 's/^var kinds = map\[string\]string{\(.*\)}$/\1/p' "$(dirname "$0")/../../pkg/runlog/runlog.go" | grep -o '"[a-z_]*":' | tr -d '":' | jq -Rsc 'split("\n") | map(select(length > 0))')
[ "$(jq -r length <<<"${KINDS:-[]}")" -ge 8 ] || fail "the event kinds could not be read from pkg/runlog/runlog.go (got ${KINDS:-nothing})"
[ "$(jq -s 'map(select(.kind)) | length' $R/outbox/events.jsonl)" -ge 3 ] && jq -s -e --argjson k "$KINDS" 'all(.[]; has("t") and has("kind") and (.kind as $x | $k | index($x)))' $R/outbox/events.jsonl >/dev/null && jq -s -e 'any(.[]; .kind=="tool") and any(.[]; .kind=="llm")' $R/outbox/events.jsonl >/dev/null && pass "events.jsonl: NDJSON in the contract's kinds, with llm and tool lines" || fail "events.jsonl: $(head -c 300 $R/outbox/events.jsonl)"
grep -q true < <(recq -e 'select(.path|test("completions|messages"))|.body|tostring|(contains("'$ROLE_MARK'") and contains("'$READY_MARK'"))') && pass "role.md and ready.md are in the first request as system text" || fail "role.md/ready.md did not reach the model"
[ -d $R/outbox/export ] && [ -s $R/outbox/export/transcript.md ] && pass "the transcript is exported at the end of the run (/outbox/export/transcript.md)" || fail "no transcript in the outbox"
hgo hs1c oneshell ok deliver; [ $RC = 10 ] && pass "deliver with an empty /state/session: exit 10" || fail "deliver without a session: exit $RC"
R=$(mkrun hs1b); rm -rf $R/state; cp -r $RUNS/hs1/state $R/state; role_json $R $H $WIRE $MODEL $BASE; printf 'role\n' > $R/config/role.md; inbox_msg $R PRF-1 "Read /work/facts.txt with your tools."; fake_ctl oneshell ok
wake hs1b rw $DIR --secret $KEYVAR -- /opt/harness/run deliver /inbox/msg.json; [ $RC = 0 ] && pass "deliver with a session: exit 0" || fail "deliver with a session: exit $RC"
R=$(mkrun hu1); role_json $R $H $WIRE $MODEL $BASE; wake hu1 rw $DIR -- /opt/harness/run frobnicate; [ $RC = 2 ] && pass "unknown verb: exit 2" || fail "unknown verb: exit $RC"
R=$RUNS/hs1; rm -rf $R/outbox/export; wake hs1 rw $DIR -- /opt/harness/run export /outbox/exp2; [ "$(ls $R/outbox/exp2 2>/dev/null | sort | tr '\n' ' ')" = "manifest.json transcript.jsonl transcript.md " ] && pass "export writes transcript.md, transcript.jsonl, manifest.json" || fail "export: $(ls $R/outbox/exp2 2>&1)"
wake hs1 rw $DIR -- /opt/harness/run end; [ $RC = 0 ] && pass "end: exit 0" || fail "end: exit $RC"
echo "== $H: the key is environment only, a provider with no login needs none"
hgo hk1 oneshell ok start; grep -q . < <(secret_in "${!KEYVAR}" -rl $R/state $R/outbox $R/config 2>/dev/null) && fail "the key is on disk" || pass "the key value is not in /state, /outbox or /config"
R=$(mkrun hk2); role_json $R $H $WIRE $MODEL $BASE; inbox_msg $R PRF-1 "x"; fake_ctl oneshell ok
wake hk2 rw $DIR -- /opt/harness/run start /inbox/msg.json; [ $RC = 11 ] && pass "no key in the environment for a provider with a login: exit 11" || fail "no key: exit $RC"
if [ $H = pi ]; then   # the CLI accepts only the Anthropic logins (manifest): a provider with no login is Pi's case (a local model)
R=$(mkrun hk3); role_json $R $H $WIRE $MODEL $BASE '{"auth":"none"}'; inbox_msg $R PRF-1 "Read /work/facts.txt with your tools."; fake_ctl oneshell ok
wake hk3 rw $DIR -- /opt/harness/run start /inbox/msg.json; [ $RC = 0 ] && pass "a provider with auth none runs with no key at all" || fail "auth none: exit $RC ($(tail -n 2 $R/outbox/*err*.txt 2>/dev/null | tr '\n' ' '))"
fi
echo "== $H: a conversation is resumed only when this harness holds it (slice-3 review, finding 1)"
# The marker /state/session said "a conversation exists" before the harness had saved one, and it is shared by both harnesses: a card moved from Pi to the CLI (or a run killed in its first
# half second) made the next `deliver` resume a conversation that was never there ("No conversation found", exit 13, retried until Blocked with the wrong cause).
case $H in pi) own_files() { ls $R/state/pi/sessions/*/*_card*.jsonl 2>/dev/null; };; claude) own_files() { ls $R/state/home/.claude/projects/*/*.jsonl 2>/dev/null; };; esac
R=$(mkrun hz1); role_json $R $H $WIRE $MODEL $BASE; inbox_msg $R PRF-1 "Read /work/facts.txt with your tools."; fake_ctl oneshell ok
printf 'another-harness-session-id\n' > $R/state/session
wake hz1 rw $DIR --secret $KEYVAR -- /opt/harness/run deliver /inbox/msg.json
[ $RC = 0 ] && pass "deliver when the session marker came from another harness: exit 0, a new conversation (it was exit 13, 'No conversation found')" || { fail "deliver with a foreign marker: exit $RC"; tail -n 3 $R/outbox/*err*.txt 2>/dev/null | sed 's/^/      /'; }
jq -e '.session_note|type=="string" and length>20' $R/outbox/result.json >/dev/null 2>&1 && pass "result.json carries session_note, the words the card shows: the earlier conversation was not here, this one is new" || fail "no session_note in result.json: $(jq -c . $R/outbox/result.json 2>/dev/null | head -c 300)"
[ "$(cat $R/state/session 2>/dev/null)" != another-harness-session-id ] && [ -n "$(own_files)" ] && pass "the marker no longer names the other harness's conversation, and this harness saved its own" || fail "marker: $(cat $R/state/session 2>/dev/null); own files: $(own_files)"
fake_ctl oneshell ok; wake hz1 rw $DIR --secret $KEYVAR -- /opt/harness/run deliver /inbox/msg.json
[ $RC = 0 ] && ! jq -e '.session_note|length>0' $R/outbox/result.json >/dev/null 2>&1 && pass "the next deliver resumes its own conversation, with no note" || fail "second deliver: exit $RC, note: $(jq -c .session_note $R/outbox/result.json 2>/dev/null)"
R=$(mkrun hz2); role_json $R $H $WIRE $MODEL $BASE '{"max_turns":500}'; inbox_msg $R PRF-1 "Loop."; fake_ctl turns slow
RUN_RM= runenv hz2 rw $DIR --secret $KEYVAR --detach -- /opt/harness/run start /inbox/msg.json >/dev/null; sleep 0.3
podman stop -t 20 aoci-run-hz2 >/dev/null 2>&1; podman rm -f -v aoci-run-hz2 >/dev/null 2>&1
{ [ ! -s $R/state/session ] && pass "a run stopped in its first moments leaves no marker (nothing was saved)"; } || { [ -s $R/state/session ] && [ -n "$(own_files)" ] && pass "a run stopped early that did save a conversation has a marker for it"; } || fail "marker $(cat $R/state/session 2>/dev/null) but no conversation file"
fake_ctl oneshell ok; wake hz2 rw $DIR --secret $KEYVAR -- /opt/harness/run start /inbox/msg.json; [ $RC = 0 ] && pass "start after a run that was stopped early: exit 0" || fail "start after an early stop: exit $RC"
echo "== $H: a key the agent prints is not stored (slice-3 review, finding 2)"
# The agent prints its environment unasked; the key comes back to the model as a tool result and is said again in its answer. Nothing the run stores may hold the key: the raw stream, the events,
# the export, the turn file, result.json, the error file, and the harness's own session files in /state.
leak_files() { secret_in "${!KEYVAR}" -rl $R/outbox $R/state $R/config 2>/dev/null | sed "s|$R/||" | tr '\n' ' '; }
hgo hx1 leakenv ok start; [ $RC = 0 ] && pass "a run that prints its environment ends 0" || fail "leakenv exit $RC"
recq -e 'select(.path|test("completions|messages"))|.body|tostring|contains("'${!KEYVAR}'")' | grep -q true && pass "control: the key did reach the model as a tool result (the agent did print it)" || fail "control: the key never came back to the model, so this test proves nothing"
[ -z "$(leak_files)" ] && pass "the key is in no stored file after the run" || fail "the key is stored in: $(leak_files)"
grep -q 'end-of-env' $R/outbox/export/transcript.md && grep -q '\[redacted\]' $R/outbox/export/transcript.md && pass "the transcript still shows what the agent did, with the value replaced by [redacted]" || fail "the transcript lost its content or shows no mark: $(head -c 300 $R/outbox/export/transcript.md)"
R=$(mkrun hx2); role_json $R $H $WIRE $MODEL $BASE '{"max_turns":500}'; inbox_msg $R PRF-1 "Loop."; fake_ctl leakloop ok
RUN_RM= runenv hx2 rw $DIR --secret $KEYVAR --detach -- /opt/harness/run start /inbox/msg.json >/dev/null
for i in $(seq 1 25); do sleep 1; [ "$(jq -s '[.[]|select(.kind=="llm" or .kind=="tool")]|length' $R/outbox/events.jsonl 2>/dev/null || echo 0)" -ge 4 ] && break; done
podman stop -t 20 aoci-run-hx2 >/dev/null 2>&1; podman rm -f -v aoci-run-hx2 >/dev/null 2>&1
[ -z "$(leak_files)" ] && pass "a run that was stopped mid-way holds the key nowhere (redacted as it was written, not at the end)" || fail "a stopped run stored the key in: $(leak_files)"
echo "== $H: the exit table"
hgo he1 oneshell 401 start; [ $RC = 11 ] && pass "401 -> exit 11" || fail "401 -> $RC"
hgo he2 oneshell 429always start; [ $RC = 12 ] && pass "429 forever -> exit 12" || fail "429 forever -> $RC"
hgo he3 oneshell 529 start; [ $RC = 12 ] && pass "529 forever -> exit 12" || fail "529 -> $RC"
echo "== $H: T-CAP, a cap the agent has set (a turn cap) or the context window ends in exit 15 (design 8.4)"
hgo hc2 oneshell context start; [ $RC = 15 ] && [ "$(jq -r .stop_reason $R/outbox/result.json)" = context ] && pass "a context-length refusal -> exit 15, stop_reason context" || fail "context -> $RC $(jq -c .stop_reason $R/outbox/result.json 2>/dev/null)"
hgo hc3 turns ok start '{"max_turns":3}'; [ $RC = 15 ] && [ -f $R/outbox/capped.json ] && [ "$(jq -r .stop_reason $R/outbox/result.json)" = turn_cap ] && pass "turn cap 3 -> exit 15, stop_reason turn_cap" || fail "turn cap -> $RC"
# slice-3 review, finding 6: the card says "after N turns". The CLI reported the tool-less final report's own single turn ("after 1 turns" at a cap of 3); Pi counted that report as a turn (3 at a cap of 2).
# The model answers slowly here (2 s a call) so the poll sees the cap at the turn it is reached.
hgo hc3b turns slow start '{"max_turns":3}'; [ $RC = 15 ] && [ "$(jq -r .turns $R/outbox/result.json)" = 3 ] && pass "turn cap 3: result.json says 3 turns (the work), not the final report's turn" || fail "turns at a cap of 3: exit $RC, turns $(jq -c .turns $R/outbox/result.json 2>/dev/null)"
echo "== $H: events are translated while the agent runs; SIGTERM ends it with 143"
R=$(mkrun hl1); role_json $R $H $WIRE $MODEL $BASE '{"max_turns":500}'; inbox_msg $R PRF-1 "Loop."; fake_ctl turns slow
RUN_RM= runenv hl1 rw $DIR --secret $KEYVAR --detach -- /opt/harness/run start /inbox/msg.json >/dev/null
live=0; for i in $(seq 1 25); do sleep 1; n=$(wc -l < $R/outbox/events.jsonl 2>/dev/null || echo 0); st=$(podman inspect aoci-run-hl1 --format '{{.State.Running}}' 2>/dev/null); [ "${n:-0}" -ge 2 ] && [ "$st" = true ] && { live=1; break; }; done
[ $live = 1 ] && pass "events.jsonl had $n lines while the container was still running" || fail "no events while running (lines ${n:-0}, running $st)"
podman stop -t 20 aoci-run-hl1 >/dev/null 2>&1; code=$(podman inspect aoci-run-hl1 --format '{{.State.ExitCode}}' 2>/dev/null); podman rm -f -v aoci-run-hl1 >/dev/null 2>&1
[ "$code" = 143 ] && pass "SIGTERM -> exit 143" || fail "SIGTERM -> exit '$code'"
echo "== $H: a tool call of 90 seconds returns its answer (each CLI cuts a call at 60 s unless its MCP file says more: role.json tool_timeout_seconds)"
squid_allow provider mcphost; export MCPTOK_TESTMCP=testtoken
R=$(mkrun hw1); role_json $R $H $WIRE $MODEL $BASE '{"tool_timeout_seconds":200,"mcp":[{"name":"testmcp","url":"http://mcphost:8080/mcp","bearer_env":"MCPTOK_TESTMCP"}]}'
inbox_msg $R PRF-1 "Use the MCP tools."; fake_ctl site ok '[{"name":"echo","args":{"text":"wait:90"}}]'; t0=$SECONDS
wake hw1 rw $DIR --secret $KEYVAR --secret MCPTOK_TESTMCP -- /opt/harness/run start /inbox/msg.json; took=$((SECONDS-t0))
[ $RC = 0 ] && [ $took -ge 90 ] && grep -q 'echo: wait:90' $FK/rec.jsonl && pass "a tool that answers after 90 s: its answer reaches the model (${took}s)" || fail "slow tool: exit $RC after ${took}s: $(grep -o 'timed out[^\\"]*' $FK/rec.jsonl | head -n 1)"
squid_allow provider
echo "== $H: native skills (ci/harness-contract/skills.sh, design v3 M4 §6.2; PROVE_ALWAYS_OUT receives the always-present set)"
sklog=$RUNS/skills-$H.log; bash "$(dirname "$0")/skills.sh" $H > $sklog 2>&1; rc=$?; sed 's/^/   /' $sklog
[ $rc = 0 ] && grep -qx 'ITEM RESULT: ALL PASS' < <(tail -n 1 $sklog) && pass "skills are delivered natively and only the delivered ones are listed" || fail "the skills proof failed (exit $rc)"
echo "   real model calls in this file: 0 (the fake provider)"
finish
