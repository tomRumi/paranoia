#!/usr/bin/env bash
# Slice-end step 7 (ops/outside-observed.sh) asks the product's own health path and shows the connector's own words (slice-end #3: the script ran the connector itself without its secrets and printed
# "unreadable", losing the connector's words, so a healthy site read red and a broken one would have too). Here the real script and the real `ao connhealth` run against a stand-in admin socket and
# a stand-in owner instance (python, local), in each answer the broker can give: healthy -> green with its points; the connector refused or answered non-JSON -> red AND its words are in the output;
# the project is on no instance -> said in words, not an error. The connector call itself, through the real runner, is tested in cmd/ao/connhealth_test.go and pkg/connector.
set -euo pipefail; cd "$(dirname "$0")/../.."
T=$(mktemp -d); trap 'kill $(cat $T/pid 2>/dev/null) 2>/dev/null || true; rm -rf $T' EXIT
cat > $T/stub.py <<'PY'
import http.server, os, socketserver, sys, threading
T = sys.argv[1]
class Admin(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_POST(self):
        status, body = open(T + "/answer").read().split("\n", 1)
        self.send_response(int(status)); self.send_header("Content-Length", str(len(body.encode()))); self.end_headers(); self.wfile.write(body.encode())
class Owner(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        b = {"/healthz": b'{"ok":true}', "/s.css": b"body{}"}.get(self.path, b'<html><head><link rel="stylesheet" href="/s.css"></head><body>board</body></html>')
        self.send_response(200); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
class U(socketserver.UnixStreamServer):
    def get_request(self):
        r, _ = super().get_request(); return r, ("local", 0)
adm = U(T + "/admin.sock", Admin); own = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Owner)
open(T + "/port", "w").write(str(own.server_address[1]))
threading.Thread(target=adm.serve_forever, daemon=True).start(); own.serve_forever()
PY
python3 $T/stub.py $T & echo $! > $T/pid
for i in $(seq 50); do [ -s $T/port ] && break; sleep 0.1; done; [ -s $T/port ] || { echo "observed-step7: the stand-in did not start"; exit 1; }
SLUG=site; mkdir -p $T/cfg/projects/$SLUG; echo '{"connector":"fake"}' > $T/cfg/projects/$SLUG/settings.json; export AO_CONFIG_DIR=$T/cfg   # a stand-in owner config with one connector project
observe() { # <HTTP status> <body> : the stand-in broker answers every connector health call so; prints the script's output, sets $rc
  printf '%s\n%s' "$1" "$2" > $T/answer
  out=$(AO_OBSERVE_SOCK=$T/admin.sock AO_HOST=127.0.0.1:$(cat $T/port) ops/outside-observed.sh 2>&1) && rc=0 || rc=$?
}
want() { # <name> <expected rc> <words that must be in the output...>
  local name=$1 erc=$2 w; shift 2
  [ "$rc" = "$erc" ] || { echo "FAIL observed-step7 ($name): the script exited $rc, wanted $erc"; echo "$out"; exit 1; }
  for w in "$@"; do case "$out" in *"$w"*) ;; *) echo "FAIL observed-step7 ($name): the output lacks '$w'"; echo "$out"; exit 1;; esac; done
  case "$out" in *unreadable*|*"Expecting value"*) echo "FAIL observed-step7 ($name): the connector's words were replaced"; echo "$out"; exit 1;; esac
  echo "ok   observed-step7: $name"
}
observe 200 '{"ok":true,"problems":[],"points":{"front":"ok","touched":"ok"}}'
want "a healthy connector is green, with its points" 0 "$SLUG: health OK (2 points, 0 bad)" "OUTSIDE SYSTEMS OBSERVED: all work"
observe 200 '{"ok":false,"problems":["the front page answers 500"],"points":{"front":"bad","touched":"ok"}}'
want "an unhealthy target is red and says why" 1 "health RED: the front page answers 500" "(2 points, 1 bad)" "OUTSIDE SYSTEMS OBSERVED: RED"
observe 200 'this is not json at all'
want "a non-JSON answer is red and shows what the connector printed" 1 "health RED" "this is not json at all" "OUTSIDE SYSTEMS OBSERVED: RED"
observe 502 'the connector'"'"'s health failed (exit status 1): the secrets SITE_USER and SITE_PASS were not given'
want "a connector that refuses is red in its own words" 1 "health RED" "the secrets SITE_USER and SITE_PASS were not given" "OUTSIDE SYSTEMS OBSERVED: RED"
observe 404 "no project \"$SLUG\""
want "a project the instance does not hold is said in words" 0 "not on this instance" "OUTSIDE SYSTEMS OBSERVED: all work"
echo "observed-step7 OK"
