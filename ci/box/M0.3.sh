#!/usr/bin/env bash
# M0.3 acceptance, production half, as root on the box. Never prints a password; the whole output is scanned for the machine login's password at the end.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
. $REL/ops/main-only.sh; main_release_or_refuse $REL "the M0.3 root half (it deploys)" || exit 1
exec > >(tee /tmp/m03-box.log) 2>&1
PORTAL=$(tailscale ip -4 | head -n 1):8310   # the box's tailnet address
ufac() { as ao_app bash -c "cd /srv/ao_app && $*"; }
echo "== 1. build and deploy"
as ao_ci CI_LOCKED=$CI_LOCKED bash -c "cd $SRC && ci/run.sh" >/tmp/m03-build.log 2>&1 && pass "ci/run.sh green before deploy" || { fail "build"; tail -n 5 /tmp/m03-build.log; }
bash $REL/ops/deploy.sh 2>&1 | sed 's/^/   /' | tail -n 3
sleep 2
echo "== 1b. how the app starts: a SYSTEM unit (the earlier user unit of ao_app was invisible to systemctl list-units and could not be ordered after Postgres)"
[ "$(systemctl is-active ao.service)" = active ] && pass "ao.service is active (system unit)" || fail "service not active"
[ "$(systemctl is-enabled ao.service)" = enabled ] && pass "ao.service is enabled (starts at boot)" || fail "service not enabled"
grep -q 'ao.service' < <(systemctl list-units --no-legend 'ao.service') && pass "systemctl list-units shows ao.service" || fail "not listed"
[ -L /etc/systemd/system/multi-user.target.wants/ao.service ] && pass "multi-user.target wants ao.service (boot link present)" || fail "no boot link"
[ "$(systemctl show -p User --value ao.service)" = ao_app ] && pass "runs as ao_app" || fail "wrong user"
[ "$(as ao_app bash -c 'cd /srv/ao_app && systemctl --user cat ao.service 2>&1 | head -n 1' | grep -c 'No files found')" = 1 ] && pass "no leftover user unit of ao_app" || fail "a user unit ao.service still exists"
[ "$(loginctl show-user ao_app -p Linger --value)" = yes ] && pass "linger is on for ao_app (podman needs its /run/user at boot)" || fail "linger"
systemd-analyze verify /etc/systemd/system/ao.service 2>&1 | grep -v '^$' | sed 's/^/   verify: /'; systemd-analyze verify /etc/systemd/system/ao.service >/dev/null 2>&1 && pass "systemd-analyze verify: unit file is valid" || fail "verify"
systemctl show -p After --value ao.service | tr ' ' '\n' | grep -qx 'postgresql.service' && systemctl show -p Wants --value ao.service | tr ' ' '\n' | grep -qx 'postgresql.service' && pass "ordered After and Wants postgresql.service" || fail "postgres ordering"
systemd-analyze critical-chain ao.service 2>/dev/null | sed 's/^/   chain: /' | head -n 8
echo "-- cold start order: stop the app and Postgres, start only the app: systemd must bring Postgres up first and the app must answer"
systemctl stop ao.service postgresql.service postgresql@18-main.service; sleep 1
curl -fsS -m 2 http://127.0.0.1:8310/healthz >/dev/null 2>&1 && fail "app still answering while stopped" || pass "stopped: nothing answers on :8310"
systemctl start ao.service; ok=0; for i in $(seq 1 40); do curl -fsS -m 2 http://127.0.0.1:8310/healthz >/dev/null 2>&1 && { ok=1; break; }; sleep 1; done
[ "$(systemctl is-active postgresql@18-main.service)" = active ] && pass "starting ao.service started Postgres (Wants/After)" || fail "Postgres not started by the app unit"
[ $ok = 1 ] && pass "the app answers /healthz after a cold start ($i s)" || fail "app did not come up after cold start"
echo "-- a reboot itself is T-REBOOT (Inc 1): not done here, the box runs other things"
echo "== 1c. no drift: running app = deployed copy = source = REVISION"
r1=$(curl -fsS http://127.0.0.1:8310/healthz | jq -r .revision); r2=$(cat /srv/ao_app/REVISION); r3=$(cat $REL/REVISION); echo "   running $r1 / deployed $r2 / release $r3"
[ "$r1" = "$r2" ] && [ "$r2" = "$r3" ] && [ "$r1" != unknown ] && pass "three revisions agree" || fail "revision drift"
case "$r1" in *-dirty) fail "deployed a dirty tree";; *) pass "deployed tree was clean (commit before deploy)";; esac
cat /etc/ao_app/app.env | sed 's/^/   app.env: /'
echo "== 2. a machine login for the browser test: generated here, written through ao-secret-writer, read through ao-broker, never printed"
SECRET=services/ci/tester-login; wt=$(role_token writer); bt=$(role_token broker)
[ -n "$wt" ] && [ -n "$bt" ] && pass "AppRole tokens obtained from /srv/ao_broker/approle (writer and broker)" || fail "approle tokens"
if [ -z "$(bao_read "$bt" agent_orchestrator $SECRET password)" ]; then
  pw=$(openssl rand -base64 30 | tr -d '\n'); c=$(printf '%s' "$pw" | jq -Rs '{login:"ci-tester",password:.}' | bao_write "$wt" agent_orchestrator $SECRET); unset pw; echo "   wrote agent_orchestrator/$SECRET: HTTP $c"
fi
[ -n "$(bao_read "$bt" agent_orchestrator $SECRET password)" ] && pass "agent_orchestrator/$SECRET holds login and password" || fail "tester login missing"
bao_read "$bt" agent_orchestrator $SECRET password | as ao_app bash -c 'cd /srv/ao_app && ./bin/ao admin set-password ci-tester --role member' | sed 's/^/   /'
[ "$(pgsu -d agent_orchestrator -c "select substr(password_hash,1,10)||' '||role from ao.users where login='ci-tester'")" = '$argon2id$ member' ] && pass "user ci-tester (role member) exists with an argon2id hash only" || fail "no ci-tester user"
echo "   (the owner's own login is not here: ops/owner-login.sh sets it from the Mac and keeps it in the Mac Keychain)"
echo "== 3. binds the tailnet IP and loopback"
ss -ltnp 2>/dev/null | grep ':8310' | sed 's/^/   /'
grep -q "$PORTAL" < <(ss -ltn) && grep -q "127.0.0.1:8310" < <(ss -ltn) && pass "listening on $PORTAL and 127.0.0.1:8310" || fail "listeners"
curl -fsS http://127.0.0.1:8310/healthz | sed 's/^/   healthz: /'
echo "== 4. survives kill -9; StartLimit is real"
p1=$(systemctl show -p MainPID --value ao.service); kill -9 "$p1"; ok=0
for i in $(seq 1 20); do sleep 1; curl -fsS http://127.0.0.1:8310/healthz >/dev/null 2>&1 && { ok=1; break; }; done
p2=$(systemctl show -p MainPID --value ao.service); echo "   main pid before $p1, after $p2, healthz back after ${i}s"
[ $ok = 1 ] && [ "$p1" != "$p2" ] && pass "kill -9 of the service: restarted by systemd with a new pid, /healthz answers again" || fail "did not come back"
sb=$(systemctl show -p StartLimitBurst -p StartLimitIntervalUSec ao.service | tr '\n' ' '); echo "   $sb"
echo "$sb" | grep -q 'StartLimitBurst=10' && pass "StartLimit stays (burst 10 per 120 s) for real crash loops" || fail "StartLimit"
echo "== 5. real browser test through the tailnet address, tester login read from OpenBao into the container's environment only"
as ao_ci bash -c "cd $SRC && ci/stack up playwright" >/dev/null 2>&1; as ao_ci bash -c 'rm -f /srv/ao_ci/data/pwout/*.png'
( cd / && export PASSWORD="$(bao_read "$bt" agent_orchestrator $SECRET password)" BASE=http://$PORTAL LOGIN=ci-tester; sudo --preserve-env=PASSWORD,BASE,LOGIN -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) $SRC/ci/pw/run.sh t_auth.js ) 2>&1 | sed 's/^/   /' > /tmp/m03-pw.log; cat /tmp/m03-pw.log
grep -q 'ITEM RESULT: ALL PASS' /tmp/m03-pw.log && pass "Playwright t_auth.js against $PORTAL (production instance, ci-tester login) all green" || fail "Playwright against production"
echo "== 6. no secret in output"
pw=$(bao_read "$bt" agent_orchestrator $SECRET password)
if secret_in "$pw" -q /tmp/m03-box.log /tmp/m03-pw.log /tmp/m03-build.log; then fail "password found in output"; else pass "tester password appears in none of this item's output"; fi
journalctl -u ao.service --since '-10 min' 2>/dev/null | secret_in "$pw" -q && fail "password in journal" || pass "password not in the app's journal"
unset pw
echo "   test login: OpenBao agent_orchestrator/$SECRET (fields login, password)"
finish
