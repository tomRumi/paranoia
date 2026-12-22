#!/usr/bin/env bash
# M0.6 proof 0b: the users of the stand-in model of ci/prod/m3lib.sh cannot clobber each other. aoci-wall-llm has ONE scenario and ONE step counter, and `llm` resets them; M5.6 and M6.2 (rest lane
# of ci/run-all) use it while M3.2 and M3.4 (wall lane) do: slice-end #2 had M5.6 end "without a typed result" because another item had set its own scenario. Two users start at once: A sets its
# scenario and holds the model for 4 s; B starts 1 s later. Each must find its own scenario at the end, and B must start its work only after A has ended.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
ci/stack need wall >/dev/null 2>&1; for i in $(seq 1 20); do [ "$(podman inspect -f '{{.State.Running}}' aoci-wall-llm 2>/dev/null)" = true ] && break; sleep 1; done
[ "$(podman inspect -f '{{.State.Running}}' aoci-wall-llm 2>/dev/null)" = true ] || { fail "the stand-in model aoci-wall-llm is not running"; finish; exit; }
T=$(mktemp -d)
ci/harness-proof/wallllm-user.sh A 4 > $T/A 2>&1 &
sleep 1
ci/harness-proof/wallllm-user.sh B 1 > $T/B 2>&1 &
wait
sed 's/^/   /' $T/A $T/B
grep -q '^A ok' $T/A && pass "user A found its own scenario after user B ran" || fail "user A was clobbered by user B"
grep -q '^B ok' $T/B && pass "user B found its own scenario" || fail "user B was clobbered"
a_end=$(awk '$2=="end"{print $3}' $T/A); b_start=$(awk '$2=="start"{l=$3} END{print l}' $T/B)   # B's last start line is the one after the lock
awk -v a="$a_end" -v b="$b_start" 'BEGIN{exit !(b>=a)}' && pass "B started its work only after A had finished (one user of the stand-in model at a time)" || fail "B started at $b_start, before A ended at $a_end"
rm -rf $T
finish
