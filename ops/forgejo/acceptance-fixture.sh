#!/usr/bin/env bash
# The acceptance's Forgejo fixtures (design v3 M3 PR 5 and PR 7), idempotent. Run as root by ops/install.sh on a test install only (--test-modules) with the bundled Forgejo,
# after ops/forgejo/bot.sh:
#   bash ops/forgejo/acceptance-fixture.sh <fixture dir> <out dir>
# Production never runs it. It makes, all owned by the code host's bot paranoia-bot (made when missing; kept when ops/forgejo/bot.sh made it):
#   - paranoia-bot/acceptance-app: an initialised private repository (main) that a project picks on the code host (ci/acceptance/first-run.js step 13); the bot owns it,
#     so it is its admin and the pick makes the webhook.
#   - paranoia-bot/acceptance-skills: a private repository with the skills of <fixture dir> (each <skill>/SKILL.md; a file already there is left), the skill source of step 12.
#   - a token of the bot that only reads repositories (read:repository), written once to <out dir>/skills-fixture.token (root, 0600). first-run.js takes that file
#     (SKILLS_TOKEN_FILE, as it takes the owner's password) and pastes it into a tool credential on the Credentials page: the fixture is set up here, the product in the GUI.
# The setup's own token is the bot's, made per run with write:repository and write:user: Forgejo files POST /user/repos (a user making a repository of its own) under the
# user scope, and refuses it without write:user. It lives only in this script's 0600 header file, deleted at exit; it never reaches the vault, the code host or a log. No
# site admin is needed (a product install has none, and Forgejo never deletes its last admin). No token is on a command line (curl reads its header from a file) or printed.
set -euo pipefail
. "$(dirname "$0")/lib.sh"
BOT=${FJ_CODEHOST_BOT:-paranoia-bot} API=http://127.0.0.1:$FJ_PORT/api/v1

api() { curl -fsS -m 30 -H @"$hdr" -H 'Content-Type: application/json' "$@"; }

# repo_make NAME DESCRIPTION: the bot's private repository NAME, initialised on main, when it is missing
repo_make() {
  if api -o /dev/null "$API/repos/$BOT/$1" 2>/dev/null; then echo "acceptance-fixture: repository $BOT/$1 is there"; return; fi
  jq -n --arg n "$1" --arg d "$2" '{name: $n, description: $d, private: true, auto_init: true, default_branch: "main", readme: "Default"}' \
    | api -o /dev/null -X POST "$API/user/repos" -d @-
  echo "acceptance-fixture: repository $BOT/$1 made (private)"
}

# skills_put REPO SRC: each SRC/<skill>/SKILL.md that REPO lacks, committed to main; ADDED counts them (not a $(...): a failed POST must stop the script)
skills_put() {
  local f p; ADDED=0
  for f in "$2"/*/SKILL.md; do
    p=${f#"$2"/}
    api -o /dev/null "$API/repos/$BOT/$1/contents/$p?ref=main" 2>/dev/null && continue
    jq -n --arg c "$(base64 -w0 < "$f")" --arg m "fixture: $p" '{content: $c, message: $m, branch: "main"}' | api -o /dev/null -X POST "$API/repos/$BOT/$1/contents/$p" -d @-
    ADDED=$((ADDED + 1))
  done
}

# token_reads REPO TOKFILE HDRFILE: the token in TOKFILE reads REPO (its header goes through HDRFILE, 0600)
token_reads() { [ -s "$2" ] && sed 's/^/Authorization: token /' "$2" > "$3" && curl -fs -m 10 -H @"$3" -o /dev/null "$API/repos/$BOT/$1"; }

# read_token REPO TOKFILE: the skill source's token (read:repository), kept in TOKFILE while it still reads REPO, else made anew
read_token() {
  local rh; rh=$(mktemp); chmod 600 "$rh"
  if ! token_reads "$1" "$2" "$rh"; then
    ( umask 077; fj admin user generate-access-token --username "$BOT" --token-name "acceptance-skills-read-$(date +%s%N)" --scopes read:repository --raw > "$2.new" )
    [ -s "$2.new" ] || { echo "acceptance-fixture: no read token for $BOT"; rm -f "$2.new" "$rh"; return 1; }
    mv "$2.new" "$2"; chmod 600 "$2"
    token_reads "$1" "$2" "$rh" || { echo "acceptance-fixture: the read token of $BOT does not read $BOT/$1"; rm -f "$rh"; return 1; }
    echo "acceptance-fixture: a read-only token of $BOT written to $2"
  fi
  rm -f "$rh"
}

main() {
  local src=${1:?usage: acceptance-fixture.sh <fixture dir> <out dir>} out=${2:?usage: acceptance-fixture.sh <fixture dir> <out dir>} domain
  [ "$(id -u)" = 0 ] || { echo "acceptance-fixture: run as root"; exit 1; }
  fj_ready || { echo "acceptance-fixture: Forgejo does not answer its health check on 127.0.0.1:$FJ_PORT"; exit 1; }
  install -d -o root -g root -m 0700 "$out"
  domain=$(sed -n 's/^DOMAIN *= *//p' /etc/forgejo/app.ini); domain=${domain:-localhost}
  if ! fj admin user list | awk 'NR > 1 {print $2}' | grep -qx "$BOT"; then
    fj admin user create --username "$BOT" --email "$BOT@$domain" --random-password --random-password-length 32 --must-change-password=false >/dev/null
    echo "acceptance-fixture: Forgejo account $BOT made"
  fi
  hdr=$(mktemp); chmod 600 "$hdr"; trap 'rm -f "$hdr"' EXIT
  fj admin user generate-access-token --username "$BOT" --token-name "acceptance-fixture-$(date +%s%N)" --scopes write:repository,write:user --raw \
    | sed 's/^/Authorization: token /' > "$hdr"
  grep -q '^Authorization: token .' "$hdr" || { echo "acceptance-fixture: no setup token for $BOT"; exit 1; }
  repo_make acceptance-app "the acceptance's code-host fixture: the repository a project picks"
  repo_make acceptance-skills "the acceptance's skill-source fixture"
  skills_put acceptance-skills "$src"
  read_token acceptance-skills "$out/skills-fixture.token"
  echo "RESULT codehost_fixture=http://127.0.0.1:$FJ_PORT/$BOT/acceptance-app.git"
  echo "RESULT skills_fixture=http://127.0.0.1:$FJ_PORT/$BOT/acceptance-skills.git ($ADDED file(s) added; token in $out/skills-fixture.token)"
}
main "$@" </dev/null
