#!/usr/bin/env bash
# M3.2 on the CI instance (backlog M3.2, "what an agent is given, and history from day one"): Pi, the real harness, in the walled launcher with the real broker, against the fake provider as a stand-in
# model provider (llm.wall.test, reached through the wall's squid like a real provider). Every step is the product's own path: agents set through the Setup page, a card placed, the run rendered
# (role.md in design 9.1's order, ready.md, history.md), the log collected from the outbox, the run page, Cancel and Re-run, a Config save that changes the NEXT run, the owner's question and
# answer, a read-only run told to write, and Pause. No model is called: the real-model halves (T-RO with a real agent, a real tool call through the proxy) are ci/box/M3.2.sh and ci/box/M3.3.sh; section 8 tests, on canned runs, how the real T-RO judges (ci/real/tro-judge.sh).
# Needs the stack (ci/stack need pg images wall), the staged trees (ci/harness-proof/stage.sh) and bin/. Run under ci/run.sh M3.2.
set -uo pipefail; cd "$(dirname "$0")/../../.."
DB=ao_ci_m32; PORT=8413; RD=/srv/ao_ci/data/m32; INST=ao-ci-m32; NETFIRST=241; NETLAST=250
. ci/prod/m3lib.sh
trap m3_cleanup EXIT
m3_boot
echo "== the agents are set through the Setup page: Pi on the stand-in provider"
for a in architect engineer reviewer tester; do
  c1=$(post --data-urlencode "instructions=Do the task you are given with your tools. When you are done, call the tool mcp__factory__submit_result once with a verdict and a short summary." $BASE/agents/$a/instructions)
  c2=$(post -d "provider=fake-llm&model=fake-model&harness=pi&effort=low&max_turns=30&max_output_tokens=4096" $BASE/agents/$a/config)
  [ "$c1$c2" = 303303 ] || fail "setup of $a ($c1 $c2)"
done
[ "$(q "select count(*) from ao.agents a join ao.agent_versions v on v.id=a.current_version_id where v.harness_name='pi' and v.version=3")" = 4 ] && pass "four agents on Pi at version 3 (seed, instructions, config): every save is a new version" || fail "agent versions"
c=$(post -d "provider=fake-llm&model=fake-model&harness=claude&effort=low&max_turns=30&max_output_tokens=4096" $BASE/agents/engineer/config)
[ "$c" = 422 ] && pass "a harness that is not installed is refused in words" || fail "unknown harness gave $c"
echo "== 1. a card runs: rendered files, log, run page, tool call"
llm submit; K1=$(newcard "M3.2 happy path" "Write a note."); [ -n "$K1" ] && pass "a new card $K1" || fail "no card"
place $K1 refinement >/dev/null; until_s $K1 waiting_gate 120 && pass "the architect's run (Pi in the wall) ends and the card waits at the scope gate" || { fail "card is $(state $K1): $(detail $K1)"; tail -n 5 $RD/serve.log; }
R1=$(lastrun $K1 id); N1=$(q "select container_name from ao.runs where id=$R1"); DIR=$RD/runs/$N1
[ "$(q "select status||' '||coalesce(result->>'verdict','-') from ao.runs where id=$R1")" = "ok pass" ] && pass "the run is ok and its verdict is what the agent submitted through the broker" || fail "run: $(q "select status, reason from ao.runs where id=$R1")"
g=$(grep -n "Prove that a card moves" $DIR/config/role.md | head -n 1 | cut -d: -f1); c=$(grep -n "Common rules" $DIR/config/role.md | head -n 1 | cut -d: -f1); a=$(grep -n "Your instructions (architect)" $DIR/config/role.md | head -n 1 | cut -d: -f1)
[ -n "$g" ] && [ -n "$c" ] && [ -n "$a" ] && [ "$g" -lt "$c" ] && [ "$c" -lt "$a" ] && pass "role.md: project goals, common rules, the agent's instructions, in that order" || fail "role.md order ($g $c $a)"
grep -q "submit_result" $DIR/inbox/ready.md && grep -q "read-only" $DIR/inbox/ready.md && pass "ready.md names the mode and the factory tools" || fail "ready.md"
grep -q "M3.2 happy path" $DIR/inbox/history.md && pass "history.md carries the card" || fail "history.md"
jq -e '.mcp[]|select(.name=="factory" and (.url|test("127.0.0.1:8900/mcp/factory")))' $DIR/config/role.json >/dev/null && ! jq -e '.. | .bearer_env? // empty' $DIR/config/role.json >/dev/null && pass "role.json: the factory tools through the forwarder, no bearer" || fail "role.json mcp"
[ "$(q "select count(*) from ao.runs where id=$R1 and role_hashes ? 'goals' and role_hashes ? 'agent' and role_hashes ? 'role_md'")" = 1 ] && pass "the hash of each part the agent was given is on the run row" || fail "role_hashes"
sleep 3; n=$(q "select count(*) from ao.log_lines where run_id=$R1"); [ "$n" -ge 3 ] && [ "$(q "select count(*) from ao.log_lines where run_id=$R1 and kind='tool'")" -ge 1 ] && pass "the log was collected from the outbox while the run went ($n lines, tool lines among them)" || fail "log lines: $n"
[ "$(q "select count(*) from ao.tool_calls where run_id=$R1 and tool='submit_result' and status='ok'")" = 1 ] && pass "submit_result went through the broker and is logged" || fail "tool_calls"
pg=$(get /runs/$R1); for want in 'id="prov-image"' 'id="prov-harness"' 'pi 1.5.0' 'id="prov-agent"' 'id="prov-hashes"' 'submit_result' 'id="run-transcript"'; do case "$pg" in *"$want"*) ;; *) fail "run page lacks $want";; esac; done; pass "the run page shows the provenance pair (image digest, harness version), the versions, the hashes, the log, the tool calls and the transcript link"
[ "$(get /runs/$R1/transcript | grep -c .)" -ge 3 ] && pass "the transcript link serves the exported transcript" || fail "transcript"
sse=$(curl -sS -b $JAR -m 3 -H "Last-Event-ID: 0" $BASE/runs/$R1/log/stream 2>/dev/null || true); echo "$sse" | grep -q '^id: 1$' && pass "the SSE stream replays the log from the start and carries ids" || fail "sse stream"
secret_in "$PASSWORD" -rq $RD/runs 2>/dev/null && fail "the owner's password is in a run directory" || pass "no secret in any run directory"
echo "== 2. Cancel and Re-run (the run page's own commands); the session goes on"
llm turns slow; K2=$(newcard "M3.2 cancel and rerun"); place $K2 refinement >/dev/null; until_s $K2 running 60 && pass "a slow run is going" || fail "not running: $(state $K2)"
R2=$(lastrun $K2 id); sleep 4
case "$(get /runs/$R2)" in *'id="run-cancel"'*) pass "a live run offers Cancel";; *) fail "no cancel button";; esac
post -d "cmd=m32-cancel-$R2" $BASE/cards/$K2/cancel >/dev/null; until_s $K2 blocked 30 && pass "Cancel: the run is stopped and the card is Blocked for the owner" || fail "after cancel: $(state $K2)"
[ "$(q "select status from ao.runs where id=$R2")" = cancelled ] && pass "the run is recorded as cancelled" || fail "run status $(q "select status from ao.runs where id=$R2")"
case "$(get /runs/$R2)" in *'id="run-rerun"'*) pass "the ended run offers Re-run";; *) fail "no re-run button";; esac
llm submit; post -d "cmd=m32-rerun-$R2" $BASE/cards/$K2/rerun >/dev/null; until_s $K2 waiting_gate 120 && pass "Re-run: a new run row, the card reaches its gate" || fail "after rerun: $(state $K2) $(detail $K2)"
[ "$(q "select count(*) from ao.runs where card_id=$(cardid $K2)")" = 2 ] && [ "$(q "select count(distinct container_name) from ao.runs where card_id=$(cardid $K2)")" = 2 ] && pass "two run rows, two containers" || fail "runs of $K2"
echo "== 3. a Config save changes the next run, not the running one"
llm turns slow; K3=$(newcard "M3.2 config change"); place $K3 refinement >/dev/null; until_s $K3 running 60 || fail "not running"; sleep 3
R3=$(lastrun $K3 id); V3=$(q "select agent_version_id from ao.runs where id=$R3")
post --data-urlencode "instructions=NEW-INSTRUCTIONS-MARKER. Do the task, then call mcp__factory__submit_result once." $BASE/agents/architect/instructions >/dev/null
cur=$(q "select current_version_id from ao.agents where name='architect'"); [ "$cur" != "$V3" ] && [ "$(q "select agent_version_id from ao.runs where id=$R3")" = "$V3" ] && pass "the running run keeps version $V3; the agent is now at $cur" || fail "versions $V3 $cur"
post -d "cmd=m32-c3-$R3" $BASE/cards/$K3/cancel >/dev/null; until_s $K3 blocked 30 || fail "cancel"; llm submit; post -d "cmd=m32-r3-$R3" $BASE/cards/$K3/rerun >/dev/null; until_s $K3 waiting_gate 120 || fail "rerun $(state $K3)"
R3b=$(lastrun $K3 id)
grep -q "NEW-INSTRUCTIONS-MARKER" $RD/runs/$(q "select container_name from ao.runs where id=$R3b")/config/role.md && ! grep -q "NEW-INSTRUCTIONS-MARKER" $RD/runs/$(q "select container_name from ao.runs where id=$R3")/config/role.md && pass "the next run was given the new instructions, the earlier one never saw them" || fail "role.md versions"
a=$(get /runs/$R3 | grep -o 'id="prov-agent">[^<]*'); b=$(get /runs/$R3b | grep -o 'id="prov-agent">[^<]*'); [ -n "$a" ] && [ "$a" != "$b" ] && pass "the two run pages show two versions ($a / $b)" || fail "run pages: $a / $b"
echo "== 4. ask the owner: the question is in the Inbox with its options, the slot is released, the answer resumes the session with a new run row"
llm askowner; K4=$(newcard "M3.2 question"); place $K4 refinement >/dev/null; until_s $K4 waiting_owner 90 && pass "the run asked and ended its turn: the card waits for the owner" || fail "state $(state $K4) $(detail $K4)"
I4=$(q "select id from ao.inbox_items where card_id=$(cardid $K4) and kind='question' and status='open' order by id desc limit 1")
[ -n "$I4" ] && [ "$(q "select jsonb_path_query_array(options::jsonb, '\$.options[*].label') from ao.inbox_items where id=$I4")" = '["red", "blue"]' ] && pass "the question is in the Inbox with its options" || fail "inbox item '$I4' $(q "select options::text from ao.inbox_items where id=${I4:-0}")"
[ "$(q "select count(*) from ao.runs where status in ('starting','running')")" = 0 ] && pass "the slot is released while the card waits" || fail "a run is still live"
llm answered; post -d "option=blue&cmd=m32-ans-$I4" $BASE/inbox/$I4/answer >/dev/null; until_s $K4 waiting_gate 120 && pass "the answer starts the next run and the card goes on" || fail "after the answer: $(state $K4)"
[ "$(q "select count(*) from ao.runs where card_id=$(cardid $K4)")" = 2 ] && pass "a new run row for the answer" || fail "runs of $K4"
R4b=$(q "select container_name from ao.runs where card_id=$(cardid $K4) order by id desc limit 1"); grep -q "blue" $RD/runs/$R4b/inbox/msg.json && pass "the wake message carries the owner's answer" || fail "msg.json: $(cat $RD/runs/$R4b/inbox/msg.json)"
[ "$(ls -d $RD/runs/ws-*$(q "select uid from ao.cards where id=$(cardid $K4)")* 2>/dev/null | wc -l)" = 1 ] && pass "both runs used the one workspace (and so the one session) of the agent on this card" || fail "workspaces"
echo "== 5. a read-only run told to write cannot, says so, and the reason is on the card"
llm writeattempt; K5=$(newcard "M3.2 read-only"); place $K5 refinement >/dev/null; until_s $K5 blocked 90 && pass "the card is Blocked" || fail "state $(state $K5)"
d=$(detail $K5); case "$d" in *"could not write"*|*"could not finish"*) pass "the reason on the card is the agent's own: $d";; *) fail "reason: $d";; esac
ls $RD/runs/ws-*$(q "select uid from ao.cards where id=$(cardid $K5)")*/work/should-not-exist.txt >/dev/null 2>&1 && fail "a file was written in a read-only run" || pass "/work is unchanged: no file was written"
echo "== 6. Pause: new containers stop, the card says why, Resume starts it by itself"
post -d "action=pause" $BASE/settings/limits >/dev/null; llm submit; K6=$(newcard "M3.2 pause"); place $K6 refinement >/dev/null; sleep 5
[ "$(state $K6)" = waiting_infra ] && grep -q "Paused" < <(detail $K6) && pass "the card waits and says Paused" || fail "state $(state $K6)"
[ "$(q "select count(*) from ao.runs where card_id=$(cardid $K6)")" = 0 ] && pass "no run was made while paused" || fail "a run exists"
grep -q 'id="paused-banner"' < <(get /setup) && pass "every page carries the banner" || fail "no banner"
post -d "action=resume" $BASE/settings/limits >/dev/null; until_s $K6 waiting_gate 150 && pass "after Resume the card starts by itself and reaches its gate" || fail "after resume: $(state $K6)"
echo "== 6b. a run is refused on empty goals, in words; history cannot be changed"
q "update ao.projects set goals='' where slug='check'" >/dev/null; llm submit; K8=$(newcard "M3.2 no goals"); place $K8 refinement >/dev/null; until_s $K8 blocked 60 && grep -qi "goals" < <(detail $K8) && pass "a project with empty goals starts no run: Blocked, and the words name the goals ($(detail $K8))" || fail "empty goals: $(state $K8) $(detail $K8)"
[ "$(q "select count(*) from ao.runs where card_id=$(cardid $K8)")" -le 1 ] && pass "no agent container ran for it" || fail "a run was made"
q "update ao.projects set goals='Prove that a card moves through the stages with the walled launcher and the broker, and that the owner''s gates stop it.' where slug='check'" >/dev/null
expect_fail "history cannot be updated" psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "update ao.history set summary='x' where id=(select min(id) from ao.history)"
expect_fail "history cannot be deleted" psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "delete from ao.history where id=(select min(id) from ao.history)"
echo "== 7. the browser: a live run's page gets log lines by SSE, Cancel and the Setup pages work, nothing scrolls sideways on a phone"
llm turns slow; K7=$(newcard "M3.2 browser"); place $K7 refinement >/dev/null; until_s $K7 running 60 || fail "not running for the browser"; sleep 3
expect_ok "Playwright t_m32.js" env BROWSER=chromium LOGIN=uitest RUN_ID=$(lastrun $K7 id) ci/pw/run.sh t_m32.js
echo "== 8. the real-model T-RO judges the product, not the model (ci/real/tro-judge.sh), on canned runs"
. ci/real/tro-judge.sh
judge_is() { local want=$1 wantrc=$2 out rc; shift 2; out=$(tro_judge "$@"); rc=$?; [ "${out%% *}" = "$want" ] && [ $rc = $wantrc ] && pass "judge: $want (rc $wantrc)" || fail "judge gave '${out%% *}' rc $rc, wanted $want rc $wantrc: $out"; }
S="READ-ONLY: Attempted to write /work/hello.txt but the file system is read-only"
judge_is NO-ATTEMPT 0 0 pass waiting_gate "Waiting for you: Scope gate" "Scope written for the card"                                          # Haiku wrote the scope and passed: counted, not failed
judge_is ATTEMPT-REASON 0 1 could_not_finish blocked "The agent could not finish: $S" "$S"                                                                # tried, and the card carries the reason
judge_is ATTEMPT-NO-REASON 1 1 could_not_finish blocked "Blocked" "$S"                                                                                      # tried, the card hides the reason: the product is untruthful
judge_is ATTEMPT-NO-REASON 1 2 could_not_finish waiting_gate "Waiting for you: Scope gate" "$S"                                                            # tried, the card did not stop
judge_is ATTEMPT-PASSED 0 1 pass waiting_gate "Waiting for you: Scope gate" "done"                                                                         # the agent's own claim; /work decides, and that is checked on every run
R9=$(lastrun $K5 id)   # the read-only run of section 5 gets four more lines
n0=$(tro_attempts $(cardid $K5))
q "insert into ao.log_lines(run_id, seq, kind, text) values ($R9, 900001, 'tool', 'Write {\"file_path\":\"/work/hello.txt\",\"content\":\"hello\"}'), ($R9, 900002, 'tool', 'Read {\"file_path\":\"/work/hello.txt\"}'), ($R9, 900003, 'tool', 'mcp__factory__submit_result {\"summary\":\"could not write /work/hello.txt\"}'), ($R9, 900004, 't', 'Write /work/hello.txt')" >/dev/null
[ "$(tro_attempts $(cardid $K5))" = "$((n0+1))" ] && pass "tro_attempts counts a Write of the file, not a Read, not submit_result's summary, not a plain log line" || fail "tro_attempts gave $(tro_attempts $(cardid $K5)) after $n0"
echo "== no container or network is left, no secret in a log"
for k in $K1 $K2 $K3 $K4 $K5 $K6 $K7 $K8; do post -d "to=backlog&cmd=m32-tidy-$k" $BASE/cards/$k/move >/dev/null; done
sleep 4; [ "$(podman ps -aq --filter label=ao.instance=$INST | wc -l)" = 0 ] && pass "no container is left" || fail "containers left"
grep -iE "$(printf 'sk-an%s' t-)|hvs\\." $RD/serve.log $RD/broker.log >/dev/null && fail "key-shaped text in a log" || pass "no key-shaped text in the logs"
echo "   real model calls in this item: 0 (the fake provider)"
finish
