# Sourced by ci/lib.sh and ci/box/boxlib-body.sh. The owner's own config, projects, connectors and their proofs are not in Paranoia (R3): a read-only checkout of the owner's config repository,
# AO_CONFIG_DIR, holds them (layout: the export's files, connectors/<name>/, projects/<slug>/ with proof.env, the proofs, recall-questions.json and memory/). Paranoia's own CI runs without
# one: a part that needs the owner's project says so and does not run.
OWNER_CFG=""; [ -n "${AO_CONFIG_DIR:-}" ] && [ -d "$AO_CONFIG_DIR/projects" ] && OWNER_CFG=$(cd "$AO_CONFIG_DIR" && pwd)
NO_OWNER_CFG="no owner config here (AO_CONFIG_DIR, a checkout of the config repository, is not set): the owner's project is not part of Paranoia"
# guinea_pig DIR: the one project folder of DIR with recall questions (the owner's guinea-pig project), or empty.
guinea_pig() { local f; f=$(ls "$1"/projects/*/recall-questions.json 2>/dev/null | head -n 1); [ -n "$f" ] && basename "$(dirname "$f")"; true; }
# real_site_host: the host of the owner's real site (REAL_SITE_HOST of its proof.env), which no run may ever reach. Without owner config, a stand-in name: the walls refuse it the same way.
real_site_host() { local h=""; [ -n "$OWNER_CFG" ] && h=$(sed -n 's/^REAL_SITE_HOST=//p' "$OWNER_CFG"/projects/*/proof.env 2>/dev/null | head -n 1); echo "${h:-never.wall.test}"; }
# owner_slot SLUG SLOT: the name of the MCP server that answers the slot of an owner project in the export: envs/<slug>.json version.slots (migration 0731 on), else an export from
# before it, projects/<slug>/settings.json mcp_slots. Empty for no answer and for "none".
owner_slot() { [ -n "$OWNER_CFG" ] && jq -rs --arg s "$2" '[.[] | (.version.slots // .mcp_slots // {})[$s] // empty | strings | select(. != "none")][0] // empty' \
  "$OWNER_CFG/envs/$1.json" "$OWNER_CFG/projects/$1/settings.json" 2>/dev/null; true; }
# owner_target: the name of the MCP server that fills an owner project's target slot, or empty.
owner_target() { local d t; [ -n "$OWNER_CFG" ] && for d in "$OWNER_CFG"/projects/*/; do t=$(owner_slot "$(basename "$d")" target); [ -n "$t" ] && { echo "$t"; break; }; done; true; }
