#!/usr/bin/env bash
# The second Forgejo Actions runner: it runs the merge gates (.forgejo/workflows/gates.yml, ci/merge-gates.sh) on the host as ao_ci, idempotent.
# Run as root after ops/forgejo/runner.sh (it uses that script's binary /usr/local/bin/forgejo-runner and its registration way):
#   sudo bash ops/forgejo/gates-runner.sh
# Why a second runner: the engine gate needs ao_ci's own podman, the CI postgres and /srv/ao_ci, which the first runner's job containers (user ci, no route out) do not have.
# Label `gates:host`: the `host` scheme runs a job directly on the runner's machine, as the runner's user, with no container. Source: `forgejo-runner generate-config`
# (v13.2.1): "Like: [\"macos-arm64:host\", ...]" under runner.labels, and its `host:` section ("The parent directory of a job's working directory" = workdir_parent).
# ao_ci already runs unreviewed code (the product's CI), so a job as ao_ci adds no user; pull requests to this repo come from the bot and the owner only.
# A card's own new or changed test scripts run here too, before its review (.forgejo/workflows/card-scripts.yml, PAR-279). The accepted risk: that code is unreviewed and can leave things in ao_ci's home
# that a later job trusts. The remedy when in doubt: remove ao_ci and set it up anew (ops/install.sh, then this script).
# The wall around ao_ci (PAR-286): a card's workflow runs here before any approval, so ao_ci and its container ids open no new connection to a private network (nft table
# inet paranoia_ci, paranoia-ci-wall.service, which the runner requires) and no non-root account reaches Tailscale's socket (tailscaled would connect for it, past the wall).
#   bash ops/forgejo/gates-runner.sh --print-rules [--resolv FILE] UID [START:COUNT ...]   prints the rules text and does nothing else (ci/features/ops/ci-network.sh loads it)
# Skipped, in words, when the user ao_ci does not exist (it is made by ops/install.sh). Prints "RESULT changed=<yes|no>" last.
set -euo pipefail
WALL_V4='10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, 169.254.0.0/16' WALL_V6='fc00::/7, fe80::/10'   # privateNets of pkg/domain/integrations without loopback
# resolvers FILE: the name servers of FILE that lie in a refused range, one "ip|ip6 address" per line; a name lookup to them stays open
resolvers() {
  [ -r "$1" ] || return 0
  python3 -I -c 'import ipaddress,sys
nets=[ipaddress.ip_network(n.strip()) for n in sys.argv[2].split(",")]
seen=[]
for l in open(sys.argv[1]):
    f=l.split()
    if len(f)<2 or f[0]!="nameserver": continue
    try: a=ipaddress.ip_address(f[1].split("%")[0])
    except ValueError: continue
    if a not in seen and any(a.version==n.version and a in n for n in nets): seen.append(a); print("ip" if a.version==4 else "ip6", a)' "$1" "$WALL_V4, $WALL_V6"
}
# wall_rules RESOLV_FILE UID [START:COUNT ...]: the whole nft file; loading it swaps the table in one step
wall_rules() {
  local resolv=$1 who=$2 r fam addr proto; shift 2
  for r; do who+=", ${r%:*}-$(( ${r%:*} + ${r#*:} - 1 ))"; done
  cat <<NFT
# written by ops/forgejo/gates-runner.sh: the CI user and its containers open no new connection to a private network
table inet paranoia_ci
delete table inet paranoia_ci
table inet paranoia_ci {
  chain out {
    type filter hook output priority filter; policy accept;
    meta skuid { $who } ct state new jump walled
  }
  chain walled {
    fib daddr type local accept
    fib daddr type { multicast, broadcast } reject with icmpx admin-prohibited
NFT
  while read -r fam addr; do
    [ -n "$fam" ] || continue
    for proto in udp tcp; do echo "    $fam daddr $addr $proto dport 53 accept"; done
  done < <(resolvers "$resolv")
  # IPv4 has no TCP reset: nft sends it in the other machine's name over lo, and Tailscale's rule drops a 100.64/10 source there, so the connect hung (PAR-286). The ICMP
  # answer comes from the box's own address. IPv6 keeps the reset: there the ICMP answer takes a second, or never arrives on a link-local address.
  cat <<NFT
    ip daddr { $WALL_V4 } reject with icmpx admin-prohibited
    ip6 daddr { $WALL_V6 } meta l4proto tcp reject with tcp reset
    ip6 daddr { $WALL_V6 } reject with icmpx admin-prohibited
  }
}
NFT
}
if [ "${1:-}" = --print-rules ]; then
  shift; resolv=/run/systemd/resolve/resolv.conf
  [ "${1:-}" != --resolv ] || { resolv=$2; shift 2; }
  wall_rules "$resolv" "$@"; exit 0
fi
main() { # one function, run with stdin closed (the script may arrive on stdin)
id ao_ci >/dev/null 2>&1 || { echo "RESULT gates_runner=skipped (no user ao_ci: run ops/install.sh first)"; echo "RESULT changed=no"; return 0; }
R_ETC=/etc/forgejo-gates-runner R_BIN=/usr/local/bin/forgejo-runner FJ=/usr/local/bin/forgejo   # own directory: /etc/forgejo-runner is the first runner's (root:ci), never touched here
[ -x $R_BIN ] || { echo "no $R_BIN: run ops/forgejo/runner.sh first"; exit 1; }
AOUID=$(id -u ao_ci); AO_HOME=$(getent passwd ao_ci | cut -d: -f6); W=$AO_HOME/gates-runner
changed=no restart=no
[ "$(loginctl show-user ao_ci -p Linger --value 2>/dev/null)" = yes ] || { loginctl enable-linger ao_ci; changed=yes; }
systemctl start "user@$AOUID.service"

# the wall, before anything of the runner: its rules, its unit, then Tailscale's folder
WALL=/etc/paranoia/ci-wall.nft WU=/etc/systemd/system/paranoia-ci-wall.service resolv=/run/systemd/resolve/resolv.conf
command -v nft >/dev/null || { apt-get install -y nftables </dev/null >/dev/null; changed=yes; }
[ -r $resolv ] || resolv=/etc/resolv.conf
subids=$(awk -F: -v n=ao_ci -v u="$AOUID" '$1==n || $1==u {print $2":"$3}' /etc/subuid)
[ -n "$subids" ] || { echo "no subordinate ids of ao_ci in /etc/subuid: the wall would miss its containers"; exit 1; }
install -d -m 0755 /etc/paranoia
# shellcheck disable=SC2086
wall_rules $resolv "$AOUID" $subids > $WALL.new
wall_load=no
if cmp -s $WALL.new $WALL; then rm -f $WALL.new; else nft -c -f $WALL.new; chmod 0644 $WALL.new; mv $WALL.new $WALL; changed=yes wall_load=yes; fi
cat > $WU.new <<UNIT
[Unit]
Description=Network wall around the CI user ao_ci (no private network for code a card's workflow runs)
DefaultDependencies=no
After=local-fs.target nftables.service
Before=network-pre.target shutdown.target
Wants=network-pre.target
Conflicts=shutdown.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=$(command -v nft) -f $WALL
# a change of the rules is a reload: a restart would restart the runner that requires this unit, and kill its job
ExecReload=$(command -v nft) -f $WALL

[Install]
WantedBy=sysinit.target
UNIT
if cmp -s $WU.new $WU; then rm -f $WU.new; else mv $WU.new $WU; systemctl daemon-reload; changed=yes wall_load=yes; fi
systemctl is-enabled --quiet paranoia-ci-wall.service || { systemctl enable paranoia-ci-wall.service >/dev/null 2>&1; changed=yes; }
if ! systemctl is-active --quiet paranoia-ci-wall.service; then systemctl start paranoia-ci-wall.service; changed=yes
elif [ $wall_load = yes ] || ! nft list table inet paranoia_ci >/dev/null 2>&1; then systemctl reload paranoia-ci-wall.service; changed=yes; fi
open=$(resolvers $resolv | awk '{print $2}' | paste -sd, -)
echo "RESULT ci_wall=active users=$AOUID,$(paste -sd, - <<<"$subids") resolvers_open_on_53=${open:-none}"

# Tailscale runs as root and connects for whoever reaches its socket (mode 0666): its folder is closed to every account but root. A deny for ao_ci alone would leave its
# container ids, which count as "others". tailscaled is not restarted (that can cut an admin's session over the tailnet); the drop-in holds for its next start.
if command -v tailscale >/dev/null && systemctl cat tailscaled.service >/dev/null 2>&1; then
  D=/etc/systemd/system/tailscaled.service.d TD=$D/paranoia-ci-wall.conf
  install -d -m 0755 $D
  printf '%s\n' '# written by ops/forgejo/gates-runner.sh: only root reaches the socket' '[Service]' 'RuntimeDirectoryMode=0750' > $TD.new
  if cmp -s $TD.new $TD; then rm -f $TD.new; else chmod 0644 $TD.new; mv $TD.new $TD; systemctl daemon-reload; changed=yes; fi
  if [ -d /run/tailscale ] && [ "$(stat -c %a /run/tailscale)" != 750 ]; then chmod 0750 /run/tailscale; changed=yes; fi
  op=$(tailscale debug prefs 2>/dev/null | jq -r '.OperatorUser // empty' 2>/dev/null || true)
  echo "RESULT tailscale=closed: an account other than root now needs sudo for the tailscale command${op:+ (the operator account $op too)}; undo: rm $TD, systemctl daemon-reload, chmod 0755 /run/tailscale"
  args=""; ! pid=$(pidof tailscaled) || args=$(tr '\0' ' ' < "/proc/${pid%% *}/cmdline")
  if [[ $args =~ --(socks5-server|outbound-http-proxy-listen) ]]; then
    echo "WARNING: tailscaled has a proxy listener (--socks5-server or --outbound-http-proxy-listen): through it a CI job passes the wall. Switch it off."
  fi
else echo "RESULT tailscale=skipped (not installed)"; fi

install -d -o ao_ci -g ao_ci -m 0750 $W
install -d -o root -g ao_ci -m 0750 $R_ETC
fj_url=$(sed -n 's/^ROOT_URL *= *//p' /etc/forgejo/app.ini)
[ -n "$fj_url" ] || { echo "no ROOT_URL in /etc/forgejo/app.ini"; exit 1; }

# registration as runner.sh does it: a shared secret only root (and the unit's credential) reads; Forgejo registers it idempotently and prints the uuid
[ -s $R_ETC/gates-token ] || { ( umask 077; openssl rand -hex 20 | tr -d '\n' > $R_ETC/gates-token ); changed=yes; }
uuid=$(runuser -u git -- $FJ forgejo-cli actions register --config /etc/forgejo/app.ini --work-path /srv/forgejo \
         --name gates --keep-labels --secret-stdin=1 < $R_ETC/gates-token)
[[ $uuid =~ ^[0-9a-f-]{36}$ ]] || { echo "gates runner registration failed"; exit 1; }

cat > $R_ETC/gates-config.yaml.new <<YAML
log:
  level: info
  job_level: info
runner:
  file: $W/.runner
  capacity: 1
  timeout: 5h   # a full nightly (.forgejo/workflows/nightly.yml) takes 3.5 to 4 h
  shutdown_timeout: 10m
  fetch_interval: 2s
  labels:
    - "gates:host"
cache:
  enabled: false
host:
  workdir_parent: $W/host
server:
  connections:
    forgejo:
      url: $fj_url
      uuid: $uuid
      token_url: file:\$CREDENTIALS_DIRECTORY/token
YAML
if cmp -s $R_ETC/gates-config.yaml.new $R_ETC/gates-config.yaml; then rm -f $R_ETC/gates-config.yaml.new
else chown root:ao_ci $R_ETC/gates-config.yaml.new; chmod 0640 $R_ETC/gates-config.yaml.new; mv $R_ETC/gates-config.yaml.new $R_ETC/gates-config.yaml; changed=yes restart=yes; fi

cat > /etc/systemd/system/forgejo-gates-runner.service.new <<UNIT
[Unit]
Description=Forgejo Actions runner for the merge gates (host jobs as ao_ci)
After=network-online.target forgejo.service user@$AOUID.service paranoia-ci-wall.service
Requires=paranoia-ci-wall.service
Wants=forgejo.service user@$AOUID.service

[Service]
User=ao_ci
Group=ao_ci
WorkingDirectory=$W
Environment=HOME=$AO_HOME XDG_RUNTIME_DIR=/run/user/$AOUID
LoadCredential=token:$R_ETC/gates-token
ExecStart=$R_BIN daemon --config $R_ETC/gates-config.yaml
Restart=always
RestartSec=5s
# memory bound (review 2026-12-12 B3): host jobs (go build, vet, test) run in this unit and peaked at 3.66 GB in 23 days; a job above 5 GB is killed, not the box's other services
MemoryHigh=4G
MemoryMax=5G

[Install]
WantedBy=multi-user.target
UNIT
# needrestart (run by apt after an upgrade) must not restart this runner: a restart kills the job in flight (2026-12-17: a 52-min gates run, no reason in its log).
# New libraries reach it at the next reboot or at this script's own restart.
NR=/etc/needrestart/conf.d/forgejo-gates-runner.conf; install -d -m 0755 /etc/needrestart/conf.d
printf '%s\n' '# written by ops/forgejo/gates-runner.sh: never restart a runner mid-job' '$nrconf{override_rc}{qr(^forgejo-gates-runner\.service$)} = 0;' > $NR.new
if cmp -s $NR.new $NR; then rm -f $NR.new; else chmod 0644 $NR.new; mv $NR.new $NR; changed=yes; fi
U=/etc/systemd/system/forgejo-gates-runner.service
if cmp -s $U.new $U; then rm -f $U.new; else mv $U.new $U; systemctl daemon-reload; changed=yes restart=yes; fi
systemctl is-enabled --quiet forgejo-gates-runner.service || { systemctl enable forgejo-gates-runner.service >/dev/null 2>&1; changed=yes; }
if [ $restart = yes ]; then systemctl restart forgejo-gates-runner.service
elif ! systemctl is-active --quiet forgejo-gates-runner.service; then systemctl start forgejo-gates-runner.service; changed=yes; fi

[ $restart = no ] || for _ in $(seq 30); do j=$(journalctl -u forgejo-gates-runner --since "-2min" --no-pager -q); [[ $j == *"declared successfully"* ]] && break; sleep 1; done
declared=$(journalctl -u forgejo-gates-runner -b --no-pager -q -o cat | grep 'declared successfully' | tail -n 1 | grep -o 'with labels: [^,]*' || true)
echo "RESULT gates_runner uuid=$uuid active=$(systemctl is-active forgejo-gates-runner.service) user=ao_ci linger=$(loginctl show-user ao_ci -p Linger --value) $declared"
echo "RESULT changed=$changed"
}
main </dev/null
