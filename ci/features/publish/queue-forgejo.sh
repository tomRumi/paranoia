#!/usr/bin/env bash
# PAR-132: approved cards publish one after the other, checked against a real Forgejo (scratch: its own port, database and repository, removed at the end). The engine runs the real
# Forgejo connector and pkg/gitsync; two approved cards whose branches both lack the newest main must both be merged, the second saying whom it waits for (ci/engine/gate). Both add a migration
# with the same number, and the second is published under the next one (PAR-243).
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
FJ=/usr/local/bin/forgejo; PW='Scratch-pw-0123456789'
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null 2>&1
T=$(mktemp -d "${AO_CI_DATA:-/srv/ao_ci/data}"/fjqueue.XXXXXX); fpid=
cleanup() { [ -z "$fpid" ] || kill "$fpid" 2>/dev/null; [ -z "$fpid" ] || wait "$fpid" 2>/dev/null; rm -rf "$T"; }; trap cleanup EXIT
PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'); U=http://127.0.0.1:$PORT
mkdir -p "$T/data" "$T/repos"
cat > "$T/app.ini" <<INI
APP_NAME = scratch
RUN_MODE = prod
WORK_PATH = $T
[server]
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $PORT
ROOT_URL = $U/
DISABLE_SSH = true
OFFLINE_MODE = true
[database]
DB_TYPE = sqlite3
PATH = $T/data/f.db
[repository]
ROOT = $T/repos
[security]
INSTALL_LOCK = true
SECRET_KEY = $(openssl rand -hex 16)
INTERNAL_TOKEN = $($FJ generate secret INTERNAL_TOKEN)
[service]
DISABLE_REGISTRATION = true
[log]
MODE = console
LEVEL = Error
INI
F="$FJ --config $T/app.ini --work-path $T"
$F web > "$T/web.log" 2>&1 < /dev/null & fpid=$!
for _ in $(seq 60); do curl -fsS -m 2 -o /dev/null $U/api/v1/version 2>/dev/null && break; sleep 1; done
$F admin user create --admin --username scratch --password "$PW" --email a@x.y --must-change-password=false >"$T/user.log" 2>&1 || { fail "scratch Forgejo: user: $(tail -n 2 "$T/user.log" | cut -c1-200)"; finish; exit 1; }
TOK=$($F admin user generate-access-token --username scratch --token-name queue --scopes all --raw 2>>"$T/user.log" | tail -n 1)
curl -fsS -o /dev/null -H "Authorization: token $TOK" -H 'Content-Type: application/json' -d '{"name":"queue","auto_init":true,"default_branch":"main"}' "$U/api/v1/user/repos" \
  || { fail "scratch Forgejo: repository"; finish; exit 1; }
out=$(AO_TEST_QUEUE_FORGEJO_URL=$U AO_TEST_QUEUE_FORGEJO_REPO=scratch/queue AO_TEST_QUEUE_FORGEJO_TOKEN=$TOK go test ./ci/engine/gate -run '^TestTwoApprovedCardsArePublishedOnARealForgejo$' -count=1 -v 2>&1)
if grep -q '^--- PASS: TestTwoApprovedCardsArePublishedOnARealForgejo' <<<"$out"; then pass "two approved cards are published one after the other on a real Forgejo"
else echo "$out" | tail -n 40 | sed 's/^/      /'; fail "the two-card publish on a real Forgejo did not pass (a skip counts as a failure here)"; fi
finish
