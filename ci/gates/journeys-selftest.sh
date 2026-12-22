#!/usr/bin/env bash
# The owner-journey gate's own rules (ci/acceptance/journeys): the words table and the strictness rules on recorded results, in node, no browser; then the browser half
# (journeys/test/browser.test.js: lib/ux.js with the shared measure of ci/pw/t_overflow.js, fixLinks, steps 1.3 to 1.5) in the pinned Playwright image, the one ci/pw/run.sh uses
# (ops/pins.txt PW_IMAGE_REF, the playwright-core of PW_TOOLS, default /srv/ao_ci/tools/pw). It never skips: no image or no playwright-core is a failure that says so.
set -euo pipefail
cd "$(dirname "$0")/../.."
. ops/pins.txt
cd ci/acceptance/journeys
node test/words.test.js | tail -1
node test/rules.test.js | tail -1
node test/m4.test.js | tail -1
node test/received.test.js | tail -1
node test/mask.test.js | tail -1
node test/create-repo.test.js | tail -1
for f in run.js rules.js words.js j*.js ../steps.js ../m4.js ../lib/*.js test/*.js ../../pw/t_overflow.js; do node --check "$f"; done
cd ../../..
tools=${PW_TOOLS:-/srv/ao_ci/tools/pw}
command -v podman >/dev/null || { echo "journeys-selftest: podman is not installed on this host: the browser half cannot run (it is never skipped)"; exit 1; }
podman image exists "$PW_IMAGE_REF" || { echo "journeys-selftest: the pinned Playwright image $PW_IMAGE_REF is not on this host: pull it (see ci/pw/run.sh); the browser half is never skipped"; exit 1; }
[ -d "$tools/node_modules/playwright-core" ] || { echo "journeys-selftest: no playwright-core in $tools/node_modules (the image's tools, mounted as /w by ci/pw/run.sh); set PW_TOOLS or install it; the browser half is never skipped"; exit 1; }
d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
if timeout "${PW_TIMEOUT:-330}" podman run --rm --network host --userns keep-id -v "$tools":/w:ro -v "$PWD/ci":/ci:ro -v "$PWD/web/static":/web/static:ro -v "$d":/o:rw \
  -e PW_CORE=/w/node_modules/playwright-core -e HOME=/tmp "$PW_IMAGE_REF" node /ci/acceptance/journeys/test/browser.test.js /o > "$d.log" 2>&1; then
  tail -n 1 "$d.log"; rm -f "$d.log"
else
  grep -vE '^ok ' "$d.log" | tail -n 40; rm -f "$d.log"; echo "journeys-selftest: browser.test.js FAILED in the pinned Playwright image"; exit 1
fi
