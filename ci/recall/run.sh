#!/usr/bin/env bash
# T-RECALL (backlog M4.5): can the seeded memory be found? the questions, those on the guinea-pig project ($RECALL_SEED/projects/<slug>/recall-questions.json, the owner's, see ci/lib.sh owner_seed) and those on factory facts
# (seed/shared/recall-questions.json), each naming a marker that appears only in the note that should answer it. They go to hms's own `recall` tool over MCP, the way a run asks (ci/recall/score.py),
# over the seeded namespaces of an instance. The score is the baseline; under 60% first position is a FLAG that opens a fix item, not a failed gate (backlog).
# Usage: ci/recall/run.sh <hms MCP url> <vault url (the stand-in's, holding the owner tokens)> <out dir> [slug...]    (default slugs: every $RECALL_SEED/projects/*/recall-questions.json; RECALL_SEED defaults to seed)
set -uo pipefail; cd "$(dirname "$0")/../.."
exec python3 -I ci/recall/score.py "${1:?hms MCP url}" "${2:?vault url}" "${3:?out dir}" "${@:4}"
