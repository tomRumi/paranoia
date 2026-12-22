#!/usr/bin/env bash
# The restore round trip of ops/install.sh (LLD 3.1), as root from a release: bash $REL/ci/box/install-proof.sh <source instance> <new instance> [port].
# Works only on two instance installs (ops/instance.sh), never on production: no live secret, no live seal key, no live config is read or written.
#   1. into the source: a test secret (random, only its sha256 is kept), a setting saved the way Settings > Notifications saves it, and owner config that names a server of the
#      install (R29 a): a new version of the system project's env that lists deputy_tools, and a project slot filled with it; its skills repository pushed to an origin (a bare
#      repository beside the source, standing in for <forgejo>/<org>/skills) and the setting skills_repo naming it (R23)
#   2. from the source: `ao config export` (a read-only connection), a raft snapshot (its backup AppRole), its seal key (systemd-creds decrypt, a root-only file), its memory home
#   3. ops/install.sh --instance <new> --restore <export> <snapshot> <seal key> --bao-admin <the source's admin AppRole files> --wiki <memory copy>
#   4. the new instance: its export is byte-identical to the source's (skills.json included), its skills repository's main is the source's commit, the test secret reads back with
#      the same sha256, /healthz ok, the notes are there, deputy_tools is at its own port (R25); a second run changes nothing
# The seal key copy is removed at the end; the export, snapshot and logs stay in /root/ao-proof-<new> as evidence.
set -uo pipefail; umask 077
REL=$(cd "$(dirname "$0")/../.." && pwd); . "$REL/ops/pins.txt"
SRC_N=${1:?source instance}; DST_N=${2:?new instance}; PORT=${3:-}
[ -n "$SRC_N" ] && [ -n "$DST_N" ] && [ "$SRC_N" != "$DST_N" ] || { echo "two different instance names"; exit 2; }
rc=0; pass() { echo "PASS  $*"; }; fail() { echo "FAIL  $*"; rc=1; }
names() { unset AO_PORT NET_BASE MARKER; AO_INST=$1; . "$REL/ops/instance.sh"; }   # sets the names of one instance in this shell
W=/root/ao-proof-$DST_N; rm -rf "$W"; install -d -m 0700 "$W"
export_of() { # instance dir: the config export as the app's user, read-only, with the skills reference (skills.json: skills_repo and the commit of the box's main)
  names "$1"; local t; t=$(mktemp -d); chown "$APP_U" "$t"
  (cd / && sudo -u "$APP_U" -H env AO_DSN="$DSN" AO_SKILLS_DIR="$APP_HOME/skills" AO_SKILLS_SCRIPT="$APP_HOME/bin/skills.sh" "$APP_HOME/bin/ao" config export --out "$t/x") | sed 's/^/   /'
  rsync -a --delete "$t/x/" "$2/"; rm -rf "$t"
}

echo "== 1. the source instance $SRC_N: a test secret and a saved setting"
names "$SRC_N"; [ -f "$MARKER" ] || { echo "no instance $SRC_N"; exit 1; }
SRC_ADMIN=$BAO_ROOT
v=$(head -c 24 /dev/urandom | base64); printf '%s' "$v" | sha256sum | cut -d' ' -f1 > "$W/secret.sha256"
printf '%s' "$v" | BAO_TOKEN=$(bao_admin) BAO_ADDR=$BAO_ADDR bao kv put -mount=agent_orchestrator services/install-proof value=- >/dev/null && pass "test secret written to $SRC_N's vault (agent_orchestrator/services/install-proof; value not shown)" || fail "test secret"
unset v
pgsu "INSERT INTO ao.settings(key, value, updated_by) VALUES ('ci_stale_hours', to_jsonb('7'::text), (SELECT id FROM ao.actors WHERE name='system'))
      ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_by=excluded.updated_by, updated_at=now()" -d "$DB" >/dev/null && pass "setting ci_stale_hours=7 saved as the GUI saves it" || fail "setting"
SYSENV=$(pgsu "SELECT e.name FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system'" -d "$DB")
pgsu "WITH cur AS (SELECT v.* FROM ao.envs e JOIN ao.env_versions v ON v.id=e.current_version_id WHERE e.name='$SYSENV' FOR UPDATE OF e),
        nv AS (INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,tools,mcp_server_ids,egress,secrets,memory,cpus,pids,shm,state_max_mb,browser,allow_dangerous,skills,slots,note,created_by)
          SELECT env_id,version+1,image_ref,image_digest,tools,array(SELECT DISTINCT unnest(mcp_server_ids || (SELECT id FROM ao.mcp_servers WHERE name='deputy_tools')) ORDER BY 1),egress,secrets,memory,cpus,pids,shm,state_max_mb,browser,allow_dangerous,
            skills,slots || jsonb_build_object('ops', (SELECT id FROM ao.mcp_servers WHERE name='deputy_tools')),
            'install proof: the owner lists deputy_tools',(SELECT id FROM ao.actors WHERE name='system') FROM cur RETURNING id, env_id)
      UPDATE ao.envs SET current_version_id=nv.id FROM nv WHERE ao.envs.id=nv.env_id" -d "$DB" >/dev/null \
  && pgsu "UPDATE ao.projects SET mcp_slots = mcp_slots || jsonb_build_object('ops', (SELECT id FROM ao.mcp_servers WHERE name='deputy_tools')) WHERE kind='system'" -d "$DB" >/dev/null \
  && pass "env $SYSENV lists deputy_tools in a new version, and the system project's slot ops names it" || fail "env and slot naming deputy_tools"
ORIGIN=/srv/ao_$SRC_N/proof-skills-origin.git; rm -rf "$ORIGIN"; install -d -o "$APP_U" -g "$APP_U" "$ORIGIN"
SKC=$(cd / && sudo -u "$APP_U" git clone -q --bare --no-hardlinks "$APP_HOME/skills/skills.git" "$ORIGIN" && chmod -R a+rX "$ORIGIN" && sudo -u "$APP_U" git --git-dir="$ORIGIN" rev-parse refs/heads/main) \
  && pgsu "INSERT INTO ao.settings(key, value, updated_by) VALUES ('skills_repo', to_jsonb('file://$ORIGIN'::text), (SELECT id FROM ao.actors WHERE name='system'))
      ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_by=excluded.updated_by, updated_at=now()" -d "$DB" >/dev/null \
  && pass "skills repository pushed to the origin $ORIGIN (main $SKC), setting skills_repo names it" || fail "skills origin"

echo "== 2. from $SRC_N: export, snapshot, seal key, memory"
export_of "$SRC_N" "$W/export"; n=$(find "$W/export" -type f | wc -l); [ "$n" -gt 10 ] && pass "export: $n files" || fail "export: $n files"
grep -q '"ci_stale_hours": "7"' "$W/export/settings.json" && pass "the export holds the saved setting" || fail "setting not in the export"
[ "$(jq -r '.repo + " " + .commit' "$W/export/skills.json" 2>/dev/null)" = "file://$ORIGIN ${SKC:-none}" ] && pass "skills.json names the origin and the commit" || fail "skills.json: $(cat "$W/export/skills.json" 2>/dev/null)"
grep -q '"deputy_tools"' "$W/export/envs/$SYSENV.json" && grep -q '"ops": "deputy_tools"' "$W/export/projects/"*/settings.json && [ ! -e "$W/export/mcp/deputy_tools.json" ] \
  && pass "the export names deputy_tools in envs/$SYSENV.json and a slot, and does not hold the server (install state)" || fail "deputy_tools references or server in the export"
names "$SRC_N"
tok=$(jq -Rn --rawfile r "$BAO_ROOT/backup-role-id" --rawfile s "$BAO_ROOT/backup-secret-id" '{role_id:($r|rtrimstr("\n")),secret_id:($s|rtrimstr("\n"))}' | BAO_ADDR=$BAO_ADDR bao write -field=token auth/approle/login -)
BAO_TOKEN=$tok BAO_ADDR=$BAO_ADDR bao operator raft snapshot save "$W/src.snap" && pass "raft snapshot of $SRC_N's vault ($(stat -c %s "$W/src.snap") bytes, backup AppRole)" || fail "snapshot"; unset tok
systemd-creds decrypt --name=static-key "$CRED" "$W/src-seal.key" && [ "$(stat -c %s "$W/src-seal.key")" = 32 ] && pass "$SRC_N's seal key: 32 bytes, a root-only file (not shown)" || fail "seal key"
rsync -a "$HMS_DIR/memory/" "$W/wiki/" && pass "memory home copied ($(find "$W/wiki" -path '*/.git' -prune -o -type f -print | wc -l) files)" || fail "memory copy"

echo "== 3. ops/install.sh --instance $DST_N --restore"
bash "$REL/ops/install.sh" --instance "$DST_N" ${PORT:+--port $PORT} --restore "$W/export" "$W/src.snap" "$W/src-seal.key" --bao-admin "$SRC_ADMIN" --wiki "$W/wiki" > "$W/install-1.log" 2>&1
r=$?; grep -E '^(RESULT|install:|bao:|memory install:|deploy: ok|config import|seed:)' "$W/install-1.log" | sed 's/^/   /'
[ $r = 0 ] && pass "install --restore exit 0" || { fail "install --restore exit $r"; tail -n 25 "$W/install-1.log"; }

echo "== 4. $DST_N holds what $SRC_N held"
export_of "$DST_N" "$W/export2"
if diff -r "$W/export" "$W/export2" >"$W/export.diff"; then pass "the exports are byte-identical ($(cd "$W/export" && find . -type f | sort | xargs sha256sum | sha256sum | cut -c1-16) both)"
else fail "the exports differ:"; head -n 30 "$W/export.diff"; fi
names "$DST_N"
h=$(cd / && sudo -u "$APP_U" git --git-dir="$APP_HOME/skills/skills.git" rev-parse refs/heads/main 2>&1)
[ "$h" = "${SKC:-none}" ] && pass "$DST_N's skills repository is restored: main at $h" || fail "$DST_N's skills main is $h, not ${SKC:-none}"
got=$(BAO_TOKEN=$(bao_admin) BAO_ADDR=$BAO_ADDR bao kv get -mount=agent_orchestrator -field=value services/install-proof 2>/dev/null | tr -d '\n' | sha256sum | cut -d' ' -f1)
[ "$got" = "$(cat "$W/secret.sha256")" ] && pass "the test secret reads back from $DST_N's vault with the same sha256" || fail "test secret differs or missing"
echo "   $DST_N vault: $(curl -s "$BAO_ADDR/v1/sys/seal-status" | jq -c '{sealed,initialized,type}')"
echo "   $DST_N healthz: $(curl -s -m 5 "http://127.0.0.1:$APP_PORT/healthz" | jq -c '{ok,revision}')"
a=$(cd "$W/wiki" && find . -path ./.git -prune -o -type f -print | sort | xargs sha256sum | sha256sum); b=$(cd "$HMS_DIR/memory" && find . -path ./.git -prune -o -type f -print | sort | xargs sha256sum | sha256sum)
[ "$a" = "$b" ] && pass "the memory files of $DST_N equal the copy of $SRC_N's" || fail "memory files differ"
for i in "$SRC_N" "$DST_N"; do names "$i"; u=$(pgsu "SELECT url FROM ao.mcp_servers WHERE name='deputy_tools'" -d "$DB")
  [ "$u" = "http://127.0.0.1:$DEPUTY_PORT/mcp" ] && pass "$i's deputy_tools is at its own port: $u" || fail "$i's deputy_tools is at $u, not port $DEPUTY_PORT"; done

echo "== 5. a second run of the same command changes nothing"
fp() { names "$DST_N"; { sha256sum $ETC/* /etc/systemd/system/$U_APP.service /etc/systemd/system/$U_BRK.service /etc/systemd/system/$U_HMS.service /etc/systemd/system/$U_BAO.service /etc/systemd/system/$U_NTFY.service 2>/dev/null
  for u in $U_APP $U_BRK $U_HMS $U_BAO $U_NTFY $PG_UNIT; do echo "$u $(systemctl show -p MainPID --value $u)"; done; } | sha256sum | cut -c1-16; }
f1=$(fp)
bash "$REL/ops/install.sh" --instance "$DST_N" --restore "$W/export" "$W/src.snap" "$W/src-seal.key" --bao-admin "$SRC_ADMIN" --wiki "$W/wiki" > "$W/install-2.log" 2>&1; r=$?
grep -E '^RESULT (deploy|bao|hms_restarted|squid_unit|postgres_restarted)' "$W/install-2.log" | sed 's/^/   /'
f2=$(fp); [ $r = 0 ] && [ "$f1" = "$f2" ] && pass "second run: exit 0, files and service PIDs unchanged ($f1)" || fail "second run: exit $r, fingerprint $f1 -> $f2"
shred -u "$W/src-seal.key" 2>/dev/null || rm -f "$W/src-seal.key"; [ ! -e "$W/src-seal.key" ] && pass "the seal key copy is removed"
[ $rc = 0 ] && echo "ITEM RESULT: ALL PASS" || echo "ITEM RESULT: FAIL"; exit $rc
