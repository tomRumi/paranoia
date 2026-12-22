#!/usr/bin/env bash
# M7.5 on the CI box (backlog M7.5, T-UXIDEA; design 4.3 "UX ideas"): an idea a checker has while it checks becomes its own card, linked to the card under test, and never changes the verdict.
#   - the tester's seeded role text names ux_ideas, the field submit_result really has (pkg/broker)
#   - a tester's pass with one idea: the pass is the result, one Backlog card, idle, linked from the card under test, created by the tester's actor, a history row on both cards; a pass with no
#     idea files no card; a refused result files nothing; the same result again files nothing twice; a bug with an idea stays the bug, the idea is filed (pkg/broker)
#     the cards one run files (create_card and ux_ideas) have no per-run cap (fn-must M3); an idea already filed is not filed again (pkg/broker)
#   - the engine: the card under test ends in Done after a pass whose result carries an idea and goes back to Build after a bug with one (ci/engine/gate)
#   - both card pages show the link (web/screens/work)
#   - grader: the same tests with ux_ideas removed from the tester's seed text, and from the tool, turn RED (scratch copies)
#   - end to end (T-UXIDEA): the app as deployed (ao serve with AO_WALLS=1, its broker, the wall stack) runs a card of the check project through Refinement, Build and QA with the fake
#     harness (the M2.5 flow, ci/pw/t_m25.js, owner gates clicked); the tester's run says pass with one UX idea. The card under test ends in Done, and one card is in the Backlog, idle,
#     linked from it, created by the tester, never run
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null 2>&1
declare -a want=(
 "./pkg/broker TestTheTesterIsToldToFileUxIdeasThroughTheToolsField"
 "./pkg/broker TestAUxIdeaInATestersResultBecomesALinkedBacklogCard"
 "./pkg/broker TestAUxIdeaBesideABugIsFiledAndTheBugStaysTheResult"
 "./pkg/broker TestTheCardsARunFilesAreNotCappedAndAnIdeaIsFiledOnce"
 "./pkg/broker TestASubtaskIsACardWithAParentInTheOrderItWasMade"
 "./ci/engine/gate TestAUxIdeaDoesNotChangeWhereTheCardUnderTestGoes"
 "./web/screens/work TestBothCardPagesShowTheLinkOfAFiledCard"
)
for pkg in $(printf '%s\n' "${want[@]}" | awk '{print $1}' | sort -u); do
  names=$(printf '%s\n' "${want[@]}" | awk -v p="$pkg" '$1==p{print $2}' | paste -sd'|' -)
  out=$(go test -v -run "^($names)\$" "$pkg" 2>&1); echo "$out" | grep -E '^(--- |ok|FAIL)' | sed 's/^/      /'
  for n in $(printf '%s\n' "${want[@]}" | awk -v p="$pkg" '$1==p{print $2}'); do
    echo "$out" | grep -q -- "--- PASS: $n " && pass "$pkg $n" || { fail "$pkg $n did not pass or did not run"; echo "$out" | grep -vE '^(=== |--- PASS|PASS|ok)' | tail -n 10; }
  done
done
expect_ok "role-lint: no angle-bracket tag in a seed text" ci/role-lint.sh
# grader: a scratch copy of the tree with ux_ideas taken out; the named test must FAIL there (a test that cannot fail proves nothing)
grade() { # label, sed expression, file, package, test
  local label=$1 expr=$2 file=$3 pkg=$4 test=$5 d; d=$(mktemp -d /srv/ao_ci/data/m75.XXXXXX)
  rsync -a --exclude .git --exclude /bin ./ "$d/"; sed -i "$expr" "$d/$file"
  if grep -q ux_ideas "$d/$file" && [ "$label" = seed ]; then fail "grader $label: the scratch copy still names ux_ideas"; rm -rf "$d"; return; fi
  out=$(cd "$d" && go test -run "^$test\$" "$pkg" 2>&1)
  echo "$out" | grep -q -- "--- FAIL: $test" && pass "grader $label: with ux_ideas removed $test is RED" || { fail "grader $label: with ux_ideas removed $test stays green"; echo "$out" | tail -n 8; }
  rm -rf "$d"
}
grade seed '/ux_ideas/d' seed/agents/tester/instructions.md ./pkg/broker TestTheTesterIsToldToFileUxIdeasThroughTheToolsField
grade tool 's/`json:"ux_ideas,omitempty"`/`json:"-"`/' pkg/broker/result.go ./pkg/broker TestAUxIdeaInATestersResultBecomesALinkedBacklogCard
# end to end: one walled fake run of the tester files the idea, and the card under test reaches Done
DB=ao_ci_m75; PORT=8438; RD=/srv/ao_ci/data/m75; INST=ao-ci-m75; IDEA="M7.5 idea from QA"; export BASE=http://127.0.0.1:$PORT LOGIN=uitest BROWSER=chromium
cleanup() { [ -f $RD/serve.pid ] && kill -TERM $(cat $RD/serve.pid) 2>/dev/null; [ -f $RD/broker.pid ] && kill -TERM $(cat $RD/broker.pid) 2>/dev/null; sleep 2
  podman ps -aq --filter label=ao.instance=$INST | xargs -r podman rm -f -v -t0 >/dev/null 2>&1
  for n in $(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}'); do podman network disconnect $n aoci-wall-squid >/dev/null 2>&1; podman network rm $n >/dev/null 2>&1; done; ci_db_drop $DB; }
trap cleanup EXIT
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... || { fail "build"; finish; exit; }
mkdir -p $RD; rm -rf $RD/*; ci/stack need pg images wall playwright >/dev/null 2>&1
# the harness as seeded: a copy of harness/fake with its script beside it (ao serve's renderer writes no fake.json): the tester's result carries one idea, the other roles' none
mkdir -p $RD/harness; cp -a harness/fake/. $RD/harness/; printf '{"ux_idea":"%s","ux_idea_by":"tester"}\n' "$IDEA" > $RD/harness/fake.json; chmod -R a+rX $RD/harness
expect_ok "fresh CI database" ci_db_new $DB
export AO_DSN="$(ci_dsn $DB)"
ref=$(podman image inspect localhost/aoci-env:1 --format '{{index .RepoDigests 0}}')
expect_ok "ao seed (the check project, the scripted fake harness)" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$RD/harness" --contract-ok
q() { psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$1"; }
q "update ao.env_versions set image_ref='${ref%@*}', image_digest='${ref#*@}'" >/dev/null   # an image with curl: the fake calls the broker in every run
export PASSWORD="$(openssl rand -base64 24)"; printf '%s\n' "$PASSWORD" | bin/ao admin set-password uitest --role owner >/dev/null 2>&1 && pass "owner-role test login created on stdin" || fail "set-password"
mkdir -p $RD/runs $RD/socks $RD/art
AO_DSN="$AO_DSN" AO_ADMIN_SOCK=$RD/admin.sock setsid nohup bin/ao-broker >> $RD/broker.log 2>&1 < /dev/null & echo $! > $RD/broker.pid
for i in $(seq 1 30); do [ -S $RD/admin.sock ] && break; sleep 0.5; done; [ -S $RD/admin.sock ] && pass "the broker is up (admin socket)" || fail "broker did not start"
AO_WALLS=1 AO_LISTEN=127.0.0.1:$PORT AO_RUNDIR=$RD/runs AO_ARTIFACTS=$RD/art AO_INSTANCE=$INST AO_NET_BASE=10.91 AO_NET_FIRST=201 AO_NET_LAST=240 AO_SQUID=aoci-wall-squid AO_LISTS=/srv/ao_ci/data/wall/lists \
  AO_SOCKET_ROOT=$RD/socks AO_ADMIN_SOCK=$RD/admin.sock setsid nohup bin/ao serve >> $RD/serve.log 2>&1 < /dev/null & echo $! > $RD/serve.pid
for i in $(seq 1 40); do curl -fsS $BASE/healthz >/dev/null 2>&1 && break; sleep 0.5; done; curl -fsS $BASE/healthz >/dev/null 2>&1 && pass "ao serve is up with AO_WALLS=1" || { fail "serve did not start"; tail -n 5 $RD/serve.log; }
ci/pw/run.sh t_m25.js 2>&1 | tee /srv/ao_ci/data/out-m75.log | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "Playwright t_m25.js: the card goes Refinement, Build, QA, Done with both owner gates clicked" || fail "t_m25.js"
card="(select c.id from ao.cards c join ao.projects p on p.id=c.project_id where p.slug='check' and c.title like 'M2.5 check %' order by c.id desc limit 1)"
got=$(q "select stage_key||'|'||state from ao.cards where id=$card")
[ "$got" = "done|done" ] && pass "the card under test is in Done ($got)" || fail "the card under test: $got, want done|done"
got=$(q "select r.result->>'verdict'||'|'||coalesce(r.result->'ux_ideas'->0->>'title','') from ao.runs r join ao.agents a on a.id=r.agent_id where r.card_id=$card and a.name='tester' and r.status='ok' order by r.id desc limit 1")
[ "$got" = "pass|$IDEA" ] && pass "the tester's walled run said pass with one idea, through submit_result ($got)" || fail "the tester's result: '$got', want 'pass|$IDEA'"
got=$(q "select string_agg(c.title||'|'||c.stage_key||'|'||c.state||'|'||c.wip_held::text||'|'||a.name||'|'||(select count(*) from ao.runs where card_id=c.id)::text, ' ; ') from ao.cards c join ao.agents a on a.id=c.created_by where c.linked_from_card_id=$card")
[ "$got" = "$IDEA|backlog|idle|false|tester|0" ] && pass "one idea card: in the Backlog, idle, no WIP slot, linked from the card under test, created by the tester, never run ($got)" || fail "the idea cards: '$got', want '$IDEA|backlog|idle|false|tester|0'"
sleep 3; [ "$(podman ps -aq --filter label=ao.instance=$INST | wc -l)" = 0 ] && pass "no container is left" || fail "a container is left behind"
finish
