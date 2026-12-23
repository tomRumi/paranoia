#!/usr/bin/env python3
"""CI test MCP server (ported from S2c); GET /page.html serves a small responsive page for the browser proof (stdlib). `testmcp.py http PORT [HOST]` = streamable HTTP (HOST default 0.0.0.0) (JSON replies), bearer 'testtoken' required; `testmcp.py stdio` = newline-JSON stdio.
Tools: echo (long description on purpose), png (image content), big (N chars of text), ask (schema copied from S4 broker.py:134-135, canned answer)."""
import base64, json, struct, sys, time, zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
PAGE = '''<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1"><title>Test page</title>
<style>body{font:16px sans-serif;margin:0}nav{display:flex;gap:16px;padding:12px;background:#eee}.menu{display:none}@media(max-width:600px){nav a{display:none}.menu{display:block}}h1{padding:12px}</style>
<nav><span class=menu id=burger>MENU</span><a href=#>One</a><a href=#>Two</a><a href=#>Three</a></nav><h1 id=title>Hello from the test page</h1><canvas id=c width=320 height=80></canvas><script>var x=document.getElementById("c").getContext("2d");x.fillStyle="#c00";x.fillRect(0,0,320,80);x.fillStyle="#fff";x.font="bold 36px sans-serif";x.fillText("ZEBRA-4417",14,54)</script><p style=padding:0 12px>Responsive: the links collapse below 600 px.</p>'''
def png(w=64, h=64):
    raw = b"".join(b"\x00" + bytes([220, 30, 30] * w) for _ in range(h))
    ch = lambda t, d: struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d))
    return b"\x89PNG\r\n\x1a\n" + ch(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + ch(b"IDAT", zlib.compress(raw)) + ch(b"IEND", b"")
LONG = "Echo the given text back. DESCRIPTION-MARKER-7731: " + "Use this tool only to test that tool descriptions reach the model unchanged. " * 6
TOOLS = [
 {"name": "echo", "description": LONG, "inputSchema": {"type": "object", "properties": {"text": {"type": "string", "description": "text to echo"}}, "required": ["text"]}},
 {"name": "png", "description": "Return a 64x64 red PNG image (image content block).", "inputSchema": {"type": "object", "properties": {}}},
 {"name": "big", "description": "Return n characters of text.", "inputSchema": {"type": "object", "properties": {"n": {"type": "integer"}}, "required": ["n"]}},
 {"name": "ask", "description": "Ask a resident agent (e.g. itsec) a question mid-task and wait for its answer. Returns the verdict and text. The exchange is logged on the card.",
  "inputSchema": {"type": "object", "properties": {"to": {"type": "string", "description": "resident role, e.g. itsec"}, "question": {"type": "string"}}, "required": ["to", "question"]}},
]
def call(name, a):
    if name == "echo" and a.get("text", "").startswith("wait:"): time.sleep(int(a["text"][5:]))   # a slow tool (ci/harness-contract/real.sh)
    if name == "echo": return {"content": [{"type": "text", "text": "echo: " + a.get("text", "")}]}
    if name == "png": return {"content": [{"type": "image", "data": base64.b64encode(png()).decode(), "mimeType": "image/png"}, {"type": "text", "text": "red square 64x64"}]}
    if name == "big": return {"content": [{"type": "text", "text": ("0123456789" * 10000)[:int(a.get("n", 1000))]}]}
    if name == "ask": return {"content": [{"type": "text", "text": "approval: yes\nAPPROVED (canned) re: " + a.get("question", "")[:60]}]}
    return {"content": [{"type": "text", "text": "unknown tool"}], "isError": True}
def handle(m):
    meth = m.get("method"); i = m.get("id")
    if i is None: return None
    if meth == "initialize": r = {"protocolVersion": m["params"].get("protocolVersion", "2025-03-26"), "capabilities": {"tools": {}}, "serverInfo": {"name": "testmcp", "version": "1"}}
    elif meth == "tools/list": r = {"tools": TOOLS}
    elif meth == "tools/call": r = call(m["params"]["name"], m["params"].get("arguments") or {})
    elif meth == "ping": r = {}
    else: return {"jsonrpc": "2.0", "id": i, "error": {"code": -32601, "message": "no method"}}
    return {"jsonrpc": "2.0", "id": i, "result": r}
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))) or b"{}")
        if self.headers.get("Authorization") != "Bearer testtoken":
            b = b'{"error":"unauthorized"}'; self.send_response(401); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b); return
        r = handle(body)
        if r is None: self.send_response(202); self.send_header("Content-Length", "0"); self.end_headers(); return
        b = json.dumps(r).encode(); self.send_response(200); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(b)))
        if body.get("method") == "initialize": self.send_header("Mcp-Session-Id", "s2c")
        self.end_headers(); self.wfile.write(b)
    def do_GET(self):
        if self.path.startswith("/page.html"):
            b = PAGE.encode(); self.send_response(200); self.send_header("Content-Type", "text/html; charset=utf-8"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b); return
        self.send_response(405); self.send_header("Content-Length", "0"); self.end_headers()
    def do_DELETE(self): self.send_response(200); self.send_header("Content-Length", "0"); self.end_headers()
if __name__ == "__main__":
    if sys.argv[1] == "both":   # plain on argv[2], TLS on argv[3] (cert and key under /tls)
        import ssl, threading
        tls = ThreadingHTTPServer(("0.0.0.0", int(sys.argv[3])), H)
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); ctx.load_cert_chain("/tls/cert.pem", "/tls/key.pem"); tls.socket = ctx.wrap_socket(tls.socket, server_side=True)
        threading.Thread(target=tls.serve_forever, daemon=True).start()
        ThreadingHTTPServer(("0.0.0.0", int(sys.argv[2])), H).serve_forever()
    elif sys.argv[1] == "http": ThreadingHTTPServer((sys.argv[3] if len(sys.argv) > 3 else "0.0.0.0", int(sys.argv[2])), H).serve_forever()   # [HOST]: 127.0.0.1 on a test install (ops/units/ao-testmcp.service)
    else:
        for line in sys.stdin:
            if not line.strip(): continue
            r = handle(json.loads(line))
            if r: sys.stdout.write(json.dumps(r) + "\n"); sys.stdout.flush()
