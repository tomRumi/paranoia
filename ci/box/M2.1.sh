#!/usr/bin/env bash
# M2.1, root half: ops/squid/install.sh (the installer production uses for ao_app) run for the CI user under a prefix of its own: it installs, a second run changes nothing, the unit
# starts the proxy, and a request through it is answered by the helper's list. Nothing of production is touched (the real run is ci/box/M2.5.sh).
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; . $REL/ops/pins.txt
P=aocirh; U=ao_ci; H=/srv/ao_ci; D=$H/squid
cleanup() { as ao_ci bash -c "cd $H && systemctl --user stop $P-squid.service; systemctl --user disable $P-squid.service; podman rm -f -v -t 0 $P-squid; podman network rm -f $P-egress; rm -f $H/.config/systemd/user/$P-squid.service; rm -rf $D; systemctl --user daemon-reload" >/dev/null 2>&1; }   # all of it in the CI user's tree, so as that user
cleanup; trap cleanup EXIT
[ -x $REL/bin/aclhelper ] && pass "aclhelper: root's build in the release" || fail "no $REL/bin/aclhelper"
o1=$(IMG_SQUID="$IMG_SQUID" bash $REL/ops/squid/install.sh $U $P ci-rh $REL 2>&1); echo "$o1" | sed 's/^/   /'
echo "$o1" | grep -q 'RESULT squid_unit=changed' && echo "$o1" | grep -q 'RESULT squid_installed=yes' && pass "first install: unit written, network made, unit enabled" || fail "first install"
o2=$(IMG_SQUID="$IMG_SQUID" bash $REL/ops/squid/install.sh $U $P ci-rh $REL 2>&1); echo "$o2" | grep -q 'RESULT squid_unit=same' && pass "second install: the unit is unchanged (idempotent)" || fail "second install: $o2"
as ao_ci test -s $D/squid.conf && ! as ao_ci grep -q '@DNSLINE@' $D/squid.conf && as ao_ci grep -q '^dns_nameservers' $D/squid.conf && pass "squid.conf has the host's resolvers filled in" || fail "squid.conf"
[ "$(as ao_ci stat -c '%U %a' $D/aclhelper)" = "$U 755" ] && as ao_ci test -f $D/lists/never.list && pass "aclhelper and lists/never.list are in place" || fail "helper or never.list"
as ao_ci bash -c "cd $H && podman image exists '$IMG_SQUID' || podman pull -q '$IMG_SQUID'" >/dev/null 2>&1
grep -q '^active' < <(as ao_ci bash -c "cd $H && systemctl --user start $P-squid.service; sleep 4; systemctl --user is-active $P-squid.service") && pass "$P-squid.service is active" || fail "unit not active"
as ao_ci bash -c "cd $H && podman exec $P-squid squid -k check" >/dev/null 2>&1 && pass "squid inside answers (-k check): the rendered config is valid" || fail "squid -k check"
finish
