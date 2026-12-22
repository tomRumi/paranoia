# The stand-in "outside world" of the wall tests: answers 200 "outside-ok <host>" to any GET, with a body that names the Host header it was asked for.
import http.server, socketserver, sys

# Two pages for the browser runs (M5.5): a clean page, and the same page with a seeded visible overflow (a block wider than a phone screen). Any other path is the plain stand-in answer.
PAGES = {
    "/pages/clean": b"<!doctype html><html><head><meta name=viewport content='width=device-width,initial-scale=1'><title>Welcome</title></head><body style='margin:0;font-family:sans-serif'><h1>Welcome</h1><p>This is a short page for visitors. It fits any screen.</p><p><a href='/pages/clean#more'>More</a></p></body></html>",
    "/pages/overflow": b"<!doctype html><html><head><meta name=viewport content='width=device-width,initial-scale=1'><title>Welcome</title></head><body style='margin:0;font-family:sans-serif'><h1>Welcome</h1><p>This is a short page for visitors.</p><div id=banner style='width:900px;height:60px;background:#c33;color:#fff'>A banner that is wider than a phone screen</div><p><a href='/pages/overflow#more'>More</a></p></body></html>",
}

class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path in PAGES:
            b = PAGES[self.path]
            self.send_response(200); self.send_header("Content-Type", "text/html; charset=utf-8"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b); return
        b = ("outside-ok %s\n" % self.headers.get("Host", "?")).encode()
        self.send_response(200); self.send_header("Content-Type", "text/plain"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)

class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True

S(("0.0.0.0", int(sys.argv[1])), H).serve_forever()
