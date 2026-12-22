#!/usr/bin/env bash
# Forgejo on this box, idempotent. Run as root by ops/install.sh, with the pins exported and ACCESS (the recorded access choice, ops/instance.sh) in the environment.
# Root downloads the binary itself and checks its sha256. Git over HTTP(S) only (no SSH).
# Listens on loopback. ACCESS=tailscale: the tailnet reaches it through `tailscale serve` on its own https port. ACCESS=local: an SSH tunnel to the loopback port. No public port.
# Prints "RESULT changed=<yes|no>" last, so a second run can show it changed nothing.
set -euo pipefail
main() { # one function, run with stdin closed: the script itself arrives on stdin, so nothing below may read it
: "${FORGEJO_VERSION:?pins missing}" "${FORGEJO_URL:?pins missing}" "${FORGEJO_SHA256:?pins missing}" "${ACCESS:?the access choice missing (ops/install.sh passes it)}"
FJ_PORT=${FJ_PORT:-3030}         # loopback HTTP
FJ_TS_PORT=${FJ_TS_PORT:-3443}   # tailnet HTTPS
FJ_DATA=/srv/forgejo FJ_ETC=/etc/forgejo FJ_BIN=/usr/local/bin/forgejo
changed=no restart=no

# binary
if ! { [ -x $FJ_BIN ] && echo "$FORGEJO_SHA256  $FJ_BIN" | sha256sum -c --status; }; then
  t=$(mktemp); curl -4 -fsSL "$FORGEJO_URL" -o "$t"
  echo "$FORGEJO_SHA256  $t" | sha256sum -c --status || { echo "forgejo sha256 mismatch"; rm -f "$t"; exit 1; }
  install -m 0755 -o root -g root "$t" $FJ_BIN; rm -f "$t"; changed=yes restart=yes
fi

# user and directories: data is git's, config and secrets are root's (git reads them)
id git >/dev/null 2>&1 || { useradd --system --user-group --home-dir $FJ_DATA --no-create-home --shell /usr/sbin/nologin git; changed=yes; }
install -d -o git -g git -m 0750 $FJ_DATA $FJ_DATA/data $FJ_DATA/repos $FJ_DATA/log $FJ_DATA/custom
install -d -o root -g git -m 0750 $FJ_ETC $FJ_ETC/secrets
for s in SECRET_KEY INTERNAL_TOKEN JWT_SECRET; do
  f=$FJ_ETC/secrets/$s
  [ -s "$f" ] && continue
  ( umask 027; runuser -u git -- $FJ_BIN generate secret "$s" > "$f.new" ); chgrp git "$f.new"; mv "$f.new" "$f"; changed=yes
done

# Postgres: peer auth over the local socket, so the role is the OS user's name
pg() { sudo -u postgres psql -v ON_ERROR_STOP=1 -tAc "$1"; }
[ "$(pg "select 1 from pg_roles where rolname='git'")" = 1 ] || { pg 'CREATE ROLE git LOGIN'; changed=yes; }
[ "$(pg "select 1 from pg_database where datname='forgejo'")" = 1 ] \
  || { pg "CREATE DATABASE forgejo OWNER git ENCODING 'UTF8' LC_COLLATE 'C.UTF-8' LC_CTYPE 'C.UTF-8' TEMPLATE template0"; changed=yes; }

# app.ini from the template below; Forgejo never writes it (all secrets come from files)
# the address people use: the tailnet name behind serve, or the loopback port at the end of an SSH tunnel (ssh -L <port>:127.0.0.1:<port>); cookies are secure on https only
if [ "$ACCESS" = tailscale ]; then
  host=$(tailscale status --json | jq -r '.Self.DNSName' | sed 's/\.$//')
  [ -n "$host" ] && [ "$host" != null ] || { echo "no tailnet name"; exit 1; }
  root=https://$host:$FJ_TS_PORT/ secure=true
else host=127.0.0.1 root=http://127.0.0.1:$FJ_PORT/ secure=false; fi
cat > $FJ_ETC/app.ini.new <<INI
APP_NAME = Forgejo
RUN_USER = git
RUN_MODE = prod
WORK_PATH = $FJ_DATA

[server]
PROTOCOL = http
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $FJ_PORT
DOMAIN = $host
ROOT_URL = $root
LOCAL_ROOT_URL = http://127.0.0.1:$FJ_PORT/
APP_DATA_PATH = $FJ_DATA/data
DISABLE_SSH = true
START_SSH_SERVER = false
LFS_START_SERVER = false
OFFLINE_MODE = true

[database]
DB_TYPE = postgres
HOST = /var/run/postgresql
NAME = forgejo
USER = git
PASSWD =
SSL_MODE = disable

[repository]
ROOT = $FJ_DATA/repos
DEFAULT_PRIVATE = private
DEFAULT_PUSH_CREATE_PRIVATE = true
ENABLE_PUSH_CREATE_USER = false
ENABLE_PUSH_CREATE_ORG = false

[security]
INSTALL_LOCK = true
SECRET_KEY_URI = file:$FJ_ETC/secrets/SECRET_KEY
INTERNAL_TOKEN_URI = file:$FJ_ETC/secrets/INTERNAL_TOKEN

[oauth2]
ENABLED = false
JWT_SECRET_URI = file:$FJ_ETC/secrets/JWT_SECRET

[service]
DISABLE_REGISTRATION = true
REQUIRE_SIGNIN_VIEW = true
DEFAULT_KEEP_EMAIL_PRIVATE = true
DEFAULT_ALLOW_CREATE_ORGANIZATION = false
ENABLE_NOTIFY_MAIL = false

[openid]
ENABLE_OPENID_SIGNIN = false
ENABLE_OPENID_SIGNUP = false

[mailer]
ENABLED = false

[session]
PROVIDER = db
COOKIE_SECURE = $secure

[log]
MODE = console
LEVEL = Info
ROOT_PATH = $FJ_DATA/log

[actions]
ENABLED = true
# Forgejo stops a running task after ENDLESS_TASK_TIMEOUT (default 3h, custom/conf/app.example.ini); the nightly may run 4 h, so it matches the gates runner (ops/forgejo/gates-runner.sh)
ENDLESS_TASK_TIMEOUT = 5h

[cron.update_checker]
ENABLED = false
INI
if cmp -s $FJ_ETC/app.ini.new $FJ_ETC/app.ini; then rm -f $FJ_ETC/app.ini.new
else chown root:git $FJ_ETC/app.ini.new; chmod 0640 $FJ_ETC/app.ini.new; mv $FJ_ETC/app.ini.new $FJ_ETC/app.ini; changed=yes restart=yes; fi

# unit
cat > /etc/systemd/system/forgejo.service.new <<UNIT
[Unit]
Description=Forgejo
After=network.target postgresql.service
Wants=postgresql.service

[Service]
User=git
Group=git
WorkingDirectory=$FJ_DATA
Environment=USER=git HOME=$FJ_DATA FORGEJO_WORK_DIR=$FJ_DATA
ExecStart=$FJ_BIN web --config $FJ_ETC/app.ini --work-path $FJ_DATA
Restart=always
RestartSec=2s
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ReadWritePaths=$FJ_DATA

[Install]
WantedBy=multi-user.target
UNIT
if cmp -s /etc/systemd/system/forgejo.service.new /etc/systemd/system/forgejo.service; then rm -f /etc/systemd/system/forgejo.service.new
else mv /etc/systemd/system/forgejo.service.new /etc/systemd/system/forgejo.service; systemctl daemon-reload; changed=yes restart=yes; fi
systemctl is-enabled forgejo.service >/dev/null 2>&1 || { systemctl enable forgejo.service >/dev/null 2>&1; changed=yes; }
if [ $restart = yes ]; then systemctl restart forgejo.service
elif ! systemctl is-active --quiet forgejo.service; then systemctl start forgejo.service; changed=yes; fi
for _ in $(seq 60); do curl -fsS -m 2 "http://127.0.0.1:$FJ_PORT/api/healthz" >/dev/null 2>&1 && break; sleep 1; done
echo "RESULT forgejo=$(runuser -u git -- $FJ_BIN --version | awk '{print $3}') health=$(curl -s -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$FJ_PORT/api/healthz")"

# tailnet: one more https port in front of loopback; the other serve entries stay as they are. local: an entry an earlier tailscale run made (this port, to Forgejo) goes.
want="http://127.0.0.1:$FJ_PORT"
if [ "$ACCESS" = tailscale ]; then
  have=$(tailscale serve status --json | jq -r --arg k "$host:$FJ_TS_PORT" '.Web[$k].Handlers["/"].Proxy // empty')
  if [ "$have" != "$want" ]; then tailscale serve --bg --https="$FJ_TS_PORT" "$want" >/dev/null; changed=yes; fi
elif command -v tailscale >/dev/null && [ "$(tailscale serve status --json 2>/dev/null | jq -r --arg p ":$FJ_TS_PORT" '.Web // {} | to_entries[] | select(.key | endswith($p)) | .value.Handlers["/"].Proxy')" = "$want" ]; then
  tailscale serve --https="$FJ_TS_PORT" off >/dev/null; changed=yes
fi
echo "RESULT url=$root loopback=$want/"

# no public port: the public address does not answer on either port
pub=$(ip -4 route get 1.1.1.1 | awk '{for (i=1;i<NF;i++) if ($i=="src") print $(i+1)}')
open=""
curl -s -m 3 -o /dev/null "http://$pub:$FJ_PORT/" && open="$open $FJ_PORT"
curl -sk -m 3 -o /dev/null "https://$pub:$FJ_TS_PORT/" && open="$open $FJ_TS_PORT"
[ -z "$open" ] || { echo "public address answers on:$open"; exit 1; }
echo "RESULT public_closed=yes"
echo "RESULT changed=$changed"
}
main </dev/null
