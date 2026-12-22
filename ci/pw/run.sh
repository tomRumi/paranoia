#!/usr/bin/env bash
# ci/pw/run.sh <script.js> : run a Playwright script in the pinned podman image, host network, no secrets on argv.
# Environment passed through by name only: BASE, LOGIN, PASSWORD, PROJECT (t_m25.js), MEMBER_LOGIN, MEMBER_PASSWORD, BROWSER (chromium|firefox|webkit), SCRIPT (new|old, t_settle.js), RUN_ID (t_m32.js), SHOT_TAG (t_ui1shots.js), EXTRA (t_overflow.js). PW_TIMEOUT: seconds before the script is killed (default 330; t_m62.js asks for more). Output dir: /srv/ao_ci/data/pwout.
set -euo pipefail; cd "$(dirname "$0")/../.."; . ops/pins.txt; . ci/liveguard.sh
# Against the live instance the browser may read and may write only the work routes of ci/live-writes.txt (ci/pw/lib.js launch refuses the rest): AO_LIVE=1 and the list go in; one rule, in ci/liveguard.sh
AO_LIVE=0; live_url "${BASE:-}" && AO_LIVE=1; export AO_LIVE
mkdir -p /srv/ao_ci/data/pwout
exec timeout ${PW_TIMEOUT:-330} podman run --rm --network host --userns keep-id -v /srv/ao_ci/tools/pw:/w:ro -v "$PWD/ci/pw":/t:ro -v /srv/ao_ci/data/pwout:/o:rw -v "$PWD/ci/mockup":/m:ro -v "$PWD/ci/live-writes.txt":/live-writes.txt:ro \
  -e BASE -e LOGIN -e PASSWORD -e MEMBER_LOGIN -e MEMBER_PASSWORD -e DEBUG -e BROWSER -e SCRIPT -e RUN_ID -e SHOT_TAG -e PROJECT -e MCP_URL -e EXTRA -e AO_LIVE -e OUT=/o -e HOME=/tmp "$PW_IMAGE_REF" node "/t/$1"
