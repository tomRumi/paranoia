# sourced by item scripts. pass/fail helpers: every line printed is evidence.
export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOPATH=/srv/ao_ci/gopath GOFLAGS=-mod=vendor GOPROXY=off CGO_ENABLED=0 GOCACHE=${AO_JOB_GOCACHE:-/srv/ao_ci/gocache}   # AO_JOB_GOCACHE: a job that brings its own cache and removes it (ci/merge-gates.sh); every other caller shares /srv/ao_ci/gocache
FAILS=0; SKIPS=0
. "$(dirname "${BASH_SOURCE[0]}")/rm.sh"   # ci_rm: the one remover of trees a container wrote
. "$(dirname "${BASH_SOURCE[0]}")/liveguard.sh"   # CI may read the live instance, never write its config (the helpers below and in ci/prod/m3lib.sh ask it)
# secret_in <value> <grep options and files...> : is a fixed string in the files, WITHOUT the string on any argv (any user on the box can read argv with ps, review F9).
# The pattern travels as a file descriptor (a pipe); an empty value never matches.
secret_in() { local v=$1; shift; [ -n "$v" ] || return 1; grep -F -f <(printf '%s\n' "$v") "$@"; }
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; FAILS=$((FAILS+1)); }
expect_ok()   { local name=$1 f; shift; f=$(mktemp /srv/ao_ci/data/exp.XXXXXX); if "$@" >"$f" 2>&1; then pass "$name"; else local rc=$?; fail "$name (exit $rc)"; sed 's/^/      /' "$f" | tail -n 15; fi; rm -f "$f"; }
expect_fail() { local name=$1 f; shift; f=$(mktemp /srv/ao_ci/data/exp.XXXXXX); if "$@" >"$f" 2>&1; then fail "$name (expected non-zero exit)"; else pass "$name -> refused: $(tail -n 1 "$f" | cut -c1-140)"; fi; rm -f "$f"; }
skip() { echo "NOT RUN  $*"; SKIPS=$((SKIPS+1)); }   # a part that did not run: said, counted, and finish() does not call the item ALL PASS
skip_covered() { local h=$1; shift; skip "$* [the root half ci/box/$h.sh runs it; not run here]"; echo "SKIP COVERED BY: $h"; }
skip_owner() { skip "$*: $NO_OWNER_CFG"; echo "SKIP OWNER CONFIG"; }   # a part that needs the owner's config (AO_CONFIG_DIR), which is not part of Paranoia: ci/features/run.sh says it and passes   # a skipped part whose proof is a root half that ci/box/run.sh all runs: ci/run-all then says not-run for the item, lists it under "skipped" and stays ok
. "$(dirname "${BASH_SOURCE[0]}")/owner.sh"   # OWNER_CFG, NO_OWNER_CFG, guinea_pig, real_site_host: the owner's config is not in Paranoia
# owner_seed: a seed directory for the parts that need the owner's guinea-pig project (its memory notes, recall questions, own skills): Paranoia's seed/ with the owner's projects/ laid
# on it, the overlay ci/real/M3real.sh makes for its workflow. Without owner config it is seed/ itself.
owner_seed() { [ -n "$OWNER_CFG" ] || { echo "$PWD/seed"; return; }; local d; d=$(mktemp -d /srv/ao_ci/data/ownerseed.XXXXXX); cp -R seed/. "$d/"; cp -R "$OWNER_CFG"/projects/. "$d/projects/"; echo "$d"; }
# owner_import SEEDDIR [all] : on a FRESH CI database (AO_DSN), the owner's config from the owner's export, by the install order (R10): the seed's install phase, then `ao config import`.
# By default only the providers with their models, the MCP servers no agent owns (the target sites) and the secret names; with "all", the whole export (a restore of the owner's box:
# projects, agents, workflows). `ao seed` comes after, as on a restored box. Without owner config it does nothing (the seed's placeholder and the item's own stand-in providers).
owner_import() { [ -n "$OWNER_CFG" ] || return 0; [ "${2:-}" = all ] && { bin/ao seed --seed-dir "$1" --install && bin/ao config import "$OWNER_CFG"; return; }
  local d f; d=$(mktemp -d /srv/ao_ci/data/ownerprov.XXXXXX); mkdir -p "$d/mcp"
  cp "$OWNER_CFG/secret-refs.json" "$d/" && cp -R "$OWNER_CFG/providers" "$d/" || { rm -rf "$d"; return 1; }
  for f in "$OWNER_CFG"/mcp/*.json; do [ -f "$f" ] && jq -e '.agent == null' "$f" >/dev/null && cp "$f" "$d/mcp/"; done
  bin/ao seed --seed-dir "$1" --install && bin/ao config import "$d"; local rc=$?; rm -rf "$d"; return $rc; }
finish() { [ "$FAILS" = 0 ] && { [ "$SKIPS" = 0 ] && echo "ITEM RESULT: ALL PASS" || echo "ITEM RESULT: SKIPPED ($SKIPS part(s) NOT RUN, the rest PASS)"; } || { echo "ITEM RESULT: $FAILS FAILED"; exit 1; }; }
# gocap [ENV]: the Go cache's cap, the one place (parent ruling, 14 Nov: the cache grew to 19 GB over a day's chains and the chaos step's 25 GB floor went red; 27 Nov: ci/modtest.sh never capped it and /srv fell under
# the 27 GB the merge gate needs). The cache is cleaned when its disk has under 30 GB free or it holds over 8 GB; GOCAP_MAX_MB / GOCAP_MIN_FREE_MB lower the limits (ci/gates/gocap.sh). ENV, when given, is evaluated first
# (ci/chain.sh passes its CHAIN_ENV, which says where the cache is). Callers that use the shared cache call it before they take ci/lock.sh: ci/chain.sh and ci/modtest.sh. No cleanup by hand.
gocap() { ( [ -z "${1:-}" ] || eval "$1"; k=1024; free=$(df -Pk "$(dirname "$GOCACHE")" | awk 'NR==2{print $4}'); size=$(du -sk "$GOCACHE" 2>/dev/null | awk '{print $1}')
  if [ "${free:-0}" -lt $((${GOCAP_MIN_FREE_MB:-30720} * k)) ] || [ "${size:-0}" -gt $((${GOCAP_MAX_MB:-8192} * k)) ]; then go clean -cache && echo "go cache cleaned (free $((${free:-0} / k / k)) GB, cache $((${size:-0} / k / k)) GB)"; fi ) }
# --- CI database helpers (the aoci-pg container; superuser ao_ci, Unix socket)
# The Postgres a run of the suites uses is the one PGSOCK names: the shared one (aoci-pg) by default, or a Postgres of one's own made by ci/engine/pg.sh (PGSOCK=/srv/ao_ci/pg-<name>/sock).
# Everything that starts, stops or restarts it goes through pg_container / pg_up, so a run on its own Postgres never touches the shared one.
export PGSOCK=${PGSOCK:-/srv/ao_ci/data/pgsock}
pg_container() { case $PGSOCK in /srv/ao_ci/pg-*/sock) local n=${PGSOCK#/srv/ao_ci/pg-}; echo "aoeg-pg-${n%/sock}";; *) echo aoci-pg;; esac; }
pg_up() { case $PGSOCK in /srv/ao_ci/pg-*/sock) local n=${PGSOCK#/srv/ao_ci/pg-}; ci/engine/pg.sh up "${n%/sock}" >/dev/null;; *) ci/stack need pg >/dev/null;; esac; }
ci_dsn() { echo "host=$PGSOCK user=ao_ci dbname=$1"; }
ci_db_new() { # name : fresh database with the roles of production, migrated by the app binary
  pg_up
  psql -h $PGSOCK -U ao_ci -d postgres -qAt -v ON_ERROR_STOP=1 <<SQL >/dev/null
DO \$\$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_owner') THEN CREATE ROLE ao_owner NOLOGIN; END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_app') THEN CREATE ROLE ao_app LOGIN; END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_broker') THEN CREATE ROLE ao_broker LOGIN; END IF;
END \$\$;
DROP DATABASE IF EXISTS $1 WITH (FORCE);
CREATE DATABASE $1;
GRANT CREATE ON DATABASE $1 TO ao_owner;
SQL
  AO_DSN="$(ci_dsn $1)" bin/ao migrate
}
ci_db_drop() { psql -h $PGSOCK -U ao_ci -d postgres -qAt -c "DROP DATABASE IF EXISTS $1 WITH (FORCE)" >/dev/null; }
# slots_sql PROJECTS EXPR: the SQL that sets the slot answers of the current env version of the projects PROJECTS selects (SQL on ao.projects p) to EXPR (jsonb; the current
# answers are the column slots) and writes their mirror (projects.mcp_slots, "none" as 0), as store.MakeEnvCurrent does (migration 0731). For fixtures of CI scripts only.
# asks_slot_sql PROJECT SLOT: the SQL that gives the project a new workflow version whose agent steps ask for the tool-server slot SLOT (the Environment page lists a slot only for a name its
# workflow asks for; the seed's example workflow asks for none). Bound by hand, as slots_sql: for fixtures of CI scripts only.
asks_slot_sql() { printf '%s' "WITH cur AS (SELECT wf.id wid, v.graph FROM ao.workflows wf JOIN ao.projects p ON p.id=wf.project_id AND p.workflow_id=wf.id JOIN ao.workflow_versions v ON v.id=wf.current_version_id WHERE p.slug='$1'),
  g AS (SELECT wid, jsonb_set(graph, '{nodes}', (SELECT jsonb_agg(CASE WHEN n->>'type'='agent' THEN jsonb_set(n, '{cfg,mcp}', '[\"$2\"]'::jsonb) ELSE n END ORDER BY o) FROM jsonb_array_elements(graph->'nodes') WITH ORDINALITY t(n,o))) AS graph FROM cur),
  v AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by) SELECT wid, (SELECT max(version)+1 FROM ao.workflow_versions WHERE workflow_id=g.wid), graph, encode(sha256(graph::text::bytea),'hex'), 'CI fixture: asks for $2', (SELECT created_by FROM ao.workflow_versions WHERE workflow_id=g.wid ORDER BY version DESC LIMIT 1) FROM g RETURNING id, workflow_id)
  UPDATE ao.workflows w SET current_version_id=v.id FROM v WHERE w.id=v.workflow_id"; }
slots_sql() { printf '%s' "WITH v AS (UPDATE ao.env_versions ev SET slots=($2) FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE ev.id=e.current_version_id AND ($1) RETURNING e.project_id, ev.slots)
  UPDATE ao.projects p SET mcp_slots=(SELECT coalesce(jsonb_object_agg(k, CASE WHEN a='\"none\"'::jsonb THEN '0'::jsonb ELSE a END),'{}'::jsonb) FROM jsonb_each(v.slots) s(k,a)) FROM v WHERE p.id=v.project_id"; }
