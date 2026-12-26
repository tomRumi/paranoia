#!/usr/bin/env bash
# Backup before a deploy, as root on the box: the ao schema (pg_dump -Fc), the two binaries as they run, and the revision, into /root/fn-backup/ (an instance: /root/ao_<name>/backup, ops/instance.sh), root-only, mode 600.
# ops/deploy.sh runs it as its first step and stops if it refuses or fails; it can also be run by hand. The suffix is the clock at run time, never an argument, and the script refuses (nonzero, the path named) before writing anything
# if any target exists, so a backup is never overwritten (2026-11-13: a copy with a fixed suffix overwrote the rollback point). The record for state.md is printed at the end.
# Retention: after the new set is fully written and its sizes printed, only the AO_BACKUP_KEEP newest complete sets (all four files of one suffix) are kept, default 10; older complete sets are removed
# and printed. Incomplete or foreign files are never removed, they are printed as "left alone". A refused or failed run (set -e) prunes nothing.
# Only ci/harness-proof/P0h-backup-guard.sh sets AO_BACKUP_TEST_ROOT (a directory standing in for / : the output below it, the sources under it) and AO_BACKUP_TEST_TS (the clock).
set -euo pipefail
set -o noclobber
KEEP=${AO_BACKUP_KEEP:-10}   # complete backup sets to keep
R=${AO_BACKUP_TEST_ROOT:-}; TS=$(date -u +%Y%m%dT%H%M%SZ); [ -z "$R" ] || TS=${AO_BACKUP_TEST_TS:-$TS}
. "$(dirname "$0")/pins.txt"; . "$(dirname "$0")/instance.sh"
D=$R$BACKUP_DIR
case $KEEP in ''|*[!0-9]*|0) echo "backup: AO_BACKUP_KEEP must be a number of at least 1, got '$KEEP'. Nothing was written."; exit 1;; esac
deployed "$R" || { echo "backup: $R$APP_HOME/REVISION is not there: no deploy of this install passed its health check yet (a first deploy, or its retry), nothing to back up."; exit 0; }
T=("$D/ao-$TS.dump" "$D/ao-app-bin-$TS" "$D/ao-broker-bin-$TS" "$D/REVISION-$TS")
for f in "${T[@]}"; do [ ! -e "$f" ] || { echo "backup: $f exists, refusing: a backup is never overwritten. Nothing was written."; exit 1; }; done
umask 077; mkdir -p -m 0700 "$D"
sudo -u postgres pg_dump -p "$PG_PORT" -Fc -n ao "$DB" > "${T[0]}"
cat "$R$APP_HOME/bin/ao" > "${T[1]}"
b=$R$BRK_HOME/bin/ao-broker; [ -e "$b" ] || b=$R$BRK_HOME/bin/ao   # an install from before the broker's own binary (R38) runs bin/ao broker
cat "$b" > "${T[2]}"
cat "$R$APP_HOME/REVISION" > "${T[3]}"
for f in "${T[@]}"; do echo "backup: $f $(wc -c < "$f") bytes"; done
# retention: complete sets by suffix (the suffix sorts by time); the newest KEEP stay
sets=(); for f in "$D"/ao-????????T??????Z.dump; do t=${f##*/ao-}; t=${t%.dump}; [ -e "$D/ao-app-bin-$t" ] && [ -e "$D/ao-broker-bin-$t" ] && [ -e "$D/REVISION-$t" ] && sets+=("$t"); done
marked=$(jq -r '.dump // empty' "$R$LIVE/mark" 2>/dev/null || true)   # the backup of an update that is not over yet (ops/versions.sh) stays
for ((i = 0; i < ${#sets[@]} - KEEP; i++)); do t=${sets[i]}; [ "$D/ao-$t.dump" != "$marked" ] || continue; rm -f "$D/ao-$t.dump" "$D/ao-app-bin-$t" "$D/ao-broker-bin-$t" "$D/REVISION-$t"; echo "backup: removed set $t"; done
kept=" ${sets[*]:${#sets[@]}>KEEP?${#sets[@]}-KEEP:0} "
for f in "$D"/*; do b=${f##*/}; t=${b##*-}; t=${t%.dump}; case $b in ao-$t.dump|ao-app-bin-$t|ao-broker-bin-$t|REVISION-$t) [[ $kept == *" $t "* ]] && continue;; esac; echo "backup: left alone: $f"; done
