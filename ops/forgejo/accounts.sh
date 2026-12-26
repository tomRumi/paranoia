#!/usr/bin/env bash
# The two Forgejo accounts, idempotent. Run as root after ops/forgejo/install.sh:
#   cat ops/forgejo/accounts.sh | sudo bash -s
# FJ_ADMIN: the site admin (a person). FJ_BOT: AO's bot, the only account that pushes or merges to main.
# A secret is made only when its account is made, and printed once as "SECRET <name> <value>" for the caller to
# store (the caller must not show it). The bot's password is thrown away; it works with its token only.
set -euo pipefail
main() { # stdin closed: the script itself arrives on stdin
FJ_ADMIN=${FJ_ADMIN:-paranoia-admin} FJ_BOT=${FJ_BOT:-ao-bot}
FJ_BOT_SCOPES=${FJ_BOT_SCOPES:-write:repository,read:organization,read:issue}
fj() { runuser -u git -- /usr/local/bin/forgejo --config /etc/forgejo/app.ini --work-path /srv/forgejo "$@"; }
domain=$(sed -n 's/^DOMAIN *= *//p' /etc/forgejo/app.ini)
users=$(fj admin user list | awk 'NR > 1 {print $2}')
changed=no

if ! grep -qx "$FJ_ADMIN" <<<"$users"; then
  out=$(fj admin user create --username "$FJ_ADMIN" --email "$FJ_ADMIN@$domain" --admin \
          --random-password --random-password-length 32 --must-change-password=false)
  pw=$(sed -n "s/^generated random password is '\(.*\)'\$/\1/p" <<<"$out")
  [ -n "$pw" ] || { echo "no password for $FJ_ADMIN"; exit 1; }
  echo "SECRET $FJ_ADMIN-password $pw"; changed=yes
fi

if ! grep -qx "$FJ_BOT" <<<"$users"; then
  out=$(fj admin user create --username "$FJ_BOT" --email "$FJ_BOT@$domain" \
          --random-password --random-password-length 32 --must-change-password=false \
          --access-token --access-token-name ao --access-token-scopes "$FJ_BOT_SCOPES")
  tok=$(sed -n 's/^Access token was successfully created\.\.\. //p' <<<"$out")
  [ -n "$tok" ] || { echo "no token for $FJ_BOT"; exit 1; }
  echo "SECRET $FJ_BOT-token $tok"; changed=yes
fi
echo "RESULT users=$(fj admin user list | awk 'NR > 1 {printf "%s%s(admin=%s) ", sep, $2, $5}')"
echo "RESULT changed=$changed"
}
main </dev/null
