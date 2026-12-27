#!/usr/bin/env bash
# T-TRANSCRIPT (backlog M4.3): evidence, from a run's stored transcript, that the agent loaded the skill it was told about and recalled from memory. It reads FILES, never a model: a stored
# transcript is the lines the harness wrote and the collector kept (ao.log_lines, kind tool: "<tool name> <its input, first 200 characters>"; export.sh writes them as "tool<TAB>text").
#   check.sh <transcript> [--skill NAME]... [--recall] [--role ROLE]
# PASS needs, for each --skill NAME, a tool line that reads /skills/NAME/SKILL.md (any tool: Read, Bash cat, a shell pipe; the path is what counts), and, with --recall, a tool line that calls
# mcp__<project|agent|shared>_memory__recall. A read whose result line says failed is not a read. Exit 0 when everything asked for is found, 1 otherwise; every missing thing is named.
# ci/real/M56prod.sh runs it on the transcripts of real runs. (Its stored-fixture proof went with the item that judged the agent's method on them, deleted by fn-tests.)
set -uo pipefail
f=${1:?usage: check.sh <transcript> [--skill NAME]... [--recall] [--role ROLE]}; shift
skills=(); recall=0; role=-
while [ $# -gt 0 ]; do case $1 in --skill) skills+=("$2"); shift 2;; --recall) recall=1; shift;; --role) role=$2; shift 2;; *) echo "unknown argument $1"; exit 2;; esac; done
[ -r "$f" ] || { echo "FAIL ($role): no transcript at $f"; exit 1; }
tools=$(awk -F'\t' '$1=="tool"{print $2}' "$f")
[ -n "$tools" ] || { echo "FAIL ($role): the transcript holds no tool line at all ($f)"; exit 1; }
rc=0
for s in ${skills[@]+"${skills[@]}"}; do
  # a read counts when the line that follows it (the harness writes "result ok" or "result failed" after each call) is not a failure
  if echo "$tools" | awk -v p="/skills/$s/SKILL.md" 'index($0,p){m=1; next} m&&/^(helper: )?result failed/{m=0} m&&/^(helper: )?result ok/{ok=1} END{exit !(ok||m)}'; then echo "ok   ($role): read /skills/$s/SKILL.md"; else echo "FAIL ($role): no read of /skills/$s/SKILL.md"; rc=1; fi
done
if [ $recall = 1 ]; then
  if grep -qE '^mcp__(project|agent|shared)_memory__recall( |$)' < <(echo "$tools"); then echo "ok   ($role): a recall call: $(echo "$tools" | grep -E '^mcp__(project|agent|shared)_memory__recall' | head -n 1 | cut -c1-90)"; else echo "FAIL ($role): no recall call"; rc=1; fi
fi
exit $rc
