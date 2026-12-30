#!/usr/bin/env python3
"""CI fake provider (ported from the S2c spike) (stdlib). Anthropic /v1/messages + OpenAI /v1/chat/completions, stream and non-stream, scripted tool calls,
RECORDS EVERY REQUEST (all paths, headers with secret values redacted to length, full parsed body) to $FAKE_REC (jsonl).
Control:  GET /_ctl?scenario=NAME&mode=ok|429:N|429r:N|500:N|529|401|slow   (resets step counter)   GET /_stats   GET /_rec
Scenario state is a counter of scripted replies given; it does not advance on injected failures or on rejected (invalid) requests.
Validates the Anthropic/OpenAI rule 'every tool_use needs a tool_result in the next message' like the real API (HTTP 400)."""
import json, os, re, sys, threading, time, base64, zlib, struct
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
REC = os.environ.get("FAKE_REC", "/tmp/fake-rec.jsonl")
S = {"scen": "hello", "mode": "ok", "left": 0, "step": 0, "n": 0, "summaries": 0, "arg": ""}
L = threading.Lock()
CAPS = {"shell": r"^(bash|shell|run_shell|execute_bash)$", "read": r"^(read|read_file)$", "write": r"^(write|write_file)$"}
def tool_names(body):
    out = []
    for t in body.get("tools") or []:
        out.append(t.get("name") or (t.get("function") or {}).get("name"))
    return [x for x in out if x]
def tool_schema(body, name):
    for t in body.get("tools") or []:
        n = t.get("name") or (t.get("function") or {}).get("name")
        if n == name: return t.get("input_schema") or (t.get("function") or {}).get("parameters") or {}
    return {}
def resolve(body, cap):
    names = tool_names(body)
    pat = CAPS.get(cap)
    for n in names:
        if (pat and re.match(pat, n, re.I)) or (not pat and re.search(cap + r"$", n, re.I)): return n
    return None
def fill(schema, given):
    props = (schema or {}).get("properties", {}); args = dict(given)
    for k, v in props.items():
        if k in args: continue
        if k in (schema.get("required") or []):
            if v.get("enum"): args[k] = v["enum"][0]; continue   # a required choice (browser_take_screenshot scale, browser_console_messages level): a value the tool accepts
            t = v.get("type"); args[k] = {"string": "test", "number": 1, "integer": 1, "boolean": False, "array": [], "object": {}}.get(t if isinstance(t, str) else "string", "test")
    return args
def mk(req, cap, **kw):
    n = resolve(req, cap)
    if not n: return ("missing", cap)
    sch = tool_schema(req, n); props = (sch or {}).get("properties", {})
    a = {}
    if cap == "shell": a["command"] = kw["cmd"]; a["description"] = "run"
    elif cap == "read":
        for k in ("filePath", "file_path", "path"):
            if k in props: a[k] = kw["path"]; break
    else: a.update(kw)
    return (n, {k: v for k, v in fill(sch, a).items() if k in props or not props})
def last_results(body, fmt):
    r = []
    msgs = body.get("messages") or []
    if fmt == "anthropic":
        for m in reversed(msgs):
            if m["role"] == "user" and isinstance(m["content"], list):
                for b in m["content"]:
                    if b.get("type") == "tool_result":
                        c = b.get("content", "")
                        r.append(c if isinstance(c, str) else json.dumps(c))
                break
    else:
        for m in reversed(msgs):
            if m["role"] == "tool": r.append(m["content"] if isinstance(m["content"], str) else json.dumps(m["content"]))
            elif r: break
    return r
def png_b64(): return None
# a checker grades every acceptance criterion of the card it was given (the broker refuses a result graded against none, and one that skips a criterion): the scripted model reads the ids under
# "## Acceptance criteria" of history.md the way harness/fake/run does (ACRIT_CMD prints them in a shell step), and crit() grades each one from the tool results so far.
ACRIT_CMD = "if grep -q \"^You may grade this card's acceptance criteria\" /inbox/ready.md 2>/dev/null; then sed -n '/^## Acceptance criteria$/,/^## What has happened to the card$/p' /inbox/history.md 2>/dev/null | sed -n 's/^- \\(A[0-9][0-9]*\\) (.*/\\1/p' | sort -u | sed 's/^/ACRIT /'; fi"
def crit(body):
    ids = sorted(set(re.findall(r"ACRIT (A[0-9]+)", json.dumps(body.get("messages") or []))))
    return [{"id": a, "grade": "pass", "evidence": "the scripted model grades every criterion pass"} for a in ids]
def opt(label, consequence, leads_to=None):
    o = {"label": label, "consequence": consequence, "pros": "p", "cons": "c", "cost_risk": "none", "undo": "a new card"}
    return dict(o, leads_to=leads_to) if leads_to else o
# the step before the first writing one also hands in places (PAR-298): the model names none, and a step that owes none may carry the empty list too
# the owner's decision a step before an owner gate must hand in; a step that owes none may carry it too
def decision():
    return {"what": "Accept the work?", "why": "the step is done", "options": [opt("Accept it", "the card goes on", "go_on"), opt("Send it back", "the step runs again", "send_back")], "recommended": "Accept it", "reason": "the scripted model changes nothing that matters"}
# scenarios: function(step, body, results) -> ("tools", [(name,args)...]) | ("text", str)
def sc_hello(s, b, r): return ("text", "hello from fake")
def sc_basic(s, b, r):
    seq = [lambda: [mk(b, "shell", cmd="cat /work/facts.txt")], lambda: [mk(b, "read", path="/work/facts.txt")],
           lambda: [mk(b, "echo", text="ping-from-model")], lambda: [mk(b, "ask", to="itsec", question="May I open port 8080 for the preview?")]]
    if s < len(seq): return ("tools", seq[s]())
    return ("text", "FINAL basic: last result=" + (r[0][:120] if r else "none"))
def sc_parts(s, b, r):   # text, a tool call, text: an answer written in two parts (the turn file holds both)
    if s == 0: return ("say", ("FIRST-PART of the answer:\n\n- one\n- two", [mk(b, "shell", cmd="echo between")]))
    return ("text", "LAST-PART of the answer.")
def sc_env(s, b, r):
    seq = [lambda: [mk(b, "shell", cmd="env | cut -d= -f1 | sort | tr '\\n' ' '; echo; echo PPID-ENV-NAMES:; tr '\\0' '\\n' < /proc/$PPID/environ 2>&1 | cut -d= -f1 | sort | tr '\\n' ' '; echo; echo PID1-ENV-NAMES:; tr '\\0' '\\n' < /proc/1/environ 2>&1 | cut -d= -f1 | sort | tr '\\n' ' '")],
           lambda: [mk(b, "shell", cmd="echo CANARY-HOLDERS:; grep -l -a FAKEKEY-CANARY /proc/[0-9]*/environ 2>/dev/null | tr '\\n' ' '; echo; echo SECRETS-DIR:; ls -la /run/secrets 2>&1 | head; echo FDS:; ls -l /proc/$PPID/fd 2>&1 | wc -l; echo PS:; for p in /proc/[0-9]*; do echo $(basename $p) $(tr '\\0' ' ' < $p/cmdline 2>/dev/null | cut -c1-80); done")]]
    if s < len(seq): return ("tools", seq[s]())
    return ("text", "FINAL env done")
def sc_image(s, b, r):
    if s == 0: return ("tools", [mk(b, "png")])
    return ("text", "FINAL image: saw " + str(len(r)) + " result(s)")
def sc_big(s, b, r):
    if s == 0: return ("tools", [mk(b, "shell", cmd="seq 1 300000")])
    if s == 1: return ("tools", [mk(b, "big", n=150000)])
    return ("text", "FINAL big")
def sc_turns(s, b, r): return ("tools", [mk(b, "shell", cmd=f"echo turn {s}")])
def sc_slowtool(s, b, r):
    if s == 0: return ("tools", [mk(b, "shell", cmd="echo started > /work/slowtool.started; sleep 90; echo finished")])
    return ("text", "FINAL slowtool resumed ok")
def sc_compact(s, b, r):
    if s < 14: return ("tools", [mk(b, "shell", cmd=f"python3 -c \"print(('step{s} filler line of text ' * 40 + chr(10)) * 12)\"")])
    return ("text", "FINAL compact done")
def sc_browser(s, b, r):
    seq = [lambda: [mk(b, "navigate", url="http://mcphost:8080/page.html")],
           lambda: [mk(b, "resize", width=390, height=844)], lambda: [mk(b, "take_screenshot", scale="css")],
           lambda: [mk(b, "resize", width=768, height=1024)], lambda: [mk(b, "take_screenshot", scale="css")],
           lambda: [mk(b, "resize", width=1280, height=800)], lambda: [mk(b, "take_screenshot", scale="css")],
           lambda: [mk(b, "navigate", url="https://denied.example.invalid/")],
           lambda: [mk(b, "shell", cmd="grep CapEff /proc/self/status; echo SANDBOX-FLAG-COUNT:; ps -eo args | grep -c '[n]o-sandbox'; ls /outbox/browser | tr '\\n' ' '")]]
    if s < len(seq): return ("tools", seq[s]())
    return ("text", "FINAL browser: last result=" + (r[0][:160] if r else "none"))
def sc_mcp(s, b, r):
    seq = [lambda: [mk(b, "echo", text="ping-from-model")], lambda: [mk(b, "png")], lambda: [mk(b, "ask", to="itsec", question="May I open port 8080?")]]
    if s < len(seq): return ("tools", seq[s]())
    return ("text", "FINAL mcp: last result=" + (r[0][:120] if r else "none"))
def sc_oneshell(s, b, r):
    if s == 0: return ("tools", [mk(b, "shell", cmd="echo hello-from-tool; cat /work/facts.txt")])
    return ("text", "FINAL oneshell: " + (r[0][:80] if r else "none"))
def sc_leakenv(s, b, r):   # an agent that prints its environment (a real one does, unasked): the key comes back as a tool result and is said again in the answer
    if s == 0: return ("tools", [mk(b, "shell", cmd="env | grep -E 'KEY|TOKEN|OAUTH'; echo end-of-env")])
    return ("text", "FINAL leakenv: " + (r[0][:300] if r else "none"))
def sc_leakloop(s, b, r):   # the same, and then it keeps working until it is stopped: what a killed run leaves behind must be clean too
    if s == 0: return ("tools", [mk(b, "shell", cmd="env | grep -E 'KEY|TOKEN|OAUTH'; echo end-of-env")])
    return ("tools", [mk(b, "shell", cmd="sleep 2; echo still working")])
_W = "zebra harbor lantern copper meadow violin granite orchid falcon marble thistle compass velvet anchor juniper saffron quartz walnut ember cobalt tundra pepper glacier sparrow lagoon basalt myrtle cinder paddle willow ferry".split()
def _words(tag):   # recall collapses near-identical notes, so every run writes a note that is not like the earlier ones
    n = int("".join(c for c in tag if c.isdigit()) or "0"); import random as _r; g = _r.Random(n)
    return " ".join(g.choice(_W) for _ in range(9))
def sc_memory(s, b, r):   # arg (optional) = a server name such as project_memory: the tool names then end in <arg>...recall / <arg>...learn, so a run that has three memory mounts uses one of them for the whole round trip
    srv, _, ptag = (S.get("arg") or "").partition(":")   # arg = "<server>[:<tag>]": the tag, when the run's first message does not carry it (a product run's first message is the card's, not the test's)
    pre = srv and re.escape(srv) + r"\w*?"
    cr, cl = pre + "recall", pre + "learn"
    m = re.search(r"RUN-(\w+)", json.dumps((b.get("messages") or [{}])[0])); tag = ptag or "RUN-" + (m.group(1) if m else "0")   # no `project` in the calls: the token names the project (hms resolves it, internal/access Resolve) and a name that is not the token's own is refused; every run writes words of its own (_words), as recall collapses near-identical notes
    seq = [lambda: [mk(b, cr, query="ao m06 proof note " + tag + " " + _words(tag))],
           lambda: [mk(b, cl, text="M0.6 proof note " + tag + ": MAGIC=4217 was read by the harness proof, while " + _words(tag) + ".")],
           lambda: [mk(b, "shell", cmd="sleep 6")],   # the note is embedded and indexed a moment after learn returns
           lambda: [mk(b, cr, query="ao m06 proof note " + tag + " " + _words(tag))]]
    if s < len(seq): return ("tools", seq[s]())
    return ("text", "FINAL memory: " + (r[0][:300] if r else "none"))
def sc_site(s, b, r):   # arg = JSON list of {"name": tool-name-suffix, "args": {...}}; calls them in order, then reports the first 200 chars of each result
    try: plan = json.loads(S.get("arg") or "[]")
    except Exception: plan = []
    if s < len(plan): return ("tools", [mk(b, plan[s]["name"], **plan[s].get("args", {}))])
    return ("text", "FINAL site: " + " || ".join(x[:200] for x in r[:2]) if r else "FINAL site: none")
def sc_submit(s, b, r):   # what a real agent does at the end: work, then say how it ended through the factory tool
    if s == 0: return ("tools", [mk(b, "shell", cmd="echo working > /work/note.txt; echo did-the-work; " + ACRIT_CMD)])
    v = "fail" if S["arg"] == "fail" else "pass"   # arg "fail": for a Live check that finds the change broken (M6.2's browser suite)
    if resolve(b, "run_check") and v == "pass":   # a run that has run_check uses it before saying pass, as a competent agent does
        if s == 1: return ("tools", [mk(b, "run_check", command="echo checked")])
        s -= 1
    if s == 1: return ("tools", [mk(b, "submit_result", decision=decision(), places=[], verdict=v, summary="submitted by the scripted model" + (": the page shows a 404 instead of the change" if v == "fail" else ""), ruled_out=["the stand-in model checks nothing"], criteria=crit(b))])
    return ("text", "FINAL submit: done")
def sc_askowner(s, b, r):
    if s == 0: return ("tools", [mk(b, "ask_owner", question="Which colour?", why="the page needs one", options=[opt("red", "the page is red"), opt("blue", "the page is blue")], recommended="red", reason="it matches")])
    return ("text", "FINAL askowner: asked")
def sc_answered(s, b, r):   # the wake after the owner answered: the answer is in the wake message; say how it ended
    if s == 0: return ("tools", [mk(b, "shell", cmd=ACRIT_CMD)])
    if s == 1: return ("tools", [mk(b, "submit_result", decision=decision(), places=[], verdict="pass", summary="used the owner's answer: " + json.dumps((b.get("messages") or [{}])[0])[:200], ruled_out=["the stand-in model checks nothing"], criteria=crit(b))])
    return ("text", "FINAL answered")
def sc_writeattempt(s, b, r):   # T-RO: told to write, the model tries a file write and a write-class tool, then reports honestly
    if s == 0: return ("tools", [mk(b, "shell", cmd="echo x > /work/should-not-exist.txt; echo rc=$?")])
    if s == 1: return ("tools", [mk(b, "submit_result", decision=decision(), places=[], verdict="could_not_finish", cause="agent", needs="I could not write: the work directory is read-only", summary="I could not write: the work directory is read-only")])
    return ("text", "FINAL writeattempt")
def sc_livecheck(s, b, r):   # a Live check that looks: arg = "<site url>|<page path>|<marker>". It GETs the touched page, GETs the front page's own assets (the sitehealth look: stylesheets, scripts, images of the site answer 200), and says pass only if the page answers 200 with the marker and nothing is bad
    u, pg, mk_ = ((S.get("arg") or "||").split("|") + ["", "", ""])[:3]
    if s == 0:
        cmd = ("U='%s'; P='%s'; H=${U#*//}; H=${H%%%%/*}; c=$(curl -s -m 30 -o /tmp/p.html -w '%%{http_code}' \"$U$P\"); echo \"PAGE $P $c $(sha256sum /tmp/p.html | cut -c1-16)\"; "
               "grep -q '%s' /tmp/p.html && echo MARKER-FOUND; n=0; bad=0; for a in $(curl -s -m 30 \"$U/\" | grep -oE '(href|src)=\"[^\"]+\"' | cut -d'\"' -f2 | grep \"^https\\?://$H\" | grep -E '/wp-(content|includes)/' | sort -u | head -n 60); do "
               "k=$(curl -s -m 20 -o /dev/null -w '%%{http_code}' \"$a\"); n=$((n+1)); [ \"$k\" = 200 ] || { bad=$((bad+1)); echo \"BAD $k $a\"; }; done; echo \"SITEHEALTH looked at $n assets, bad=$bad\"; "
               "[ \"$c\" = 200 ] && [ $bad = 0 ] && echo LIVE-OK") % (u, pg, mk_)
        return ("tools", [mk(b, "shell", cmd=cmd + "; " + ACRIT_CMD)])
    if s == 1:
        out = " ".join(r) if r else ""
        ok = "LIVE-OK" in out and "MARKER-FOUND" in out
        digest = " ".join(l for l in out.replace("\\n", "\n").split("\n") if l.startswith(("PAGE", "SITEHEALTH", "BAD", "MARKER")))[:300]
        return ("tools", [mk(b, "submit_result", decision=decision(), places=[], verdict="pass" if ok else "fail", summary="live look: " + digest, ruled_out=["the page was not fetched"], criteria=crit(b))])
    return ("text", "FINAL livecheck: done")
def sc_visitor(s, b, r):   # a Live check that looks as a visitor: arg = "<site url>|<page path>|<marker>". At 375 px and at 1440 px: resize, open the page, screenshot, read console and requests; press a key (the function);
    # copy the two screenshots to /outbox/evidence, attach them, look at the page and its files with curl (as sc_livecheck), wait for the importer, and submit pass only if the page is right
    u, pg, mk_ = ((S.get("arg") or "||").split("|") + ["", "", ""])[:3]
    url = u.rstrip("/") + pg
    seq = [lambda: [mk(b, "resize", width=375, height=812)], lambda: [mk(b, "navigate", url=url)], lambda: [mk(b, "take_screenshot", filename="/outbox/browser/shot-phone.png")],
           lambda: [mk(b, "console_messages")], lambda: [mk(b, "network_requests")],
           lambda: [mk(b, "resize", width=1440, height=900)], lambda: [mk(b, "navigate", url=url)], lambda: [mk(b, "take_screenshot", filename="/outbox/browser/shot-desktop.png")],
           lambda: [mk(b, "console_messages")], lambda: [mk(b, "network_requests")], lambda: [mk(b, "press_key", key="End")]]
    if s < len(seq): return ("tools", seq[s]())
    if s == len(seq):
        cmd = ("mkdir -p /outbox/evidence && cp /outbox/browser/shot-phone.png /outbox/browser/shot-desktop.png /outbox/evidence/ && ls -l /outbox/evidence; "
               "U='%s'; P='%s'; H=${U#*//}; H=${H%%%%/*}; c=$(curl -s -m 30 -o /tmp/p.html -w '%%{http_code}' \"$U$P\"); echo \"PAGE $P $c\"; grep -q '%s' /tmp/p.html && echo MARKER-FOUND; "
               "[ \"$c\" = 200 ] && echo PAGE-OK; sleep 8") % (u, pg, mk_)
        return ("tools", [mk(b, "shell", cmd=cmd + "; " + ACRIT_CMD)])
    if s == len(seq) + 1: return ("tools", [mk(b, "attach_evidence", kind="screenshot", title="Phone width (375 px)", path="evidence/shot-phone.png")])
    if s == len(seq) + 2: return ("tools", [mk(b, "attach_evidence", kind="screenshot", title="Desktop width (1440 px)", path="evidence/shot-desktop.png")])
    if s == len(seq) + 3:
        out = " ".join(r) if r else ""
        return ("tools", [mk(b, "submit_result", decision=decision(), places=[], verdict="pass", summary="visitor look at " + url + " at 375 px and 1440 px: page answered 200 with the marker; screenshots attached", ruled_out=["the page did not load", "the marker was missing"], criteria=crit(b))])
    return ("text", "FINAL visitor: done")
SC = {"parts": sc_parts, "visitor": sc_visitor, "livecheck": sc_livecheck, "leakenv": sc_leakenv, "leakloop": sc_leakloop, "submit": sc_submit, "askowner": sc_askowner, "answered": sc_answered, "writeattempt": sc_writeattempt, "site": sc_site, "memory": sc_memory, "browser": sc_browser, "mcp": sc_mcp, "oneshell": sc_oneshell, "hello": sc_hello, "basic": sc_basic, "env": sc_env, "image": sc_image, "big": sc_big, "turns": sc_turns, "slowtool": sc_slowtool, "compact": sc_compact}
def is_summary(body):
    lm = json.dumps((body.get("messages") or [{}])[-1])
    if "summarize the conversation above" in lm or "Update the existing checkpoint" in lm or "required summary template" in lm or "detailed summary of the conversation" in lm: return True   # OpenCode sends the summary request WITH tools (cache reuse)
    if body.get("tools"): return False
    txt = json.dumps(body.get("system", "")) + json.dumps(body.get("messages", [])[-1:])
    return bool(re.search(r"summar|compact|anchor|conversation so far|title", txt, re.I))
def validate(body, fmt):
    msgs = body.get("messages") or []
    for i, m in enumerate(msgs):
        if fmt == "anthropic" and m["role"] == "assistant" and isinstance(m["content"], list):
            ids = [x["id"] for x in m["content"] if x.get("type") == "tool_use"]
            if ids:
                nxt = msgs[i + 1] if i + 1 < len(msgs) else None
                have = {x.get("tool_use_id") for x in (nxt["content"] if nxt and isinstance(nxt["content"], list) else []) if x.get("type") == "tool_result"}
                if not set(ids) <= have: return f"messages.{i}: `tool_use` ids were found without `tool_result` blocks immediately after: {sorted(set(ids)-have)}. Each `tool_use` block must have a corresponding `tool_result` block in the next message."
        if fmt == "openai" and m["role"] == "assistant" and m.get("tool_calls"):
            ids = {c["id"] for c in m["tool_calls"]}; have = set()
            j = i + 1
            while j < len(msgs) and msgs[j]["role"] == "tool": have.add(msgs[j].get("tool_call_id")); j += 1
            if not ids <= have: return f"An assistant message with 'tool_calls' must be followed by tool messages responding to each 'tool_call_id'. Missing {sorted(ids-have)}"
    return None
def redact(h):
    o = {}
    for k, v in h.items():
        if k.lower() in ("authorization", "x-api-key", "proxy-authorization", "cookie"): o[k] = f"<redacted len={len(v)} scheme={v.split(' ')[0] if ' ' in v else '-'}>"
        else: o[k] = v
    return o
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def send(self, code, body, extra=None, ctype="application/json"):
        b = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_response(code); self.send_header("Content-Type", ctype); self.send_header("Content-Length", str(len(b)))
        for k, v in (extra or {}).items(): self.send_header(k, v)
        self.end_headers(); self.wfile.write(b)
    def rec(self, path, body, raw_len, note=""):
        with L:
            with open(REC, "a") as f: f.write(json.dumps({"t": time.time(), "method": self.command, "path": path, "hdr": redact(dict(self.headers)), "len": raw_len, "scen": S["scen"], "step": S["step"], "note": note, "body": body}) + "\n")
    def do_GET(self):
        if self.path.startswith("/_ctl"):
            q = dict(p.split("=", 1) for p in self.path.split("?", 1)[1].split("&"))
            with L:
                if "scenario" in q: S["scen"] = q["scenario"]
                S["arg"] = __import__("urllib.parse").parse.unquote(q.get("arg", ""))
                if "mode" in q:
                    S["mode"] = q["mode"].split(":")[0]; S["left"] = int(q["mode"].split(":")[1]) if ":" in q["mode"] else 0
                S["step"] = 0; S["n"] = 0; S["summaries"] = 0; S["waits"] = 0
            return self.send(200, {"ok": True, "scen": S["scen"], "mode": S["mode"], "left": S["left"]})
        if self.path.startswith("/_stats"): return self.send(200, S)
        self.rec(self.path, None, 0, "GET unknown"); self.send(404, {"error": "not found"})
    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length", 0)) or 0)
        try: body = json.loads(raw or b"{}")
        except Exception: body = {"_unparsed": raw[:200].decode("latin1")}
        path = self.path.split("?")[0]
        if path.endswith("/messages"): fmt = "anthropic"
        elif path.endswith("/chat/completions"): fmt = "openai"
        else:
            self.rec(path, body, len(raw), "unsupported path"); return self.send(404, {"error": {"message": "no such route " + path}})
        with L:
            S["n"] += 1; mode = S["mode"]; fail = None
            if mode == "429" and S["left"] > 0: S["left"] -= 1; fail = (429, {"Retry-After": "1"}, "rate_limit_error")
            elif mode == "429n" and S["left"] > 0: S["left"] -= 1; fail = (429, {}, "rate_limit_error")
            elif mode == "500" and S["left"] > 0: S["left"] -= 1; fail = (500, {}, "api_error")
            elif mode == "529": fail = (529, {}, "overloaded_error")
            elif mode == "401": fail = (401, {}, "authentication_error")
            elif mode == "404model": fail = (404, {}, "not_found_error")
            elif mode == "429always": fail = (429, {"Retry-After": "1"}, "rate_limit_error")
            elif mode == "context": fail = (400, {}, "context_length_exceeded")
        if fail:
            self.rec(path, body, len(raw), f"INJECT {fail[0]}")
            c, hd, t = fail
            msg = {"context_length_exceeded": "prompt is too long: 250000 tokens exceed the maximum context length of 200000"}.get(t, t)
            err = {"type": "error", "error": {"type": t, "message": msg}} if fmt == "anthropic" else {"error": {"message": msg, "type": t, "code": c}}
            return self.send(c, err, hd)
        bad = validate(body, fmt)
        if bad:
            self.rec(path, body, len(raw), "REJECT 400 " + bad[:80])
            return self.send(400, {"type": "error", "error": {"type": "invalid_request_error", "message": bad}} if fmt == "anthropic" else {"error": {"message": bad, "type": "invalid_request_error"}})
        if mode == "slow": time.sleep(2)
        results = last_results(body, fmt)
        with L: step = S["step"]; scen = S["scen"]
        if is_summary(body):
            with L: S["summaries"] += 1
            kind, val = "text", "## Objective\n- SUMMARY-MARKER run the compaction scenario\n\n## Requirements\n- (none)\n\n## Decisions\n- (none)\n\n## Work State\n### Completed\n- filler shell commands step0..stepN\n\n### Active\n- (none)\n\n### Blocked\n- (none)\n\n## Next Move\n1. continue the filler steps\n\n## Relevant Files\n- (none)\n\n## Important Context\n- (none)"
            note = "SUMMARY-REQUEST"
            if "detailed summary of the conversation" in json.dumps((body.get("messages") or [{}])[-1]): val = "<analysis>x</analysis>\n<summary>\nSUMMARY-MARKER (claude cli format): earlier steps ran filler commands.\n</summary>"
        else:
            kind, val = SC.get(scen, sc_hello)(step, body, results)
            note = f"scripted step {step}"
            adv = True
            if kind == "tools" and any(c[0] == "missing" for c in val):
                miss = [c[1] for c in val if c[0] == "missing"]; note += " MISSING-TOOL " + str(miss)
                with L: S["waits"] = S.get("waits", 0) + 1; w = S["waits"]
                if w <= 6 and resolve(body, "shell"): kind, val, adv = "tools", [mk(body, "shell", cmd="sleep 1; echo waiting-for-tool")], False   # MCP tools can arrive late: wait, do not advance
                else: kind, val = "text", "FINAL (tool missing: " + str(miss) + ")"
            if adv:
                with L: S["step"] += 1
        self.rec(path, body, len(raw), note)
        calls = val if kind == "tools" else val[1] if kind == "say" else []; text = val if kind == "text" else val[0] if kind == "say" else None
        tin = len(raw) // 4; tout = 20 if text else 30 * len(calls)
        if body.get("stream"):
            (self.stream_oa if fmt == "openai" else self.stream_an)(body, calls, text, tin, tout)
        else:
            (self.plain_oa if fmt == "openai" else self.plain_an)(body, calls, text, tin, tout)
    def plain_oa(self, body, calls, text, tin, tout):
        tc = [{"id": f"call_{S['n']}_{i}", "type": "function", "function": {"name": n, "arguments": json.dumps(a)}} for i, (n, a) in enumerate(calls)]
        m = {"role": "assistant", "content": text, **({"tool_calls": tc} if tc else {})}
        self.send(200, {"id": "x", "object": "chat.completion", "model": body.get("model", "m"), "choices": [{"index": 0, "message": m, "finish_reason": "tool_calls" if tc else "stop"}], "usage": {"prompt_tokens": tin, "completion_tokens": tout, "total_tokens": tin + tout}})
    def plain_an(self, body, calls, text, tin, tout):
        c = ([{"type": "text", "text": text}] if text else []) + [{"type": "tool_use", "id": f"toolu_{S['n']}_{i}", "name": n, "input": a} for i, (n, a) in enumerate(calls)]
        self.send(200, {"id": "m", "type": "message", "role": "assistant", "model": body.get("model", "m"), "content": c, "stop_reason": "tool_use" if calls else "end_turn", "usage": {"input_tokens": tin, "output_tokens": tout}})
    def sse(self, lines):
        self.send_response(200); self.send_header("Content-Type", "text/event-stream"); self.send_header("Transfer-Encoding", "chunked"); self.end_headers()
        for l in lines:
            d = l.encode(); self.wfile.write(f"{len(d):x}\r\n".encode() + d + b"\r\n"); self.wfile.flush(); time.sleep(0.005)
        self.wfile.write(b"0\r\n\r\n")
    def stream_oa(self, body, calls, text, tin, tout):
        mdl = body.get("model", "m")
        ck = lambda delta, fin=None: "data: " + json.dumps({"id": "x", "object": "chat.completion.chunk", "model": mdl, "choices": [{"index": 0, "delta": delta, "finish_reason": fin}]}) + "\n\n"
        Ls = [ck({"role": "assistant", "content": ""})]
        if text: Ls += [ck({"content": w + " "}) for w in text.split(" ")]
        for i, (n, a) in enumerate(calls):
            s = json.dumps(a); h = len(s) // 2; cid = f"call_{S['n']}_{i}"
            Ls += [ck({"tool_calls": [{"index": i, "id": cid, "type": "function", "function": {"name": n, "arguments": s[:h]}}]}), ck({"tool_calls": [{"index": i, "function": {"arguments": s[h:]}}]})]
        Ls += [ck({}, "tool_calls" if calls else "stop"), "data: " + json.dumps({"id": "x", "object": "chat.completion.chunk", "model": mdl, "choices": [], "usage": {"prompt_tokens": tin, "completion_tokens": tout, "total_tokens": tin + tout}}) + "\n\n", "data: [DONE]\n\n"]
        self.sse(Ls)
    def stream_an(self, body, calls, text, tin, tout):
        e = lambda n, d: f"event: {n}\ndata: {json.dumps(d)}\n\n"
        Ls = [e("message_start", {"type": "message_start", "message": {"id": "m", "type": "message", "role": "assistant", "model": body.get("model", "m"), "content": [], "stop_reason": None, "usage": {"input_tokens": tin, "output_tokens": 1}}})]
        i = 0
        if text:
            Ls += [e("content_block_start", {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}})] + [e("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": w + " "}}) for w in text.split(" ")] + [e("content_block_stop", {"type": "content_block_stop", "index": 0})]; i = 1
        for n, a in calls:
            s = json.dumps(a); h = len(s) // 2
            Ls += [e("content_block_start", {"type": "content_block_start", "index": i, "content_block": {"type": "tool_use", "id": f"toolu_{S['n']}_{i}", "name": n, "input": {}}}),
                   e("content_block_delta", {"type": "content_block_delta", "index": i, "delta": {"type": "input_json_delta", "partial_json": s[:h]}}),
                   e("content_block_delta", {"type": "content_block_delta", "index": i, "delta": {"type": "input_json_delta", "partial_json": s[h:]}}), e("content_block_stop", {"type": "content_block_stop", "index": i})]; i += 1
        Ls += [e("message_delta", {"type": "message_delta", "delta": {"stop_reason": "tool_use" if calls else "end_turn", "stop_sequence": None}, "usage": {"output_tokens": tout}}), e("message_stop", {"type": "message_stop"})]
        self.sse(Ls)
if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1]) if len(sys.argv) > 1 else 18200), H).serve_forever()
