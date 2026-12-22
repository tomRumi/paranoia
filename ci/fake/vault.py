#!/usr/bin/env python3
"""CI stand-in for OpenBao (stdlib), for the real-model halves of the CI items (ci/box/M3.2.sh, M3.3.sh): the broker of a CI instance reads the provider key from it exactly as it would from the real
vault (AppRole login, KV v2 data and metadata reads). The values come from the process ENVIRONMENT (FAKE_VAULT_OR, FAKE_VAULT_CC): the root half read them once from the real vault, read only, and
starts this process with them; they are never written to a file, never printed, and the process ends with the item. Writes are refused (403): a test never changes a vault, unless the process was
started with FAKE_VAULT_WRITABLE=1 (slice 4: the CI instance mints the memory tokens of its own namespaces and a project's vault folder). Then a KV v2 write (check-and-set honoured) is kept IN MEMORY
only, in this process, and goes with it; the two provider entries above stay read-only either way.
usage: vault.py PORT      (listens on 127.0.0.1 only)"""
import json, os, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
DATA = {"agent_orchestrator/providers/openrouter": {"api_key": os.environ.get("FAKE_VAULT_OR", "")},
        "agent_orchestrator/providers/anthropic": {"oauth_token": os.environ.get("FAKE_VAULT_CC", "")}}
WRITABLE = os.environ.get("FAKE_VAULT_WRITABLE") == "1"
VER = {}
NOW = time.strftime("%Y-%m-%dT%H:%M:%S.000000000Z", time.gmtime())
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def send(self, code, obj):
        b = json.dumps(obj).encode(); self.send_response(code); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0) or 0))
        if self.path == "/v1/auth/approle/login": return self.send(200, {"auth": {"client_token": "stand-in-token", "lease_duration": 3600}})
        parts = self.path.split("?")[0][len("/v1/"):].split("/", 2)
        key = parts[0] + "/" + parts[2] if len(parts) == 3 else ""
        if WRITABLE and len(parts) == 3 and parts[1] == "data" and self.headers.get("X-Vault-Token") == "stand-in-token" and key not in ("agent_orchestrator/providers/openrouter", "agent_orchestrator/providers/anthropic"):
            req = json.loads(body or b"{}"); cas = (req.get("options") or {}).get("cas")
            if cas is not None and cas != VER.get(key, 0): return self.send(400, {"errors": ["check-and-set parameter did not match the current version"]})
            DATA[key] = req.get("data") or {}; VER[key] = VER.get(key, 0) + 1
            return self.send(200, {"data": {"version": VER[key]}})
        self.send(403, {"errors": ["the stand-in vault takes no writes"]})
    def do_DELETE(self):   # KV v2 DELETE on metadata: the entry with every version (a Remove of a credential or a code host's token); only where writes are allowed, and never the two seeded entries
        parts = self.path.split("?")[0][len("/v1/"):].split("/", 2)
        key = parts[0] + "/" + parts[2] if len(parts) == 3 else ""
        if WRITABLE and len(parts) == 3 and parts[1] == "metadata" and self.headers.get("X-Vault-Token") == "stand-in-token" and key not in ("agent_orchestrator/providers/openrouter", "agent_orchestrator/providers/anthropic"):
            DATA.pop(key, None); VER.pop(key, None)
            self.send_response(204); self.send_header("Content-Length", "0"); self.end_headers(); return
        self.send(403, {"errors": ["the stand-in vault takes no deletes"]})
    def do_GET(self):
        p = self.path.split("?")[0]
        if p == "/v1/sys/health": return self.send(200, {"initialized": True, "sealed": False})   # unauthenticated, as OpenBao's: the app's readiness asks it
        if self.headers.get("X-Vault-Token") != "stand-in-token": return self.send(403, {"errors": ["permission denied"]})
        parts = p[len("/v1/"):].split("/", 2) if p.startswith("/v1/") else []
        if len(parts) == 3 and parts[1] in ("data", "metadata"):
            key = parts[0] + "/" + parts[2]
            if key not in DATA or not any(DATA[key].values()): return self.send(404, {"errors": []})
            if parts[1] == "data": return self.send(200, {"data": {"data": DATA[key], "metadata": {"version": VER.get(key, 1)}}})
            return self.send(200, {"data": {"current_version": VER.get(key, 1), "updated_time": NOW}})
        self.send(404, {"errors": []})
if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
