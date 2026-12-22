"""A small MCP client over streamable HTTP, stdlib only, for the CI scripts that ask hms something as one token (the recall scorer, the cutover rehearsal)."""
import json, urllib.request


class MCP:
    def __init__(self, url, token):
        self.url, self.t, self.sid, self.n = url, token, None, 1
        self.post({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2025-03-26", "capabilities": {}, "clientInfo": {"name": "ci", "version": "1"}}})
        try:
            self.post({"jsonrpc": "2.0", "method": "notifications/initialized"})
        except Exception:
            pass

    def post(self, body):
        h = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Authorization": "Bearer " + self.t}
        if self.sid:
            h["Mcp-Session-Id"] = self.sid
        r = urllib.request.urlopen(urllib.request.Request(self.url, json.dumps(body).encode(), h), timeout=60)
        self.sid = self.sid or r.headers.get("Mcp-Session-Id")
        raw = r.read().decode()
        if "data:" in raw:
            raw = [l[5:].strip() for l in raw.splitlines() if l.startswith("data:")][-1]
        return json.loads(raw) if raw.strip() else {}

    def call(self, tool, **args):
        """The text of a tool's answer; a refusal is an exception (SystemExit with the words)."""
        self.n += 1
        res = self.post({"jsonrpc": "2.0", "id": self.n, "method": "tools/call", "params": {"name": tool, "arguments": args}})["result"]
        text = "".join(c.get("text", "") for c in res["content"])
        if res.get("isError"):
            raise SystemExit("%s refused: %s" % (tool, text[:300]))
        return text
