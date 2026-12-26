#!/usr/bin/env bash
# M6.3 The guinea pig's connector (backlog Slice 6; design 4.6). Generic: it reads every connector of the owner's config (AO_CONFIG_DIR, a checkout of the config repository: connectors/<name>/) and
# the owner's project that names it (projects/<slug>/settings.json of the export), so no project or site name is in this file. Without owner config the item says so and does not run.
# Live checks, no stored proof text:
#   - the project's shape in the owner's config: config (connector, site_url, secret NAMES, each a secret ref of the export), connector with all verbs, the target slot filled by an
#     exported server, the memory folder
#   - the connector's own host guard: pointed at any other host it refuses before a network call (offline, fake credentials)
#   - ci/connector-contract on the connector's READ verbs against the live site (AO_CONTRACT_READONLY=1: manifest, check, verify of a made-up point, effect_check of an unused key; nothing is written).
#     It needs the site secrets in the environment (the names are the project's connector_config.secrets, in its settings.json): ao_ci has no vault access, so ci/box/run.sh M6.3 reads them from the vault and runs this item with them.
#     Without them this part prints NOT RUN and says why; it is never counted as passed, and the item ends ITEM RESULT: SKIPPED, not ALL PASS (ci/lib.sh skip/finish).
#   - the connector's `health` verb (the one the product asks around every change, pkg/connector/guard.go) answers ok with its points, live (same secrets as above; NOT RUN without them)
#   - sitehealth (`ao sitehealth <site_url>`, pkg/sitehealth): the public look from outside, GREEN
# The writing half (publish and restore through the broker, hashes of a public GET) is ci/box/M6.3.sh.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null 2>&1
[ -n "$OWNER_CFG" ] || { skip_owner "the owner's connector and its site"; finish; exit 0; }
go build -o bin/ ./cmd/... || { fail "build"; finish; }
found=0
for exe in "$OWNER_CFG"/connectors/*/connector; do
  [ -x "$exe" ] || continue; found=1
  cdir=$(dirname "$exe"); cn=$(basename "$cdir")
  slug=$(cd "$OWNER_CFG/projects" && for d in */; do [ "$(jq -r '.connector // empty' "$d/settings.json" 2>/dev/null)" = "$cn" ] && { echo "${d%/}"; break; }; done)
  [ -n "$slug" ] || { fail "$cn: no project of the owner's config names this connector"; continue; }
  dir=$OWNER_CFG/projects/$slug; ps=$dir/settings.json
  cfg=$(jq -c '.connector_config' "$ps"); site=$(jq -r '.connector_config.site_url' "$ps"); names=$(jq -r '.connector_config.secrets | keys | join(",")' "$ps")
  jq -e --slurpfile r "$OWNER_CFG/secret-refs.json" '[.connector_config.secrets[]] - [$r[0][].name] | length == 0' "$ps" >/dev/null && pass "$slug: every secret name of the connector config is a secret ref of the export (names only)" || fail "$slug: a secret name of the connector config is not in secret-refs.json"
  # --- the connector's own offline tests (connectors/<name>/test-*.py: the call budget, the site-health reader)
  for t in "$cdir"/test-*.py; do [ -f "$t" ] || continue; o=$(python3 -I "$t" 2>&1); echo "$o" | grep -q '^PASS' && pass "$slug: $(basename "$t"): $(echo "$o" | tail -n 1)" || { fail "$slug: $(basename "$t")"; echo "$o" | tail -n 6 | sed 's/^/      /'; }; done
  # --- the env slots and the memory project
  tgt=$(owner_slot "$slug" target); [ -n "$tgt" ] && [ -f "$OWNER_CFG/mcp/$tgt.json" ] && pass "$slug: the slot target is filled by the exported server $tgt" || fail "$slug: the slot target is not filled by an exported server (target: ${tgt:-none})"
  ls "$dir"/memory/*.md >/dev/null 2>&1 && pass "$slug: the project has its memory folder (the recall project)" || fail "$slug: no memory/*.md"
  m=$(printf '%s' "{\"config\":$cfg}" | "$exe" manifest 2>&1)
  for v in manifest check restore_point verify restore publish effect_check health; do grep -q "\"$v\"" < <(echo "$m") || fail "$slug: the manifest does not offer $v"; done
  echo "$m" | grep -q '"publish_is_noop": false' && pass "$slug: manifest offers every verb; publish_is_noop false (the target can do a real publish)" || fail "$slug: manifest: $m"
  # --- the host guard: any host but the project's own is refused before any network call
  fake=$(echo "$names" | tr ',' '\n' | sed 's/$/=x/' | tr '\n' ' ')
  r=$(printf '%s' '{"config":{"site_url":"https://other-host.invalid/"}}' | env $fake "$exe" check 2>&1 || true)
  echo "$r" | grep -qi 'REFUSED' && pass "$slug: pointed at another host, the connector refuses before any network call" || fail "$slug: pointed at another host it did not refuse: $r"
  # --- live: the contract on the read verbs
  have=1; for n in ${names//,/ }; do [ -n "${!n:-}" ] || have=0; done
  if [ $have = 1 ]; then
    out=$(AO_CONTRACT_READONLY=1 AO_CONTRACT_SECRETS=$names ci/connector-contract "$exe" "$cfg" 2>&1); echo "$out" | sed 's/^/      /' | tail -n 8
    echo "$out" | grep -q '^PASS  contract:' && pass "$slug: ci/connector-contract on the live site, read verbs (manifest, check, verify, effect_check)" || fail "$slug: the contract test on the live site"
    out=$(printf '%s' "{\"config\":$cfg,\"touched\":[]}" | "$exe" health 2>&1); echo "$out" | cut -c1-300 | sed 's/^/      /'
    python3 -c "import json,sys;d=json.loads(sys.argv[1]);assert d['ok'] is True and len(d['points'])>0 and all(v=='ok' for v in d['points'].values())" "$out" 2>/dev/null && pass "$slug: the connector's health verb answers ok with its points, live" || fail "$slug: the health verb does not answer ok with points: $(echo "$out" | cut -c1-200)"
  else
    skip_covered M6.3 "$slug: the live contract test and the health verb need the secrets $names in the environment (the vault is read by ci/box/run.sh M6.3, which runs this item with them)"
  fi
  # --- live: the site works for a visitor
  sh=$(bin/ao sitehealth "$site" 2>&1); echo "$sh" | tail -n 1 | sed 's/^/      /'
  echo "$sh" | grep -q '^SITE HEALTH OK' && pass "$slug: sitehealth GREEN ($site)" || { fail "$slug: sitehealth is not green"; echo "$sh" | grep -v '^200' | head -n 8 | sed 's/^/      /'; }
done
[ $found = 1 ] || fail "the owner's config has no connector (connectors/<name>/connector)"
finish
