#!/usr/bin/env bash
# ci/ui/run.sh : see the app this tree builds, in a browser, from inside one container (an agent's run, a workstation). No podman, no CI box: it needs Go, a Postgres (AO_TEST_DSN, a superuser
# connection), Node with a playwright-core, and a Chromium. In the image of the project paranoia: `testdb ci/ui/run.sh ...`.
#   up                      build and start the app with a seeded example database; prints its address and the file with the test password. It stays up: open it with the browser tool.
#   look [PATH...]          up, then every page the sidebar leads to and the pages they link to (or only the PATHs), at 1440 and 390 px, light and dark: a picture of each in $UI_DIR/shots, and what
#                           is wrong on it: overflow, crushed text, a console error, text under the smallest size, weak contrast (ci/ui/look.js). Exit 1 on a finding.
#   test t_NAME.js [...]    up, then these browser tests of ci/pw against it (Chromium only; the merge gates run all three browsers). No engine runs here: a test that waits for an agent to
#                           start, or that wants the fixture of its own script in ci/features, fails here and belongs to the gates (t_board.js, t_smoke.js). The tests get a
#                           member login (MEMBER_LOGIN, MEMBER_PASSWORD) and NO_AGENTS=1, which makes t_roles.js use a waiting example card and print what it did NOT RUN.
#                           Name one test per call: they share the example data, and one uses up what the next needs (t_roles.js approves DEMO-901; t_chatline.js is red after t_sessions.js)
#                           UI_EXAMPLES="name ..." adds ci/ui/example.name.sql to the data (up, look); `test t_name.js` adds its own by itself.
#   down                    stop it and drop its database
# UI_DIR (default /state/ui, else ~/.cache/ao-ui) holds the binaries, logs and pictures; UI_PORT the port (8460). The stand-in vault and the fake harness: no secret and no model is involved.
set -euo pipefail; cd "$(dirname "$0")/../.."
if [ -z "${UI_DIR:-}" ]; then if [ -w /state ]; then UI_DIR=/state/ui; else UI_DIR=$HOME/.cache/ao-ui; fi; fi
PORT=${UI_PORT:-8460}; VPORT=$((PORT + 1)); DB=ao_ui_$PORT; export BASE=http://127.0.0.1:$PORT LOGIN=uitest MEMBER_LOGIN=member1
: "${AO_TEST_DSN:?a Postgres is needed (AO_TEST_DSN, a superuser connection): in the project image, run this through testdb}"
export NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost
sql() { psql "$AO_TEST_DSN" -qAt -v ON_ERROR_STOP=1 "$@"; }
dsn() { sed -E "s/dbname=[^ ]*/dbname=$DB/" <<<"$AO_TEST_DSN"; }
down() { for f in serve broker vault; do [ ! -f "$UI_DIR/$f.pid" ] || kill "$(cat "$UI_DIR/$f.pid")" 2>/dev/null || true; rm -f "$UI_DIR/$f.pid"; done; sql -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" >/dev/null 2>&1 || true; }
bg() { local n=$1; shift; setsid nohup "$@" >"$UI_DIR/$n.log" 2>&1 </dev/null & echo $! >"$UI_DIR/$n.pid"; }
die() { echo "ci/ui: $1" >&2; [ -z "${2:-}" ] || tail -n 15 "$UI_DIR/$2.log" >&2; exit 1; }
up() {
  mkdir -p "$UI_DIR/bin" "$UI_DIR/bao" "$UI_DIR/shots"; down
  go build -buildvcs=false -o "$UI_DIR/bin/" ./cmd/ao ./cmd/ao-broker
  for r in "ao_owner NOLOGIN" "ao_app LOGIN" "ao_broker LOGIN"; do sql -c "DO \$\$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='${r% *}') THEN CREATE ROLE $r; END IF; END \$\$" >/dev/null; done
  sql -c "CREATE DATABASE $DB" >/dev/null; sql -c "GRANT CREATE ON DATABASE $DB TO ao_owner" >/dev/null
  export AO_DSN; AO_DSN=$(dsn)
  { "$UI_DIR/bin/ao" migrate && "$UI_DIR/bin/ao" seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok; } >"$UI_DIR/seed.log" 2>&1 || die "the example database was not made" seed
  export AO_SKILLS_DIR=$UI_DIR/skills AO_SKILLS_SCRIPT=$PWD/ops/skills/skills.sh
  "$UI_DIR/bin/ao" skills seed --seed-dir "$PWD/seed" >>"$UI_DIR/seed.log" 2>&1 || die "the example skills were not made" seed
  psql "$AO_DSN" -qAt -v ON_ERROR_STOP=1 -f ci/ui/example.sql >"$UI_DIR/example.log" 2>&1 || die "ci/ui/example.sql does not fit the schema" example
  for x in ${UI_EXAMPLES:-}; do psql "$AO_DSN" -qAt -v ON_ERROR_STOP=1 -f "ci/ui/example.$x.sql" >>"$UI_DIR/example.log" 2>&1 || die "ci/ui/example.$x.sql does not fit the schema" example; done
  psql "$AO_DSN" -qAt -v ON_ERROR_STOP=1 -c "INSERT INTO ao.harness_versions(name,version,path,tree_sha256,manifest,is_current,contract_ok_at) VALUES ('claude','stand-in','$PWD/harness','sha','{\"name\":\"claude\",\"auth\":[\"anthropic_oauth\",\"anthropic_key\"]}',true,now())" >>"$UI_DIR/seed.log" 2>&1 || die "no harness for the sign-in" seed
  for f in broker-role-id broker-secret-id writer-role-id writer-secret-id; do echo stand-in >"$UI_DIR/bao/$f"; done
  # the connectors of this tree (the provider pages), and a stand-in podman that only knows the sign-in containers
  export PODMAN=$PWD/ci/fake/podman-signin.sh FAKE_PODMAN_DIR=$UI_DIR/podman AO_LISTS=$UI_DIR/lists AO_CONNECTOR_DIR=$PWD/connectors AO_CONNECTOR_WORK=$UI_DIR/connector-work AO_CONNECTOR_UID; AO_CONNECTOR_UID=$(id -u)
  rm -rf "$FAKE_PODMAN_DIR"; mkdir -p "$AO_LISTS" "$AO_CONNECTOR_WORK"
  FAKE_VAULT_WRITABLE=1 bg vault python3 ci/fake/vault.py "$VPORT"
  AO_ADMIN_SOCK=$UI_DIR/admin.sock AO_BAO_ADDR=http://127.0.0.1:$VPORT AO_BAO_DIR=$UI_DIR/bao bg broker "$UI_DIR/bin/ao-broker"
  for _ in $(seq 40); do [ -S "$UI_DIR/admin.sock" ] && break; sleep 0.5; done; [ -S "$UI_DIR/admin.sock" ] || die "the broker did not start" broker
  (umask 077; head -c 24 /dev/urandom | base64 >"$UI_DIR/password"); "$UI_DIR/bin/ao" admin set-password "$LOGIN" --role owner <"$UI_DIR/password" >/dev/null 2>&1 || die "no test login"
  "$UI_DIR/bin/ao" admin set-password "$MEMBER_LOGIN" --role member <"$UI_DIR/password" >/dev/null 2>&1 || die "no member login"
  AO_LISTEN=127.0.0.1:$PORT AO_ADMIN_SOCK=$UI_DIR/admin.sock AO_RUNDIR=$UI_DIR/runs AO_ARTIFACTS=$UI_DIR/art bg serve "$UI_DIR/bin/ao" serve
  for _ in $(seq 60); do curl -fsS "$BASE/healthz" >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS "$BASE/healthz" >/dev/null 2>&1 || die "the app did not start" serve
  psql "$AO_DSN" -qAt -v ON_ERROR_STOP=1 -c "UPDATE ao.proposals SET status='running', decided_at=now() WHERE tool='export_orders'" >>"$UI_DIR/example.log" 2>&1 || die "no running call for the example" example
  echo "the app is up: $BASE  login $LOGIN  password in $UI_DIR/password"
}
browser() { # the browser and the playwright-core of this place, unless PW_CORE and CHROMIUM name them
  [ -n "${PW_CORE:-}" ] || for d in /usr/local/lib/node_modules/@playwright/mcp/node_modules/playwright-core /w/node_modules/playwright-core; do [ ! -d "$d" ] || { PW_CORE=$d; break; }; done
  [ -n "${CHROMIUM:-}" ] || CHROMIUM=$(ls -d "${PLAYWRIGHT_BROWSERS_PATH:-/opt/pw-browsers}"/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell 2>/dev/null | tail -n 1)
  [ -n "${PW_CORE:-}" ] && [ -x "${CHROMIUM:-}" ] || die "no browser here (PW_CORE, CHROMIUM): the project image needs the browser stack"
  export PW_CORE CHROMIUM BROWSER=chromium PASSWORD OUT=$UI_DIR/shots HOME=${HOME:-/tmp}; PASSWORD=$(cat "$UI_DIR/password")
  export MEMBER_PASSWORD=$PASSWORD NO_AGENTS=1
}
cmd=${1:-look}; shift || true
case $cmd in
up) up ;;
down) down ;;
look) up; browser; rm -f "$UI_DIR"/shots/*; node ci/ui/look.js "$@" ;;
test) [ $# -gt 0 ] || die "which test of ci/pw?"
  for t in "$@"; do n=${t#t_}; n=${n%.js}; [ ! -f "ci/ui/example.$n.sql" ] || UI_EXAMPLES="${UI_EXAMPLES:-} $n"; done; up; browser; rc=0; for t in "$@"; do echo "== $t"; node "ci/pw/$t" || rc=1; done; exit $rc ;;
*) die "up, look, test or down, not '$cmd'" ;;
esac
