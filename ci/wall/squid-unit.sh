#!/usr/bin/env bash
# M2.1: the proxy unit keeps its attachments (the property that made the design reject a Quadlet container). Renders ops/squid/ao-squid.service.in for the CI user under its own prefix,
# starts it, attaches a run network, KILLS the proxy's container (systemd restarts the unit; the container is not removed, no --rm), and shows the run network still attached and a
# request through it still answered. Control: the same kill on a container run with --rm loses the attachment (what a Quadlet unit would do).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
P=aociu; D=/srv/ao_ci/data/squidunit; UD=$HOME/.config/systemd/user; NET=${P}run1
cleanup() { systemctl --user stop $P-squid.service >/dev/null 2>&1; systemctl --user disable $P-squid.service >/dev/null 2>&1; rm -f $UD/$P-squid.service; systemctl --user daemon-reload; podman rm -f -v -t 0 $P-squid $P-back >/dev/null 2>&1; podman network rm -f $NET $P-egress >/dev/null 2>&1; rm -rf $D; }
cleanup; trap cleanup EXIT
mkdir -p $D/lists $UD; [ -x bin/aclhelper ] || go build -o bin/ ./cmd/aclhelper
install -m 755 bin/aclhelper $D/aclhelper; sed "s#@DNSLINE@##" ops/squid/squid.conf > $D/squid.conf
echo 'acl private_ok dst 10.91.3.20/32' > $D/private-ok.conf   # the stand-in outside host of this test is on a private address
sed "s#@PREFIX@#$P#g; s#@INSTANCE@#ci-unit#g; s#@DIR@#$D#g; s#@IMAGE@#$IMG_SQUID#g" ops/squid/ao-squid.service.in > $UD/$P-squid.service
podman network create --subnet 10.91.3.0/24 $P-egress >/dev/null
podman run -d --name $P-back --network $P-egress:ip=10.91.3.20 --userns keep-id:uid=2001,gid=2001 --user 2001:2001 -v "$PWD/ci/wall":/app:ro "$IMG_PY" python3 /app/backend.py 8080 >/dev/null
systemctl --user daemon-reload && systemctl --user start $P-squid.service && sleep 3
systemctl --user is-active --quiet $P-squid.service && pass "the unit starts the proxy ($P-squid)" || { fail "unit did not start"; journalctl --user -u $P-squid.service -n 5 --no-pager | tail -n 5; finish; exit; }
podman network create --internal --subnet 10.91.4.0/24 $NET >/dev/null; podman network connect --alias egress $NET $P-squid
: > $D/lists/never.list   # the helper refuses everything without a never list (the launcher writes it before any run list)
echo allowed.t > $D/lists/10.91.4.list
req() { podman run --rm --network $NET --add-host allowed.t:10.91.3.20 localhost/aoci-env:1 curl -s -m 8 -o /dev/null -w '%{http_code}' -x http://egress:3128 http://10.91.3.20:8080/; }
echo 10.91.3.20 > $D/lists/10.91.4.list
[ "$(req)" = 200 ] && pass "a request through the unit's proxy is answered" || fail "first request: $(req)"
id0=$(podman inspect $P-squid --format '{{.Id}}'); podman kill $P-squid >/dev/null; sleep 5
systemctl --user is-active --quiet $P-squid.service && pass "systemd restarted the unit after the container was killed" || fail "unit not active after kill"
[ "$(podman inspect $P-squid --format '{{.Id}}')" = "$id0" ] && pass "the same container came back (it was not removed)" || fail "a new container: the attachments are gone"
grep -q "$NET" < <(podman inspect $P-squid --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}') && pass "the run network is still attached after the restart" || fail "attachment lost"
[ "$(req)" = 200 ] && pass "and a request through it is answered again" || fail "request after restart: $(req)"
# control: a container run with --rm (what Quadlet makes) loses the attachment on the same treatment
podman run -d --rm --name $P-ctl --network $P-egress localhost/aoci-env:1 sleep 60 >/dev/null; podman network connect $NET $P-ctl; podman kill $P-ctl >/dev/null; sleep 1
podman container exists $P-ctl && fail "control: the --rm container still exists" || pass "control: a --rm container is gone after a kill, with its attachments"
finish
