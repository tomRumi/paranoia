#!/usr/bin/env bash
# The nightly workflow (.forgejo/workflows/nightly.yml) is OFF by default on every box, with no admin web sign-in: its job runs only `if: vars.NIGHTLY == 'on'` (a repository Actions variable), and
# ops/forgejo/repo.sh neither creates that variable nor switches any workflow (Forgejo's web "disable" refuses token auth). Checked on a scratch Forgejo (its own port, database and repositories,
# removed at the end): the repository as repo.sh creates it has no NIGHTLY variable, and a second run still has none. The job's `if` is checked in the file; the variable's type "on" is the owner's switch.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
FJ=/usr/local/bin/forgejo; PW='Scratch-pw-0123456789'; ORG=paranoia; REPO=paranoia
T=$(mktemp -d "${AO_CI_DATA:-/srv/ao_ci/data}"/fjrepo.XXXXXX); fpid=
cleanup() { [ -z "$fpid" ] || kill "$fpid" 2>/dev/null; [ -z "$fpid" ] || wait "$fpid" 2>/dev/null; rm -rf "$T"; }; trap cleanup EXIT
PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'); U=http://127.0.0.1:$PORT
mkdir -p "$T/data" "$T/repos"
cat > "$T/app.ini" <<EOF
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
[actions]
ENABLED = true
[service]
DISABLE_REGISTRATION = true
[log]
MODE = console
LEVEL = Error
EOF
F="$FJ --config $T/app.ini --work-path $T"
$F web > "$T/web.log" 2>&1 < /dev/null & fpid=$!
for _ in $(seq 60); do curl -fsS -m 2 -o /dev/null $U/api/v1/version 2>/dev/null && break; sleep 1; done
$F admin user create --admin --username paranoia-admin --password "$PW" --email a@x.y --must-change-password=false >"$T/user.log" 2>&1 \
  && $F admin user create --username ao-bot --password "${PW}b" --email b@x.y --must-change-password=false >>"$T/user.log" 2>&1 || { fail "scratch Forgejo: users: $(tail -n 2 "$T/user.log" | cut -c1-200)"; finish; exit 1; }
repo() { FJ_URL=$U FJ_ADMIN_PASSWORD=$PW FJ_ORG=$ORG FJ_REPO=$REPO bash ops/forgejo/repo.sh 2>&1; }
repo >/dev/null   # creates the org and the repository (no main yet)
nv() { curl -s -u "paranoia-admin:$PW" "$U/api/v1/repos/$ORG/$REPO/actions/variables" | jq -r '[.[]?|select(.name=="NIGHTLY")]|length'; }
[ "$(nv)" = 0 ] && pass "a repository made by repo.sh has no NIGHTLY variable: the nightly is off" || fail "NIGHTLY variable present after repo.sh (count: $(nv))"
repo >/dev/null
[ "$(nv)" = 0 ] && pass "repo.sh run again still sets no NIGHTLY variable" || fail "repo.sh set a NIGHTLY variable"
grep -qE "^    if: \\$\\{\\{ vars\\.NIGHTLY == 'on' \\}\\}$" .forgejo/workflows/nightly.yml && pass "nightly.yml's job runs only if vars.NIGHTLY == 'on'" || fail "nightly.yml's job has no if on vars.NIGHTLY"
! grep -q 'workflow_off\|actions/disable' ops/forgejo/repo.sh && pass "repo.sh has no web sign-in step to switch a workflow" || fail "repo.sh still switches a workflow through the web"
# the owner sets the variable in the GUI (Settings -> Actions -> Variables); the API takes the same record
c=$(curl -s -o /dev/null -w '%{http_code}' -u "paranoia-admin:$PW" -H 'Content-Type: application/json' -X POST -d '{"value":"on"}' "$U/api/v1/repos/$ORG/$REPO/actions/variables/NIGHTLY")
[ "$c" = 204 ] || [ "$c" = 201 ] && [ "$(nv)" = 1 ] && pass "the owner's switch (NIGHTLY = on) is a repository variable" || fail "NIGHTLY could not be set (HTTP $c)"
repo >/dev/null
[ "$(nv)" = 1 ] && pass "repo.sh run again leaves the owner's NIGHTLY choice" || fail "repo.sh removed NIGHTLY"
finish
