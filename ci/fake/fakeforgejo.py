#!/usr/bin/env python3
"""CI stand-in Forgejo API (stdlib): `fakeforgejo.py PORT`. Answers what a code host's registration and a project's pick ask of the forgejo connector: /api/v1/version, /api/v1/user and
/api/v1/user/repos (one repository, acme/app, the bot may push to). Every other path answers 404, so a project's health and webhook report their failure in words and the pick still stands."""
import json, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
ANSWERS = {"/api/v1/version": {"version": "15.0.0"}, "/api/v1/user": {"login": "paranoia-bot"},
           "/api/v1/user/repos": [{"full_name": "acme/app", "default_branch": "main", "archived": False, "permissions": {"push": True, "admin": False}}]}
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = ANSWERS.get(self.path.split("?")[0])
        out = json.dumps(body if body is not None else {"message": "not found"}).encode()
        self.send_response(200 if body is not None else 404); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(out))); self.end_headers(); self.wfile.write(out)
    do_POST = do_PUT = do_DELETE = do_GET
    def log_message(self, *a): pass
ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
