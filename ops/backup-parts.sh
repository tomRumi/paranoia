# ops/backup-parts.sh : the one list of what a snapshot of ops/nightly-backup.sh holds and where each part lives, sourced after ops/instance.sh by the backup and by ops/restore.sh, so
# the two cannot differ. Every path here is as on a running install; a test puts its root in front.
# Always: db globals vault sealkey rootlogins repos cardfiles skills config release. When the install has chosen them: forgejo (AO_FORGEJO), memory (AO_MEMORY), connectors (the
# owner's own). When it is there: updatecred, the update button's read login.
STAGE_DIR=/var/backups/paranoia/$INST_LABEL/stage       # the dumps, the vault snapshot and the manifest
KEYS_DIR=/run/paranoia-backup/$INST_LABEL               # the clear copies, in memory, root only: there while a backup runs and never after it
HELD=$STATE/backup/$INST_LABEL.held                     # a restored install until the owner accepts it: nothing is written to the storage it was restored from
OWN_CONNECTORS=$STATE/connectors.$APP_U                 # the owner's own connectors this install has had, one name per line
UPDATE_CRED=/etc/credstore.encrypted/paranoia-forgejo-read.cred
FJ_DB=${FJ_DB:-forgejo} FJ_DATA=${FJ_DATA:-/srv/forgejo} FJ_ETC=${FJ_ETC:-/etc/forgejo}
PARTS="db globals vault sealkey rootlogins repos cardfiles skills config release forgejo memory connectors updatecred"
part_words() {
  case $1 in
    db) echo "app database";; globals) echo "database roles";; vault) echo "vault snapshot";; sealkey) echo "vault seal key";; rootlogins) echo "root's vault logins";;
    repos) echo "projects' repositories";; cardfiles) echo "cards' files";; skills) echo "skills repository";; config) echo "install settings";; release) echo "release record";;
    forgejo) echo "Forgejo";; memory) echo "memory notes";; connectors) echo "own connectors";; updatecred) echo "update button's login";;
  esac
}
# part_trees <part> : the folders stored as they are
part_trees() {
  case $1 in
    repos) echo "$APP_HOME/git";; cardfiles) echo "$APP_HOME/artifacts";; skills) echo "$APP_HOME/skills";; config) echo "$ETC";;
    forgejo) echo "$FJ_DATA $FJ_ETC";; memory) echo "$HMS_DIR/memory";;
  esac
}
# own_connectors <installed connectors dir> <release tree> : the installed names that the release does not ship
own_connectors() {
  local d n; for d in "$1"/*/; do [ -x "$d/connector" ] || continue; n=$(basename "$d"); case $n in *.new) continue;; esac; [ -d "$2/connectors/$n" ] || [ -d "$2/seed/connectors/$n" ] || echo "$n"; done
}
# record_connectors <record file> : the names on stdin are added to the record (root's, so a connector that later goes missing is noticed)
record_connectors() {
  local all; all=$( { cat "$1" 2>/dev/null || true; cat; } | sed '/^$/d' | sort -u); [ -n "$all" ] || return 0
  install -d -m 0755 "${1%/*}" && printf '%s\n' "$all" > "$1.new" && chmod 0644 "$1.new" && mv -f "$1.new" "$1"
}
