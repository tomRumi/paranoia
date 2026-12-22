#!/usr/bin/env bash
# M6.3 web half, run as ao_ci by ci/box/M6.3.sh (the root half; not an item of its own): the project's real connector, through the broker running as ao_broker, on the CI instance.
# STATE: NOT PROVEN (slices/6-state.md, M6.3 step 3). The instance is M6.2's (ci/prod/m3lib.sh; the broker is the root half's, M3_BROKER_HAND: it must also serve the Live check's walled run, which has
# not been tried with a broker running as ao_broker). The project, connector, secret names and vault paths are the owner's real ones (the owner's config imported, M3_OWNER=all); only the project's workflow is
# M6.2's CI-only publish workflow (ci/pw/publish-ci.json: R14 wants a Live check after every publish, so a model run is part of it, the scripted model of M6.2).
# A card goes: placed in Publish -> the engine takes the restore point (a real snapshot) and files the approval in the Inbox -> a draft is built and tagged with the card key (as the engineer
# would, after the point) -> the CI owner approves in the Inbox (POST /inbox/<id>/gate, the route of the Approve button) -> the engine calls publish -> the owner's Restore (POST /cards/<key>/restore).
# At each stage: GET hash of the touched page, `ao sitehealth`, effect_check by the publish key (asked of the connector through the broker). The effects table says how long each real call took.
# Needs in the environment (from the root half): SLUG, HAND, the project's secrets by their env names, OUTSIDE_ENV's variables (the owner's projects/<slug>/outside.sh), AO_CONFIG_DIR.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
: "${SLUG:?}" "${HAND:?}"
DB=ao_ci_m63; PORT=8436; RD=/srv/ao_ci/data/m63; INST=ao-ci-m63; NETFIRST=211; NETLAST=220; IN=/srv/ao_ci/data/m63-in; PROJECT=$SLUG
[ -n "$OWNER_CFG" ] || { echo "the web half needs the owner's config: $NO_OWNER_CFG"; exit 2; }
PJ=$OWNER_CFG/projects/$SLUG
SITE=$(jq -r '.connector_config.site_url | rtrimstr("/")' $PJ/settings.json)
. $PJ/outside.sh; outside_env   # how this project's site is reached beyond the connector (the project's own file)
PAGE=/ao-m63-ci-proof/; MARK="ao-m63-ci-marker-$(date +%s)"
rm -rf $IN; mkdir -p $IN; cp -R seed $IN/seed
cp ci/pw/publish-ci-visitor.json $IN/seed/graphs/publish-ci.json   # M6.2's CI-only publish workflow (owner gate, connector, Live check, condition), the Live check with the browser: a pass on a site needs the visitor evidence (pkg/visitor)
SITEHOST=${SITE#*//}; SITEHOST=${SITEHOST%%/*}; export M3_EGRESS_JSON="[{\"host\":\"llm.wall.test\",\"allowed_in\":\"both\"},{\"host\":\"$SITEHOST\",\"allowed_in\":\"both\"}]"   # the Live check's run may look at the site (and at nothing else)
export AO_SECCOMP_BROWSER=/srv/ao_ci/data/seccomp-browser-m63.json   # the browser environment's profile (the app reads it from here; `ao admin seccomp-browser` writes it)
export M3_BROKER_HAND=$HAND M3_ADMIN_SOCK=$HAND/b.sock M3_SEED_DIR=$IN/seed M3_OWNER=all
. ci/prod/m3lib.sh; trap 'm3_cleanup' EXIT
m3_boot
q "update ao.agent_versions set provider_id=(select id from ao.providers where name='fake-llm'), model='fake-model', harness_name='pi' where id in (select current_version_id from ao.agents where name='tester')" >/dev/null; llm visitor ok "$SITE|$PAGE|$MARK" >/dev/null   # the Live check: Pi against the scripted model, scripted to look: GET the touched page, GET the site's assets, pass only if the page is 200 with the marker
# The Live check's browser: m3_boot gives every environment the plain CI image, which carries no browser, so the run would have no browser tools and the visitor rule could never be met (the cause of the
# "ended without a typed result" of 0a18008). Record the real browser image as the environment of the project $SLUG (as ci/real/M3real.sh does: a project owns one environment), let it reach the model stand-in and the site only.
bin/ao admin seccomp-browser >/dev/null && bin/ao admin env-image $SLUG localhost/ao-tools-browser:1 >/dev/null && pass "the browser image is recorded as the environment of $SLUG (tools and browser flag from its labels)" || { fail "browser image"; finish; }
q "update ao.env_versions set egress='$M3_EGRESS_JSON' where id=(select current_version_id from ao.envs where name='$SLUG')" >/dev/null
q "$(slots_sql "p.slug='$SLUG'" "slots||jsonb_build_object('playwright',(select id from ao.mcp_servers where name='playwright'))")" >/dev/null
[ "$(q "select tools::text from ao.env_versions where id=(select current_version_id from ao.envs where name='$SLUG')")" = '["playwright"]' ] && pass "the environment of $SLUG carries the playwright server" || { fail "browser env tools"; finish; }
q "WITH t AS (SELECT v.* FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='publish-ci'), o AS (SELECT w.id FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id AND w.project_id=p.id WHERE p.slug='$SLUG'), n AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by,template_version_id) SELECT o.id,(SELECT max(version)+1 FROM ao.workflow_versions WHERE workflow_id=o.id),t.graph,t.graph_sha256,'from template publish-ci (CI)',t.created_by,t.id FROM t, o RETURNING id, workflow_id) UPDATE ao.workflows w SET current_version_id=n.id FROM n WHERE w.id=n.workflow_id" >/dev/null && pass "$SLUG (seed: its connector, config, secret names) runs the CI publish workflow (its own workflow updated from the template publish-ci)" || { fail "workflow swap"; finish; }
grep -qv '^0$' < <(q "select count(*) from ao.secret_refs") && pass "the seeded secret_refs point at the vault entries of the project" || fail "no secret_refs"

hashof() { curl -s -m 40 -A 'm63-ci/1' -o $RD/page.body -w '%{http_code} ' $SITE$PAGE; sha256sum $RD/page.body | cut -c1-16; }
health() { bin/ao sitehealth $SITE/ 2>&1 | tail -n 1; }
bcall() { curl -s -m ${CX_MAX:-200} --unix-socket $HAND/b.sock -d "$3" http://b/connector/$1/$2; }
effect() { bcall $SLUG effect_check "{\"key\":\"$1\"}" | python3 -c "import json,sys;print(json.load(sys.stdin)['state'])"; }
stage() { # name expect_status(200|404) same|diff(hash against the start) publish_key expect_effect
  local h s hl eff; h=$(hashof); s=${h% *}; hl=$(health); eff=$(effect "$4"); echo "      [$1] public GET $PAGE: $h; sitehealth: $hl; effect_check: $eff"
  [ "$s" = "$2" ] || return 1
  if [ "$3" = same ]; then [ "${h#* }" = "${H0#* }" ] || return 1; else [ "${h#* }" != "${H0#* }" ] || return 1; fi
  case $hl in "SITE HEALTH OK"*) ;; *) return 1;; esac; [ "$eff" = "$5" ]
}

H0=$(hashof); echo "      before everything: public GET $PAGE: $H0; sitehealth: $(health)"
[ "${H0% *}" = 404 ] && [ "$(health | cut -c1-14)" = 'SITE HEALTH OK' ] && pass "start: the page does not exist for a visitor and the site is GREEN" || { fail "start state (page exists or site not green)"; finish; }
LEFT=$(outside_remove_leftovers)
[ "$LEFT" = 0 ] && pass "no leftover draft of an earlier run on the site" || echo "      note: $LEFT leftover post(s) of an earlier run (slug ao-m63-ci-proof*) were deleted before the start"
F0=$(outside_fingerprint); echo "      fingerprint of the whole site before: ${F0:0:16}"
KEY=$(newcard "M6.3 publish through the broker $(date +%s)"); [ -n "$KEY" ] && pass "card $KEY created in $SLUG" || { fail "card"; finish; }
UID_=$(q "select uid from ao.cards where id=$(cardid $KEY)"); PL=$(q "select placement_seq from ao.cards where id=$(cardid $KEY)")
echo "== the card is placed in Publish: the engine takes the restore point through the broker (a real snapshot of the site)"
t0=$(date +%s); [ "$(place $KEY publish)" -lt 400 ] && pass "$KEY placed in Publish by the owner" || { fail "place"; finish; }
for i in $(seq 1 200); do [ -n "$(q "select id from ao.inbox_items where status='open' and kind='approval' and card_id=$(cardid $KEY)")" ] && break; sleep 2; done
ITEM=$(q "select id from ao.inbox_items where status='open' and kind='approval' and card_id=$(cardid $KEY) order by id desc limit 1")
[ -n "$ITEM" ] && pass "the approval is in the Inbox (item $ITEM) after $(( $(date +%s)-t0 )) s; the restore point was taken first" || { fail "no approval in the Inbox"; q "select state, state_detail, last_error from ao.cards where id=$(cardid $KEY)"; finish; }
RP=$(q "select output->>'id' from ao.effects where kind='restore_point' and status='done' and card_id=$(cardid $KEY) order by started_at limit 1")
[ -n "$RP" ] && pass "restore point $RP: effect done, verified=$(q "select output->>'verified' from ao.effects where kind='restore_point' and card_id=$(cardid $KEY) order by started_at limit 1")" || fail "no restore point effect"
echo "== the engineer's draft, built after the point and tagged with the card key"
PID=$(outside_make_draft "$KEY" "$MARK")
[ -n "$PID" ] && [ "$PID" != null ] && pass "draft page $PID tagged ao_publish_card=$KEY" || fail "draft not created: $PID"
GS=$(q "select gate_seq from ao.cards where id=$(cardid $KEY)"); PKEY="card:$UID_:p$PL:n4:g0:v$GS:publish"
echo "== stage 1: before the approval"
stage before 404 same "$PKEY" not_applied && pass "BEFORE APPROVAL: the draft changes nothing a visitor can fetch (GET hash = start), sitehealth GREEN, effect_check not_applied" || fail "before approval"
echo "== the CI owner approves in the Inbox; the engine calls publish through the broker"
t1=$(date +%s); [ "$(post -d "action=approve&cmd=m63-appr-$RANDOM" $BASE/inbox/$ITEM/gate)" -lt 400 ] && pass "owner approved item $ITEM" || fail "approve"
until_s $KEY done 400 && pass "$KEY is Done after $(( $(date +%s)-t1 )) s" || { fail "card not Done: $(state $KEY) $(detail $KEY)"; q "select last_error from ao.cards where id=$(cardid $KEY)"; q "select * from ao.runs where card_id=$(cardid $KEY) order by id desc limit 2" | cut -c1-400; tail -n 15 $RD/serve.log | cut -c1-300; tail -n 8 /tmp/m63-broker.log | cut -c1-300; }
q "select r.status||': '||left(replace(r.result::text, chr(10), ' / '),600) from ao.runs r where r.card_id=$(cardid $KEY) order by r.id" 2>&1 | sed 's/^/      live check run: /'
# the tester's own browser evidence: two stored screenshots (real images) of the Live check run, and the card page shows them to the owner
NSHOT=$(q "select count(*) from ao.evidence e join ao.artifacts a on a.id=e.artifact_id where e.card_id=$(cardid $KEY) and e.kind='screenshot' and a.mime like 'image/%' and a.size_bytes>0")
SHA=$(q "select string_agg(a.sha256, ' ') from ao.evidence e join ao.artifacts a on a.id=e.artifact_id where e.card_id=$(cardid $KEY) and e.kind='screenshot'")
[ "${NSHOT:-0}" -ge 2 ] && pass "the Live check stored $NSHOT screenshots (375 px and desktop) as images" || fail "stored screenshots: ${NSHOT:-0}"
CARDPAGE=$(get /card/$KEY); n=0; for h in $SHA; do grep -q "$h" < <(echo "$CARDPAGE") && n=$((n+1)); done
[ "$n" -ge 2 ] && pass "the card page shows the $n screenshots" || fail "the card page shows $n of the screenshots"
AK=$(q "select key from ao.effects where kind='publish' and card_id=$(cardid $KEY) order by started_at desc limit 1")
[ "$AK" = "$PKEY" ] && pass "the publish key is the one predicted before the approval" || echo "      note: predicted key $PKEY, the engine's $AK"
echo "== stage 2: after the publish"
for i in 1 2 3 4 5 6; do h=$(hashof); [ "${h% *}" = 200 ] && break; sleep 3; done
stage published 200 diff "${AK:-$PKEY}" applied && grep -q "$MARK" $RD/page.body && pass "AFTER PUBLISH: the public GET shows the change (200, new hash, the marker), sitehealth GREEN, effect_check applied" || fail "after publish"
echo "== the owner's Restore (the point at the gate)"
t2=$(date +%s); [ "$(post -d "point=gate&cmd=m63-rest-$RANDOM" $BASE/cards/$KEY/restore)" -lt 400 ] && pass "owner asked Restore of the point at the gate" || fail "restore post"
for i in $(seq 1 200); do d=$(detail $KEY); echo "$d" | grep -q 'Restored to restore point' && break; sleep 2; done
echo "      card: $(state $KEY): $(detail $KEY | cut -c1-160) ($(( $(date +%s)-t2 )) s)"
echo "== stage 3: after the restore"
for i in 1 2 3 4 5 6; do h=$(hashof); [ "${h% *}" = 404 ] && break; sleep 3; done
stage restored 404 same "${AK:-$PKEY}" not_applied && pass "AFTER RESTORE: the public GET hash is the start state (404, same hash), sitehealth GREEN, effect_check not_applied" || fail "after restore"
F1=$(outside_fingerprint)
[ "$F1" = "$F0" ] && pass "the fingerprint of the whole site equals the one from before (${F1:0:16})" || fail "fingerprint before ${F0:0:16} after ${F1:0:16}"
echo "== how long the real calls took, engine to broker to connector (ao.effects started_at to ended_at)"
q "select kind||' '||status||' '||round(extract(epoch from ended_at-started_at)::numeric,1)||' s' from ao.effects where card_id=$(cardid $KEY) order by started_at" | sed 's/^/      /'
q "select action||' '||summary from ao.history where kind='secret' order by id" | sort | uniq -c | sed 's/^/      /' | head -n 6
q "select 'engine decisions: '||count(*)||'; blocked: '||count(*) filter (where state='blocked') from ao.cards where id=$(cardid $KEY)" | sed 's/^/      /'
echo "== the snapshots this run took are deleted; the site is as it was"
for n in $(outside_snapshots); do outside_delete_snapshot $n; done
[ -z "$(outside_snapshots)" ] && pass "no ao- snapshot is left on the site" || fail "snapshots left"
H9=$(hashof); [ "$H9" = "$H0" ] && [ "$(health | cut -c1-14)" = 'SITE HEALTH OK' ] && pass "the site left GREEN and in its before state (GET $H9)" || fail "final state"
finish
