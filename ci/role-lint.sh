#!/usr/bin/env bash
# No angle-bracket tags in seed texts: OpenRouter answers 403 "role_tag_injection" to patterns like mcp__<server>__<tool> (S2c). Texts an agent is given as instructions or recalls from memory are linted. The skills (seed/**/skills/)
# are the owner's own files, copied whole, and are read by the agent as files; they are NOT linted, and whether a skill with angle brackets can be read on the OpenRouter route is proved by a real run (slices/4-state.md).
set -euo pipefail
cd "$(dirname "$0")/.."
[ -d seed ] || { echo "role-lint ok (no seed)"; exit 0; }
if grep -rInE '<[A-Za-z/_][^<>]*>' seed --include='*.md' --include='*.txt' --include='*.json' --include='*.yaml' --include='*.yml' --exclude-dir=skills; then
  echo "role-lint: angle-bracket tag in a seed text (see above)"; exit 1
fi
echo "role-lint ok"
