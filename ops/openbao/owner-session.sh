#!/usr/bin/env bash
# ops/openbao/owner-session.sh : the owner's working credentials in owner/session/<name>, for the owner's interactive session on the box (policy owner-session.hcl, AppRole
# owner-session, made by layout.sh; the owner's decision 2026-11-18, Mac exit). AO_INST names the install (ops/instance.sh; empty = production).
# As the session's user, each call logs in with the AppRole from that user's systemd credential ~/.config/paranoia/owner-session.cred (role_id and secret_id as JSON; a fresh token
# of at most 30 minutes, held by this process only):
#   get <name> [field]   the field's value to stdout, exactly as stored (for piping); without a field, the entry's fields as JSON
#   put <name> <field>   the value from stdin, exactly (printf, not echo, unless the trailing newline belongs to it, as in a key file); the entry's other fields are kept
#   list                 the names
#   rm <name>            the entry, all its versions
# As root, from a release (production: of main only): deliver <user> makes that user's credential, once (a fresh secret-id; to replace it, delete the file and run it again).
# No secret on any argv (review F9): the secret-id, the token and every value travel through stdin, bao's environment and file descriptors.
set -euo pipefail; umask 077
HERE=$(cd "$(dirname "$0")" && pwd); R=$(cd "$HERE/../.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
export BAO_ADDR
F=.config/paranoia/owner-session.cred   # under the user's home
name() { [[ ${1:-} =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || { echo "owner-session: '${1:-}' is not a name (letters, digits, . _ -)" >&2; exit 2; }; }
login() { BAO_TOKEN=$(systemd-creds --user decrypt --name=owner-session "$HOME/$F" - | bao write -field=token auth/approle/login -); export BAO_TOKEN; }
# entry <name> : the entry's fields as JSON; {} when there is none (bao: exit 2), any other failure stops
entry() { local j rc=0; j=$(bao kv get -mount=owner -format=json "session/$1" 2>/dev/null) || rc=$?
  case $rc in 0) jq -c '.data.data // {}' <<<"$j";; 2) echo '{}';; *) echo "owner-session: cannot read session/$1" >&2; exit 1;; esac; }
case ${1:-} in
  get) name "${2:-}"; login; e=$(entry "$2")
    if [ -n "${3:-}" ]; then name "$3"; jq -nj --rawfile e <(printf '%s' "$e") --arg f "$3" '$e|fromjson|if has($f) then .[$f] else error("no field \($f)") end'
    else [ "$e" != '{}' ] || { echo "owner-session: no entry session/$2" >&2; exit 1; }; jq -n --rawfile e <(printf '%s' "$e") '$e|fromjson'; fi
    unset e;;
  put) name "${2:-}"; name "${3:-}"; login; e=$(entry "$2")
    e=$(jq -nc --rawfile e <(printf '%s' "$e") --rawfile v /dev/stdin --arg f "$3" 'if $v == "" then error("empty value on stdin") else ($e|fromjson) + {($f): $v} end')
    printf '%s' "$e" | bao kv put -mount=owner "session/$2" - >/dev/null
    unset e; echo "owner-session: session/$2 field $3 stored" >&2;;
  list) login; rc=0; j=$(bao kv list -mount=owner -format=json session/ 2>/dev/null) || rc=$?
    case $rc in 0) jq -r '.[]' <<<"$j";; 2) ;; *) echo "owner-session: cannot list session/" >&2; exit 1;; esac;;
  rm) name "${2:-}"; login; bao kv metadata delete -mount=owner "session/$2" >/dev/null; echo "owner-session: session/$2 removed, all versions" >&2;;
  deliver) u=${2:-}; [ "$(id -u)" = 0 ] && [ -n "$u" ] && id -u "$u" >/dev/null 2>&1 || { echo "owner-session: deliver <user> runs as root, for an existing user" >&2; exit 2; }
    [ -n "$N" ] || { . "$HERE/../main-only.sh"; main_release_or_refuse "$R" owner-session || exit 1; }   # production's vault: a release of main only
    if sudo -u "$u" -H sh -c "test -s ~/$F"; then echo "owner-session: $u has ~/$F already; nothing changed"; exit 0; fi
    export BAO_TOKEN=$(bao_admin)
    j=$(jq -n --rawfile r <(bao read -field=role_id auth/approle/role/owner-session/role-id) --rawfile s <(bao write -f -field=secret_id auth/approle/role/owner-session/secret-id) \
        '($r|rtrimstr("\n")) as $r | ($s|rtrimstr("\n")) as $s | if $r == "" or $s == "" then error("no role-id or secret-id: run layout.sh first") else {role_id:$r, secret_id:$s} end')
    printf '%s' "$j" | systemd-creds encrypt --user --uid="$u" --name=owner-session - - | sudo -u "$u" -H sh -c "umask 077; mkdir -p ~/${F%/*} && cat > ~/$F.new && mv -f ~/$F.new ~/$F"
    unset j; echo "owner-session: ~$u/$F made (systemd user credential, mode 600)";;
  *) echo "usage: $0 get <name> [field] | put <name> <field> (value on stdin) | list | rm <name> | deliver <user> (root)" >&2; exit 2;;
esac
