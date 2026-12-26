#!/usr/bin/env bash
# M2.1 acceptance: the launcher and its walls (T-WALL, backlog M2.1). Unit tests (argv is a pure function, the ACL helper), then the wall tests of pkg/launcher against real podman
# and the real squid with the external ACL helper: limits from the host cgroup, ro attempts all refused and the host identical, a per-run --internal network, allowed host 200,
# denied 403, direct refused, host services unreachable, two runs cannot reach each other, squid killed fails closed, the real site (named in the owner's config, or a stand-in) gets 403,
# list edits are immediate and drop nothing. AO_WALL_REQUESTS (default 60) is the number of requests of the list-edit test; ci/run-all's nightly sets 400.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... 2>&1 | tail -n 5
expect_ok "the wall stack comes up (squid with the external ACL helper, the stand-in outside host)" ci/stack need wall
ci/stack need images >/dev/null 2>&1
# the real site is named in the owner's config only (T-GENERIC, a checkout of the config repository): read it from there; without one, a stand-in name
REAL=$(real_site_host)
[ -n "$OWNER_CFG" ] && pass "the real site host is read from the owner's config (not shown here)" || pass "the real site host is a stand-in ($REAL): $NO_OWNER_CFG"
digest() { podman image inspect "$1" --format '{{index .RepoDigests 0}}'; }
export AO_WALL=1 AO_REQUIRE_WALL=1 AO_WALL_DIR=/srv/ao_ci/data/wall AO_WALL_ENV_IMAGE=$(digest localhost/aoci-env:1) AO_WALL_PY_IMAGE=$IMG_PY AO_WALL_PROBE=$PWD/ci/wall/probe AO_WALL_STACK=$PWD/ci/stack AO_WALL_REAL_HOST=$REAL
podman image exists localhost/ao-tools-review:2 && export AO_WALL_RESEARCH_IMAGE=$(digest localhost/ao-tools-review:2) # the researcher's image (the deputy-owner's environment): its tools are checked when the box image is built here
podman image exists "$IMG_PY" || podman pull -q "$IMG_PY" >/dev/null
out=$(go test -count=1 -v -run 'TestWall' ./pkg/launcher 2>&1); echo "$out" | grep -E '^(--- |=== RUN|ok|FAIL|PASS)' | grep -vE '=== RUN' | sed 's/^/      /'
echo "$out" | grep -E 'list edits:' | sed 's/^ */      /'
if grep -qE '^(ok|PASS)' < <(echo "$out") && ! grep -qE '^(--- FAIL|FAIL)' < <(echo "$out"); then pass "T-WALL: $(echo "$out" | grep -c '^--- PASS') wall tests passed on real podman and real squid"; else fail "T-WALL"; echo "$out" | grep -vE '^=== ' | tail -n 60; fi
ci/wall/breakwall.sh 2>&1 | tee /srv/ao_ci/data/out-m21-breakwall.log | grep -E '^(PASS|FAIL|ITEM)' | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "the wall tests go RED when a wall is switched off, GREEN when it is on (7 walls)" || fail "breakwall"
expect_ok "the proxy unit keeps the run networks across a restart of the proxy (not a Quadlet, which would remove the container)" ci/wall/squid-unit.sh
expect_ok "the proxy serves its release after every refresh (install and deploy): a new helper restarts it, a new create line makes it anew with its run networks, --check names a stale one" ci/wall/squid-refresh.sh
# nothing of ours is left behind: no run network, no list, no container of the wall instance
left_n=$(podman network ls --filter label=ao.instance=ci-wall --format '{{.Name}}' | wc -l); left_c=$(podman ps -aq --filter label=ao.instance=ci-wall | wc -l)
[ "$left_n" = 0 ] && [ "$left_c" = 0 ] && pass "no run network and no container of the wall instance is left after the tests" || fail "left behind: $left_n networks, $left_c containers"
lists=$(ls /srv/ao_ci/data/wall/lists 2>/dev/null | grep -v '^never.list$' | grep -c 'list$'); [ "$lists" = 0 ] && pass "no egress list is left" || fail "$lists lists left"
# merged from the old readiness item: test 4 at the launcher and T-SEC (pkg/broker on the wall stack), and `ao janitor --dry-run`. Its package re-runs and its two gates are gone (fast and the gates run them); its rails are in rails.sh.
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg images wall >/dev/null 2>&1
export AO_WALL=1 AO_REQUIRE_WALL=1 AO_WALL_DIR=/srv/ao_ci/data/wall AO_WALL_ENV_IMAGE=$(digest localhost/aoci-env:1) AO_WALL_FAKE=$PWD/harness/fake AO_WALL_PROBE=$PWD/ci/wall/probe AO_WALL_STACK=$PWD/ci/stack AO_WALL_PY_IMAGE=$IMG_PY AO_WALL_REAL_HOST=real.example
out=$(go test -count=1 -v -run 'TestReadyAtTheLauncher|TestAgentShell' ./pkg/broker 2>&1); echo "$out" | grep -E '^--- ' | sed 's/^/      /'
echo "$out" | grep -q '^ok' && pass "test 4 at the launcher (401 -> Configuration naming the provider, no work container, fix -> ready; 429 and a gone broker -> Environment) and T-SEC: the agent's shell finds no secret but its own key" || { fail "ready/T-SEC wall tests"; echo "$out" | tail -n 20; }
# ao janitor: lists without removing (dry run), removes with no flag. An orphan run network of the wall instance (no container) is the thing it finds.
net=aonet-m24-orphan; podman network rm $net >/dev/null 2>&1
podman network create --internal --subnet 10.91.199.0/24 --label ao.instance=ci-wall $net >/dev/null
ci_db_new m24_janitor >/dev/null   # the janitor asks the engine's rule, which reads the runs table: a migrated database
j() { env AO_DSN="$(ci_dsn m24_janitor)" AO_INSTANCE=ci-wall AO_NET_BASE=10.91 AO_SQUID=aoci-wall-squid AO_LISTS=/srv/ao_ci/data/wall/lists bin/ao janitor "$@"; }
dry=$(j --dry-run --min-age=0s 2>&1); echo "$dry" | sed 's/^/      /' | head -n 5
echo "$dry" | grep -q "would remove network $net" && podman network exists $net && pass "ao janitor --dry-run names the orphan network and removes nothing" || fail "janitor dry run: $dry"
j --min-age=0s >/dev/null 2>&1; podman network exists $net && fail "ao janitor left the orphan network" || pass "ao janitor (no flag) removed it"
# test 4 end to end in the engine (waiting_infra for environment problems, Blocked INFRA for configuration, Re-run passes) is ci/prod/t_ready.sh, run by M2.3
ci_db_drop m24_janitor
finish
