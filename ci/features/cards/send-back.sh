#!/usr/bin/env bash
# M3.4 checkpoint (backlog): a REAL model takes one real card to the Refinement gate; a stand-in for the owner clicks Send back, the agent answers. The owner can look: the script ends by printing the card
# and the run pages and leaves the card at its gate (M34_KEEP=1) or tidies it away.
# It runs on the CI instance only (the stand-in provider and Pi/the fake model): the checkpoint's logic with no cost, under ci/run.sh M3.4. The run on the owner's instance is retired (the owner's GUI acceptance run covers it;
# ci/liveguard.sh refuses its config writes).
set -uo pipefail; cd "$(dirname "$0")/../../.."
PROJECT=check
TITLE="M3.4 checkpoint $(date +%H%M%S)"
BODY="Write a short scope for a page on the site that greets a visitor by name. Say what it does, why, and how we will know it is done."
DB=ao_ci_m34; PORT=8414; RD=/srv/ao_ci/data/m34; INST=ao-ci-m34; NETFIRST=231; NETLAST=240
. ci/prod/m3lib.sh; trap m3_cleanup EXIT; m3_boot
M34_HARNESS=pi; M34_PROVIDER=fake-llm; M34_MODEL=fake-model; WAITRUN=120
llm submit
INSTR="You are the architect of a small team. You are woken on a card in the Refinement stage. Your job: write the scope of the card: what it must do, why, and a short list of checks that show it is done. Read /inbox/history.md first: it has the card, what happened to it, and, if the owner sent it back, the reason (the newest entries). Write the scope in plain words, at most 12 lines. Save it with the tool mcp__factory__write_scope (argument scope_md). Then call mcp__factory__submit_result once with the verdict pass and one sentence saying what you wrote. Do not do anything else."
echo "== the architect is set to $M34_HARNESS / $M34_PROVIDER / $M34_MODEL through the Setup page"
c1=$(post --data-urlencode "instructions=$INSTR" $BASE/agents/architect/instructions)
c2=$(post -d "provider=$M34_PROVIDER&model=$M34_MODEL&harness=$M34_HARNESS&effort=low&max_turns=40&max_output_tokens=4096" $BASE/agents/architect/config)
{ [ "$c1" = 303 ] || [ "$c1" = 422 ]; } && [ "$c2" = 303 ] && pass "instructions and Config saved (new versions; $c1/$c2)" || { fail "setup of the architect ($c1 $c2)"; finish; exit; }
echo "== a real card goes to Refinement"
K=$(newcard "$TITLE" "$BODY"); [ -n "$K" ] && pass "a new card $K in the check project" || { fail "no card"; finish; exit; }
place $K refinement >/dev/null
until_s $K waiting_gate $WAITRUN && pass "the architect's run ends and the card waits at the scope gate for the owner" || { fail "the card is $(state $K): $(detail $K)"; q "select id, status, reason from ao.runs where card_id=$(cardid $K) order by id"; finish; exit; }
R1=$(lastrun $K id)
[ "$(q "select status||' '||coalesce(result->>'verdict','-') from ao.runs where id=$R1")" = "ok pass" ] && pass "run R-$R1 is ok; the verdict is what the agent submitted through the broker" || fail "run R-$R1: $(q "select status, reason from ao.runs where id=$R1")"
q "select 'run R-'||r.id||': '||h.name||' '||h.version||', '||pr.name||' / '||r.model||', agent version '||av.version||', '||r.turns||' turns, '||r.input_tokens||' tokens in, '||r.output_tokens||' out' from ao.runs r join ao.harness_versions h on h.id=r.harness_version_id join ao.providers pr on pr.id=r.provider_id join ao.agent_versions av on av.id=r.agent_version_id where r.id=$R1" | sed 's/^/   /'
[ "$(q "select count(*) from ao.log_lines where run_id=$R1")" -ge 3 ] && pass "the run has its log ($(q "select count(*) from ao.log_lines where run_id=$R1") lines)" || fail "no log lines"
[ "$(q "select count(*) from ao.tool_calls where run_id=$R1 and tool='submit_result' and status='ok'")" = 1 ] && pass "submit_result went through the broker" || fail "submit_result not logged"
echo "== the stand-in owner clicks Send back; the agent answers"
I=$(q "select id from ao.inbox_items where card_id=$(cardid $K) and kind='approval' and status='open' order by id desc limit 1")
[ -n "$I" ] && pass "the gate is in the Inbox (item $I)" || fail "no inbox item"
llm submit 2>/dev/null
code=$(post --data-urlencode "reason=Add one line about what could go wrong, and keep the whole scope under ten lines." -d "action=send_back&cmd=m34-sendback-$I" $BASE/inbox/$I/gate); [ "$code" = 303 ] || [ "$code" = 200 ] && pass "Send back with a reason ($code)" || fail "send back gave $code"
until_s $K waiting_gate $WAITRUN && [ "$(q "select count(*) from ao.runs where card_id=$(cardid $K)")" -ge 2 ] && pass "the agent answered: a second run, and the card waits at the gate again" || { fail "after Send back: $(state $K) $(detail $K)"; finish; exit; }
R2=$(lastrun $K id); N2=$(q "select container_name from ao.runs where id=$R2")
[ "$(q "select status||' '||coalesce(result->>'verdict','-') from ao.runs where id=$R2")" = "ok pass" ] && pass "run R-$R2 is ok" || fail "run R-$R2: $(q "select status, reason from ao.runs where id=$R2")"
grep -q "Add one line about what could go wrong" $RD/runs/$N2/inbox/history.md && pass "the second run was told why: the owner's reason is in its history.md" || fail "the reason did not reach the agent"
[ "$(ls -d $RD/runs/ws-* | wc -l)" = 1 ] && pass "both runs shared the agent's workspace on the card" || fail "workspaces"

echo "== the owner can look"
echo "   card:  $BASE/card/$K"; echo "   run 1: $BASE/runs/$R1"; echo "   run 2: $BASE/runs/$R2"
echo "   real model runs in this item: 0"
if [ "${M34_KEEP:-}" != 1 ]; then post -d "to=backlog&cmd=m34-tidy-$K" $BASE/cards/$K/move >/dev/null; echo "   the card was moved back to the Backlog of the check project (M34_KEEP=1 leaves it at its gate)"; fi
finish
