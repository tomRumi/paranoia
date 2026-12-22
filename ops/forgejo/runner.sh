#!/usr/bin/env bash
# The Forgejo Actions runner on this box, idempotent. Run as root after ops/forgejo/install.sh, with ops/pins.txt and the
# committed sources of the proxy in front (from the checkout):
#   { cat ops/pins.txt; printf 'SRC_TGZ=%s\n' "$(git archive HEAD ops/squid cmd/aclhelper go.mod | gzip | base64 | tr -d '\n')"
#     cat ops/forgejo/runner.sh; } | sudo bash -s
# The runner runs as `ci` (nologin, linger) and starts jobs in ci's rootless podman through ci's podman.socket.
# Jobs do not get the socket: the runner finds it through DOCKER_HOST and container.docker_host is "-".
# Jobs run on an internal network whose one exit is a proxy that lets through Forgejo's host:port only (the CI wall below).
# Prints "RESULT changed=<yes|no>" last.
set -euo pipefail
main() { # one function, run with stdin closed: the script itself arrives on stdin, so nothing below may read it
: "${RUNNER_VERSION:?pins missing}" "${RUNNER_URL:?pins missing}" "${RUNNER_SHA256:?pins missing}" "${IMG_DEBIAN:?pins missing}"
: "${IMG_SQUID:?pins missing}" "${IMG_GOLANG:?pins missing}" "${SRC_TGZ:?proxy sources missing (see the header)}"
CI_HOME=/srv/ci CI_SUB=${CI_SUB:-920000}   # subuid/subgid start, 65536 ids
CI_NET=ci-jobs CI_NET24=${CI_NET24:-10.89.240}   # the job network and its /24
R_ETC=/etc/forgejo-runner R_BIN=/usr/local/bin/forgejo-runner FJ=/usr/local/bin/forgejo
changed=no restart=no

# user: nologin shell, own subuid range, linger (user units without a login)
if ! id ci >/dev/null 2>&1; then
  awk -F: -v a=$CI_SUB -v b=$((CI_SUB+65535)) '!($2+$3-1 < a || $2 > b) {print "subid range taken by " $1; bad=1} END {exit bad}' /etc/subuid /etc/subgid
  useradd --system --user-group --home-dir $CI_HOME --create-home --shell /usr/sbin/nologin ci
  usermod --add-subuids $CI_SUB-$((CI_SUB+65535)) --add-subgids $CI_SUB-$((CI_SUB+65535)) ci
  changed=yes
fi
chmod 0750 $CI_HOME
grep -q "^ci:" /etc/subuid && grep -q "^ci:" /etc/subgid || { echo "ci has no subuid/subgid range"; exit 1; }
CIUID=$(id -u ci)
as_ci() { runuser -u ci -- env HOME=$CI_HOME XDG_RUNTIME_DIR=/run/user/$CIUID bash -c "cd $CI_HOME && $*"; }
[ "$(loginctl show-user ci -p Linger --value 2>/dev/null)" = yes ] || { loginctl enable-linger ci; changed=yes; }
systemctl start "user@$CIUID.service"
systemctl --user -M ci@ is-enabled --quiet podman.socket 2>/dev/null || { systemctl --user -M ci@ enable podman.socket >/dev/null 2>&1; changed=yes; }
systemctl --user -M ci@ is-active --quiet podman.socket || systemctl --user -M ci@ start podman.socket
install -d -o ci -g ci -m 0750 $CI_HOME/runner

# binary
if ! { [ -x $R_BIN ] && echo "$RUNNER_SHA256  $R_BIN" | sha256sum -c --status; }; then
  t=$(mktemp); curl -4 -fsSL "$RUNNER_URL" -o "$t"
  echo "$RUNNER_SHA256  $t" | sha256sum -c --status || { echo "forgejo-runner sha256 mismatch"; rm -f "$t"; exit 1; }
  install -m 0755 -o root -g root "$t" $R_BIN; rm -f "$t"; changed=yes restart=yes
fi

# The runner reaches Forgejo at its ROOT_URL (the tailnet address), because jobs clone from the URL the runner
# connects to and job containers cannot reach the host's loopback.
fj_url=$(sed -n 's/^ROOT_URL *= *//p' /etc/forgejo/app.ini)
[ -n "$fj_url" ] || { echo "no ROOT_URL in /etc/forgejo/app.ini"; exit 1; }

# CI wall. Job containers (they run agent-written code) sit on an internal podman network with no route out; its one exit
# is a squid on that network (ops/squid/install.sh, the proxy AO's runs use) that lets through Forgejo's host:port, which
# the checkout uses, and nothing else. The proxy's files are root-owned next to this config, so ci cannot widen them.
# The policy goes into the proxy's include file (private-ok.conf, squid.conf: "include"): Forgejo's address is private
# (tailnet), so it is named there, with its port as the only one, and a hosts file, because the proxy resolves against
# the host's outside resolvers, which do not know the tailnet name (squid docs: hosts_file).
hp=${fj_url#*://}; hp=${hp%%/*}; fj_host=${hp%%:*}; fj_port=443; [ "$hp" = "$fj_host" ] || fj_port=${hp##*:}
fj_ip=$(getent ahostsv4 "$fj_host" | awk 'NR == 1 {print $1}')
[ -n "$fj_ip" ] || { echo "cannot resolve $fj_host"; exit 1; }
SQ=$R_ETC/squid UD=$CI_HOME/.config/systemd/user
sq_sum() { { find $SQ -type f -exec sha256sum {} + 2>/dev/null | sort; cat $UD/ci-squid.service 2>/dev/null || true; } | sha256sum; }
before=$(sq_sum)
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; chmod 0755 "$T"
base64 -d <<<"$SRC_TGZ" | tar -xz -C "$T"; install -d -o ci -g ci "$T/bin"
as_ci "podman image exists $IMG_GOLANG || podman pull -q $IMG_GOLANG >/dev/null"
as_ci "podman run --rm --network none -v $T:/src:ro -v $T/bin:/out -w /src -e GOTOOLCHAIN=local -e GOPROXY=off -e GOFLAGS=-mod=mod \
  -e CGO_ENABLED=0 $IMG_GOLANG go build -trimpath -ldflags=-buildid= -o /out/aclhelper ./cmd/aclhelper"   # the bytes of the release's build (ops/build.sh): ops/deploy.sh's refresh of this proxy finds it current
install -d -o root -g ci -m 0750 $R_ETC
SQUID_DIR=$SQ SQUID_OWNER=root IMG_SQUID=$IMG_SQUID bash "$T/ops/squid/install.sh" ci ci ci "$T" | sed 's/^RESULT /RESULT proxy /'
put() { printf '%s\n' "$2" > "$1.new"; chmod 0644 "$1.new"
  if cmp -s "$1.new" "$1"; then rm -f "$1.new"; else mv "$1.new" "$1"; fi; }
put $SQ/lists/$CI_NET24.list "$fj_host"
put $SQ/lists/hosts "$fj_ip $fj_host"
put $SQ/private-ok.conf "# CI job network (ops/forgejo/runner.sh): the one exit is Forgejo, $fj_host = $fj_ip, port $fj_port.
acl private_ok dst $fj_ip/32
acl SSL_ports port $fj_port
acl Safe_ports port $fj_port
acl ci_forgejo_port port $fj_port
http_access deny !ci_forgejo_port
hosts_file /etc/squid/lists/hosts"
as_ci "podman image exists $IMG_SQUID || podman pull -q $IMG_SQUID >/dev/null"
if ! as_ci "podman network exists $CI_NET"; then
  as_ci "podman network create --internal --subnet $CI_NET24.0/24 $CI_NET >/dev/null"; changed=yes
fi
net=$(as_ci "podman network inspect $CI_NET --format '{{.Internal}} {{range .Subnets}}{{.Subnet}}{{end}}'")
[ "$net" = "true $CI_NET24.0/24" ] || { echo "network $CI_NET is '$net', want internal $CI_NET24.0/24: remove it when no job runs"; exit 1; }
if [ "$before" != "$(sq_sum)" ]; then   # new files or unit: a fresh container (it loses its attachment, made again below)
  systemctl --user -M ci@ stop ci-squid.service >/dev/null 2>&1 || true; as_ci "podman rm -f -v -t 0 ci-squid >/dev/null 2>&1" || true; changed=yes
fi
systemctl --user -M ci@ is-active --quiet ci-squid.service || { systemctl --user -M ci@ start ci-squid.service; changed=yes; }
for _ in $(seq 20); do as_ci "podman container exists ci-squid" && break; sleep 0.5; done
if ! as_ci "podman container inspect ci-squid --format '{{json .NetworkSettings.Networks}}'" | jq -e --arg n $CI_NET 'has($n)' >/dev/null; then
  as_ci "podman network connect --alias egress $CI_NET ci-squid"; changed=yes
fi

# registration: a shared secret only root reads; Forgejo registers it idempotently and prints the runner's uuid.
# The runner gets the secret as a systemd credential, never as a file of its own.
install -d -o root -g ci -m 0750 $R_ETC
[ -s $R_ETC/token ] || { ( umask 077; openssl rand -hex 20 | tr -d '\n' > $R_ETC/token ); changed=yes; }
uuid=$(runuser -u git -- $FJ forgejo-cli actions register --config /etc/forgejo/app.ini --work-path /srv/forgejo \
         --name ci --keep-labels --secret-stdin=1 < $R_ETC/token)
[[ $uuid =~ ^[0-9a-f-]{36}$ ]] || { echo "runner registration failed"; exit 1; }

cat > $R_ETC/config.yaml.new <<YAML
log:
  level: info
  job_level: info
runner:
  file: $CI_HOME/runner/.runner
  capacity: 1
  timeout: 3h
  shutdown_timeout: 10m
  fetch_interval: 2s
  labels:
    - "docker:docker://$IMG_DEBIAN"
  envs:   # the job network's one exit (alias of the proxy on it)
    HTTPS_PROXY: http://egress:3128
    https_proxy: http://egress:3128
cache:
  enabled: false   # its server would listen on the outbound (public) address
container:
  network: $CI_NET
  privileged: false
  options:
  valid_volumes: []
  docker_host: "-"
  force_pull: false
host:
  workdir_parent: $CI_HOME/runner/host
server:
  connections:
    forgejo:
      url: $fj_url
      uuid: $uuid
      token_url: file:\$CREDENTIALS_DIRECTORY/token
YAML
if cmp -s $R_ETC/config.yaml.new $R_ETC/config.yaml; then rm -f $R_ETC/config.yaml.new
else chown root:ci $R_ETC/config.yaml.new; chmod 0640 $R_ETC/config.yaml.new; mv $R_ETC/config.yaml.new $R_ETC/config.yaml; changed=yes restart=yes; fi

# needrestart (run by apt after an upgrade) must not restart this runner: a restart kills the job in flight (2026-12-17: a 52-min gates run, no reason in its log).
# New libraries reach it at the next reboot or at this script's own restart.
NR=/etc/needrestart/conf.d/forgejo-runner.conf; install -d -m 0755 /etc/needrestart/conf.d
printf '%s\n' '# written by ops/forgejo/runner.sh: never restart a runner mid-job' '$nrconf{override_rc}{qr(^forgejo-runner\.service$)} = 0;' > $NR.new
if cmp -s $NR.new $NR; then rm -f $NR.new; else chmod 0644 $NR.new; mv $NR.new $NR; changed=yes; fi
cat > /etc/systemd/system/forgejo-runner.service.new <<UNIT
[Unit]
Description=Forgejo Actions runner (rootless podman of ci)
After=network-online.target forgejo.service user@$CIUID.service
Wants=forgejo.service user@$CIUID.service

[Service]
User=ci
Group=ci
WorkingDirectory=$CI_HOME/runner
Environment=HOME=$CI_HOME XDG_RUNTIME_DIR=/run/user/$CIUID DOCKER_HOST=unix:///run/user/$CIUID/podman/podman.sock
LoadCredential=token:$R_ETC/token
ExecStart=$R_BIN daemon --config $R_ETC/config.yaml
Restart=always
RestartSec=5s
NoNewPrivileges=true
# memory bound (review 2026-12-12 B3): the daemon peaked at 35 MB in 33 days; its jobs run in ci's podman, outside this unit
MemoryHigh=256M
MemoryMax=512M

[Install]
WantedBy=multi-user.target
UNIT
if cmp -s /etc/systemd/system/forgejo-runner.service.new /etc/systemd/system/forgejo-runner.service; then rm -f /etc/systemd/system/forgejo-runner.service.new
else mv /etc/systemd/system/forgejo-runner.service.new /etc/systemd/system/forgejo-runner.service; systemctl daemon-reload; changed=yes restart=yes; fi
systemctl is-enabled --quiet forgejo-runner.service || { systemctl enable forgejo-runner.service >/dev/null 2>&1; changed=yes; }
if [ $restart = yes ]; then systemctl restart forgejo-runner.service
elif ! systemctl is-active --quiet forgejo-runner.service; then systemctl start forgejo-runner.service; changed=yes; fi

# proof: rootless podman answers for ci on its socket, and the runner is online in Forgejo
sock=$(runuser -u ci -- env XDG_RUNTIME_DIR=/run/user/$CIUID curl -s -m 5 --unix-socket /run/user/$CIUID/podman/podman.sock http://d/v4.0.0/libpod/info \
       | jq -r '"rootless=\(.host.security.rootless) version=\(.version.Version) graph=\(.store.graphRoot)"')
echo "RESULT wall network=$CI_NET ($net) proxy=$(systemctl --user -M ci@ is-active ci-squid.service) exit=$fj_host:$fj_port ($fj_ip)"
echo "RESULT podman $sock shell=$(getent passwd ci | cut -d: -f7)"
[ $restart = no ] || for _ in $(seq 30); do grep -q 'declared successfully' < <(journalctl -u forgejo-runner --since "-2min" --no-pager -q) && break; sleep 1; done
declared=$(journalctl -u forgejo-runner -b --no-pager -q -o cat | grep 'declared successfully' | tail -n 1 | grep -o 'with labels: [^,]*' || true)
echo "RESULT runner=$($R_BIN --version 2>&1 | awk '{print $NF}') uuid=$uuid active=$(systemctl is-active forgejo-runner.service) $declared"
echo "RESULT changed=$changed"
}
main </dev/null
