#!/usr/bin/env bash
# M6.3 root half, as root on the box (ci/box/run.sh M6.3): the guinea pig's real connector end to end on the CI instance. Generic: the connector is the one of the owner's config
# (AO_CONFIG_DIR, a checkout of the config repository: connectors/<name>/), the project the owner's project that names it.
#   1. the connector is installed root-owned by ops/install-connectors.sh and run as ao_broker through the broker's /connector route (ci/box/connector-lib.sh, the same functions as M6.1), the
#      secrets read by that broker from the CI vault (the AppRole of ao_broker; names from the project's connector_config.secrets and mcp.json, values never shown)
#   2. the item's live read-only contract part (ci/features/publish/project-connectors.sh) runs with those secrets; there it prints NOT RUN no longer
#   3. (only with the argument `web`, unfinished) a card in that project goes through the publish gate on the CI instance (ci/box/M6.3-web.sh: restore point, owner approves in the Inbox, engine publishes, owner's Restore; GET hash of the
#      touched page, sitehealth and effect_check by key at each stage)
#   4. how long the real calls took, engine to broker to connector (printed by the web half from ao.effects), against the project's one limit (timeout_seconds in connector_config, pkg/connlimit), from which the broker's and the engine's bounds derive; and the engine's
# The CI instance's own state is scratch (database ao_ci_m63, port 8436); the owner's instance (8310) is not touched. The only outside system written is the project's site, left as it was.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; . $REL/ci/box/connector-lib.sh
exec > >(tee /tmp/m63-box.log) 2>&1
OUT=/srv/ao_ci/data/out/M6.3; RO=$(mktemp -d /tmp/m63-out.XXXXXX)   # root's own output goes to RO, and the CI user copies it to OUT at the end (root writes nothing in that user's tree)
export PGSOCK=/srv/ao_ci/data/pgsock; DB=ao_ci_m63; HAND=/srv/ao_ci/data/m63-hand; BASEDIR=/srv/ao_broker/m63; CD=$BASEDIR/connectors; WORK=$BASEDIR/work; BIN=/srv/ao_broker/bin/ao-m63
cleanup() {
  pkill -u ao_broker -x ao-m63 2>/dev/null; sleep 0.5; as ao_ci setfacl -x u:ao_broker /srv/ao_ci 2>/dev/null
  rm -rf ${BASEDIR:?} $BIN; as ao_ci rm -rf $HAND /srv/ao_ci/data/m63-in; as ao_ci psql -h $PGSOCK -U ao_ci -d postgres -qAt -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" >/dev/null 2>&1
}
cleanup; trap 'cleanup; ci_copy $RO $OUT; rm -rf $RO' EXIT

echo "== 0. the owner's project with a connector, its secrets' names and vault places (from the owner's config, a checkout of the config repository; no value shown)"
[ -n "$OWNER_CFG" ] || { echo "NOT RUN  M6.3: $NO_OWNER_CFG"; finish; exit 0; }
CN=$(cd $OWNER_CFG/connectors 2>/dev/null && for d in */; do [ -x "$d/connector" ] && { echo "${d%/}"; break; }; done)   # the folder's name is the connector's
SLUG=$(cd $OWNER_CFG/projects && for d in */; do [ -n "$CN" ] && [ "$(jq -r '.connector // empty' "$d/settings.json" 2>/dev/null)" = "$CN" ] && { echo "${d%/}"; break; }; done)
PJ=$OWNER_CFG/projects/$SLUG; PS=$PJ/settings.json
[ -n "$SLUG" ] && pass "project $SLUG uses the owner's connector $CN" || { fail "no owner project uses a connector of connectors/"; finish; }
SITE=$(jq -r '.connector_config.site_url' $PS)
# env name -> secret_refs name (the project's connector_config) -> vault path + field (secret-refs.json), one line each: ENV MOUNT PATH FIELD
mapfile -t SECRETS < <(python3 - $PS $OWNER_CFG/secret-refs.json <<'E'
import json, sys
ps, refs = json.load(open(sys.argv[1])), {r["name"]: r for r in json.load(open(sys.argv[2]))}
for env, name in ps["connector_config"]["secrets"].items():
    mount, rest = refs[name]["path"].split("/", 1)
    print(env, mount, rest, refs[name]["field"])
E
)
bt=$(role_token broker); [ -n "$bt" ] && pass "AppRole token (ao-broker, read only)" || { fail "approle token"; finish; }
NAMES=""; for l in "${SECRETS[@]}"; do set -- $l; v=$(bao_read "$bt" $2 $3 $4); [ -n "$v" ] && pass "vault $2/$3 field $4 -> $1 (${#v} characters, not shown)" || fail "vault $2/$3 field $4 is empty"
  export "$1=$v"; NAMES="$NAMES,$1"; done; unset bt v; NAMES=${NAMES#,}
SITE=${SITE%/}; PJ=$PJ; . $PJ/outside.sh; outside_env

echo "== 1. build; the connector installed root-owned; the item's live contract part with the secrets"
as ao_ci bash -c "cd $SRC && bash -c 'export PATH=/usr/local/lib/paranoia/go/bin:\$PATH GOFLAGS=-mod=vendor GOPROXY=off CGO_ENABLED=0 GOCACHE=/srv/ao_ci/gocache GOPATH=/srv/ao_ci/gopath; go build -o bin/ ./cmd/...'" >/tmp/m63-build.log 2>&1 && pass "ao built" || { fail "build"; tail -n 5 /tmp/m63-build.log; finish; }
install -d -o root -g ao_broker -m 0750 $BASEDIR; install -d -o ao_broker -g ao_broker -m 0700 $WORK
install -o root -g ao_broker -m 0755 $REL/bin/ao-broker $BIN   # root's build (the release); the CI tree's build above is for the parts that run as ao_ci
cx_install $OWNER_CFG/connectors $CD $CN
runas() { # NAMES-by-environment only; the item under the CI lock as ao_ci
  ( cd / && sudo --preserve-env=$1 -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) HAND=$HAND SLUG=$SLUG AO_CONFIG_DIR=$OWNER_CFG bash -c "cd $SRC && $2" ) 2>&1; }
runas ${NAMES},$OUTSIDE_ENV ci/features/publish/project-connectors.sh | tee $RO/item.log | sed 's/^/   /' | grep -E '^   (PASS|FAIL|NOT RUN|ITEM)'
grep -q '^ITEM RESULT: ALL PASS' $RO/item.log && ! grep -q '^NOT RUN' $RO/item.log && grep -q '^PASS  .*ci/connector-contract on the live site' $RO/item.log && pass "ci/features/publish/project-connectors.sh with the secrets: ALL PASS, the live contract part RAN" || fail "the item with the secrets (see item.log of the evidence)"

echo "== 2. the CI instance (database $DB) is made by the web half; the broker that serves it is ao_broker's, with the vault"
as ao_ci install -d -m 0755 $HAND; as ao_ci setfacl -m u:ao_broker:rwx $HAND; as ao_ci setfacl -m u:ao_broker:--x /srv/ao_ci   # ao_broker may enter the CI directory (the CI Postgres socket is under it) and the socket directory
TO=$(jq -r '.connector_config.timeout_seconds // empty' $PS); [ -n "$TO" ] && pass "the connector's limit is the project's own: ${TO} s (the owner's projects/$SLUG/settings.json connector_config.timeout_seconds)" || fail "no timeout_seconds in the project's connector_config"
WEBMODE=0; case " ${PROOFS:-} " in *" web "*) WEBMODE=1;; esac
if [ $WEBMODE = 1 ]; then   # the CI instance (m3_boot) makes the database; the broker below serves it
  runas ${NAMES},$OUTSIDE_ENV "ci/box/M6.3-web.sh" >$RO/web.log 2>&1 &
  WEB=$!
  for i in $(seq 1 600); do as ao_ci test -f $HAND/db-ready && break; kill -0 $WEB 2>/dev/null || break; sleep 0.5; done
  as ao_ci test -f $HAND/db-ready || { fail "the web half did not reach its database"; tail -n 15 $RO/web.log; finish; }
else   # a scratch database of the CI Postgres restored from the owner's config (the project, its connector config and its secret_refs), then the product's seed
  as ao_ci bash -c "cd $SRC && export AO_CONFIG_DIR=$OWNER_CFG && . ci/lib.sh && ci/stack up pg >/dev/null 2>&1 && ci_db_new $DB >/dev/null && export AO_DSN=\"\$(ci_dsn $DB)\" && owner_import seed all >/dev/null && bin/ao seed --projects-dir ci/fixtures/projects --seed-dir seed --harness-dir harness/fake --contract-ok >/dev/null" && pass "scratch database $DB, migrated, the owner's config imported, seeded" || { fail "scratch database"; finish; }
fi
cx_broker_start $BIN "host=$PGSOCK user=ao_broker dbname=$DB" $HAND/b.sock $CD $WORK /tmp/m63-broker.log AO_BAO_DIR=/srv/ao_broker/approle AO_BAO_ADDR=http://127.0.0.1:8200   # root-ok: the broker (ao_broker) makes the socket in the hand-off directory; root only names it
as ao_ci test -S $HAND/b.sock && pass "the broker runs as ao_broker on the hand-off socket b.sock" || { fail "broker did not start"; tail -n 5 /tmp/m63-broker.log; finish; }
export CX_CALLER=ao_ci CX_MAX=120
out=$(cx_call $HAND/b.sock $SLUG manifest); echo "$out" | grep -q 'HTTP 200' && echo "$out" | grep -q effect_check && pass "manifest through the broker's /connector route" || fail "manifest: $out"   # root-ok: cx_call runs as CX_CALLER=ao_ci
( cx_call $HAND/b.sock $SLUG check '{}' >$RO/check.out ) & CK=$!   # root-ok: cx_call runs as CX_CALLER=ao_ci; the answer goes to root's own RO
for i in $(seq 1 60); do pu=$(ps -eo user:20,args | awk -v c="$CD/$CN/connector" 'index($0,c)>0 && $1!="root"{print $1; exit}'); [ -n "$pu" ] && break; sleep 0.5; done
[ "$pu" = ao_broker ] && pass "the connector $CD/$CN/connector runs as ao_broker (seen in ps while it ran)" || fail "connector process user: '$pu'"
wait $CK; grep -q '"ok": *true' $RO/check.out && grep -q 'HTTP 200' $RO/check.out && pass "check through the broker with the vault's secrets: ok:true on the live site" || { fail "check: $(head -c 300 $RO/check.out)"; }
[ "$(stat -c %U $WORK/$SLUG 2>/dev/null)" = ao_broker ] && pass "its working directory is the broker's own" || fail "work dir"
n=$(as ao_ci psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "select count(*) from ao.history where action='secret.used' and summary like '%connector of $SLUG%'"); [ "${n:-0}" -ge 2 ] && pass "the broker recorded each hand-out of the secrets ($n history rows, names only)" || fail "no secret.used history ($n)"
if [ $WEBMODE = 1 ]; then
  as ao_ci touch $HAND/broker-ready
  echo "== 3. the card through the publish gate (web half output follows)"
  wait $WEB; rc=$?; sed 's/^/   /' $RO/web.log | grep -vE '^   (ITEM RESULT)'
  grep -q '^ITEM RESULT: ALL PASS' $RO/web.log && [ $rc = 0 ] && pass "the web half: ALL PASS (publish gate with the real connector through the broker)" || fail "the web half (exit $rc, web.log of the evidence)"
else
  echo "NOT RUN  3. the card through the publish gate with the real connector (restore point, Inbox approval, publish, Restore; hashes, sitehealth, effect_check; the engine's call limit): ci/box/run.sh M6.3 web - unfinished, see slices/6-state.md (M6.3 step 3)"
fi
echo "== 4. no secret value in any output"
leak=0; for l in "${SECRETS[@]}"; do set -- $l; v=${!1}; grep -q . < <(secret_in "$v" -rl $RO /tmp/m63-box.log /tmp/m63-broker.log 2>/dev/null) && leak=1; done
[ $leak = 0 ] && pass "no secret value of the project in the output, the evidence or the broker log" || fail "a secret value is on disk"
for l in "${SECRETS[@]}"; do set -- $l; unset $1; done
finish
