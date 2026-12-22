# Sourced by ci/lib.sh (items) and ci/box/boxlib-body.sh (root halves). THE RULE, in one place: CI code may READ the owner's instance and never change its configuration.
# Cause (M5.6, M2.5): the CI scripts that run against the deployed instance (the "root halves" and the checkpoints) used the same write helpers as the CI instance's items, so one line set the owner's
# agent models and another seeded fake-model agents into it, and nothing told a CI instance from the owner's. Now the helpers themselves tell them apart and refuse, in words.
# "Live" = the deployed instance: its HTTP port (8310 and each port of AO_LISTEN in /etc/ao_app/app.env) and its database (dbname of AO_DSN there, else agent_orchestrator). A CI instance has its own port (84xx) and database (ao_ci_*).
# Writes are told apart by what they write, never by a flag of the script:
#   HTTP (post in ci/prod/m3lib.sh, the Playwright container in ci/pw/run.sh): a write to a live URL passes only when its path is a work route of ci/live-writes.txt; every other path is config.
#   SQL (q in ci/prod/m3lib.sh, pgsu below): a statement on the live database that writes a config table (LG_CONFIG_TABLES) is refused; reads, and writes to work tables (cards, users, sessions), pass.
#   ao CLI (as below): as ao_app on the live database, `ao seed`, `memory seed`, `harness install`, `admin env-image` and `box-images build --record` (the commands that write agents, environments, workflows, harnesses, memory namespaces) are refused.
#   vault (bao_write in ci/box/boxlib-body.sh, api in ci/box/M0.4.sh): a write to the box vault passes only on a `vault:` route of ci/live-writes.txt (mount/path, no /data/).
#   app.env: no CI script edits it (ci/gates/live-bypass.sh refuses a write to /etc/ao_app/app.env); the wall lines are rendered by ops/deploy.sh (ops/instance.sh env_files).
# ci/gates/live-bypass.sh refuses any script that goes round these helpers with a raw curl, psql, sudo -u ao_app, podman exec into the app, app.env write or layout.sh.
# No switch turns it off. Config reaches the live instance by the owner in the GUI, or by ops/deploy.sh (which is not CI).
LG_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
LG_CONFIG_TABLES='agents|agent_versions|instruction_versions|goals_versions|envs|env_versions|providers|provider_models|settings|workflows|workflow_versions|secret_refs|mcp_servers|mcp_tools|harness_versions|projects|project_image_versions|memory_bindings|skill_sources|code_hosts'
live_ports() { { echo 8310; sed -n 's/^AO_LISTEN=//p' /etc/ao_app/app.env 2>/dev/null | tr ',' '\n' | sed 's/.*://'; } | sort -u; }
live_db() { local d; d=$(sed -n 's/^AO_DSN=.*dbname=\([^ ]*\).*/\1/p' /etc/ao_app/app.env 2>/dev/null | head -n 1); echo "${d:-agent_orchestrator}"; }
live_url() { local h=${1#*//}; h=${h%%[/?#]*}; live_ports | grep -qx -- "${h##*:}"; }   # a URL names the live instance when its port is the live port, on any host
live_refuse() { echo "REFUSED (ci/liveguard.sh): $* CI reads the live instance and never writes its agents, environments, models, settings, secrets or workflows: the owner does that in the GUI. Run this on a CI instance (m3_boot in ci/prod/m3lib.sh)." >&2; return 1; }
live_routes() { sed 's/#.*//; /^[[:space:]]*$/d; /^vault:/d' "$LG_DIR/live-writes.txt"; }
live_vault_routes() { sed 's/#.*//; /^vault:/!d; s/^vault://; s/[[:space:]]*$//' "$LG_DIR/live-writes.txt"; }
live_http_ok() { # url of a WRITE (post, -d, -F)
  live_url "$1" || return 0
  local p=${1#*//}; case $p in */*) p=/${p#*/};; *) p=/;; esac; p=${p%%[?#]*}
  grep -qxE -f <(live_routes) <<<"$p" && return 0
  live_refuse "an HTTP write to $p on the live instance ($1) is a config route."
}
live_vault_ok() { # mount/path of a WRITE to the box vault (the one every box script reaches on 127.0.0.1:8200; the CI instances use a stand-in vault and not these helpers)
  local p=${1#/}; p=$(sed -E 's#^([^/]+)/data/#\1/#' <<<"$p")
  grep -qxE -f <(live_vault_routes) <<<"$p" && return 0
  live_refuse "a write to the box vault at $p."
}
live_sql_ok() { # sql text run against the live database
  local s re="(insert[[:space:]]+into|update|delete[[:space:]]+from|truncate([[:space:]]+table)?|alter[[:space:]]+table|drop[[:space:]]+table)[[:space:]]+(only[[:space:]]+)?(ao\.)?($LG_CONFIG_TABLES)([^a-z_]|\$)"
  s=$(tr '[:upper:]\n' '[:lower:] ' <<<"$1")
  if [[ $s =~ $re ]]; then live_refuse "SQL on the live database writes the config table ${BASH_REMATCH[5]}."; return 1; fi
  if [[ $s =~ (drop|alter)[[:space:]]+database ]]; then live_refuse "SQL on the live database server changes a database."; return 1; fi
}
live_pgsu_ok() { # the arguments of pgsu: only a call that names the live database with -d is looked at (a scratch database and the server itself are the box's own)
  local a prev= live=0 sql=
  for a in "$@"; do
    case $prev in -d) [ "$a" = "$(live_db)" ] && live=1;; -c) sql="$sql $a";; -f) if [ -f "$a" ]; then sql="$sql $(cat "$a")"; else sql="$sql unreadable"; fi;; esac
    prev=$a
  done
  [ $live = 1 ] || return 0
  [[ $sql == *unreadable* ]] && { live_refuse "a SQL script on stdin against the live database cannot be looked at."; return 1; }
  live_sql_ok "$sql"
}
live_as_ok() { # the arguments of as: user, then the command
  [ "$1" = ao_app ] || return 0; shift; local c="$*" db; db=$(live_db)
  [[ $c =~ (^|[[:space:]/])ao[[:space:]]+(seed|memory[[:space:]]+seed|harness[[:space:]]+install|admin[[:space:]]+env-image|box-images[[:space:]]+build.*--record) ]] || return 0
  if [[ $c == *AO_DSN=* ]] && ! [[ $c =~ ($db|app\.env) ]]; then return 0; fi   # an AO_DSN of a scratch database; no AO_DSN, or the live one, is the live database
  live_refuse "an ao command that writes config ($(sed 's/[[:space:]]\+/ /g' <<<"$c" | cut -c1-80)...) as ao_app on the live database."
}
