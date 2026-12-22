#!/usr/bin/env bash
# Every message the owner can read from a failed Check (pkg/domain/integrations ownerwords.go: each kind of integration times each class) is judged by the journey gate's own words
# table (ci/acceptance/journeys/words.js judgeRed): plain words, no jargon, and an instruction that starts with a verb and has an object. The gate is shown able to fail: the
# raw texts the journeys' red list met are judged first and must all be red. It never skips: no node, or no go, is a failure that says so.
set -euo pipefail; cd "$(dirname "$0")/../.."
command -v node >/dev/null || { echo "owner-words: node is not installed: the words table cannot run (it is never skipped)"; exit 1; }
command -v go >/dev/null || { echo "owner-words: go is not on the PATH: the messages cannot be dumped (it is never skipped)"; exit 1; }
out=$(mktemp); trap 'rm -f "$out"' EXIT
OWNER_WORDS_OUT="$out" go test -count=1 -run '^TestDumpOwnerWords$' ./pkg/domain/integrations >/dev/null
node - "$out" <<'JS'
const { judgeRed } = require(process.cwd() + '/ci/acceptance/journeys/words.js');
const rows = JSON.parse(require('fs').readFileSync(process.argv[2], 'utf8'));
// the gate can fail: what the owner met on main (journeys-2026-11-20.md) is red
for (const raw of ['OpenRouter refused the key (HTTP 401: Missing Authentication header).', 'does not answer (calling "initialize": dial tcp 127.0.0.1:9: connect: connection refused)',
  "The fetch failed: remote: Unauthorized; Authentication failed for 'http://127.0.0.1:3030/x.git'."]) {
  if (judgeRed(raw).ok) { console.error('owner-words: the gate is broken: it passes ' + raw); process.exit(1); }
}
if (rows.length < 30) { console.error('owner-words: only ' + rows.length + ' messages were dumped'); process.exit(1); }
const bad = rows.map(r => ({ r, j: judgeRed(r.Text) })).filter(x => !x.j.ok);
for (const { r, j } of bad) console.error(`owner-words: ${r.Kind}/${r.Class}: "${r.Text}" jargon=[${j.jargon}] action=${j.action}`);
if (bad.length) process.exit(1);
console.log(`owner-words ok (${rows.length} messages judged by words.js, the raw ones of the red list shown red)`);
JS
