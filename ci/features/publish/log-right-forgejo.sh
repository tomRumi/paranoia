#!/usr/bin/env bash
# PAR-207: the rights ops/forgejo/bot.sh gives the bot's token are enough to read a job's log, and a token without read:issue is told so. Checked against a real Forgejo (scratch: its
# own port, database and repository, removed at the end) with the real Forgejo connector. It needs /usr/local/bin/forgejo, so it runs on the bundle, not in a card's container.
# Only the job's own account may write a log, and a scratch Forgejo has no runner to be it: the one comment is handed to that account (id -2) in the scratch database.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
FJ=${FJ:-/usr/local/bin/forgejo}; BOT=paranoia-bot
T=$(mktemp -d "${AO_CI_DATA:-/srv/ao_ci/data}"/fjlog.XXXXXX); fpid=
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
[actions]
ENABLED = true
[service]
DISABLE_REGISTRATION = true
[log]
MODE = console
LEVEL = Error
INI
F="$FJ --config $T/app.ini --work-path $T"
die() { fail "scratch Forgejo: $*"; finish; exit 1; }
$F web > "$T/web.log" 2>&1 < /dev/null & fpid=$!
for _ in $(seq 60); do curl -fsS -m 2 -o /dev/null $U/api/v1/version 2>/dev/null && break; sleep 1; done

SCOPES=$(sed -n 's/^SCOPES=//p' ops/forgejo/bot.sh)   # the bot's own rights, never a copy of them
WITHOUT=$(tr , '\n' <<<"$SCOPES" | grep -vx read:issue | paste -sd,)
[[ ,$SCOPES, == *,read:issue,* ]] && pass "bot.sh gives the bot's token read:issue ($SCOPES)" || fail "bot.sh's SCOPES lack read:issue: '$SCOPES'"

$F admin user create --admin --username scratch --random-password --must-change-password=false --email a@x.y >"$T/user.log" 2>&1 \
  && $F admin user create --username $BOT --random-password --must-change-password=false --email b@x.y >>"$T/user.log" 2>&1 || die "users: $(tail -n 2 "$T/user.log" | cut -c1-200)"
token() { $F admin user generate-access-token --username "$1" --token-name "$2" --scopes "$3" --raw 2>>"$T/user.log" | tail -n 1; }
ADM=$(token scratch setup all); FULL=$(token $BOT full "$SCOPES"); SHORT=$(token $BOT short "$WITHOUT")
[ -n "$ADM" ] && [ -n "$FULL" ] && [ -n "$SHORT" ] || die "tokens: $(tail -n 2 "$T/user.log" | cut -c1-200)"

# ask VERB TOKEN INPUT : the connector's answer, as the broker runs it (the token in its environment only)
ask() { FORGEJO_TOKEN=$2 connectors/forgejo/connector "$1" <<<"$3" 2>"$T/connector.log"; }
# is WHAT ANSWER JQ : PASS when the answer holds
is() { jq -e "$3" >/dev/null 2>&1 <<<"$2" && pass "$1" || fail "$1: $(cut -c1-600 <<<"$2") $(tail -n 2 "$T/connector.log" | cut -c1-300)"; }
right() {   # right WHEN CONFIG
  is "$1, the bot's token lacks nothing" "$(ask host_check "$FULL" "{\"config\":$2}")" '.ok and .lacks == []'
  is "$1, a token without read:issue is told it lacks read:issue" "$(ask host_check "$SHORT" "{\"config\":$2}")" '.ok and .lacks == ["read:issue"]'
}
HOSTCFG="{\"forgejo_url\":\"$U\"}"
right "before there is a repository" "$HOSTCFG"

post() { curl -fsS -H "Authorization: token $ADM" -H 'Content-Type: application/json' -d "$2" "$U/api/v1$1"; }
post "/admin/users/$BOT/repos" '{"name":"logs","auto_init":true,"default_branch":"main","private":true}' >/dev/null || die "repository"
SHA=$(post "/repos/$BOT/logs/contents/a.txt" '{"content":"aGk=","message":"a","new_branch":"card/P-1"}' | jq -r .commit.sha)
PR=$(post "/repos/$BOT/logs/pulls" '{"head":"card/P-1","base":"main","title":"P-1"}' | jq -r .number)
[[ $SHA =~ ^[0-9a-f]{40}$ && $PR =~ ^[0-9]+$ ]] || die "branch and pull request"
right "with a repository" "$HOSTCFG"

body=$(jq -n --arg s "$SHA" '{body: "<!-- ci-log sha=\($s) job=test -->\n~~~~~~~~\nthe last line of the log\n~~~~~~~~\n"}')
ID=$(post "/repos/$BOT/logs/issues/$PR/comments" "$body" | jq -r .id)
[[ $ID =~ ^[0-9]+$ ]] || die "comment"
python3 -I -c 'import sqlite3,sys; db=sqlite3.connect(sys.argv[1], timeout=30); db.execute("UPDATE comment SET poster_id=-2 WHERE id=?", (int(sys.argv[2]),)); db.commit()' "$T/data/f.db" "$ID" || die "comment's account"
who=$(curl -fsS -H "Authorization: token $ADM" "$U/api/v1/repos/$BOT/logs/issues/$PR/comments" | jq -r '.[0].user.login')
[ "$who" = forgejo-actions ] || die "the comment is by '$who', not by the job's account"

in="{\"card\":\"P-1\",\"sha\":\"$SHA\",\"config\":{\"forgejo_url\":\"$U\",\"repo\":\"$BOT/logs\"}}"
is "ci_log reads the job's log comment with the bot's rights" "$(ask ci_log "$FULL" "$in")" '.jobs[0].log | contains("the last line of the log")'
is "ci_log without read:issue gives the reason and no log" "$(ask ci_log "$SHORT" "$in")" '.jobs[0].log == "" and (.jobs[0].unread | contains("lacks read:issue"))'
finish
