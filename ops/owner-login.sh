#!/usr/bin/env bash
# Mac side. Sets the owner's login in the app (only a hash is stored in the database) and keeps the password in the Mac Keychain
# (service "agent_orchestrator", account "owner"). Generated here, never printed, never written to a file. Idempotent: does nothing if the Keychain item exists; --reset replaces it.
set -euo pipefail; cd "$(dirname "$0")/.."; . ops/box-env.sh
SVC=agent_orchestrator; ACC=owner
[ -n "$SUDO_PASS" ] || { echo "$BOX_SUDO_VAR (ops/box-env.sh) is not set"; exit 1; }
if security find-generic-password -s $SVC -a $ACC >/dev/null 2>&1 && [ "${1:-}" != --reset ]; then echo "The Keychain already holds the owner login (service $SVC, account $ACC). --reset replaces it."; exit 0; fi
pw=$(openssl rand -base64 24 | tr -d '\n')
# Keychain first, so the password is never lost; `security -i` takes the command on stdin, so the password is not on a command line
printf 'add-generic-password -U -a %s -s %s -l "Agent Orchestrator owner login" -w %s\n' "$ACC" "$SVC" "$pw" | security -i >/dev/null 2>&1
security find-generic-password -s $SVC -a $ACC >/dev/null 2>&1 || { echo "could not write the Keychain item (is the login keychain unlocked?)"; exit 1; }
{ printf '%s\n' "$SUDO_PASS"; printf '%s\n' "$pw"; } | ssh "$BOX_ADMIN" 'sudo -S -p "" -u ao_app -H bash -c "cd /srv/ao_app && ./bin/ao admin set-password owner"'
unset pw
echo "Owner login set. Password: Keychain Access, item \"Agent Orchestrator owner login\" (service $SVC, account $ACC). Sign in at http://$AO_HOST as 'owner'."
