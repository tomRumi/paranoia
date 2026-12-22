#!/usr/bin/env bash
# ops/autodeploy-cred.sh : once, as root: stores the read-only Forgejo token of ops/autodeploy.sh (a token with read:repository only, made by the owner in Forgejo for the account
# that reads main) as a systemd encrypted credential of this host, /etc/credstore.encrypted/paranoia-forgejo-read.cred, the pattern of the OpenBao seal key. The token is read from
# stdin, never from an argv, and is checked against Forgejo before it is stored. The timer's unit loads it (LoadCredentialEncrypted=forgejo-read).
# The repository: AO_SRC_REPO, else the box's (ops/instance.sh), else paranoia/paranoia.
set -euo pipefail; umask 077
FJ=${AO_FORGEJO_URL:-http://127.0.0.1:3030}; REPO=${AO_SRC_REPO:-$(sed -n 's/^AO_SRC_REPO=//p' /etc/ao_app/instance.env 2>/dev/null || true)}; REPO=${REPO:-paranoia/paranoia}; C=/etc/credstore.encrypted/paranoia-forgejo-read.cred
[ "$(id -u)" = 0 ] || { echo "autodeploy-cred: run as root"; exit 1; }
IFS= read -r tok || true; [ -n "$tok" ] || { echo "autodeploy-cred: give the token on stdin"; exit 1; }
code=$(curl -s -o /dev/null -w '%{http_code}' -H @<(printf 'Authorization: token %s\n' "$tok") "$FJ/api/v1/repos/$REPO/branches/main")
[ "$code" = 200 ] || { echo "autodeploy-cred: the token cannot read $REPO main on $FJ (HTTP $code); nothing stored"; exit 1; }
install -d -m 0700 /etc/credstore.encrypted
printf '%s' "$tok" | systemd-creds encrypt --name=forgejo-read - "$C.new"; mv -f "$C.new" "$C"; unset tok
echo "autodeploy-cred: stored in $C (encrypted for this host); the timer reads it as forgejo-read"
