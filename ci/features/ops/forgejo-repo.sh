#!/usr/bin/env bash
# Second half (PAR-286): the collecting branch next. A real CI job's own token is refused there and accepted on an unprotected branch (the control); the connector's merge by
# the bot waits while the card's workflow runs and then goes into next; a second run of repo.sh changes nothing, a rule changed by hand is brought back, main's stays.
# The nightly workflow (.forgejo/workflows/nightly.yml) is OFF by default on every box, with no admin web sign-in: its job runs only `if: vars.NIGHTLY == 'on'` (a repository Actions variable), and
# ops/forgejo/repo.sh neither creates that variable nor switches any workflow (Forgejo's web "disable" refuses token auth). Checked on a scratch Forgejo (its own port, database and repositories,
# removed at the end): the repository as repo.sh creates it has no NIGHTLY variable, and a second run still has none. The job's `if` is checked in the file; the variable's type "on" is the owner's switch.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
FJ=/usr/local/bin/forgejo; PW='Scratch-pw-0123456789'; ORG=paranoia; REPO=paranoia
T=$(mktemp -d "${AO_CI_DATA:-/srv/ao_ci/data}"/fjrepo.XXXXXX); fpid=
rpid=
cleanup() { [ -z "$rpid" ] || kill "$rpid" 2>/dev/null; [ -z "$fpid" ] || kill "$fpid" 2>/dev/null; [ -z "$fpid" ] || wait "$fpid" 2>/dev/null; rm -rf "$T"; }; trap cleanup EXIT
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

# ---------- next: only the bot and the admin push and merge (PAR-286)
RB=/usr/local/bin/forgejo-runner
[ -x $RB ] || { fail "no $RB (ops/forgejo/runner.sh)"; finish; exit 1; }
adm() { curl -s -u "paranoia-admin:$PW" -H 'Content-Type: application/json' -X "$1" ${3:+-d "$3"} "$U/api/v1/repos/$ORG/$REPO$2"; }
rule() { adm GET "/branch_protections/$1" | jq -S 'del(.created_at, .updated_at) | with_entries(.value |= if type == "array" then sort else . end)'; }
auth() { printf 'Authorization: Basic %s' "$(printf '%s:%s' "$1" "$2" | base64 -w0)"; }
g() { git -C "$T/co" -c user.name=scratch -c user.email=s@x.y "$@"; }
git init -q -b main "$T/co"; mkdir -p "$T/co/.forgejo/workflows"
# the job runs on this machine, so it leaves its two answers in a file, then holds its run open until the test lets it go
cat > "$T/co/.forgejo/workflows/probe.yml" <<EOF
on:
  push:
    branches: ['card/**']
jobs:
  probe:
    runs-on: scratch
    steps:
      - env:
          JOB_TOKEN: \${{ github.token }}
        run: |
          cd "\$(mktemp -d)" && git init -q
          q() { git -c "http.extraHeader=Authorization: token \$JOB_TOKEN" -c user.name=job -c user.email=j@x.y "\$@"; }
          q fetch -q $U/$ORG/$REPO.git next && git checkout -q FETCH_HEAD && q commit -q --allow-empty -m job
          for b in next free; do
            if q push -q $U/$ORG/$REPO.git HEAD:refs/heads/\$b 2>$T/push-\$b.log; then echo \$b=accepted; else echo \$b=refused; fi
          done > $T/job.out
          for i in \$(seq 120); do [ -e $T/go ] && exit 0; sleep 1; done
          exit 1
EOF
g add -A; g commit -q -m base
g -c "http.extraHeader=$(auth paranoia-admin "$PW")" push -q $U/$ORG/$REPO.git main main:next || { fail "scratch: main and next not pushed"; finish; exit 1; }
out=$(repo); grep -q 'protection_next=.*"rule_name":"next"' <<<"$out" && pass "repo.sh protects next" || fail "no rule for next: $(tail -n 4 <<<"$out" | cut -c1-300)"
r=$(rule next)
jq -e '.enable_push and .enable_push_whitelist and .enable_merge_whitelist and .push_whitelist_usernames == ["ao-bot","paranoia-admin"] and .merge_whitelist_usernames == ["ao-bot","paranoia-admin"]
  and (.enable_status_check | not) and (.protected_file_patterns == "")' <<<"$r" >/dev/null \
  && pass "next: push and merge for the bot and the admin only, no required check, no protected file" || fail "next's rule: $(jq -c . <<<"$r" | cut -c1-400)"
m=$(rule main)
grep -q 'changed=no$' <<<"$(repo)" && pass "repo.sh run again changes nothing" || fail "a second run of repo.sh says it changed something"
adm PATCH /branch_protections/next '{"enable_push_whitelist":false,"enable_merge_whitelist":false}' >/dev/null
grep -q 'changed=yes$' <<<"$(repo)" && [ "$(rule next)" = "$r" ] && pass "a rule changed by hand is brought back" || fail "repo.sh left a changed rule: $(rule next | jq -c . | cut -c1-300)"
[ "$(rule main)" = "$m" ] && jq -e '(.enable_push | not) and .enable_status_check' <<<"$m" >/dev/null && pass "main's rule is as before" || fail "main's rule changed"

printf '%s' "$(openssl rand -hex 20)" > "$T/runner-token"
uuid=$($F forgejo-cli actions register --name scratch --keep-labels --secret-stdin=1 < "$T/runner-token")
cat > "$T/runner.yaml" <<EOF
log:
  level: info
runner:
  file: $T/.runner
  capacity: 1
  fetch_interval: 1s
  labels:
    - "scratch:host"
cache:
  enabled: false
host:
  workdir_parent: $T/host
server:
  connections:
    forgejo:
      url: $U/
      uuid: $uuid
      token_url: file:$T/runner-token
EOF
(cd "$T" && exec $RB daemon --config "$T/runner.yaml") > "$T/runner.log" 2>&1 < /dev/null & rpid=$!

tok=$($F admin user generate-access-token --username ao-bot --token-name scratch --scopes write:repository,read:issue --raw | tail -n 1)
cfg=$(jq -nc --arg u "$U" --arg r "$ORG/$REPO" '{forgejo_url: $u, repo: $r, base: "next"}')
ask() { FORGEJO_TOKEN=$tok connectors/forgejo/connector "$1" <<<"$(jq -nc --argjson c "$cfg" --arg sha "${2:-}" '{card: "P-1", title: "scratch", sha: $sha, config: $c}')" 2>"$T/connector.log"; }
ask branch_open >/dev/null
g checkout -q -b card/P-1; g commit -q --allow-empty -m card
g -c "http.extraHeader=$(auth ao-bot "${PW}b")" push -q $U/$ORG/$REPO.git card/P-1 || fail "the bot cannot push a card branch"
sha=$(g rev-parse HEAD); ask mr_open >/dev/null
for _ in $(seq 90); do [ "$(wc -l < "$T/job.out" 2>/dev/null || echo 0)" = 2 ] && break; sleep 1; done
grep -qx next=refused "$T/job.out" && pass "the job's own token is refused on next: $(grep -m1 -i 'protected\|denied\|not allowed' "$T/push-next.log" | cut -c1-120)" || fail "job's push to next: $(cat "$T/job.out" 2>/dev/null; tail -n 3 "$T/runner.log" | cut -c1-200)"
grep -qx free=accepted "$T/job.out" && pass "the same token is accepted on an unprotected branch (control)" || fail "job's push to an unprotected branch: $(tail -n 2 "$T/push-free.log" 2>/dev/null)"
a=$(ask merge "$sha"); [ "$(jq -r .result <<<"$a")" = ci_not_green ] && pass "the bot's merge waits while the card's workflow runs" || fail "merge during the run: $(cut -c1-300 <<<"$a")"
touch "$T/go"
for _ in $(seq 90); do [ "$(ask ci_status | jq -r .state)" = success ] && break; sleep 1; done
a=$(ask merge "$sha"); [ "$(jq -r .result <<<"$a")" = merged ] && [ "$(adm GET /branches/next | jq -r .commit.id)" = "$sha" ] \
  && pass "after the run the bot's merge goes into next" || fail "merge after the run: $(cut -c1-300 <<<"$a") $(tail -n 2 "$T/connector.log")"
finish
