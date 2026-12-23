#!/usr/bin/env bash
# The egress proxy serves its release after every install and every deploy (ops/squid/refresh.sh; found 2026-12-16: production's proxy ran a helper of 2026-11-14, because only
# install.sh copied it). Run as a user with rootless podman (the CI user), on a release-shaped copy and the real squid image, under its own prefix:
#   1. two builds of the helper at two revisions are the same bytes (ops/build.sh's flags), so a deploy that did not change the helper does not restart the proxy;
#   2. a rerun of ops/squid/install.sh keeps the never list the launcher wrote (the hosts no run may reach, the floor under an open-egress "*" list);
#   3. the first refresh makes and starts the proxy, which serves the release's helper; a second changes nothing (the same container, not restarted);
#   4. a new helper: the proxy restarts (the same container, so a run network attached stays attached) and serves it; --check, the deploy's health check, says so;
#   5. a helper the proxy does not serve: --check fails and names it;
#   6. a unit whose create line changed (a new image pin, a flag): the container is made anew and the run networks it had are attached again, alias egress.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
P=aocisr; W=${SQUID_REFRESH_WORK:-/srv/ao_ci/data/squidrefresh}; D=$W/squid; REL=$W/rel; UD=$HOME/.config/systemd/user; NET=${P}run1; ME=$(id -un)
cleanup() { systemctl --user stop $P-squid.service >/dev/null 2>&1; systemctl --user disable $P-squid.service >/dev/null 2>&1; rm -f $UD/$P-squid.service; systemctl --user daemon-reload
  podman rm -f -v -t 0 $P-squid >/dev/null 2>&1; podman rm -f -v -t 0 $P-squid-prev >/dev/null 2>&1; podman network rm -f $NET ${P}run0 ${P}run2 ${P}run3 ${P}run4 $P-egress >/dev/null 2>&1; rm -rf "$W"; }
cleanup; trap cleanup EXIT
mkdir -p "$REL/bin" "$REL/ops" "$W/b"; cp -r ops/squid ops/pins.txt "$REL/ops/"
flags() { (cd "$W/b" && echo "$1" > REVISION && eval "echo \"$(sed -n 's/.*go build -trimpath -ldflags "\([^"]*\)".*/\1/p' "$OLDPWD/ops/build.sh" | head -n 1)\""); }
go build -trimpath -ldflags "$(flags aaaa)" -o "$W/b/h1" ./cmd/aclhelper && go build -trimpath -ldflags "$(flags bbbb)" -o "$W/b/h2" ./cmd/aclhelper && go build -o "$W/b/h3" ./cmd/aclhelper \
  || { fail "the helper does not build"; finish; exit; }
cmp -s "$W/b/h1" "$W/b/h2" && pass "1. two release builds of the helper at two revisions are the same bytes" || fail "1. the helper's bytes change with the revision alone: every deploy would restart the proxy"
cp "$W/b/h1" "$REL/bin/aclhelper"
# each step runs as ops/deploy.sh runs it: under env -i with only what deploy.sh passes (SQUID_DIR is what it passes for the CI proxy; HOME and PATH are the session's); the
# release copy carries its own ops/pins.txt, which the step must load itself (2026-12-16: "IMG_SQUID: pins missing" stopped the first deploy of 2.1.29)
step() { env -i PATH="$PATH" HOME="$HOME" SQUID_DIR=$D ${AO_SQUID_TEST_HOOK:+AO_SQUID_TEST_HOOK=$AO_SQUID_TEST_HOOK} bash "$@"; }
refresh() { step "$REL/ops/squid/refresh.sh" "$ME" $P ci-sr "$REL" "$@"; }
served() { podman exec $P-squid cat /etc/squid/aclhelper 2>/dev/null | sha256sum | cut -c1-64; }
sha() { sha256sum < "$1" | cut -c1-64; }
state() { podman container inspect $P-squid --format '{{.Id}} {{.State.StartedAt}}' 2>/dev/null; }
nets() { podman container inspect $P-squid --format '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}={{join $v.Aliases ","}} {{end}}' 2>/dev/null; }
podman image exists "$IMG_SQUID" || podman pull -q "$IMG_SQUID" >/dev/null
step "$REL/ops/squid/install.sh" "$ME" $P ci-sr "$REL" >/dev/null && echo real.test > "$D/lists/never.list" \
  && step "$REL/ops/squid/install.sh" "$ME" $P ci-sr "$REL" >/dev/null
[ "$(cat "$D/lists/never.list" 2>/dev/null)" = real.test ] && pass "2. a rerun of ops/squid/install.sh keeps the never list" || fail "2. a rerun of ops/squid/install.sh emptied the never list (open-egress runs would reach the real site until the next run starts)"
[ -f "$REL/ops/squid/refresh.sh" ] || { fail "3. ops/squid/refresh.sh does not exist: nothing makes the running proxy serve its release"; finish; exit; }
out=$(refresh 2>&1) && [ "$(served)" = "$(sha "$REL/bin/aclhelper")" ] && pass "3. the first refresh starts the proxy and it serves the release's helper ($(tail -n 1 <<<"$out"))" || { fail "3. first refresh: $(tail -n 4 <<<"$out")"; finish; exit; }
s0=$(state); out=$(refresh 2>&1)
[ "$(state)" = "$s0" ] && grep -q 'squid_refresh=same' <<<"$out" && pass "3. a second refresh changes nothing (the same container, not restarted)" || fail "3. a second refresh: $s0 -> $(state): $out"
runnet() { podman network create --internal --subnet 10.91.$2.0/24 --label ao.instance=ci-sr --label ao.run=$1 $1 >/dev/null; }   # a run network as the launcher makes it (pkg/launcher walls.go createArgs)
runnet $NET 241 >/dev/null && podman network connect --alias egress $NET $P-squid
id0=$(state); id0=${id0%% *}; cp "$W/b/h3" "$REL/bin/aclhelper"; out=$(refresh 2>&1)
[ "$(served)" = "$(sha "$W/b/h3")" ] && grep -q 'squid_refresh=restarted' <<<"$out" && pass "4. a new helper: the proxy restarted and serves it ($(grep RESULT <<<"$out" | tail -n 1))" || fail "4. new helper not served: $out"
s=$(state); [ "${s%% *}" = "$id0" ] && [[ " $(nets) " == *" $NET=egress"[,\ ]* ]] && pass "4. the same container, the run network still attached" || fail "4. container $id0 -> ${s%% *}, networks: $(nets)"
refresh --check >/dev/null 2>&1 && pass "4. --check: the proxy serves the release" || fail "4. --check refused a current proxy: $(refresh --check 2>&1)"
cp "$W/b/h2" "$D/aclhelper.new" && mv -f "$D/aclhelper.new" "$D/aclhelper"; cp "$W/b/h2" "$REL/bin/aclhelper"
out=$(refresh --check 2>&1); [ $? != 0 ] && grep -q aclhelper <<<"$out" && pass "5. --check fails on a helper the proxy does not serve: $(tail -n 1 <<<"$out" | cut -c1-140)" || fail "5. --check passed a stale proxy: $out"
sed -i 's/--label ao.infra=@INSTANCE@/--label ao.infra=@INSTANCE@ --label ao.test=sr2/' "$REL/ops/squid/ao-squid.service.in"; out=$(refresh 2>&1)
s=$(state); [ "${s%% *}" != "$id0" ] && grep -q 'squid_refresh=recreated' <<<"$out" && pass "6. a new create line: the container was made anew" || fail "6. not recreated: $out"
[[ " $(nets) " == *" $NET=egress"[,\ ]* ]] && [ "$(served)" = "$(sha "$W/b/h2")" ] && refresh --check >/dev/null 2>&1 && pass "6. the run network is attached again (alias egress) and the proxy serves the release" || fail "6. networks $(nets); check: $(refresh --check 2>&1)"
attached() { [[ " $(nets) " == *" $1=egress"[,\ ]* ]]; }
runnet ${P}run2 242; out=$(refresh --check 2>&1)
[ $? != 0 ] && grep -q "${P}run2" <<<"$out" && pass "7. --check fails on a live run network the proxy is not attached to: $(cut -c1-140 <<<"$out")" || fail "7. --check passed with ${P}run2 unattached: $out"
podman network connect --alias egress ${P}run2 $P-squid; runnet ${P}run0 240 && podman network connect --alias egress ${P}run0 $P-squid
cat > "$W/hook.sh" <<H
#!/bin/sh
# before-stop: the launcher attaches a new run's network; after-read: a run ends, its network goes
case \$1 in
  before-stop) podman network create --internal --subnet 10.91.243.0/24 --label ao.instance=ci-sr --label ao.run=${P}run3 ${P}run3 >/dev/null && podman network connect --alias egress ${P}run3 $P-squid;;
  after-read) podman network disconnect -f ${P}run0 $P-squid >/dev/null 2>&1; podman network disconnect -f ${P}run0 $P-squid-prev >/dev/null 2>&1; podman network rm -f ${P}run0 >/dev/null;;
esac
H
chmod +x "$W/hook.sh"; sed -i 's/--label ao.test=sr2/--label ao.test=sr3/' "$REL/ops/squid/ao-squid.service.in"
out=$(AO_SQUID_TEST_HOOK=$W/hook.sh refresh 2>&1); rc=$?
[ $rc = 0 ] && grep -q 'squid_refresh=recreated' <<<"$out" && pass "8. a recreate while runs start and end finishes ($(grep -c gone <<<"$out") vanished network skipped)" || fail "8. recreate with a network gone in the window: exit $rc: $(tail -n 3 <<<"$out")"
attached $NET && attached ${P}run2 && attached ${P}run3 && pass "8. every live run network is attached again, alias egress, the one attached in the window too" || fail "8. networks after the recreate: $(nets)"
refresh --check >/dev/null 2>&1 && pass "8. --check: current" || fail "8. --check: $(refresh --check 2>&1)"
s0=$(state); cp "$REL/ops/squid/ao-squid.service.in" "$W/unit.keep"; sed -i 's#@IMAGE@#localhost/ao-no-such-image:1#' "$REL/ops/squid/ao-squid.service.in"
out=$(refresh 2>&1); rc=$?
[ $rc != 0 ] && grep -q 'cannot be pulled' <<<"$out" && pass "9. an image that cannot be pulled: the refresh fails in words ($(grep 'cannot be pulled' <<<"$out" | cut -c1-120))" || fail "9. unpullable image: exit $rc: $(tail -n 3 <<<"$out")"
[ "$(state)" = "$s0" ] && attached $NET && attached ${P}run2 && attached ${P}run3 && [ "$(served)" = "$(sha "$W/b/h2")" ] && pass "9. and the old proxy runs on, untouched, with every run network" || fail "9. the old proxy was touched: $s0 -> $(state), networks $(nets)"
cp "$W/unit.keep" "$REL/ops/squid/ao-squid.service.in"
# the deploy: the proxy is refreshed by an EXECUTED top-level line before migrate (not a comment, not inside a block), which stops the deploy on failure; a proxy failure never
# reaches the rollback or the database restore. Checked on deploy.sh and, to show it can fail, on a copy whose refresh line is commented out.
step10() { local ref mig
  ref=$(grep -nE '^([a-z]+=\$\()?bash "\$R/ops/squid/refresh.sh" \$APP_U ' "$1" | grep -v -- '--check' | head -n 1); mig=$(grep -n '^aorun migrate' "$1" | head -n 1 | cut -d: -f1)
  [ -n "$ref" ] && [ -n "$mig" ] && [ "${ref%%:*}" -lt "$mig" ] && grep -qE 'exit [13]' <<<"$ref"; }
step10 ops/deploy.sh && pass "10. ops/deploy.sh runs the proxy refresh (a top-level line) before migrate and stops there on failure" || fail "10. ops/deploy.sh does not run the proxy refresh before migrate as a top-level line that stops the deploy on failure"
sed -E 's|^([a-z]+=\$\()?bash "\$R/ops/squid/refresh.sh" \$APP_U |# &|' ops/deploy.sh > "$W/deploy-commented.sh"; step10 "$W/deploy-commented.sh" && fail "10. step 10 passes a deploy.sh whose refresh line is commented out" || pass "10. and the step fails on a copy whose refresh line is a comment"
grep -E '^healthy "\$rev"' ops/deploy.sh | grep proxy_serves >/dev/null && fail "10. a proxy that fails its check after a healthy app sends the deploy into the rollback (and a database restore)" || pass "10. a proxy check never leads into the rollback"
# 11. the attach-only path (a run network without the proxy, nothing else stale) with other run networks attached already: podman's "already connected" is no failure
runnet ${P}run4 244; out=$(refresh 2>&1); rc=$?
[ $rc = 0 ] && attached ${P}run4 && attached $NET && pass "11. a run network without the proxy is attached, the ones attached already are left ($(grep RESULT <<<"$out" | tail -n 1 | cut -c1-80))" || fail "11. attach-only path: exit $rc: $(tail -n 2 <<<"$out")"
# 12. a squid.conf squid refuses, on the recreate path (a new create line) and on the restart path (the config alone): the refresh fails, the running proxy is left as it was,
# serving the config it had, and the files on disk are the ones it serves (a later restart of it starts the good config)
cp "$REL/ops/squid/squid.conf" "$W/conf.keep"; echo 'http_port notaport' >> "$REL/ops/squid/squid.conf"; conf0=$(podman exec $P-squid cat /etc/squid/squid.conf | sha256sum)
for path in recreate restart; do
  [ $path = restart ] || sed -i 's/--label ao.test=sr3/--label ao.test=sr4/' "$REL/ops/squid/ao-squid.service.in"
  s0=$(state); out=$(refresh 2>&1); rc=$?
  [ $rc != 0 ] && [ "$(state)" = "$s0" ] && running=$(podman container inspect $P-squid --format '{{.State.Running}}') && [ "$running" = true ] \
    && [ "$(podman exec $P-squid cat /etc/squid/squid.conf | sha256sum)" = "$conf0" ] && [ "$(sha256sum < "$D/squid.conf")" = "$conf0" ] && attached $NET && attached ${P}run4 \
    && pass "12. $path path, a config squid refuses: the refresh fails ($(grep -m1 -i 'squid.conf\|not\b' <<<"$out" | cut -c1-90)), the old proxy runs on, its config back on disk" \
    || fail "12. $path path with a bad config: exit $rc, state $s0 -> $(state), $(tail -n 2 <<<"$out")"
  [ $path = restart ] || sed -i 's/--label ao.test=sr4/--label ao.test=sr3/' "$REL/ops/squid/ao-squid.service.in"
done
cp "$W/conf.keep" "$REL/ops/squid/squid.conf"; refresh >/dev/null 2>&1
# 13. a recreate attaches the run networks to the new proxy BEFORE the old one is removed (a failed rm must not leave the proxy detached)
printf '#!/bin/sh\n[ "$1" != before-rm-prev ] || podman container inspect %s --format "{{range \\$k, \\$v := .NetworkSettings.Networks}}{{\\$k}} {{end}}" > %s\n' $P-squid "$W/at-rm" > "$W/hook13.sh"; chmod +x "$W/hook13.sh"
sed -i 's/--label ao.test=sr3/--label ao.test=sr5/' "$REL/ops/squid/ao-squid.service.in"; out=$(AO_SQUID_TEST_HOOK=$W/hook13.sh refresh 2>&1); rc=$?
[ $rc = 0 ] && grep -q "$NET" "$W/at-rm" 2>/dev/null && grep -q "${P}run4" "$W/at-rm" && pass "13. the new proxy had every run network before the old one was removed" || fail "13. at the old one's removal the new proxy had: $(cat "$W/at-rm" 2>/dev/null) (exit $rc)"
refresh --check >/dev/null 2>&1 && pass "13. --check: current" || fail "13. --check: $(refresh --check 2>&1)"
# 14. a new container that does not come up (stopped once it runs, as a squid that dies would be): the old one, with its run networks, runs again. `systemctl start` returns before the
# container runs, so the hook waits for it before it stops the unit; the waits end a hung test, nothing is asserted on their length.
cat > "$W/hook14.sh" <<H
#!/bin/sh
[ "\$1" = after-start ] || exit 0
i=0; until [ "\$(podman container inspect $P-squid --format '{{.State.Running}}' 2>/dev/null)" = true ]; do i=\$((i+1)); [ \$i -lt 120 ] || exit 0; sleep 0.5; done
: > "$W/stopped14"; systemctl --user stop $P-squid.service
H
chmod +x "$W/hook14.sh"
running14() { local i; for i in $(seq 1 120); do [ "$(podman container inspect $P-squid --format '{{.State.Running}}' 2>/dev/null)" = true ] && return 0; sleep 0.5; done; return 1; }
s0=$(state); sed -i 's/--label ao.test=sr5/--label ao.test=sr6/' "$REL/ops/squid/ao-squid.service.in"; out=$(AO_SQUID_TEST_HOOK=$W/hook14.sh refresh 2>&1); rc=$?
[ $rc != 0 ] && [ -e "$W/stopped14" ] && running14 && [ "$(state | cut -d' ' -f1)" = "${s0%% *}" ] && attached $NET && attached ${P}run4 \
  && pass "14. a new proxy that does not come up: the refresh fails and the old one runs again with its run networks ($(grep -m1 'did not come up' <<<"$out" | cut -c1-80))" \
  || fail "14. exit $rc, new one ran and was stopped: $([ -e "$W/stopped14" ] && echo yes || echo no), ${s0%% *} -> $(state), running $(podman container inspect $P-squid --format '{{.State.Running}}' 2>&1), networks $(nets); the refresh said: $(tail -n 8 <<<"$out")"
sed -i 's/--label ao.test=sr6/--label ao.test=sr5/' "$REL/ops/squid/ao-squid.service.in"
finish
