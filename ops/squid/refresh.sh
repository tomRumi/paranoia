#!/usr/bin/env bash
# ops/squid/refresh.sh <user> <prefix> <instance label> <release tree> [--check] : the egress proxy of one install serves its release. ops/install.sh and ops/deploy.sh both run it
# (ci/gates/deploy-refreshes.sh: a part install.sh puts on the box is refreshed by every deploy). Found 2026-12-16: only install.sh copied the helper, so production's proxy ran a
# helper of 2026-11-14 that refused open egress ("*") for every host. As root from a release (or as the user itself: ci/wall/squid-refresh.sh); SQUID_DIR as ops/squid/install.sh.
# Steps: ops/squid/install.sh writes the files and the unit (idempotent; it restarts nothing). Then what the RUNNING proxy serves is compared with the release, and only what differs acts:
#   - no container: the unit is started (its ExecStartPre creates it);
#   - its create line (podman's CreateCommand) is not the unit's (a new image pin, a flag): the container is made anew. The unit's image is pulled FIRST: one that cannot be
#     pulled fails the refresh with the old proxy untouched. Then the unit stops, the networks it is attached to are read (after the stop: what the launcher attached until then),
#     the old container is renamed aside, the unit starts a new one (a new one that does not run: it goes, the old one comes back), the old one goes, and every run network is
#     attached again with the alias the runs use (egress, pkg/launcher walls.go): the ones read, and every run network of this install (label ao.run) that exists by then. A network
#     gone in the window (its run ended) is skipped; one that exists and cannot be attached fails the refresh after the rest are attached.
#   - the helper or squid.conf it serves is not the release's: the unit restarts (stop and start of the same container, which keeps every run network: S7, ci/wall/squid-unit.sh).
#     Not `squid -k reconfigure`: the files are single-file bind mounts, which hold the inode the container started with, so a reconfigure re-reads the OLD helper and config
#     (measured 2026-12-16: a renamed-in file is unseen until the container starts again). A restart cuts the connections open through the proxy at that moment and refuses new ones
#     for the few seconds of the stop (podman stop -t 5) and start: a live run's request in flight fails once; its network and its list stay.
#   - else nothing (RESULT squid_refresh=same). The helper is built reproducibly (ops/build.sh -buildid=), so a release that did not change it does not restart the proxy.
# --check (the deploy's health check): writes nothing; exits 1 naming what the running proxy does not serve of this release, or a run network of this install (label
# ao.instance=<instance label> and ao.run, as the launcher makes them) it is not attached to with the alias egress (asked twice, 2 s apart: the launcher creates a network a moment
# before it attaches the proxy).
set -euo pipefail
U=${1:?user}; P=${2:?prefix}; INST=${3:?instance}; R=${4:?release tree}; MODE=${5:-}
HOME_DIR=$(getent passwd "$U" | cut -d: -f6); D=${SQUID_DIR:-$HOME_DIR/squid}; C=$P-squid; UNIT=$P-squid.service; ME=$(id -un)
asu() { if [ "$U" = "$ME" ]; then ( cd "$HOME_DIR" && XDG_RUNTIME_DIR=/run/user/$(id -u) "$@" ); else ( cd / && sudo -u "$U" -H env XDG_RUNTIME_DIR="/run/user/$(id -u "$U")" "$@" ); fi; }
sum() { sha256sum | cut -c1-64; }
want_create() { asu cat "$HOME_DIR/.config/systemd/user/$UNIT" | sed -n "s/^ExecStartPre=.*|| \(podman create .*\)'\$/\1/p"; }
have_create() { asu podman container inspect "$C" --format '{{join .Config.CreateCommand " "}}' 2>/dev/null || true; }
served() { asu podman exec "$C" cat "$1" 2>/dev/null | sum; }
running() { [ "$(asu podman container inspect "$C" --format '{{.State.Running}}' 2>/dev/null)" = true ]; }
attached() { asu podman container inspect "$1" --format '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{join $v.Aliases ","}}{{"\n"}}{{end}}' 2>/dev/null || true; }
run_nets() { asu podman network ls --filter "label=ao.instance=$INST" --filter label=ao.run --format '{{.Name}}'; }
# unattached: each run network of this install the proxy is not attached to with the alias egress
unattached() { local a n; a=$(attached "$C"); for n in $(run_nets); do awk -v n="$n" '$1 == n && ("," $2 ",") ~ /,egress,/ {f=1} END {exit !f}' <<<"$a" || echo "$n"; done; }
# stale: one line for each thing the running proxy does not serve of this release; nothing when it serves all of it
stale() {
  running || { echo "the proxy $C is not running"; return; }
  [ "$(have_create)" = "$(want_create)" ] || echo "the container $C was not made by the unit's create line (image or flags)"
  [ "$(served /etc/squid/aclhelper)" = "$(sum < "$R/bin/aclhelper")" ] || echo "the proxy does not serve the release's aclhelper"
  [ "$(served /etc/squid/squid.conf)" = "$(asu cat "$D/squid.conf" | sum)" ] || echo "the proxy does not serve $D/squid.conf"
  local u; u=$(unattached); [ -z "$u" ] || { sleep 2; u=$(unattached); }
  [ -z "$u" ] || echo "run network(s) without the proxy (alias egress): $(paste -sd ' ' <<<"$u")"
}
if [ "$MODE" = --check ]; then
  s=$(stale); [ -z "$s" ] && { echo "squid: $C serves this release (aclhelper $(sum < "$R/bin/aclhelper" | cut -c1-12))"; exit 0; }
  echo "squid: NOT current: $(paste -sd ';' <<<"$s")"; exit 1
fi
# Before the running proxy is touched (restart or recreate), the files on disk are parsed by squid itself in a throwaway container of the unit's image (squid -k parse): a
# config squid refuses fails the refresh with the running proxy as it was, and the files it serves are put back on disk (kept in $D/.prev before ops/squid/install.sh wrote them),
# so a later start of it still finds them. A started proxy counts as up only when squid answers `squid -k check` three times in a row, 0.5 s apart; until then the previous one
# is kept (a recreate) or its files go back and it starts again (a restart).
O=${SQUID_OWNER:-$U}
aso() { if [ "$O" = "$ME" ]; then ( cd "$D" && "$@" ); else ( cd / && sudo -u "$O" -H bash -c 'cd "$0" && "$@"' "$D" "$@" ); fi; }
hook() { [ -z "${AO_SQUID_TEST_HOOK:-}" ] || asu "$AO_SQUID_TEST_HOOK" "$1"; }   # the wall test's way into the windows of a recreate (ci/wall/squid-refresh.sh)
keep_files() { [ -d "$D" ] || return 0; aso bash -c 'mkdir -p .prev && for f in squid.conf aclhelper; do [ ! -e $f ] || cp -p $f .prev/$f; done'; }
put_back() { aso bash -c 'for f in squid.conf aclhelper; do [ ! -e .prev/$f ] || { cp -p .prev/$f $f.back && mv -f $f.back $f; }; done'; echo "squid: the previous squid.conf and aclhelper are back in $D"; }
image() { want_create | awk '{print $NF}'; }
parses() {
  asu podman run --rm --network none -v "$D/squid.conf:/etc/squid/squid.conf:ro" -v "$D/aclhelper:/etc/squid/aclhelper:ro" -v "$D/lists:/etc/squid/lists:ro" \
    -v "$D/private-ok.conf:/etc/squid/private-ok.conf:ro" --entrypoint squid "$(image)" -k parse -f /etc/squid/squid.conf >/dev/null 2>&1 \
    || { echo "squid: squid refuses the new $D/squid.conf (squid -k parse): the running proxy is left as it is"; put_back; return 1; }
}
up() { local ok=0
  for _ in $(seq 1 40); do
    if running && asu podman exec "$C" squid -k check >/dev/null 2>&1; then ok=$((ok + 1)); [ $ok -lt 3 ] || return 0; else ok=0; fi
    sleep 0.5
  done
  echo "squid: $C does not answer (squid -k check) steadily"; return 1; }
start() { asu systemctl --user start "$UNIT" || true; up; }
# reattach <networks read>: every run network attached again, alias egress; a gone one skipped, one attached already left (as pkg/launcher walls.go ensureNetwork), the rest
# attached before a failure is said
reattach() {
  local n out bad=""
  for n in $(printf '%s\n' $1 $(run_nets) | sort -u); do
    [ "$n" != "$P-egress" ] || continue
    asu podman network exists "$n" || { echo "squid: run network $n is gone (its run ended): skipped"; continue; }
    out=$(asu podman network connect --alias egress "$n" "$C" 2>&1) || case $out in *already*) ;; *) echo "$out"; bad="$bad $n";; esac
  done
  [ -z "$bad" ] || { echo "squid: run network(s) that exist but could not be attached:$bad"; return 1; }
}
recreate() {
  local img nets
  img=$(image)
  asu podman image exists "$img" || asu podman pull -q "$img" >/dev/null || { echo "squid: the image $img cannot be pulled: the running proxy is left as it is"; put_back; return 1; }
  parses
  hook before-stop
  asu systemctl --user stop "$UNIT"
  nets=$(attached "$C" | awk '{print $1}')   # after the stop: every network the launcher attached until now
  hook after-read
  asu podman rm -f -v -t 0 "$C-prev" >/dev/null 2>&1 || true; asu podman rename "$C" "$C-prev"
  asu systemctl --user start "$UNIT" || true; hook after-start
  if ! up; then   # the new one is not up: it goes, its files go back, and the old one, still attached to its networks, starts again
    asu systemctl --user stop "$UNIT" || true; asu podman rm -f -v -t 0 "$C" >/dev/null 2>&1 || true; put_back; asu podman rename "$C-prev" "$C"; start || true
    echo "squid: the new container did not come up; the previous one runs again"; return 1
  fi
  reattach "$nets"   # before the old one goes: a failed rm below cannot leave the proxy without its run networks
  hook before-rm-prev; asu podman rm -f -v -t 0 "$C-prev" >/dev/null
  echo "squid: $C made anew; run networks attached again"
}
restart() {
  parses
  asu systemctl --user restart "$UNIT"
  up || { put_back; asu systemctl --user restart "$UNIT"; up || true; echo "squid: the restarted proxy did not come up; it was started again on its previous files"; return 1; }
}
keep_files
bash "$R/ops/squid/install.sh" "$U" "$P" "$INST" "$R"
did=same
if ! asu podman container exists "$C"; then start; reattach ""; did=created
else
  running || start
  why=$(stale)
  if [ -n "$why" ] && [ "$(have_create)" != "$(want_create)" ]; then recreate; did=recreated
  elif [ -n "$why" ] && ! grep -qv '^run network' <<<"$why"; then reattach ""; did="attached ($why)"
  elif [ -n "$why" ]; then
    runs=$(attached "$C" | wc -l); restart
    did="restarted ($(paste -sd ';' <<<"$why"); $((runs - 1)) run network(s) attached: their open connections were cut)"
  fi
fi
s=$(stale); [ -z "$s" ] || { echo "squid: after the refresh the proxy still does not serve this release: $(paste -sd ';' <<<"$s")"; exit 1; }
echo "RESULT squid_refresh=$did"
