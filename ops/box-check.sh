#!/usr/bin/env bash
# ops/box-check.sh : the box check, as root, read-only (paranoia-boxcheck.timer: 3 minutes after every boot, then hourly). It answers "did everything come back, and is nothing
# open to the internet that should not be" for the parts the app cannot see from inside itself. The app's own causes already watch the vault, the egress proxy, the memory service,
# the broker, the disk, failed units, host memory and the nightly backup (pkg/ops); this script adds:
#   reboot    a reboot is pending: /var/run/reboot-required, or the running kernel is not the newest installed one
#   updates   apt has package upgrades pending (the goal is a box that is up to date; the unattended upgrade takes security fixes only)
#   services  an enabled service or timer of the system, or of a lingering user (the app's, the CI's, the admin's), is not running (oneshot services and unmet conditions aside)
#   tailscale the tailnet is up and this machine online in it (only where the install chose the tailnet as its access, ops/instance.sh ACCESS; else there is no such check)
#   served    every port tailscale serve publishes on the tailnet has its local service listening
#   exposure  the firewall is on and drops incoming by default; no allow rule is open to the whole internet (an allow rule must be on tailscale0 or from a private range);
#             no container port is published past the firewall (Docker's DNAT rules bypass ufw) except on loopback
#   bounds    the long-running units that carry memory bounds (ao, both Forgejo runners, ollama: proof 0k) have them live, and the CI user's network wall, where it is
#             installed (ops/forgejo/gates-runner.sh), is loaded
# The outcome is $STATUS (JSON: at, ok, checks [{name, ok, detail}]; mode 644, no secret in it), which the app's box alert reads (pkg/ops BoxCheck): the Health page, the
# deputy-owner's get_health and the phone show it. It changes nothing on the box. Production only (ops/instance.sh MAIN_ONLY): an instance shares the host and has no check of its own.
# Only ci/harness-proof/P0l-box-check.sh sets AO_BOXCHECK_TEST_ROOT (a directory standing in for /, every path below it; the tools are stand-ins on its PATH).
set -uo pipefail; umask 022
R=${AO_BOXCHECK_TEST_ROOT:-}
. "$(dirname "$0")/pins.txt"; . "$(dirname "$0")/instance.sh"
[ -z "$R" ] || ACCESS=$(access_of "$R")
STATUS=$R/var/lib/paranoia/boxcheck/$INST_LABEL.json
checks=()   # one JSON object per check
add() { # name ok detail
  checks+=("$(jq -cn --arg n "$1" --argjson ok "$2" --arg d "$3" '{name:$n, ok:$ok, detail:$d}')")
  printf 'box-check: %-9s %s %s\n' "$1" "$([ "$2" = true ] && echo ok || echo RED)" "$3"
}

# reboot
newest=$(ls "$R"/boot/vmlinuz-* 2>/dev/null | sed 's#.*/vmlinuz-##' | sort -V | tail -n 1); running=$(uname -r)
if [ -e "$R/var/run/reboot-required" ] || { [ -n "$newest" ] && [ "$newest" != "$running" ]; }; then
  why=""; [ -z "$newest" ] || [ "$newest" = "$running" ] || why="kernel $running runs, $newest is installed"
  [ ! -e "$R/var/run/reboot-required" ] || why="${why:+$why; }packages ask for one ($(tr '\n' ' ' < "$R/var/run/reboot-required.pkgs" 2>/dev/null | cut -c1-120))"
  add reboot false "A reboot is pending: $why"
else add reboot true "kernel $running is the newest installed"; fi

# updates: packages apt would upgrade (from the lists apt-daily keeps; nothing is fetched or changed here)
up=$(apt-get -s -o Debug::NoLocking=1 dist-upgrade 2>/dev/null | awk '/^Inst /{print $2}')
if [ -n "$up" ]; then add updates false "$(wc -l <<<"$up") package(s) to upgrade: $(head -n 12 <<<"$up" | tr '\n' ' ')$([ "$(wc -l <<<"$up")" -le 12 ] || echo "...")"
else add updates true "no package upgrade pending"; fi

# services: enabled units that should run and do not
down() { # [user] : enabled services and timers of the system manager, or of user@ USER, that are not active
  local m=(); [ -z "${1:-}" ] || m=(--user -M "$1@")
  systemctl "${m[@]}" list-unit-files --type=service,timer --state=enabled --no-legend --plain 2>/dev/null | awk '{print $1}' | grep -v '@\.' | while read -r u; do
    local t="" a="" c="" r="" x=0 trig=""   # properties come back in systemd's order, not the order asked: read them by name
    while IFS='=' read -r k v; do case $k in Type) t=$v;; ActiveState) a=$v;; ConditionResult) c=$v;; Result) r=$v;; ExecMainExitTimestampMonotonic) x=$v;; TriggeredBy) trig=$v;; esac
    done < <(systemctl "${m[@]}" show "$u" -p Type -p ActiveState -p ConditionResult -p Result -p ExecMainExitTimestampMonotonic -p TriggeredBy 2>/dev/null)
    case $a in active|activating|reloading) continue;; esac
    [ "$c" = no ] && continue                                   # its condition does not hold on this box (no RAID, no snap, ...)
    case $u in *.timer) echo "${1:+$1:}$u"; continue;; esac
    [ "$t" = oneshot ] && continue                              # runs and ends by design
    [ -n "$trig" ] && continue                                  # started on demand by a socket or path unit
    [ "$r" = success ] && [ "${x:-0}" != 0 ] && continue        # ran at this boot and ended cleanly (cloud-init, dmesg)
    echo "${1:+$1:}$u"
  done
}
off=$(down); # a failed unit whose file is gone (load state not-found: a test's transient unit, torn down) has nothing to bring back and is left out
failed=$(systemctl list-units --state=failed --no-legend --plain 2>/dev/null | awk '$2 != "not-found" {print $1}')
for u in $(ls "$R/var/lib/systemd/linger" 2>/dev/null); do off+=$'\n'"$(down "$u")"; failed+=$'\n'"$(systemctl --user -M "$u@" list-units --state=failed --no-legend --plain 2>/dev/null | awk -v p="$u:" '$2 != "not-found" {print p $1}')"; done
off=$(printf '%s\n' "$off" | sed '/^$/d' | sort -u | tr '\n' ' '); failed=$(printf '%s\n' "$failed" | sed '/^$/d' | sort -u | tr '\n' ' ')
if [ -n "$off$failed" ]; then add services false "${off:+not running: $off}${failed:+${off:+; }failed: $failed}"
else add services true "every enabled service and timer runs, the lingering users' too"; fi

# tailscale
if [ "$ACCESS" = tailscale ]; then
ts=$(tailscale status --json 2>/dev/null)
if [ "$(jq -r '.BackendState // ""' <<<"$ts" 2>/dev/null)" = Running ] && [ "$(jq -r '.Self.Online // false' <<<"$ts" 2>/dev/null)" = true ]; then
  add tailscale true "running, $(jq -r '.Self.HostName' <<<"$ts") online at $(jq -r '.Self.TailscaleIPs[0]' <<<"$ts")"
else add tailscale false "tailscale is not running or this machine is offline in the tailnet (state: $(jq -r '.BackendState // "no answer"' <<<"$ts" 2>/dev/null || echo no answer))"; fi
fi

# served: tailscale serve's local targets listen
listen=$(ss -Hltn 2>/dev/null | awk '{print $4}')
targets=$(tailscale serve status --json 2>/dev/null | jq -r '[.. | objects | .Proxy? // empty] | .[]' 2>/dev/null | sort -u)
bad=""; n=0
for t in $targets; do n=$((n+1)); p=${t##*:}; p=${p%%/*}
  grep -qE "(^|[^0-9])(127\.0\.0\.1|0\.0\.0\.0|\*|\[::\]|\[::1\]):$p$" <<<"$listen" || bad+="$t "; done
if [ -n "$bad" ]; then add served false "served on the tailnet but nothing listens: $bad"
else add served true "$n tailnet address(es) served, each with its service listening"; fi

# exposure
uf=$(ufw status verbose 2>/dev/null); open=""
if ! grep -q '^Status: active' <<<"$uf"; then add exposure false "the firewall (ufw) is not active: every listening port is open to the internet"
elif ! grep -qE '^Default: deny \(incoming\)' <<<"$uf"; then add exposure false "the firewall does not drop incoming by default: $(grep '^Default:' <<<"$uf")"
else
  while IFS= read -r l; do
    case $l in *"ALLOW IN"*) ;; *) continue;; esac
    grep -q ' on tailscale0 ' <<<"$l" && continue
    from=$(sed -E 's/.*ALLOW IN +//; s/ +#.*//' <<<"$l")
    grep -qE '^(10\.|172\.(1[6-9]|2[0-9]|3[01])\.|192\.168\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.|fd|fe80)' <<<"$from" && continue
    open+="$(sed -E 's/ +ALLOW IN.*//' <<<"$l") from $from; "
  done <<<"$uf"
  dn=$(iptables -t nat -S DOCKER 2>/dev/null | grep -- '-j DNAT' | grep -v -- '-d 127\.' | grep -oE -- '--dport [0-9]+' | awk '{print $2}' | sort -un | tr '\n' ' ')
  [ -z "$dn" ] || open+="container ports published past the firewall: $dn; "
  if [ -n "$open" ]; then add exposure false "open to the internet: $open"
  else add exposure true "firewall on, incoming dropped by default; allowed only on the tailnet or from private ranges; no container port published"; fi
fi

# bounds
nb=""
for u in "$U_APP" forgejo-runner forgejo-gates-runner ollama; do
  [ "$(systemctl show "$u" -p LoadState --value 2>/dev/null)" = loaded ] || continue
  mx=$(systemctl show "$u" -p MemoryMax --value 2>/dev/null); [ -n "$mx" ] && [ "$mx" != infinity ] || nb+="$u "
done
bad=""
[ -z "$nb" ] || bad="no live memory bound on: $nb(rerun the unit's installer from the release)"
if [ -e "$R/etc/paranoia/ci-wall.nft" ] && ! nft list table inet paranoia_ci >/dev/null 2>&1; then
  bad="${bad:+$bad; }the network wall of the CI user is installed but not loaded (systemctl reload paranoia-ci-wall, or rerun ops/forgejo/gates-runner.sh)"; fi
if [ -n "$bad" ]; then add bounds false "$bad"
else add bounds true "ao, the runners and ollama carry their memory bounds; the CI wall, where installed, is loaded"; fi

ok=true; for c in "${checks[@]}"; do [ "$(jq -r .ok <<<"$c")" = true ] || ok=false; done
install -d -m 0755 "${STATUS%/*}"
printf '%s\n' "${checks[@]}" | jq -s --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson ok $ok '{at:$at, ok:$ok, checks:.}' > "$STATUS.new" && chmod 0644 "$STATUS.new" && mv -f "$STATUS.new" "$STATUS"
echo "box-check: $([ $ok = true ] && echo "all checks pass" || echo "RED, see $STATUS")"
[ $ok = true ]
