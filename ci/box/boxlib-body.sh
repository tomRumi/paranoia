FAILS=0
# secret_in <value> <grep options and files...> : is a fixed string in the files, WITHOUT the string on any argv (any user on the box can read argv with ps, review F9).
# The pattern travels as a file descriptor (a pipe); an empty value never matches.
secret_in() { local v=$1; shift; [ -n "$v" ] || return 1; grep -F -f <(printf '%s\n' "$v") "$@"; }
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; FAILS=$((FAILS+1)); }
finish() { [ "$FAILS" = 0 ] && echo "ITEM RESULT: ALL PASS" || { echo "ITEM RESULT: $FAILS FAILED"; exit 1; }; }
. "$(dirname "${BASH_SOURCE[0]}")/../liveguard.sh"   # CI may read the live instance, never write its config: as and pgsu ask it
. "$(dirname "${BASH_SOURCE[0]}")/../owner.sh"   # OWNER_CFG: the owner's config (AO_CONFIG_DIR, from ci/box/run.sh), or empty
as() { local u=$1; shift; live_as_ok "$u" "$@" || return 1; ( cd / && sudo -u "$u" -H env XDG_RUNTIME_DIR=/run/user/$(id -u "$u") "$@" ); }
pgsu() { live_pgsu_ok "$@" || return 1; ( cd / && sudo -u postgres psql -v ON_ERROR_STOP=1 -qAt "$@" ); }
# The CI user's tree (/srv/ao_ci) is touched only as that user: a link it planted there would aim a write, copy or read that root makes anywhere (LLD 3.2; ci/gates/root-from-release.sh).
# ci_tee FILE              : stdin to FILE in that tree (and on to stdout), written by ao_ci. A file of that name an earlier root half left there is replaced.
# ci_copy DIR DEST         : root's DIR copied into DEST in that tree by ao_ci, from a tar stream (files of the same name are replaced, others kept).
# ci_secret_in VALUE ARGS  : secret_in for paths in that tree, read by ao_ci in its user namespace (podman unshare: the files its containers' users own too). The value goes in on stdin, never
#                            on an argv; ARGS are grep options and paths as one shell text, expanded by the CI user's shell (so root never lists that tree).
ci_tee() { as ao_ci bash -c 'rm -f -- "$1" && exec tee -- "$1"' _ "$1"; }
ci_copy() { tar -C "$1" -cf - . | as ao_ci bash -c 'mkdir -p -- "$1" && tar -x --no-same-owner --no-overwrite-dir -C "$1" -f -' _ "$2"; }
ci_secret_in() { local v=$1; shift; [ -n "$v" ] || return 1; printf '%s\n' "$v" | as ao_ci podman unshare bash -c "grep -F -f - $*"; }
# --- OpenBao helpers for box scripts (AppRole files of ao_broker; values only through pipes, env and fd paths)
BAO_ADDR=${BAO_ADDR:-http://127.0.0.1:8200}
role_token() { # broker|writer
  jq -Rn --rawfile r /srv/ao_broker/approle/$1-role-id --rawfile s /srv/ao_broker/approle/$1-secret-id '{role_id:($r|rtrimstr("\n")),secret_id:($s|rtrimstr("\n"))}' \
    | curl -s -d @- $BAO_ADDR/v1/auth/approle/login | jq -r '.auth.client_token // empty'; }
bao_read() { # token mount path field -> value on stdout (nothing when absent)
  curl -s -H @<(printf 'X-Vault-Token: %s' "$1") $BAO_ADDR/v1/$2/data/$3 | jq -r --arg f "$4" '.data.data[$f] // empty'; }
bao_write() { # token mount path ; JSON object of fields on stdin -> prints HTTP code
  live_vault_ok "$2/$3" || { echo refused-live-write; return 1; }   # a write to the box vault: only a vault: route of ci/live-writes.txt
  jq -c '{data:.}' | curl -s -o /dev/null -w '%{http_code}' -X POST -H @<(printf 'X-Vault-Token: %s' "$1") -d @- $BAO_ADDR/v1/$2/data/$3; }

# admin_login : a token for the root-only AppRole admin. The secret-id goes to bao on stdin as JSON, never on argv (review F9: `secret_id=...` was visible to every user in ps).
admin_login() { jq -Rn --rawfile r /root/openbao/admin-role-id --rawfile s /root/openbao/admin-secret-id '{role_id:($r|rtrimstr("\n")),secret_id:($s|rtrimstr("\n"))}' | bao write -field=token auth/approle/login -; }
# argv watch (review F9): a background sampler of the whole process list. argv_watch_start <file of secret values, one per line>; it counts every sample in which any
# argv contains one of them or the text `secret_id=` (hits), and, as its own control, a sample that shows the marker a probe process carries on purpose (control).
# argv_watch_stop sets AW_RESULT to "samples hits control"; the files are removed. Values are in files of mode 600 and never printed.
argv_watch_start() {
  AW=$(mktemp -d); chmod 700 "$AW"; cp "$1" "$AW/real"; printf 'secret_id=\n' >> "$AW/real"; printf 'argv-watch-control-marker\n' > "$AW/ctl"; touch "$AW/run"
  ( n=0; h=0; c=0
    while [ -f "$AW/run" ]; do
      s=$(ps -eo args= 2>/dev/null); n=$((n+1))
      printf '%s\n' "$s" | grep -qF -f "$AW/real" && h=$((h+1))
      printf '%s\n' "$s" | grep -qF -f "$AW/ctl" && c=$((c+1))
      sleep 0.03
    done; echo "$n $h $c" > "$AW/out" ) >/dev/null 2>&1 &
  AWPID=$!
}
argv_watch_control() { ( exec -a argv-watch-control-marker sleep 1 ) 2>/dev/null & sleep 1.3; }
argv_watch_stop() { rm -f "$AW/run"; wait $AWPID 2>/dev/null; AW_RESULT=$(cat "$AW/out" 2>/dev/null); rm -rf "$AW"; }   # sets AW_RESULT = "samples hits control" (not a subshell: wait needs the child)
