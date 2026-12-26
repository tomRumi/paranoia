#!/usr/bin/env bash
# ops-backend, PAR-207: an update renews the bundled bot's token when it lacks read:issue, and says in one sentence what it could not do. The real ops/deploy.sh and
# ops/forgejo/bot.sh --renew on the stand-in box of lib/update-rig.sh; `ao codehost`, Forgejo's token maker and the vault are stand-ins (the real CLI: go test ./cmd/ao).
# Run: testdb bash ci/features/ops/codehost-renew.sh
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/features/ops/lib/update-rig.sh
OLD=oldtoken1234567890abcdef GOOD=goodtoken1234567890abcdef
mkrel next 2
R=$T/rel-next
cp ops/forgejo/bot.sh $R/ops/forgejo/bot.sh
cat >> $R/ops/forgejo/lib.sh <<'EOS'
fj() { echo "$*" >> $RIG/fj.log; case $MAKER in good) echo goodtoken1234567890abcdef;; lacking) echo lackingtoken1234567890abc;; fails) echo 'Command error: the user does not exist'; return 1;; esac; }
fj_ready() { return 0; }
EOS
# the hosts of $RIG/hosts ("<name> <bot>") and their tokens in $RIG/vault.<name>: a token that starts with "good" may read the logs
{ sed -n '1,4p' $R/bin/ao; cat <<'EOS'
check() {
  local rc=0 r name bot
  [ -z "${CHECK_FAILS:-}" ] || { echo "ao: the database does not answer" >&2; return 1; }
  while read -r name bot; do
    [ -z "$1" ] || [ "$1" = "$name" ] || continue
    if grep -q '^good' $RIG/vault.$name; then echo "ok $name: the token may do all of it"; continue; fi
    r=4; [ "$name $bot" != "forgejo $FJ_CODEHOST_BOT" ] || r=3
    echo "lacks $name: the token may not read:issue"; [ $rc = 3 ] || rc=$r; [ $r = 3 ] && rc=3
  done < $RIG/hosts
  if [ -n "$1" ] && ! grep -q "^$1 " $RIG/hosts; then echo "absent $1: not registered"; fi
  return $rc
}
case "$1 ${2:-}" in
  "codehost check") FJ_CODEHOST_BOT=${FJ_CODEHOST_BOT:-paranoia-bot}; check "${3:-}"; exit;;
  "codehost token") t=$(cat); [[ $t =~ ^[A-Za-z0-9_.-]{20,255}$ ]] || { echo "ao: that has not the form of a token; nothing was written"; exit 1; }; echo "$t" > $RIG/vault.$3; check "$3"; exit;;
esac
EOS
  sed -n '5,$p' $R/bin/ao; } > $T/ao && cp $T/ao $R/bin/ao

box() { # <hosts lines>: a product box with the bundled Forgejo, one old token per host
  rig_new "$1"; shift
  printf 'AO_PROFILE=product\nAO_FORGEJO=yes\n' > $RIG/etc/instance.env
  mkstub $RIG/path/id 'case "$*" in *ao_ci*) exit 1;; -u) echo 0;; "-u ao"*) echo 990;; "-nG "*) echo "ao_app systemd-journal";; ao*) exit 0;; *) exec /usr/bin/id "$@";; esac'
  : > $RIG/hosts; : > $RIG/fj.log
  local h; for h in "$@"; do echo "$h" >> $RIG/hosts; echo $OLD > $RIG/vault.${h%% *}; done
}
update() { MAKER=$1 rig_deploy next; export MAKER; }
made() { grep -c generate-access-token $RIG/fj.log; }
vault() { cat $RIG/vault.forgejo; }
# ended <label> <tokens made so far> <token in the vault> <regex the last words must match>
ended() {
  [ $RC = 0 ] && [ "$(status_field state)" = deployed ] || { fail "$1: exit $RC, state $(status_field state)"; show; return; }
  [ "$(made)" = "$2" ] || { fail "$1: $(made) tokens made, want $2"; show; return; }
  [ -z "$3" ] || [ "$(vault)" = "$3" ] || { fail "$1: the vault holds $(vault)"; return; }
  grep -qE "$4" <<<"$(status_field text)" && pass "$1: $(status_field text)" || { fail "$1: $(status_field text)"; show; }
}
HEALTHY='runs on production, healthy\.$'
ASK='healthy\. The bot token of code host forgejo may not read CI logs \(read:issue\): set a new one under Integrations, Code hosts, the host.s card, Change the bot token\.$'
export MAKER=good

box renew "forgejo paranoia-bot"
update good; ended "the bundled bot's token is renewed" 1 $GOOD "$HEALTHY"
grep -q -- '--scopes write:repository,read:user,write:user,read:issue' $RIG/fj.log && pass "the new token asks for read:issue" || fail "scopes: $(cat $RIG/fj.log)"
update good; ended "the next update makes none" 1 $GOOD "$HEALTHY"

box removed
update good; ended "a removed host stays removed" 0 "" "$HEALTHY"

box person "forgejo someone"
update good; ended "another account's token is left and said" 0 $OLD "$ASK"

box other "forgejo paranoia-bot" "github me"
update good; ended "another host is said by name, the bundled one renewed" 1 $GOOD 'code host github may not read CI logs'

box lacking "forgejo paranoia-bot"
for i in 1 2 3 4 5; do update lacking; ended "still lacking, update $i" $((i < 3 ? i : 3)) "" "$ASK"; done

box junk "forgejo paranoia-bot"
update fails; ended "the token maker prints text and fails: the vault is as it was" 1 $OLD "$ASK"

box blind "forgejo paranoia-bot"
CHECK_FAILS=1 update good; ended "the check does not run" 0 $OLD 'healthy\. The update could not check'
finish
