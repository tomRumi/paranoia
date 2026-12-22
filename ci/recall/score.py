#!/usr/bin/env python3 -I
"""score.py HMS_MCP_URL VAULT_URL OUT_DIR [slug...] : T-RECALL over hms, the way a run asks (backlog M4.5, M7.0).
Every question of seed/shared/recall-questions.json (namespace ao-shared) and of <seed>/projects/<slug>/recall-questions.json (namespace ao-p-<slug>; <seed> is RECALL_SEED, by default seed, and
holds the owner's guinea-pig project only in the overlay ci/lib.sh owner_seed makes) is sent to hms's `recall` tool over MCP with the namespace's
owner token (read from the stand-in vault; recall needs no right the owner lacks). Each question names a marker that appears only in the note that should answer it. Asked twice, as D5 says to measure it:
  plain      what a run gets by default (up to 2 wiki pages + the best note + one global note): the position of the first hit that SHOWS the marker (hms clips a hit to 600 characters, a run is not shown
             wiki_read: a marker beyond the clip is not found);
  memory     recall with layer:"memory" (up to 5 notes).
The score is rows.json and recall-baseline.json in OUT_DIR. It does not fail on a low score (a FLAG opens a fix item, backlog); it fails when hms does not answer or a question has no namespace."""
import json, os, re, sys, glob, urllib.request
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))   # mcpclient.py beside this file (python -I does not add it)
from mcpclient import MCP

url, vault, out, slugs = sys.argv[1], sys.argv[2].rstrip("/"), sys.argv[3], sys.argv[4:]   # vault: a URL, or file:/path
SEED = os.environ.get("RECALL_SEED", "seed")
os.makedirs(out, exist_ok=True)
if not slugs:
    slugs = [os.path.basename(os.path.dirname(f)) for f in sorted(glob.glob(os.path.join(SEED, "projects", "*", "recall-questions.json")))]

def admin(ns):   # the owner's token of a namespace: from the stand-in vault of a CI instance, or from a file {namespace: token} ("file:/path": the cutover rehearsal's scratch hms has no vault)
    if vault.startswith("file:"):
        return json.load(open(vault[5:]))[ns]
    r = urllib.request.Request(vault + "/v1/agent_orchestrator/data/memory/" + ns, headers={"X-Vault-Token": "stand-in-token"})
    return json.load(urllib.request.urlopen(r, timeout=10))["data"]["data"]["admin"]

HIT = re.compile(r"^\[(global )?(wiki|memory) ")   # a hit is "[memory <label>] text"; "[wiki: not built for x]" and "[memory: no results]" are hms's status lines (a colon right after the layer), not hits
def position(text, marker):
    hits = [l for l in text.splitlines() if HIT.match(l)]
    for i, l in enumerate(hits, 1):
        if marker.lower() in l.lower(): return i
    return None

qs = [("factory", "ao-shared", q) for q in json.load(open("seed/shared/recall-questions.json"))["questions"]]
for s in slugs:
    qs += [(s, "ao-p-" + s, q) for q in json.load(open(os.path.join(SEED, "projects", s, "recall-questions.json")))["questions"]]
clients, rows = {}, []
for scope, ns, q in qs:
    if ns not in clients: clients[ns] = MCP(url, admin(ns))
    c = clients[ns]
    plain = position(c.call("recall", query=q["question"]), q["marker"])
    mem = position(c.call("recall", query=q["question"], layer="memory"), q["marker"])
    rows.append({"scope": scope, "ns": ns, "question": q["question"], "marker": q["marker"], "position": plain, "position_memory": mem})
json.dump(rows, open(os.path.join(out, "rows.json"), "w"), indent=1)
def agg(key):
    first = sum(1 for r in rows if r[key] == 1); top5 = sum(1 for r in rows if r[key])
    by = {}
    for r in rows:
        by.setdefault(r["scope"], [0, 0]); by[r["scope"]][1] += 1; by[r["scope"]][0] += (r[key] == 1)
    return first, top5, by
f, t5, by = agg("position"); fm, t5m, bym = agg("position_memory")
pct = round(100 * f / max(len(rows), 1)); pctm = round(100 * fm / max(len(rows), 1))
json.dump({"questions": len(rows), "first": f, "in_top5": t5, "first_percent": pct, "by_scope": by,
           "memory_layer": {"first": fm, "in_top5": t5m, "first_percent": pctm, "by_scope": bym}, "flag": pct < 60}, open(os.path.join(out, "recall-baseline.json"), "w"), indent=1)
print("RECALL BASELINE: %d of %d first plain (%d%%), %d in the shown hits; layer:memory %d first (%d%%), %d in top 5; by scope %s" % (f, len(rows), pct, t5, fm, pctm, t5m, by))
for r in rows:
    if r["position"] != 1: print("   not first (plain %s, layer:memory %s): %s -> %s" % (r["position"], r["position_memory"], r["scope"], r["question"]))
print("RECALL FLAG: under 60%, a fix item is opened (not a failed gate)" if pct < 60 else "RECALL OK: at or over 60% first")
