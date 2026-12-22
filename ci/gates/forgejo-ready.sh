#!/usr/bin/env bash
# The Forgejo scripts' readiness probe (ops/forgejo/lib.sh fj_ready) against a stand-in Forgejo that requires sign-in, as the bundled one does (REQUIRE_SIGNIN_VIEW = true,
# ops/forgejo/install.sh): every path answers 403 to a caller without a credential except the health check /api/healthz. Cause it closes: bot.sh waited on /api/v1/version,
# which that Forgejo answers 403, so every fresh product install exited 1 (M3 exit run, 2026-11-19); nothing ran the install path before the merge.
#   signin     /api/healthz 200, the rest 403  -> fj_ready returns 0 (the probe needs no login)
#   unhealthy  every path 403                  -> fj_ready returns 1 (it reads the health check's status, not "answers at all")
#   down       nothing listens                 -> fj_ready returns 1
set -euo pipefail; cd "$(dirname "$0")/../.."
T=$(mktemp -d); trap 'kill $(cat $T/pid 2>/dev/null) 2>/dev/null || true; rm -rf $T' EXIT
cat > $T/stub.py <<'PY'
import http.server, sys
T = sys.argv[1]
class Forgejo(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        healthy = self.path == "/api/healthz" and open(T + "/mode").read() == "signin"
        b = b'{"status":"pass"}' if healthy else b'{"message":"Only signed in user is allowed to call APIs."}'
        self.send_response(200 if healthy else 403); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Forgejo)
open(T + "/port", "w").write(str(s.server_address[1])); s.serve_forever()
PY
printf signin > $T/mode; python3 $T/stub.py $T & echo $! > $T/pid
for _ in $(seq 50); do [ -s $T/port ] && break; sleep 0.1; done; [ -s $T/port ] || { echo "forgejo-ready: the stand-in did not start"; exit 1; }
. ops/forgejo/lib.sh
check() { # <name> <base> <expected rc>
  local rc; FJ_READY_S=2 fj_ready "$2" && rc=0 || rc=$?
  [ "$rc" = "$3" ] || { echo "FAIL forgejo-ready ($1): fj_ready returned $rc, wanted $3"; exit 1; }
  echo "ok   forgejo-ready: $1"
}
base=http://127.0.0.1:$(cat $T/port)
check signin "$base" 0
printf unhealthy > $T/mode; check unhealthy "$base" 1
kill "$(cat $T/pid)"; wait 2>/dev/null || true; check down "$base" 1
echo "forgejo-ready ok"
