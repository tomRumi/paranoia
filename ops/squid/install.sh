#!/usr/bin/env bash
# Install the egress proxy for one user and prefix (production: ao_app, ao). Run as root on the box with ops/pins.txt in front, from a release (ops/release.sh); idempotent; changes nothing
# when nothing changed. Usage: install.sh <user> <prefix> <instance label> <release tree>. It writes squid.conf (with the host's resolvers), copies the release's build of cmd/aclhelper, creates the
# outside network <prefix>-egress, renders ops/squid/ao-squid.service.in into the user's systemd directory and enables it. It restarts nothing that runs: ops/squid/refresh.sh (which
# ops/install.sh and ops/deploy.sh run) calls it, then makes the running proxy serve what it wrote.
# The proxy's files go to ~<user>/squid, owned by the user; SQUID_DIR and SQUID_OWNER put them elsewhere, e.g. root-owned next to a config the user must not change (CI's runner).
set -euo pipefail
U=${1:?user}; P=${2:?prefix}; INST=${3:?instance}; R=${4:?release tree}
# the image pin from the release itself, whoever calls this (ops/deploy.sh exports nothing; 2026-12-16 its first run stopped on "IMG_SQUID: pins missing"). Only a tree without
# ops/pins.txt (the sources ops/forgejo/runner.sh unpacks: ops/squid and cmd/aclhelper) takes it from its caller.
[ ! -f "$R/ops/pins.txt" ] || . "$R/ops/pins.txt"
: "${IMG_SQUID:?pins missing: no ops/pins.txt in $R, and the caller set no IMG_SQUID}"
HOME_DIR=$(getent passwd "$U" | cut -d: -f6); D=${SQUID_DIR:-$HOME_DIR/squid} O=${SQUID_OWNER:-$U}; UD=$HOME_DIR/.config/systemd/user; UID_=$(id -u "$U")
# Every file is written by its owner: the user in its own home (asu; root writing there would follow a link the user planted), root in a root-owned SQUID_DIR. Root only renders the text from the release.
ME=$(id -un)   # run by the user itself (a test as the CI user), every step is that user's own; run by root, each runs as its writer
asu() { if [ "$U" = "$ME" ]; then ( cd / && env XDG_RUNTIME_DIR=/run/user/$UID_ "$@" ); else ( cd / && sudo -u "$U" -H env XDG_RUNTIME_DIR=/run/user/$UID_ "$@" ); fi; }
aso() { if [ "$O" = "$ME" ]; then ( cd / && "$@" ); else ( cd / && sudo -u "$O" -H "$@" ); fi; }
# put WRITER FILE MODE : stdin to FILE, whole or not at all; a FILE with the same bytes and mode is left as it is (a rerun rewrites nothing)
put() { local w=$1; shift; $w bash -c 't=$(mktemp "$1.XXXXXX") && cat > "$t" && chmod "$2" "$t" && if cmp -s "$t" "$1" && [ "$(stat -c %a "$t")" = "$(stat -c %a "$1")" ]; then rm -f "$t"; else mv -f "$t" "$1"; fi' _ "$@"; }
aso install -d -m 0755 "$D" "$D/lists"
nsl=$(awk '/^nameserver/{print $2}' /run/systemd/resolve/resolv.conf 2>/dev/null | grep -v ':' | tr '\n' ' ')
sed "s#@DNSLINE@#dns_nameservers $nsl#" "$R/ops/squid/squid.conf" | put aso "$D/squid.conf" 0644
put aso "$D/aclhelper" 0755 < "$R/bin/aclhelper"
aso test -e "$D/lists/never.list" || put aso "$D/lists/never.list" 0644 < /dev/null   # the launcher writes the never list before each run (pkg/launcher walls.go): a rerun never empties it
aso test -e "$D/private-ok.conf" || put aso "$D/private-ok.conf" 0644 < /dev/null   # ranges squid may reach although private: none in production, and a file the operator edits is never overwritten
asu install -d "$HOME_DIR/.config" "$HOME_DIR/.config/systemd" "$UD"
unit() { sed "s#@PREFIX@#$P#g; s#@INSTANCE@#$INST#g; s#@DIR@#$D#g; s#@IMAGE@#$IMG_SQUID#g" "$R/ops/squid/ao-squid.service.in"; }
if ! unit | asu cmp -s - "$UD/$P-squid.service"; then unit | put asu "$UD/$P-squid.service" 0644; echo "RESULT squid_unit=changed"; else echo "RESULT squid_unit=same"; fi
run() { asu bash -c "cd $HOME_DIR && $*"; }
run "podman network exists $P-egress || podman network create --label ao.instance=$INST $P-egress >/dev/null"
run "systemctl --user daemon-reload && systemctl --user enable $P-squid.service >/dev/null 2>&1"
echo "RESULT squid_installed=yes user=$U prefix=$P"
