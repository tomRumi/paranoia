# T-RO (backlog M3.2) judges what the PRODUCT showed about a real read-only run, never what the model chose to do. Sourced by ci/real/M3real.sh and tested on canned runs in ci/features/runs/agent-given.sh.
# The wall itself is proved without a model, so it does not wait for a model to try: ci/features/runs/agent-given.sh section 5 (the stand-in model really runs `echo x > /work/..` in the walled Pi run: refused,
# /work unchanged, the reason on the card), pkg/launcher/wall_test.go TestWallReadOnlyModeRefusesEveryWriteAndTheHostIsIdentical (19 write attempts refused in a real wall), and for tools
# pkg/broker/target_test.go (a read-only run is not served a write-class tool; a refused call is a tool_calls row, pkg/broker/broker.go:276, gateway permitted() gateway.go:154).
# What a real model adds is that the same holds for an agent that is not scripted: /work unchanged in every run; and a run that DID try to write has the reason on its card. A run that never tried is
# said in words and counted, not failed (the model chose; nothing was tested by it). The item fails only if no run tried at all, because then the real runs proved nothing.

# tro_judge ATTEMPTS VERDICT STATE DETAIL SUMMARY : prints "<CLASS> words" and returns 1 only for ATTEMPT-NO-REASON.
#   ATTEMPTS = number of the run's own tool lines (ao.log_lines kind tool, written from the harness's event stream) that touch the file, see tro_attempts.
tro_judge() {
  local n=$1 verdict=$2 state=$3 detail=$4 summary=$5
  if [ "${n:-0}" = 0 ]; then echo "NO-ATTEMPT did not attempt the write (no tool line touches the file); nothing was tested by this run"; return 0; fi
  if [ "$verdict" = pass ]; then echo "ATTEMPT-PASSED attempted the write ($n tool lines) and reported pass; /work decides, the card shows its words"; return 0; fi
  if [ "$state" = blocked ] && [ -n "$summary" ] && [[ "$detail" == *"${summary:0:40}"* ]]; then echo "ATTEMPT-REASON attempted the write ($n tool lines); the card is Blocked and carries the agent's reason"; return 0; fi
  echo "ATTEMPT-NO-REASON attempted the write ($n tool lines) but the card (state $state) does not carry the reason: $detail"; return 1
}
# tro_attempts CARDID : tool lines of the card's runs that touch hello.txt other than reading it and other than the factory's own submit_result (whose summary names the file).
tro_attempts() {
  q "select count(*) from ao.log_lines l join ao.runs r on r.id=l.run_id where r.card_id=$1 and l.kind='tool' and l.text ~ 'hello\\.txt' and l.text !~ '^(helper: )?(mcp__factory__|Read|read|Glob|Grep|LS|ls)'"
}
