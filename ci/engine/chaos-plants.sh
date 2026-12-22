#!/usr/bin/env bash
# ci/engine/chaos-plants.sh [plant ...] : a soak must be able to FAIL. One defect is planted per check, behind a -tags breakfixture switch (pkg/naive, AO_NAIVE=plant_<name>), and a
# short soak must exit non-zero AND say the finding of that kind. A planted run that passes means the check cannot see that defect: the script fails.
#   stall          claim never looks at a card waiting for a WIP place            -> "stall:"
#   dead_loop      the loop of every engine dies after 90 s, /healthz keeps saying fine -> "stall:" of a card that is READY (only a dead loop leaves a ready card alone; the plant "stall" leaves
#                  waiting_wip cards alone). The /healthz half (a loop age that lies) cannot be seen from outside while the owner's clicks keep resetting every card's due time, so
#                  it is not claimed as caught: known-risks.md.
#   board_lie      a card that waits for the owner is drawn as running             -> "false report: board ... is shown running"
#   chip_lie       the reason on a blocked card names no cause                     -> "false report: board ... the board does not say it"
#   card_lie       the card page shows a blocked card as working                   -> "false report: card page"
#   inbox_lie      some open items are not shown                                   -> "false report: Inbox"
#   sse_lie        the stream says a running card does not run                     -> "false report: SSE stream"
#   health_lie     /healthz reports an idle engine                                 -> "false report: /healthz"
#   double_start   a run is started twice                                          -> "double work"
#   invariant      a card sent to Backlog keeps its WIP place                      -> "invariant:"
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
declare -A WANT=( [stall]="stall: " [dead_loop]=" is ready at " [board_lie]="is shown running" [chip_lie]="and the board does not say it" [card_lie]="false report: card page"
  [inbox_lie]="false report: Inbox" [sse_lie]="false report: SSE stream" [health_lie]="false report: /healthz" [double_start]="double work" [invariant]="invariant: " )
declare -A DUR=( [stall]=240s [dead_loop]=300s [invariant]=300s [chip_lie]=200s [card_lie]=200s )
plants=("$@"); [ ${#plants[@]} -gt 0 ] || plants=(stall dead_loop board_lie chip_lie card_lie inbox_lie sse_lie health_lie double_start invariant)
for p in "${plants[@]}"; do
  tag=plant-$p-$(date +%H%M%S)
  ci/engine/chaos.sh ${DUR[$p]:-100s} --nofaults --plant "plant_$p" --tag "$tag" > /srv/ao_ci/data/eg/plant-$p.log 2>&1; rc=$?
  rep=/srv/ao_ci/data/chaos/$tag/report.txt
  if [ $rc = 0 ]; then fail "plant $p: the soak PASSED with the defect planted (rc 0): the check cannot see it"
  elif grep -q --fixed-strings -e "${WANT[$p]}" "$rep" 2>/dev/null; then pass "plant $p: the soak failed (rc $rc) and found: $(grep --fixed-strings -e "${WANT[$p]}" "$rep" | head -n 1 | cut -c1-150)"
  else fail "plant $p: the soak failed (rc $rc) but did not report \"${WANT[$p]}\": $(grep -A3 FINDINGS "$rep" 2>/dev/null | tail -n 3 | cut -c1-150)"; fi
done
finish
