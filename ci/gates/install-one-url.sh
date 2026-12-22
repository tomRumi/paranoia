#!/usr/bin/env bash
# Journey 1.1 (2026-11-21): install.sh prints ONE URL, the one-time first-run link (the last RESULT line, access_url). Everything else the install says about addresses goes to its log
# (/var/log/paranoia-install*.log, written by ops/install.sh through ops/install-console.sh), never to the console the owner reads. The console filter is run here on a transcript
# that holds every kind of URL the red run met (Forgejo, Ollama's download, memory, the test tool server, both fixture repositories, the ssh hint) plus the vault keys' block. It
# never skips: no node is a failure that says so.
set -euo pipefail; cd "$(dirname "$0")/../.."
command -v node >/dev/null || { echo "install-one-url: node is not installed (it is never skipped)"; exit 1; }
[ -f ops/install-console.sh ] || { echo "install-one-url: ops/install-console.sh does not exist: the install prints every URL its steps say"; exit 1; }
grep -q 'install-console.sh' ops/install.sh || { echo "install-one-url: ops/install.sh does not send its output through ops/install-console.sh"; exit 1; }
bash -n ops/install-console.sh
grep -q '^echo "RESULT access_url=\$url"$' ops/install.sh || { echo "install-one-url: ops/install.sh does not print access_url as the bare URL (prose goes on its own non-RESULT line before it)"; exit 1; }
in=ci/acceptance/journeys/test/fixtures/install-output.txt; out=$(mktemp); trap 'rm -f "$out"' EXIT
bash ops/install-console.sh < "$in" > "$out"
node - "$in" "$out" <<'JS'
const fs = require('fs'), R = require(process.cwd() + '/ci/acceptance/journeys/rules.js');
const [inn, out] = process.argv.slice(2).map(f => fs.readFileSync(f, 'utf8'));
const bad = [];
if (R.urlsPrinted(inn).length < 8) bad.push('the transcript is not the red one: it holds ' + R.urlsPrinted(inn).length + ' URLs');
const urls = R.urlsPrinted(out);
if (urls.length !== 1) bad.push('the owner reads ' + urls.length + ' URLs, not one: ' + urls.join(' '));
const last = out.trimEnd().split('\n').pop();
if (!/^RESULT access_url=https?:\/\/\S+\/first-run\?token=\S+$/.test(last)) bad.push('the last line is not the first-run access_url alone (a RESULT line holds only its value: a script takes everything after the =): ' + last);
if (urls[0] && !last.includes(urls[0])) bad.push('the one URL is not the access_url');
for (const must of ['RESULT test_tool_server=', 'RESULT codehost_fixture=', 'RESULT first_run=', 'PARANOIA VAULT KEYS: SHOWN ONCE', 'OpenBao recovery key (base64):  AAAA', 'RESULT healthz=']) if (!out.includes(must)) bad.push('the console lost: ' + must);
if (/ollama\.com|archive\.ubuntu|Forgejo is up/.test(out)) bad.push('third-party chatter with a URL is still on the console');
if (bad.length) { console.error('install-one-url: ' + bad.join('; ')); process.exit(1); }
console.log('install-one-url ok (' + inn.split('\n').length + ' lines in, one URL out: the first-run link)');
JS
