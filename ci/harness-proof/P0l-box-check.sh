#!/usr/bin/env bash
# Proof 0l: ops/box-check.sh, the box check after a boot and hourly. With stand-ins for uname, systemctl, tailscale, ss, ufw, iptables and apt-get under a test root:
#   1. a box where everything is back and closed: every check passes, the status says ok, the script exits 0
#   2. a box with each fault at once: a newer kernel installed, a package upgrade pending, an enabled service down and a lingering user's unit failed, tailscale offline,
#      a served port with nothing listening, an allow rule open to the whole internet, a container port published past the firewall, a unit without its memory bound:
#      each check is red and names what it found, the status says not ok, the script exits 1
#   5. the tailnet is checked only where it is the chosen access: a local install without Tailscale has no such check and no fault of it (the firewall warning stays), a
#      recorded tailscale choice with Tailscale stopped is red, and an install from before the choice (an app.env, nothing recorded) counts as tailscale
#   6. the CI user's network wall: red when its rules file is there and the table is not; a box without the file is not asked
#   4. the timer counts from its own start, not from boot (its first install happens during a deploy, long after boot)
#   3. what is not a fault stays green: a oneshot that ended, a unit whose condition does not hold, a socket-started service, a failed unit whose file is gone, an allow rule
#      on tailscale0 or from a private range, a container port on loopback
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; export AO_BOXCHECK_TEST_ROOT=$T/r P=$T; mkdir -p $T/bin $T/r/boot $T/r/var/lib/systemd/linger $T/r/var/run
mkdir -p $T/r/etc/ao_app; touch $T/r/boot/vmlinuz-7.0.0-48-generic $T/r/var/lib/systemd/linger/ao_app
access() { rm -f $T/r/etc/ao_app/*; [ -z "$1" ] || echo "AO_ACCESS=$1" > $T/r/etc/ao_app/instance.env; }
access tailscale
S() { cat > "$T/bin/$1"; chmod +x "$T/bin/$1"; }
S uname <<'X'
#!/bin/bash
echo 7.0.0-48-generic
X
S apt-get <<'X'
#!/bin/bash
[ ! -e $P/upgrade ] || echo "Inst libc6 [2.41-1] (2.41-2 Ubuntu:noble-updates)"
X
S systemctl <<'X'
#!/bin/bash
u=""; [ "$1" = --user ] && { u=${3%@}:; shift 3; }
case $1 in
  list-unit-files) awk -v p="$u" '(p!="" && index($1,p)==1) || (p=="" && index($1,":")==0) {n=$1; sub(/^[^:]*:/,"",n); print n" enabled enabled"}' $P/units;;
  list-units) [ -e $P/failed ] && grep "^$u" $P/failed | sed "s/^$u//"; true;;
  show) n=$2; line=$(awk -v k="$u$n" '$1==k || $1==k".service"' $P/units); shift 2
    if [ -z "$line" ]; then echo not-found; exit 0; fi
    set -- $line $@; t=$2 a=$3 c=$4 r=$5 x=$6 trig=$7 mx=$8; shift 8
    if [ "$*" = "-p LoadState --value" ]; then echo loaded
    elif [ "$*" = "-p MemoryMax --value" ]; then echo "$mx"
    else echo "Result=$r"; echo "ActiveState=$a"; echo "TriggeredBy=${trig#-}"; echo "Type=$t"; echo "ExecMainExitTimestampMonotonic=$x"; echo "ConditionResult=$c"; fi;;
esac
X
S tailscale <<'X'
#!/bin/bash
case "$1 $2" in
  "status --json") [ -e $P/ts_down ] && echo '{"BackendState":"Stopped"}' || echo '{"BackendState":"Running","Self":{"Online":true,"HostName":"box","TailscaleIPs":["100.1.2.3"]}}';;
  "serve status") echo '{"Web":{"box:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8310"}}}}}' | if [ -e $P/dead_serve ]; then sed 's/8310/8080/'; else cat; fi;;
esac
X
S ss <<'X'
#!/bin/bash
echo "LISTEN 0 4096 127.0.0.1:8310 0.0.0.0:*"; echo "LISTEN 0 4096 0.0.0.0:22 0.0.0.0:*"
X
S ufw <<'X'
#!/bin/bash
cat <<U
Status: active
Default: deny (incoming), allow (outgoing), deny (routed)

To                         Action      From
--                         ------      ----
22/tcp on tailscale0       ALLOW IN    Anywhere
8650/tcp                   ALLOW IN    172.21.0.0/16
U
[ ! -e $P/open ] || echo "8080/tcp                   ALLOW IN    Anywhere"
X
S iptables <<'X'
#!/bin/bash
echo "-A DOCKER -d 127.0.0.1/32 ! -i br-x -p tcp -m tcp --dport 2586 -j DNAT --to-destination 172.21.0.2:80"
[ ! -e $P/published ] || echo "-A DOCKER ! -i br-x -p tcp -m tcp --dport 3000 -j DNAT --to-destination 172.21.0.3:8080"
X
S nft <<'X'
#!/bin/bash
[ ! -e $P/no_wall ]
X
export PATH=$T/bin:$PATH
mkdir -p $T/r/etc/paranoia; touch $T/r/etc/paranoia/ci-wall.nft
# the box: name type active condition result exited triggeredby memorymax ("-" none)
good() { cat > $T/units <<'U'
ao.service simple active yes success 0 - 1610612736
forgejo-runner.service simple active yes success 0 - 536870912
forgejo-gates-runner.service simple active yes success 0 - 5368709120
ollama.service simple active yes success 0 - 2147483648
postgresql.service simple active yes success 0 - infinity
cloud-init-main.service notify inactive yes success 123 - infinity
setup-once.service oneshot inactive yes success 0 - infinity
mdcheck_start.timer - inactive no - 0 - infinity
snapd.service notify inactive yes success 0 snapd.socket infinity
paranoia-backup.timer - active yes - 0 - infinity
ao_app:ao-squid.service simple active yes success 0 - infinity
ao_app:ao-watchdog.timer - active yes - 0 - infinity
U
printf 'gone-probe.service not-found failed failed gone-probe.service\n' > $T/failed; printf 'ao_app:old-stack.service not-found failed failed x\n' >> $T/failed
rm -f $T/no_wall $T/upgrade $T/ts_down $T/dead_serve $T/open $T/published $T/r/var/run/reboot-required; }
st() { jq -r --arg n "$1" '.checks[] | select(.name==$n) | "\(.ok) \(.detail)"' $T/r/var/lib/paranoia/boxcheck/ao.json; }

good; out=$(bash ops/box-check.sh 2>&1); rc=$?
[ $rc = 0 ] && [ "$(jq -r .ok $T/r/var/lib/paranoia/boxcheck/ao.json)" = true ] && pass "1. a box that is back and closed passes (exit 0, ok)" || fail "1. green box: rc=$rc $(tail -n 8 <<<"$out")"
[ "$(jq '.checks|length' $T/r/var/lib/paranoia/boxcheck/ao.json)" = 7 ] && pass "1. seven checks: reboot updates services tailscale served exposure bounds" || fail "1. checks: $(jq -c '[.checks[].name]' $T/r/var/lib/paranoia/boxcheck/ao.json)"
[ "$(stat -c %a $T/r/var/lib/paranoia/boxcheck/ao.json)" = 644 ] && pass "1. the status is readable by the app (644)" || fail "1. status mode"
for c in services exposure; do [[ "$(st $c)" == true* ]] && pass "3. $c green with the non-faults present (oneshot, condition, socket, gone unit, private rule, loopback port)" || fail "3. $c: $(st $c)"; done

touch $T/r/boot/vmlinuz-7.0.0-50-generic $T/upgrade $T/ts_down $T/dead_serve $T/open $T/published
sed -i 's/^ao.service simple active/ao.service simple inactive/; s/^forgejo-runner.service \(.*\) 536870912$/forgejo-runner.service \1 infinity/' $T/units
printf 'ao_app:ao-squid.service loaded failed failed squid\n' >> $T/failed
out=$(bash ops/box-check.sh 2>&1); rc=$?
[ $rc = 1 ] && [ "$(jq -r .ok $T/r/var/lib/paranoia/boxcheck/ao.json)" = false ] && pass "2. a faulty box is red (exit 1, not ok)" || fail "2. red box: rc=$rc"
want() { [[ "$(st $1)" == false*"$2"* ]] && pass "2. $1 red: $2" || fail "2. $1: $(st $1) (want '$2')"; }
want reboot "kernel 7.0.0-48-generic runs, 7.0.0-50-generic is installed"
want updates "libc6"
want services "not running: ao.service"
want services "failed: ao_app:ao-squid.service"
want tailscale "Stopped"
want served "http://127.0.0.1:8080"
want exposure "8080/tcp from Anywhere"
want exposure "container ports published past the firewall: 3000"
want bounds "forgejo-runner"
[[ "$(st services)" != *gone-probe* ]] && [[ "$(st services)" != *old-stack* ]] && pass "3. failed units whose file is gone are left out" || fail "3. gone units named: $(st services)"
[[ "$(st exposure)" != *8650* ]] && [[ "$(st exposure)" != *2586* ]] && pass "3. a private-range rule and a loopback container port are not exposure" || fail "3. exposure: $(st exposure)"
good; touch $T/no_wall; bash ops/box-check.sh >/dev/null 2>&1; rc=$?
[ $rc = 1 ] && [[ "$(st bounds)" == false*"network wall of the CI user is installed but not loaded"* ]] && pass "6. the CI wall installed and its table gone: red" || fail "6. wall gone: rc=$rc $(st bounds)"
rm $T/r/etc/paranoia/ci-wall.nft; bash ops/box-check.sh >/dev/null 2>&1; rc=$?
[[ "$(st bounds)" == true* ]] && pass "6. a box where the wall was never installed is not asked for it" || fail "6. no wall installed: rc=$rc $(st bounds)"
touch $T/r/etc/paranoia/ci-wall.nft
has_ts() { jq -e '[.checks[].name] | index("tailscale")' $T/r/var/lib/paranoia/boxcheck/ao.json >/dev/null; }
rm $T/r/boot/vmlinuz-7.0.0-50-generic; good; touch $T/ts_down; access local; out=$(bash ops/box-check.sh 2>&1); rc=$?
[ $rc = 0 ] && ! has_ts && [ "$(jq '.checks|length' $T/r/var/lib/paranoia/boxcheck/ao.json)" = 6 ] && pass "5. local access without Tailscale: no Tailscale check, the box passes" || fail "5. local: rc=$rc $(tail -n 8 <<<"$out")"
access ""; bash ops/box-check.sh >/dev/null 2>&1; ! has_ts && pass "5. a fresh install with nothing recorded is local" || fail "5. nothing recorded, no app.env: a Tailscale check"
touch $T/open; access local; bash ops/box-check.sh >/dev/null 2>&1; rc=$?
[ $rc = 1 ] && [[ "$(st exposure)" == false*"8080/tcp from Anywhere"* ]] && pass "5. local access with an open port: the firewall warning comes" || fail "5. exposure on local: rc=$rc $(st exposure)"
rm $T/open; access tailscale; bash ops/box-check.sh >/dev/null 2>&1; rc=$?
[ $rc = 1 ] && [[ "$(st tailscale)" == false*Stopped* ]] && pass "5. tailscale chosen and stopped: red" || fail "5. chosen: rc=$rc $(st tailscale)"
access ""; touch $T/r/etc/ao_app/app.env; bash ops/box-check.sh >/dev/null 2>&1; rc=$?
[ $rc = 1 ] && [[ "$(st tailscale)" == false*Stopped* ]] && pass "5. an install from before the choice counts as tailscale" || fail "5. older install: rc=$rc $(st tailscale)"

grep -q '^OnActiveSec=' ops/units/paranoia-boxcheck.timer && ! grep -q '^OnBootSec=' ops/units/paranoia-boxcheck.timer && pass "4. the timer counts from its own start (OnActiveSec): a first install during a deploy does not run the old release" || fail "4. the timer fires an elapsed OnBootSec at once when a deploy first installs it"
finish
