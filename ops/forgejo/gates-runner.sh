#!/usr/bin/env bash
# The second Forgejo Actions runner: it runs the merge gates (.forgejo/workflows/gates.yml, ci/merge-gates.sh) on the host as ao_ci, idempotent.
# Run as root after ops/forgejo/runner.sh (it uses that script's binary /usr/local/bin/forgejo-runner and its registration way):
#   sudo bash ops/forgejo/gates-runner.sh
# Why a second runner: the engine gate needs ao_ci's own podman, the CI postgres and /srv/ao_ci, which the first runner's job containers (user ci, no route out) do not have.
# Label `gates:host`: the `host` scheme runs a job directly on the runner's machine, as the runner's user, with no container. Source: `forgejo-runner generate-config`
# (v13.2.1): "Like: [\"macos-arm64:host\", ...]" under runner.labels, and its `host:` section ("The parent directory of a job's working directory" = workdir_parent).
# ao_ci already runs unreviewed code (the product's CI), so a job as ao_ci adds no user; pull requests to this repo come from the bot and the owner only.
# Skipped, in words, when the user ao_ci does not exist (it is made by ops/install.sh). Prints "RESULT changed=<yes|no>" last.
set -euo pipefail
main() { # one function, run with stdin closed (the script may arrive on stdin)
id ao_ci >/dev/null 2>&1 || { echo "RESULT gates_runner=skipped (no user ao_ci: run ops/install.sh first)"; echo "RESULT changed=no"; return 0; }
R_ETC=/etc/forgejo-gates-runner R_BIN=/usr/local/bin/forgejo-runner FJ=/usr/local/bin/forgejo   # own directory: /etc/forgejo-runner is the first runner's (root:ci), never touched here
[ -x $R_BIN ] || { echo "no $R_BIN: run ops/forgejo/runner.sh first"; exit 1; }
AOUID=$(id -u ao_ci); AO_HOME=$(getent passwd ao_ci | cut -d: -f6); W=$AO_HOME/gates-runner
changed=no restart=no
[ "$(loginctl show-user ao_ci -p Linger --value 2>/dev/null)" = yes ] || { loginctl enable-linger ao_ci; changed=yes; }
systemctl start "user@$AOUID.service"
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
After=network-online.target forgejo.service user@$AOUID.service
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
