#!/usr/bin/env bash
# OpenBao layout for Agent Orchestrator. Run as root on the box; idempotent; never prints a secret. AO_INST names the install (ops/instance.sh; empty = production, as always).
# Rights come from AppRole "admin" (policy factory-admin, path "*") through sudo: $BAO_ROOT/admin-{role,secret}-id (/root/openbao in production; ops/openbao/bootstrap.sh makes them).
# No secret on any argv (review F9): the AppRole secret-id and every copied value travel through stdin and file descriptors; `ps` shows names only.
# Copy, don't move: the old mount "factory" is only read from, never written or deleted. Mount owner/ is for the owner's own logins and shared keys: only policy ao-owner-ui touches it, and owner-session its folder session/ only; nothing is copied in.
set -euo pipefail; umask 077
HERE=$(cd "$(dirname "$0")" && pwd)   # the policies of this tree, a release: it writes the vault of the install ops/instance.sh names
R=$(cd "$HERE/../.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
[ -n "$N" ] || { . "$HERE/../main-only.sh"; main_release_or_refuse "$R" layout || exit 1; }   # production's vault: a release of main only; an instance's own vault: any release
export BAO_ADDR
export BAO_TOKEN=$(bao_admin)
mounts=$(bao secrets list -format=json)
for m in agent_orchestrator projects owner; do
  echo "$mounts" | jq -e --arg m "$m/" '.[$m].type=="kv" and (.[$m].options.version=="2")' >/dev/null 2>&1 || { bao secrets enable -path=$m -version=2 kv >/dev/null && echo "mount $m enabled (kv v2)"; }
  bao write $m/config max_versions=10 >/dev/null
done
for p in ao-read ao-write projects-read projects-write ao-owner-ui owner-ui owner-session backup; do bao policy write $p $HERE/$p.hcl >/dev/null; done
CIDR=127.0.0.1/32
bao write auth/approle/role/ao-broker token_policies=ao-read,projects-read secret_id_bound_cidrs=$CIDR token_bound_cidrs=$CIDR token_ttl=1h token_max_ttl=4h >/dev/null
bao write auth/approle/role/ao-secret-writer token_policies=ao-write,projects-write secret_id_bound_cidrs=$CIDR token_bound_cidrs=$CIDR token_ttl=10m token_max_ttl=30m >/dev/null
# the owner's interactive session on the box: owner/session/ only (the owner's decision 2026-11-18); its credential goes to that user with ops/openbao/owner-session.sh deliver <user>
bao write auth/approle/role/owner-session token_policies=owner-session token_no_default_policy=true secret_id_bound_cidrs=$CIDR token_bound_cidrs=$CIDR token_ttl=10m token_max_ttl=30m >/dev/null
# the owner's UI identity: full admin (owner-ui, path "*", the owner's decision 2026-11-04), plus the named new-mount policy, added next to whatever it already carries.
# A vault without the userpass user owner (a fresh install) gets none here: the owner makes their login in OpenBao's own UI or CLI.
if old=$(bao read -format=json auth/userpass/users/owner 2>/dev/null | jq -r '.data.token_policies|join(",")') && [ -n "$old" ]; then
  want=$old; for p in owner-ui ao-owner-ui; do case ",$want," in *,$p,*) ;; *) want="$want,$p";; esac; done
  [ "$want" = "$old" ] || bao write auth/userpass/users/owner token_policies="$want" >/dev/null
fi
# AppRole files, owned by the broker's user, 0600 (the app user cannot read them)
install -d -m 700 -o $BRK_U -g $BRK_U $BRK_HOME/approle
deliver() { # role file-prefix
  local d=$BRK_HOME/approle
  [ -s $d/$2-secret-id ] && return 0
  bao read -field=role_id auth/approle/role/$1/role-id > $d/$2-role-id
  bao write -f -field=secret_id auth/approle/role/$1/secret-id > $d/$2-secret-id
  chown $BRK_U:$BRK_U $d/$2-role-id $d/$2-secret-id; chmod 600 $d/$2-role-id $d/$2-secret-id
}
deliver ao-broker broker; deliver ao-secret-writer writer
# Copy what machines need from the old mount; a value travels only through a pipe. One KV entry is ONE version and `kv put` replaces the whole entry, so an entry
# is written once, with what it already holds plus the fields it lacks, and not at all when it is complete. (Copying its fields one by one made each put erase the
# other: agents/tester/memory was rewritten on every run, 44 versions, and ended with only one of its two tokens.)
# entry <mount> <path> <field=old-path:old-field> ...
entry() {
  local mount=$1 path=$2; shift 2
  local merged missing=0 spec f src of v
  merged=$(bao kv get -mount=$mount -format=json $path 2>/dev/null | jq -c '.data.data // {}') || merged='{}'
  [ -n "$merged" ] || merged='{}'
  for spec in "$@"; do
    f=${spec%%=*}; src=${spec#*=}; of=${src##*:}; src=${src%:*}
    printf '%s' "$merged" | jq -e --arg f "$f" 'has($f) and ((.[$f]|tostring|length) > 0)' >/dev/null && continue
    v=$(factory-secret get "$src" "$of") || { echo "copy: cannot read old $src"; return 1; }
    [ -n "$v" ] || { echo "copy: old $src is empty"; return 1; }
    merged=$(printf '%s' "$merged" | jq -c --rawfile v <(printf '%s' "$v") --arg f "$f" '. + {($f): $v}')
    unset v; missing=$((missing+1))
  done
  [ $missing = 0 ] && return 0
  printf '%s' "$merged" | bao kv put -mount=$mount $path - >/dev/null; unset merged
  echo "wrote $mount/$path: $missing field(s) added, the fields it already had kept"
}
# only where the old mount exists (the first box); a fresh install has nothing to copy
if echo "$mounts" | jq -e '."factory/"' >/dev/null 2>&1; then
  entry agent_orchestrator providers/openrouter api_key=_shared/openrouter/api-key:api_key
  entry agent_orchestrator providers/anthropic oauth_token=_shared/tester/claude-token:value
fi
echo "layout ok"
