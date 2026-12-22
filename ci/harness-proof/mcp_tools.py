#!/usr/bin/env python3 -I
"""mcp_tools.py URL TOKEN_ENV : streamable-HTTP MCP initialize + tools/list from the host; prints {tool: description length} as JSON. The token comes from the environment."""
import json, os, sys, urllib.request
url, tok = sys.argv[1], os.environ[sys.argv[2]]
def post(body, sid=None):
    h = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Authorization": "Bearer " + tok}
    if sid: h["Mcp-Session-Id"] = sid
    r = urllib.request.urlopen(urllib.request.Request(url, json.dumps(body).encode(), h), timeout=20)
    raw = r.read().decode()
    if raw.startswith("event:") or "\ndata:" in raw or raw.startswith("data:"):
        raw = [l[5:].strip() for l in raw.splitlines() if l.startswith("data:")][-1]
    return r.headers.get("Mcp-Session-Id"), (json.loads(raw) if raw.strip() else {})
sid, _ = post({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2025-03-26", "capabilities": {}, "clientInfo": {"name": "ci", "version": "1"}}})
try: post({"jsonrpc": "2.0", "method": "notifications/initialized"}, sid)
except Exception: pass
_, j = post({"jsonrpc": "2.0", "id": 2, "method": "tools/list"}, sid)
print(json.dumps({t["name"]: len(t.get("description", "")) for t in j["result"]["tools"]}))
