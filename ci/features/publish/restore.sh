#!/usr/bin/env bash
# M6.2 Restore points, one publish never two (backlog Slice 6; design 4.6). Built so far (part 1 and the engine half of part 2; the web half is the plan in factory-app-run/slices/6-state.md):
#   - restore point max-age refresh before the publish, the connector's `check` before every restore point (readiness row connector_check), the `unknown` publish and the failed Live check
#     as engine Decisions with buttons (mark done / publish again with a NEW key; restore / keep), invariant: no second publish key without the owner's publish-again
#   - the window of design 4.6 under faults: the engine cut off between an outside call and the commit that records it (hook after_call), the answer of a call lost after the work
#     was done, the engine replaced, the connector unable to say (unknown): one publish and one restore point per key, counted by the fake connector's own per-key counters
#   - outside keys carry cards.uid and no database id
#   - no factory tool lets an agent publish or restore
#   - the web half in a real browser (chromium, firefox, webkit; ci/pw/t_m62.js): the Inbox buttons of the two Decisions clicked through, and the owner's Restore button with its confirm,
#     owner only (a member sees none and a raw POST is 403). M62_NO_WEB=1 skips the browsers, M62_ONLY_WEB=1 skips the Go tests; BROWSERS=chromium runs one.
# The engine's own publish step is the rule (pkg/engine/connector.go connectorTick); EG's mutants (publish-without-effect-check, unknown-publish-state-publishes-again,
# publish-done-without-recording, restore-point-not-verified) break it and its stages run these tests.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null 2>&1
# the window, factory-tool and Restore-button tests are Go tests that fast runs (go test ./...): not run again here (M62_ONLY_WEB is gone with them)
# ---- the web half: the CI instance of slice 3 (walled runs of Pi against the scripted model, the real broker) with a CI-only publish workflow (ci/pw/publish-ci.json: owner gate, connector,
# Live check, condition) and the fake connector, in three real browsers. Each browser gets a fresh database and a fresh engine.
if [ -z "${M62_NO_WEB:-}" ]; then
DB=ao_ci_m62; PORT=8426; RD=/srv/ao_ci/data/m62; INST=ao-ci-m62; NETFIRST=201; NETLAST=210; PWOUT=/srv/ao_ci/data/pwout; IN=/srv/ao_ci/data/m62-in   # IN: what the boot must not delete (it empties $RD)
M3_BROKER_ENV="AO_CONNECTOR_DIR=$IN/connectors AO_CONNECTOR_UID=$(id -u) AO_CONNECTOR_WORK=$RD/cw"; M3_SEED_DIR=$IN/seed; export M3_BROKER_ENV M3_SEED_DIR PW_TIMEOUT=1500
. ci/prod/m3lib.sh; trap 'kill $(cat $RD/driver.pid 2>/dev/null) 2>/dev/null; m3_cleanup' EXIT
# what the browser suite asks of this script (ci/pw/t_m62.js, ask()): the state no page can set. One line in m62.req, the answer in m62.out, m62.done when finished.
m62_id() { q "select c.id from ao.cards c join ao.projects p on p.id=c.project_id where p.slug='pub' and c.no=${1##*-}"; }
m62_driver() {
  while :; do
    [ -f $PWOUT/m62.req ] || { sleep 0.2; continue; }
    line=$(cat $PWOUT/m62.req); rm -f $PWOUT/m62.req; set -- $line; st=$RD/cw/pub/state; : > $PWOUT/m62.out
    case $1 in
      mode) q "UPDATE ao.projects SET connector_config=jsonb_build_object('state_dir','$st','mode','$2') WHERE slug='pub'" >/dev/null;;
      llm) if [ "$2" = fail ]; then llm submit ok fail; else llm submit; fi >/dev/null;;
      state) q "select state from ao.cards where id=$(m62_id $2)" > $PWOUT/m62.out;;
      published) uid=$(q "select uid from ao.cards where id=$(m62_id $2)"); { grep -l "$uid" $st/pub-* 2>/dev/null || true; } | wc -l | tr -d ' ' > $PWOUT/m62.out;;
      restored) n=0; for id in $(q "select output->>'id' from ao.effects where kind='restore_point' and status='done' and card_id=$(m62_id $2)"); do [ -f $st/restored-$id ] && n=$((n+1)); done; echo $n > $PWOUT/m62.out;;
      startpoint) id=$(m62_id $2); uid=$(q "select uid from ao.cards where id=$id"); pl=$(q "select placement_seq from ao.cards where id=$id"); key="restore:pub:card:$uid:p$pl:n8"; rid="rp-seedstart$id"   # the point before Implement, as an rw step would have left it (this workflow has none)
        mkdir -p $st; echo "$key" > $st/id-$rid
        q "INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id,output,started_at,ended_at) SELECT '$key','restore_point','verify_first','done',project_id,id,'{\"id\":\"$rid\",\"size_bytes\":1024,\"verified\":true}',now()-interval '30 minutes',now()-interval '30 minutes' FROM ao.cards WHERE id=$id" >/dev/null;;
      history) q "select action||' '||summary from ao.history where card_id=$(m62_id $2) order by id" > $PWOUT/m62.out;;
    esac
    touch $PWOUT/m62.done
  done
}
mkdir -p $PWOUT
expect_ok "pinned Playwright stack is up" ci/stack need playwright
for BR in ${BROWSERS:-chromium firefox webkit}; do
  export BROWSER=$BR; echo "== browser $BR"
  kill $(cat $RD/driver.pid 2>/dev/null) 2>/dev/null; m3_cleanup
  rm -rf $IN $PWOUT/m62.*; mkdir -p $IN/connectors/fake
  cp -R seed $IN/seed; cp ci/pw/publish-ci.json $IN/seed/graphs/publish-ci.json
  cp seed/connectors/fake/connector $IN/connectors/fake/connector; chmod 755 $IN $IN/connectors $IN/connectors/fake $IN/connectors/fake/connector
  m3_boot
  # a project made from the CI workflow template, with the fake connector. (A seeded project is bound to its workflow at seeding, before it can have a connector: so it is made here, as the GUI does.)
  # (the env's current version is set in a second statement: an UPDATE cannot see a row its own statement's CTE inserted)
  q "INSERT INTO ao.projects(slug,prefix,kind,description,goals,workflow_id,wip_limit,max_agents,review_rounds,connector,connector_config,evidence) SELECT 'pub','PUB','software','CI project with a publish workflow','Publish through the fake connector.',(SELECT id FROM ao.workflows WHERE slug='publish-ci'),5,2,3,'fake','{\"state_dir\":\"$RD/cw/pub/state\"}',evidence FROM ao.projects WHERE slug='demo'; INSERT INTO ao.workflows(slug,name,kind,project_id) SELECT 'project-pub',name,'project',(SELECT id FROM ao.projects WHERE slug='pub') FROM ao.workflows WHERE slug='publish-ci'; INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by,template_version_id) SELECT (SELECT id FROM ao.workflows WHERE slug='project-pub'),1,v.graph,v.graph_sha256,'copied from template publish-ci v'||v.version,v.created_by,v.id FROM ao.workflows t JOIN ao.workflow_versions v ON v.id=t.current_version_id WHERE t.slug='publish-ci'; UPDATE ao.workflows w SET current_version_id=(SELECT max(id) FROM ao.workflow_versions WHERE workflow_id=w.id) WHERE w.slug='project-pub'; UPDATE ao.projects SET workflow_id=(SELECT id FROM ao.workflows WHERE slug='project-pub') WHERE slug='pub'; WITH e AS (INSERT INTO ao.envs(name,description,kind,project_id) SELECT 'pub','The environment of the project pub.','project',id FROM ao.projects WHERE slug='pub' RETURNING id), v AS (INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,tools,mcp_server_ids,egress,secrets,memory,cpus,pids,shm,state_max_mb,browser,allow_dangerous,note,created_by) SELECT e.id,1,s.image_ref,s.image_digest,s.tools,s.mcp_server_ids,s.egress,s.secrets,s.memory,s.cpus,s.pids,s.shm,s.state_max_mb,s.browser,s.allow_dangerous,'copied from demo',s.created_by FROM e, ao.env_versions s WHERE s.id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo')) RETURNING id, env_id) SELECT 1; UPDATE ao.envs SET current_version_id=(SELECT max(id) FROM ao.env_versions WHERE env_id=envs.id) WHERE name='pub'" >/dev/null && pass "project pub: its own copy of the CI publish workflow (one transaction with its environment: a project points only at its own workflow and has its env, migration 0705), the fake connector" || fail "project pub"
  # (in the statement above, the same transaction) its own environment, a copy of the current version of demo's (a project owns one environment; ao.envs.kind 'project')
  q "update ao.agent_versions set provider_id=(select id from ao.providers where name='fake-llm'), model='fake-model', harness_name='pi' where id in (select current_version_id from ao.agents where name in ('tester'))" >/dev/null
  llm submit >/dev/null
  export MEMBER_LOGIN=member1 MEMBER_PASSWORD="$(openssl rand -base64 24)"
  printf '%s\n' "$MEMBER_PASSWORD" | bin/ao admin set-password member1 --role member >/dev/null 2>&1 && pass "member login created on stdin" || fail "set-password member1"
  m62_driver & echo $! > $RD/driver.pid
  ci/pw/run.sh t_m62.js 2>&1 | tee /srv/ao_ci/data/out-m62-pw-$BR.log | sed 's/^/      /'
  grep -q 'ITEM RESULT: ALL PASS' /srv/ao_ci/data/out-m62-pw-$BR.log && pass "$BR: Playwright t_m62.js: the two Decisions' buttons and the owner's Restore button, as owner and as member" || fail "$BR: Playwright t_m62.js"
  secret_in "$PASSWORD" -q $RD/serve.log && fail "$BR: password in the server log" || pass "$BR: password not in the server log"
done
fi

finish
