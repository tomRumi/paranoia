#!/usr/bin/env bash
# ops/forgejo/bot.sh : as root, idempotent (design v3 M3 §5.3). The product install's code host: on the Forgejo ops/forgejo/install.sh set up on this box, the bot account
# paranoia-bot and its token, and the code host "forgejo" registered with it, so the Code hosts page opens on a registered, checked Forgejo. ops/install.sh runs it on a
# product install with AO_FORGEJO=yes, after the deploy (the app and the broker are up); a dev box keeps its own accounts (ops/forgejo/accounts.sh) and is never touched.
#   1. paranoia-bot, made once: a random password nobody keeps (--must-change-password=false: with Forgejo's default, a fresh account's token is refused by the API until
#      the password is changed), no admin rights on the site.
#   2. its token, made only when the host's vault entry has none: forgejo admin user generate-access-token --scopes write:repository,read:user,write:user --raw (write:user: Forgejo files POST /user/repos, "Create a repository", under the user scope), piped straight into
#      the vault (<mount>/codehosts/forgejo, field token, with the admin login): never in a file, an argument or a log.
#   3. ao codehost register forgejo --module forgejo --url http://127.0.0.1:<port> --bundled --token-in-vault, as the app's user: the same service as the page, which
#      declares the token's credential and runs the host's check through the broker. A host that has its token is kept.
#   A test install's fixture repositories (the one a project picks, the skill source) are ops/forgejo/acceptance-fixture.sh's, run after this.
# Prints "RESULT codehost=..." last.
set -euo pipefail
[ "$(id -u)" = 0 ] || { echo "forgejo-bot: run as root" >&2; exit 1; }
R=$(cd "$(dirname "$0")/../.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
. "$R/ops/forgejo/lib.sh"
BOT=${FJ_CODEHOST_BOT:-paranoia-bot} MOUNT=agent_orchestrator HOST=forgejo
[ -x /usr/local/bin/forgejo ] && systemctl is-active --quiet forgejo.service || { echo "RESULT codehost=skipped: the bundled Forgejo is not running (ops/forgejo/install.sh)"; exit 0; }
[ -f "$APP_HOME/REVISION" ] || { echo "RESULT codehost=skipped: the app is not deployed yet (ops/deploy.sh)"; exit 0; }
fj_ready || { echo "forgejo-bot: Forgejo does not answer its health check on 127.0.0.1:$FJ_PORT"; exit 1; }

domain=$(sed -n 's/^DOMAIN *= *//p' /etc/forgejo/app.ini); domain=${domain:-localhost}
if fj admin user list | awk 'NR > 1 {print $2}' | grep -qx "$BOT"; then echo "forgejo-bot: $BOT is there"
else
  fj admin user create --username "$BOT" --email "$BOT@$domain" --random-password --random-password-length 32 --must-change-password=false >/dev/null
  echo "forgejo-bot: $BOT made (its password is not kept: it works with its token only)"
fi

tok_bao() { BAO_TOKEN=$(bao_admin) BAO_ADDR=$BAO_ADDR bao "$@"; }
if tok_bao kv get -mount=$MOUNT -field=token codehosts/$HOST >/dev/null 2>&1; then echo "forgejo-bot: the token of code host $HOST is in the vault"
else
  # the token goes from Forgejo's stdout into the vault's stdin: the shell never holds it in a variable, a file or an argument
  fj admin user generate-access-token --username "$BOT" --token-name "paranoia-$(date -u +%Y%m%d%H%M%S)" --scopes write:repository,read:user,write:user --raw \
    | tr -d '\n' | tok_bao kv put -mount=$MOUNT codehosts/$HOST token=- >/dev/null
  echo "forgejo-bot: a token of $BOT (write:repository, read:user, write:user) written to $MOUNT/codehosts/$HOST#token"
fi

mapfile -t AENV < <(grep -E '^[A-Z_]+=' "$ETC/app.env")   # the app's own environment, as ops/deploy.sh renders it (AO_DSN, AO_ADMIN_SOCK, AO_BAO_MOUNT)
out=$(cd "$APP_HOME" && sudo -u "$APP_U" -H env "${AENV[@]}" "$APP_HOME/bin/ao" codehost register $HOST --module forgejo --url "http://127.0.0.1:$FJ_PORT" --bundled --token-in-vault 2>&1) && rc=0 || rc=$?
echo "forgejo-bot: $out"
[ $rc = 0 ] && echo "RESULT codehost=$HOST registered (bot $BOT)" || { echo "RESULT codehost=$HOST NOT registered: $out"; exit 1; }
