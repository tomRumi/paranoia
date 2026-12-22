#!/usr/bin/env bash
# ops/config-export-role.sh : as root, idempotent. The OS user and the database role ao_export that ops/config-export-live.sh runs `ao config export` as, so the export is read only
# by grant: SELECT on the config tables only (ops/config-export-role.sql, from this script's own tree), peer auth like ao_app and ao_broker. The OS user has no home and no login
# shell. ops/install.sh and ops/deploy.sh run it after every migrate (R29 c), so a config table a migration adds gets its grant; a second run changes nothing.
# AO_INST names the install (ops/instance.sh): production's database and the OS user ao_export; an instance's own database and cluster, and the OS user ao_export_<name>, whom the
# instance's pg_ident map lets in as the role ao_export of that cluster (as ao_app_<name> is ao_app there). Production takes only a release of main (ops/main-only.sh).
# It also makes ao_query and ao.deputy_query (ops/config-export-query-role.sql) for the deputy-owner's read-only SQL tool: a database role only, nothing to log in as, so no OS user and no pg_ident line.
set -euo pipefail
[ "$(id -u)" = 0 ] || { echo "config-export-role: run as root" >&2; exit 1; }
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
[ -n "$N" ] || { . "$R/ops/main-only.sh"; main_release_or_refuse "$R" config-export-role || exit 1; }
EU=ao_export${N:+_$N}
id -u $EU >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin $EU
sudo -u postgres psql -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -1 -d "$DB" -f - < "$R/ops/config-export-role.sql"
sudo -u postgres psql -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -d "$DB" -c "GRANT CONNECT ON DATABASE $DB TO ao_export"
# the deputy-owner's query_db: the role ao_query and the function ao.deputy_query that only it runs (no login, no OS user; the app calls the function as ao_app). Same transaction rule, same run.
sudo -u postgres psql -p "$PG_PORT" -v ON_ERROR_STOP=1 -q -1 -d "$DB" -f - < "$R/ops/config-export-query-role.sql"
echo "config-export-role: ao_query (no login) reads the non-secret columns of $DB through ao.deputy_query for the deputy-owner's query_db"
echo "config-export-role: ao_export (OS user $EU $(id -u $EU), database role) reads the config tables of $DB and nothing else"
