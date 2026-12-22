#!/usr/bin/env bash
# ops/openbao/bootstrap.sh : the OpenBao of one AO install (LLD W2, 3.1), as root from a release; ops/install.sh calls it, then ops/openbao/layout.sh. Never prints a secret.
# AO_INST names the install (ops/instance.sh). A vault that is initialized and that root logs into (its admin AppRole) is left exactly as it is (unit, config, data): this script
# makes a vault, it never changes one. A run that stopped part way is resumed (see below).
#   fresh     the static seal key: 32 random bytes, encrypted for this host with systemd-creds into $CRED (never on disk in the clear); config and unit rendered; started;
#             `bao operator init` with one recovery share (init.json, root-only); with the root token: policy factory-admin (path "*") and AppRole admin for root's own logins,
#             policy backup (snapshots only) and AppRole backup; their files in $BAO_ROOT (0400). Then the root token is revoked and removed from init.json: root logs in as admin.
#             $BAO_ROOT/keys-pending marks a vault made here whose keys the operator has not been shown yet (ops/install.sh shows them once and removes it).
#   restore   BAO_RESTORE_SNAPSHOT, BAO_RESTORE_KEY (the 32-byte seal key the snapshot was sealed with) and BAO_RESTORE_ADMIN (a directory with that vault's admin-role-id and
#             admin-secret-id): the key is encrypted for THIS host, the server started empty and initialized, the snapshot restored into it. The snapshot brings its own auth, so the new
#             init's root token and recovery key are void afterwards (init.json is removed) and root logs in with the restored vault's admin AppRole, which is why it is needed.
# SEAL_KEY_ID: the id of the seal key in the config (default ao-static-1); a restore must name the id the snapshot was sealed with.
set -euo pipefail; umask 077
H=$(cd "$(dirname "$0")" && pwd); R=$(cd "$H/../.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
export BAO_ADDR SEAL_KEY_ID=${SEAL_KEY_ID:-ao-static-1}
SNAP=${BAO_RESTORE_SNAPSHOT:-}; KEY=${BAO_RESTORE_KEY:-}; ADM=${BAO_RESTORE_ADMIN:-}
inited() { curl -s -m 3 "$BAO_ADDR/v1/sys/init" | jq -r .initialized 2>/dev/null || true; }
sealed() { curl -s -m 3 "$BAO_ADDR/v1/sys/seal-status" | jq -r .sealed 2>/dev/null || true; }
up() { for _ in $(seq 1 30); do [ "$(curl -s -o /dev/null -w '%{http_code}' -m 3 "$BAO_ADDR/v1/sys/health")" = 200 ] && return 0; sleep 1; done; return 1; }
login() { [ -s "$1/admin-role-id" ] && [ -s "$1/admin-secret-id" ] && BAO_ROOT=$1 bao_admin 2>/dev/null; }   # a token of the admin AppRole whose files are in dir $1
stuck() { echo "bao: $BAO_ADDR is initialized, but root has no way in: $1. Nothing was changed. Root gets in again with the recovery key in $BAO_ROOT/init.json (bao operator generate-root), which is the owner's call."; exit 1; }
backup_role() { # the snapshot role (ops/openbao snapshots, LLD 7), for this host's files; a restored vault already has the role and gets a secret-id of its own here
  bao policy write backup "$H/backup.hcl" >/dev/null   # the nightly backup's rights (ops/nightly-backup.sh); layout.sh writes the same file on every deploy
  bao write auth/approle/role/backup token_policies=backup secret_id_bound_cidrs=127.0.0.1/32 token_bound_cidrs=127.0.0.1/32 token_ttl=10m token_max_ttl=30m >/dev/null
  bao read -field=role_id auth/approle/role/backup/role-id > "$BAO_ROOT/backup-role-id.new"
  bao write -f -field=secret_id auth/approle/role/backup/secret-id > "$BAO_ROOT/backup-secret-id.new"
  chmod 0400 "$BAO_ROOT/backup-role-id.new" "$BAO_ROOT/backup-secret-id.new"
  mv -f "$BAO_ROOT/backup-role-id.new" "$BAO_ROOT/backup-role-id"; mv -f "$BAO_ROOT/backup-secret-id.new" "$BAO_ROOT/backup-secret-id"
}
# made = initialized, with root's own login (the admin AppRole files in $BAO_ROOT) in place: left as it is. The files are written last, so a run that stopped before them resumes below;
# files that are there but do not log in are never replaced (that is not a stopped run: the vault is someone's, and root's way in is for the owner to mend).
if [ "$(inited)" = true ] && [ -s "$BAO_ROOT/admin-role-id" ] && [ -s "$BAO_ROOT/admin-secret-id" ]; then
  [ -z "$SNAP" ] || echo "bao: $BAO_ADDR is initialized: nothing restored (a restore goes into a fresh install only)"
  login "$BAO_ROOT" >/dev/null || { echo "bao: $BAO_ADDR is initialized and root's admin AppRole files are in $BAO_ROOT, but they do not log in (sealed=$(sealed)). Nothing was changed."; exit 1; }
  # a run that stopped after root's login was written and before the root token went: it goes now (revoked, or found void already), then out of init.json
  root=$(jq -r '.root_token // empty' "$BAO_ROOT/init.json" 2>/dev/null || true)
  if [ -n "$root" ]; then
    BAO_TOKEN=$root bao token revoke -self >/dev/null 2>&1 || ! BAO_TOKEN=$root bao token lookup >/dev/null 2>&1 || { echo "bao: the root token left in $BAO_ROOT/init.json by a run that stopped part way could not be revoked; it is left there"; exit 1; }
    jq 'del(.root_token)' "$BAO_ROOT/init.json" > "$BAO_ROOT/init.json.new" && mv "$BAO_ROOT/init.json.new" "$BAO_ROOT/init.json"; unset root
    echo "bao: the root token a run that stopped part way left in init.json is revoked and removed"
  fi
  [ -s "$BAO_ROOT/backup-role-id" ] && [ -s "$BAO_ROOT/backup-secret-id" ] || { BAO_TOKEN=$(login "$BAO_ROOT") backup_role; echo "bao: the backup AppRole was not in place (a run stopped after root's login): made"; }
  echo "RESULT bao=present sealed=$(sealed)"; exit 0
fi
if [ -n "$SNAP" ]; then
  for f in "$SNAP" "$KEY" "$ADM/admin-role-id" "$ADM/admin-secret-id"; do [ -s "$f" ] || { echo "bao: restore needs '$f' (BAO_RESTORE_SNAPSHOT, BAO_RESTORE_KEY, BAO_RESTORE_ADMIN)"; exit 1; }; done
  [ "$(stat -c %s "$KEY")" = 32 ] || { echo "bao: the seal key file is not 32 bytes"; exit 1; }
fi
[ -x /usr/bin/bao ] || { echo "bao: /usr/bin/bao is missing (the openbao package)"; exit 1; }
# Resumable: every step below either is done already or is done now, judged by what the vault and root's files hold. A run stopped part way (after the init, before root's own login
# exists) goes on from where it stopped: until then root's way in is the root token in init.json (fresh) or the snapshot's admin AppRole (restore).
if [ "$(inited)" != true ]; then
  install -d -m 0700 "$BAO_ROOT" /etc/credstore.encrypted
  install -d -o openbao -g openbao -m 0700 "$(dirname "$BAO_DATA")" "$BAO_DATA" "$BAO_LOG"
  if [ ! -s "$CRED" ]; then
    if [ -n "$KEY" ]; then systemd-creds encrypt --name=static-key "$KEY" "$CRED.new"
    else head -c 32 /dev/urandom | systemd-creds encrypt --name=static-key - "$CRED.new"; fi
    mv -f "$CRED.new" "$CRED"; echo "bao: seal key encrypted for this host into $CRED${KEY:+ (the given key)}"
  fi
  render "$H/openbao.hcl.in" > "$BAO_HCL.new"; install -o root -g openbao -m 0640 "$BAO_HCL.new" "$BAO_HCL"; rm -f "$BAO_HCL.new"
  render "$R/ops/units/ao-bao.service.in" > /etc/systemd/system/$U_BAO.service; chmod 0644 /etc/systemd/system/$U_BAO.service
  systemctl daemon-reload; systemctl enable --now $U_BAO.service >/dev/null 2>&1
  for _ in $(seq 1 30); do [ -n "$(inited)" ] && break; sleep 1; done
  [ "$(inited)" = false ] || { echo "bao: $U_BAO did not answer on $BAO_ADDR"; journalctl -u $U_BAO -n 20 --no-pager; exit 1; }
  bao operator init -recovery-shares=1 -recovery-threshold=1 -format=json > "$BAO_ROOT/init.json.new"; mv -f "$BAO_ROOT/init.json.new" "$BAO_ROOT/init.json"
else
  echo "bao: $BAO_ADDR is initialized but root's admin login is not in place: an earlier run stopped part way; going on from there"
  # a static seal unseals at start; a node sealed by a snapshot restore stays sealed until then
  [ "$(sealed)" = false ] || { systemctl restart $U_BAO.service; up || true; }
fi
root=$(jq -r '.root_token // empty' "$BAO_ROOT/init.json" 2>/dev/null || true)
if [ -n "$SNAP" ]; then
  if ! login "$ADM" >/dev/null; then   # the snapshot is not in yet (its admin AppRole is what it brings)
    [ -n "$root" ] || stuck "no root token in init.json, and the snapshot's admin AppRole does not log in"
    up; BAO_TOKEN=$root bao operator raft snapshot restore "$SNAP"
    # the restore replaces the keyring and the node seals itself; the static seal unseals it at the next start (seen on 2.7.2: sealed until a restart)
    sleep 2; systemctl restart $U_BAO.service
  fi
  unset root; rm -f "$BAO_ROOT/init.json"   # the new init's root token and recovery key are void once the snapshot is in
  up || true
  [ "$(sealed)" = false ] || { echo "bao: the restored vault stays sealed: the seal key or its id (SEAL_KEY_ID) is not the snapshot's"; exit 1; }
  BAO_TOKEN=$(login "$ADM") || { echo "bao: the snapshot is restored, but its admin AppRole does not log in with the given files"; exit 1; }; export BAO_TOKEN
  install -m 0400 "$ADM/admin-role-id" "$BAO_ROOT/admin-role-id.new"; install -m 0400 "$ADM/admin-secret-id" "$BAO_ROOT/admin-secret-id.new"
  mv -f "$BAO_ROOT/admin-role-id.new" "$BAO_ROOT/admin-role-id"; mv -f "$BAO_ROOT/admin-secret-id.new" "$BAO_ROOT/admin-secret-id"
  echo "bao: snapshot $(basename "$SNAP") restored; root logs in as the restored vault's admin"
else
  [ -n "$root" ] || stuck "no root token in init.json, and no admin AppRole files that log in"
  export BAO_TOKEN=$root; up
  bao policy write factory-admin - >/dev/null <<'P'
# root's own login (AppRole admin, 127.0.0.1 only): policies, mounts, roles; break-glass. No service or agent holds it.
path "*" { capabilities = ["create", "read", "update", "delete", "list", "sudo", "patch"] }
P
  bao auth list -format=json | jq -e '."approle/"' >/dev/null || bao auth enable approle >/dev/null
  bao write auth/approle/role/admin token_policies=factory-admin secret_id_bound_cidrs=127.0.0.1/32 token_bound_cidrs=127.0.0.1/32 token_ttl=1h token_max_ttl=4h >/dev/null
  bao read -field=role_id auth/approle/role/admin/role-id > "$BAO_ROOT/admin-role-id.new"
  bao write -f -field=secret_id auth/approle/role/admin/secret-id > "$BAO_ROOT/admin-secret-id.new"
  chmod 0400 "$BAO_ROOT/admin-role-id.new" "$BAO_ROOT/admin-secret-id.new"
  mv -f "$BAO_ROOT/admin-role-id.new" "$BAO_ROOT/admin-role-id"; mv -f "$BAO_ROOT/admin-secret-id.new" "$BAO_ROOT/admin-secret-id"
  BAO_TOKEN=$(bao_admin) || { echo "bao: the admin AppRole made here does not log in"; exit 1; }   # proven before the root token goes
  BAO_TOKEN=$root bao token revoke -self >/dev/null; unset root
  jq 'del(.root_token)' "$BAO_ROOT/init.json" > "$BAO_ROOT/init.json.new" && mv "$BAO_ROOT/init.json.new" "$BAO_ROOT/init.json"
  export BAO_TOKEN
  [ -n "${AO_INST:-}" ] || : > "$BAO_ROOT/keys-pending"   # production only (an instance is a test install): ops/install.sh shows the recovery key and the seal key once, at its end, then removes this file
  echo "bao: initialized (one recovery share in $BAO_ROOT/init.json, root token revoked; root logs in as AppRole admin)"
fi
backup_role
echo "RESULT bao=made sealed=$(sealed)${SNAP:+ restored=yes}"
