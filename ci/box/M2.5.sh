#!/usr/bin/env bash
# M2.5 on the deployed instance (root half, run by ops/slice-end.sh AFTER the deploy of M0.2/M0.3/M1.3 and not before: it switches the owner's instance to the walled launcher).
# What it does, in order, each step idempotent: install the egress proxy for ao_app (ops/squid/install.sh), pull its image for ao_app, start it; check the wall settings in /etc/ao_app/app.env, ao-broker and its socket; check that the owner's never-hosts file reaches the setting and the proxy's helper.
# It changes nothing on the owner's instance (it installs the egress proxy for ao_app and reads the rest; it no longer edits app.env or restarts ao.service). It writes no row of the app: not an agent, an environment, a model or a project. The walled Refinement, Build, QA,
# Done flow with both gates is proved on the CI instance (ci/features/cards/golden-path.sh). An earlier version of this script seeded a project m25 with fake-model agents and a second `template` environment version into the
# owner's instance (and ci/liveguard.sh now refuses any such write): the proof of that flow on 8310 is gone with them.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; . $REL/ops/pins.txt
. $REL/ops/main-only.sh; main_release_or_refuse $REL "the M2.5 root half (it installs the egress proxy of the live instance)" || exit 1
exec > >(tee /tmp/m25-box.log) 2>&1
ENVF=/etc/ao_app/app.env
echo "== 1. the running revision is this tree"
r1=$(curl -fsS http://127.0.0.1:8310/healthz | jq -r .revision); r3=$(cat $REL/REVISION)
[ "$r1" = "$r3" ] && pass "ao.service runs revision $r1 = the box source" || { fail "the deployed revision $r1 differs from the source $r3: deploy first (M0.3 / M1.3 root halves)"; finish; }
echo "== 2. the egress proxy for ao_app"
[ -x $REL/bin/aclhelper ] && pass "bin/aclhelper: root's build in the release" || fail "no $REL/bin/aclhelper"
IMG_SQUID="$IMG_SQUID" bash $REL/ops/squid/install.sh ao_app ao ao $REL 2>&1 | sed 's/^/   /'
as ao_app bash -c "cd /srv/ao_app && { podman image exists '$IMG_SQUID' || podman pull -q '$IMG_SQUID'; } >/dev/null" && pass "the proxy image is in ao_app's store" || fail "image pull"
grep -q '^active' < <(as ao_app bash -c "cd /srv/ao_app && systemctl --user restart ao-squid.service; sleep 3; systemctl --user is-active ao-squid.service") && pass "ao-squid.service (user unit of ao_app) is active" || fail "ao-squid not active"
echo "== 3. the wall settings in app.env, the broker, the app (read only: ops/deploy.sh renders them, never a CI script)"
for kv in AO_WALLS=1 AO_NET_BASE=10.90 AO_SQUID=ao-squid AO_LISTS=/srv/ao_app/squid/lists AO_SOCKET_ROOT=/srv/ao_app/run AO_ADMIN_SOCK=/srv/ao_app/run/admin/broker.sock; do
  grep -q "^${kv%%=*}=" $ENVF && pass "${kv%%=*} is set in app.env" || fail "${kv%%=*} is not set in $ENVF (ops/deploy.sh renders these lines: ops/instance.sh env_files)"; done
[ "$(systemctl is-active ao-broker.service)" = active ] && pass "ao-broker.service is active (user $(ps -o user= -C ao | head -n 3 | sort -u | tr '\n' ' '))" || fail "ao-broker not active"
[ -S /srv/ao_app/run/admin/broker.sock ] && pass "the broker's admin socket exists" || fail "no admin socket"
curl -fsS http://127.0.0.1:8310/healthz | jq -e '.engine.loop_age_s < 10 and .ok' >/dev/null && pass "ao.service answers and its engine loop is alive" || fail "ao.service"
echo "== 4. the owner's never-hosts file reaches the setting and the proxy's helper (slice-3 review, finding 3: the seeded list was empty, so a run whose environment listed the real site reached it)"
NF=/etc/ao_app/never-hosts   # held by the owner outside the repository (the code names no real host); ops/deploy.sh seeds the setting from it
if [ -f $NF ]; then
  hosts=$(sed 's/#.*//' $NF | tr -s ' \t\n' '\n' | grep .); n=$(echo "$hosts" | grep -c .); miss=0; T=$(mktemp -d)
  for h in $hosts; do [ "$(pgsu -d agent_orchestrator -c "select count(*) from ao.settings, jsonb_array_elements_text(value) h where key='egress_never_hosts' and lower(h)=lower('$h')")" = 1 ] || miss=$((miss+1)); done
  [ $n -gt 0 ] && [ $miss = 0 ] && pass "all $n host(s) of $NF are in the setting egress_never_hosts (names not printed)" || fail "$miss of $n host(s) of $NF are missing from the setting"
  pgsu -d agent_orchestrator -c "select h from ao.settings, jsonb_array_elements_text(value) h where key='egress_never_hosts'" > $T/never.list
  { echo control.example.test; echo "$hosts"; } > $T/10.90.250.list   # an environment that lists the real host, and a harmless one
  ans=$({ for h in $hosts; do echo "10.90.250.5 $h"; done; echo "10.90.250.5 control.example.test"; } | $REL/bin/aclhelper $T | tr '\n' ' ')
  want=$(for h in $hosts; do printf 'ERR '; done; printf 'OK ')
  [ "$ans" = "$want" ] && pass "the proxy's helper refuses every never host even when the run's own list names it (403), and still lets the control host through" || fail "helper answers '$ans', want '$want'"
  rm -rf $T
else fail "$NF does not exist: the real site is not protected (create it, then deploy)"; fi
finish
