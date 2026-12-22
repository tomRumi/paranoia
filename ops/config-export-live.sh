#!/usr/bin/env bash
# ops/config-export-live.sh [RELEASE_DIR] : as root, the configuration of the live instance as files (pkg/configexport, LLD 2.3), read only by grant.
# RELEASE_DIR (default: this script's own tree) must be a release of main (ops/main-only.sh: KIND=main under /usr/local/lib/paranoia, R15). Its bin/ao is copied root-owned next
# to the output and run as the OS user ao_export, which reaches the database as the role ao_export by peer auth: SELECT on the config tables and nothing else
# (ops/config-export-role.sh makes both). The DSN travels in the environment, never on a command line. On top of the grants: PGOPTIONS, the connection setting of
# `ao config export` and its READ ONLY transaction. ao_export cannot read the skills repository, so ao_app (its owner) reads the commit, handed in as AO_SKILLS_COMMIT.
# The files land in a new directory under /var/tmp (root-owned, mode 0700 once written); the script prints it and the sha256 of every file.
set -euo pipefail
refuse() { echo "config-export-live: REFUSED: $*. Nothing was read." >&2; exit 1; }
[ "$(id -u)" = 0 ] || refuse "run as root"
REL=$(readlink -f "${1:-$(dirname "$0")/..}")
[ -f "$REL/ops/main-only.sh" ] || refuse "$REL has no ops/main-only.sh, so it is not a release of main"
. "$REL/ops/main-only.sh"; main_release_or_refuse "$REL" config-export-live >&2 || exit 1
[ -x "$REL/bin/ao" ] || refuse "$REL/bin/ao is missing"
id -u ao_export >/dev/null 2>&1 || refuse "there is no OS user ao_export: run ops/config-export-role.sh first"
[ "$(sudo -u postgres psql -tAc "SELECT 1 FROM pg_roles WHERE rolname='ao_export'")" = 1 ] || refuse "there is no database role ao_export: run ops/config-export-role.sh first"
ENVF=/etc/ao_app/app.env
AO_DSN=$(sed -n 's/^AO_DSN=//p' "$ENVF" | head -n 1)
[ -n "$AO_DSN" ] || refuse "no AO_DSN in $ENVF"
case $AO_DSN in *://*|*user=*|*password=*) refuse "AO_DSN in $ENVF is not a plain socket DSN (host=... dbname=...); the export connects as ao_export by peer auth";; esac
AO_DSN="$AO_DSN user=ao_export"
SKILLS=$(sed -n 's/^AO_SKILLS_DIR=//p' "$ENVF" | head -n 1)
keep=AO_DSN,PGOPTIONS
if [ -n "$SKILLS" ]; then
  AO_SKILLS_DIR=$SKILLS
  AO_SKILLS_COMMIT=$(cd /srv/ao_app && sudo -u ao_app -H bash "$REL/ops/skills/skills.sh" head "$SKILLS/skills.git") || refuse "the skills commit could not be read"
  export AO_SKILLS_DIR AO_SKILLS_COMMIT; keep=$keep,AO_SKILLS_DIR,AO_SKILLS_COMMIT
fi
PGOPTIONS='-c default_transaction_read_only=on'
export AO_DSN PGOPTIONS
WORK=$(mktemp -d /var/tmp/ao-config-export.XXXXXX)
install -m 0755 "$REL/bin/ao" "$WORK/ao"
install -d -o ao_export -g ao_export -m 0700 "$WORK/out"
chmod 0711 "$WORK"   # ao_export reaches the binary and its own output, nothing else here
(cd "$WORK" && sudo -u ao_export --preserve-env="$keep" "$WORK/ao" config export --out "$WORK/out")
chown -R root:root "$WORK/out"; chmod -R go-rwx "$WORK"
echo "config-export-live: $WORK/out"
(cd "$WORK/out" && find . -type f -name '*.json' | LC_ALL=C sort | xargs sha256sum)
