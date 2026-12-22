#!/usr/bin/env bash
# M5.6, the checkpoint (backlog): one NO-OP card in the throwaway `check` project goes through Refinement, Build and QA to Done with real agents (each role on the route it is configured with), the two owner gates
# answered by a stand-in (this script, signed in as a throwaway owner login). The roles are never configured here on the deployed instance: they run on the owner's own models and texts (the CI instance's stand-in route is set by the script).
# It checks what the Agent flow gate and the Fable advisory ask of every agent run: the flow behaves (Done through both gates, a typed result from each role), the evidence rows agree with the broker's
# tool_calls (a row that cites a tool call finds it, ok, in the same run; the attach calls and the rows are the same number), the transcripts show skills read and recall.
# One script, two targets: the DEPLOYED instance (ci/box/M5.6.sh: the owner's agents as they are; M56_PROVIDER/M56_MODEL are read only by the CI instance) and the CI instance with the stand-in model (ci/features/cards/golden-path-memory.sh: proves the script, M56_FAKE=1).
# Needs BASE, LOGIN, PASSWORD (throwaway owner login), M34_PSQL=1 as root on the box. It touches nothing but this one card in `check`; the owner's own cards are never read or moved.
set -uo pipefail; cd "$(dirname "$0")/../.."
: "${BASE:?}" "${LOGIN:?}" "${PASSWORD:?}"; DB=${DB:-agent_orchestrator}; RD=${RD:-$(mktemp -d /tmp/m56.XXXXXX)}; JAR=${JAR:-$RD/jar}; PROJECT=check; WAITRUN=${WAITRUN:-480}; FAKE=${M56_FAKE:-}
. ci/prod/m3lib.sh
H=${M56_HARNESS:-claude}; P=${M56_PROVIDER:-anthropic-max}; M=${M56_MODEL:-claude-haiku-4-5}
EV=${EVIDENCE_DIR:-$RD/ev}; mkdir -p $EV
[ -n "$FAKE" ] || [ "$(printf 'login=%s&password=%s' "$LOGIN" "$PASSWORD" | post -d @- $BASE/login)" = 303 ] && pass "signed in as the throwaway owner login" || { fail "login"; finish; exit; }
# The roles' models and texts. On the CI instance (M56_FAKE) the script sets the stand-in route (its database is fresh from the seed, so the texts are the seed's). On the deployed instance it sets NOTHING: the agents are the owner's (ci/liveguard.sh refuses
# a write to /agents/* there; it was this step that left the live roles on Haiku, low effort, 40 turns). It reads them and says what ran.
for a in architect engineer tester; do
  if [ -n "$FAKE" ]; then
    c=$(post -d "provider=$P&model=$M&harness=$H&effort=low&max_turns=40&max_output_tokens=4096" $BASE/agents/$a/config)
    [ "$c" = 303 ] || [ "$c" = 422 ] && pass "$a is set to $H / $P / $M by Config alone (its instructions are the seeded role text)" || fail "Config of $a gave $c"
  else
    echo "   $a runs as the owner set it: $(q "select av.harness_name||' / '||p.name||' / '||av.model||' / '||av.effort||' / '||av.max_turns||' turns, v'||av.version from ao.agents x join ao.agent_versions av on av.id=x.current_version_id join ao.providers p on p.id=av.provider_id where x.name='$a'")"
  fi
done
# the seeded role text is what runs on the CI instance: the instructions of each agent's current version are the seed file's, byte for byte. On the deployed instance the owner's texts are theirs: shown, not judged.
for a in architect engineer tester; do
  want=$(cat seed/agents/$a/instructions.md); have=$(q "select av.instructions_md from ao.agents x join ao.agent_versions av on av.id=x.current_version_id where x.name='$a'")   # both read whole; command substitution drops the trailing newline of each
  if [ -n "$FAKE" ]; then [ "$want" = "$have" ] && pass "$a: the instructions of the current version are seed/agents/$a/instructions.md" || fail "$a: the instructions are not the seed text"
  else [ "$want" = "$have" ] && echo "   $a: the owner's text is the seed text" || echo "   $a: the owner's text differs from seed/agents/$a/instructions.md (the owner's choice, left as it is)"; fi
done
goals=$(q "select goals from ao.projects where slug='check'" | tr '\n' ' ')
K=$(newcard "M5.6 no-op probe $(date +%H%M%S)" "A no-op card: nothing in the project needs to change. Say what you checked, and that nothing needs to change.") ; [ -n "$K" ] && pass "a new card $K in the check project" || { fail "no card"; finish; exit; }
place $K refinement >/dev/null
gate() { local want=$1 i; until_s $K waiting_gate $WAITRUN || { fail "the card is $(state $K): $(detail $K)"; q "select id, status, reason from ao.runs where card_id=$(cardid $K) order by id"; return 1; }
  i=$(q "select id from ao.inbox_items where card_id=$(cardid $K) and kind='approval' and status='open' order by id desc limit 1"); [ -n "$i" ] || { fail "no inbox item at the $want"; return 1; }
  [ -n "$FAKE" ] && llm submit   # the stand-in model's script is one for the whole conversation count: a fresh one for the next agent
  [ "$(post -d "action=approve&cmd=m56-$want-$i" $BASE/inbox/$i/gate)" = 303 ] && pass "the stand-in owner approves the $want" || { fail "approve at $want"; return 1; }; }
gate "scope gate" && gate "build gate" && until_s $K done $WAITRUN && pass "the card reaches Done through both owner gates (the end of QA)" || fail "the card ended as $(state $K): $(detail $K)"
CID=$(cardid $K)
echo "== the roles' runs"
for role in architect engineer tester; do
  R=$(q "select r.id from ao.runs r join ao.agents a on a.id=r.agent_id where r.card_id=$CID and a.name='$role' and r.status='ok' order by r.id desc limit 1")
  [ -n "$R" ] || { fail "no finished run of the $role"; continue; }
  v=$(q "select coalesce(result->>'verdict','-')||' / '||coalesce(left(result->>'summary',120),'') from ao.runs where id=$R"); echo "   $role R-$R ($(q "select h.name||' '||r.model from ao.runs r join ao.harness_versions h on h.id=r.harness_version_id where r.id=$R")): $v"
  q "select kind||E'\\t'||replace(replace(text, E'\\n', ' '), E'\\t', ' ') from ao.log_lines where run_id=$R order by seq" > $EV/transcript-$role-R$R.txt
  [ -n "$(q "select result->>'verdict' from ao.runs where id=$R")" ] && pass "$role: a typed result" || fail "$role: no typed result"
  if [ -z "$FAKE" ]; then
    skills=$(q "select array_to_string(av.skills,' ') from ao.runs r join ao.agent_versions av on av.id=r.agent_version_id where r.id=$R"); args=(); for s in $skills; do args+=(--skill $s); done
    out=$(ci/transcript-check/check.sh $EV/transcript-$role-R$R.txt ${args[@]+"${args[@]}"} --recall --role $role 2>&1); rc=$?; echo "$out" | sed 's/^/      /'
    [ $rc = 0 ] && pass "$role: the transcript shows the skills read and a recall" || fail "$role: the transcript check failed"
  fi
done
if [ -n "${M56_MEMORY:-}" ]; then   # the instance has the memory servers (M3_MEMORY=1): the start recall and the card's "learned nothing" are the product's own, seen in a real run (D17)
  echo "== memory at the start and the end of each run (D17)"
  nr=0
  for R in $(q "select id from ao.runs where card_id=$CID and status='ok' order by id"); do
    nr=$((nr+1)); st=$(q "select coalesce(recall_status,'-') from ao.run_memory where run_id=$R"); N=$(q "select container_name from ao.runs where id=$R"); f=$RD/runs/$N/inbox/ready.md
    case $st in ok|empty) pass "R-$R: the recall at the start is recorded on the run ($st)";; *) fail "R-$R: recall_status is '$st' (unavailable, or never asked)";; esac
    if [ -f "$f" ]; then grep -q "^Memory recalled for this card at the start" $f && pass "R-$R: ready.md holds the recall of the start, though the agent never asked" || fail "R-$R: ready.md has no recall text"; else fail "R-$R: no ready.md at $f"; fi
    [ "$(q "select notes_written from ao.run_memory where run_id=$R")" = 0 ] && pass "R-$R: the gateway's record holds no learn call (the scripted model never learns)" || fail "R-$R: a learn call in the record"
  done
  [ "$nr" -ge 3 ] && [ "$(get /card/$K | grep -o 'learned nothing' | wc -l)" = "$nr" ] && pass "the card page says \"learned nothing\" for each of its $nr finished runs, from the gateway's record" || fail "the card page does not say learned nothing $nr times"
fi
echo "== the Fable watch list: evidence rows against the broker's tool_calls (every run of the card)"
bad=$(q "select count(*) from ao.evidence e where e.card_id=$CID and e.tool_call_id is not null and not exists (select 1 from ao.tool_calls t where t.id=e.tool_call_id and t.run_id=e.run_id and t.tool='attach_evidence' and t.status='ok')")
[ "$bad" = 0 ] && pass "every evidence row that cites a tool call finds an ok attach_evidence call of the same run" || fail "$bad evidence rows cite a tool call that is not there"
n1=$(q "select count(*) from ao.evidence e where e.card_id=$CID and e.tool_call_id is not null"); n2=$(q "select count(*) from ao.tool_calls t join ao.runs r on r.id=t.run_id where r.card_id=$CID and t.tool='attach_evidence' and t.status='ok'")
[ "$n1" = "$n2" ] && pass "evidence rows with a tool call ($n1) = ok attach_evidence calls ($n2)" || fail "evidence rows with a tool call: $n1, ok attach_evidence calls: $n2"
echo "   tool calls of the card by server: $(q "select string_agg(server||'='||n, ', ') from (select t.server, count(*) n from ao.tool_calls t join ao.runs r on r.id=t.run_id where r.card_id=$CID group by 1 order by 1) x")"
echo "   runs of the card: $(q "select count(*) from ao.runs where card_id=$CID") ($H / $M); gate outcomes: $(q "select string_agg(chosen||':'||status, ', ') from ao.decisions where card_id=$CID and kind='gate'")"
[ -n "$(q "select 1 from ao.decisions where card_id=$CID and kind='gate' and chosen='refused_no_evidence' limit 1")" ] && echo "   NOTE: the engine refused an approval for lack of evidence (visible, as it should be)"
echo "   the card: $BASE/card/$K"
post -d "to=backlog&cmd=m56-tidy-$K" $BASE/cards/$K/move >/dev/null; echo "   the card was moved back to the Backlog of the check project"
finish
