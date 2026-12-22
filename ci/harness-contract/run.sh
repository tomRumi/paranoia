#!/usr/bin/env bash
# ci/harness-contract/run.sh <harness dir> : the harness contract (design 8.1), every verb, in a real container. A harness cannot be selected until this passes.
# Uses the pinned alpine image, no network. Exit 0 and "ITEM RESULT: ALL PASS" only when every check passed. It needs no lock and no stack (ci/harness-proof/prove-release.sh runs it on a
# release's staged fake tree outside any CI run): its container is named for this process, so two runs never remove each other's.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
H=$(cd "${1:?usage: run.sh <harness dir>}" && pwd); T=$(mktemp -d ${HC_DIR:-/srv/ao_ci/data}/hc.XXXXXX); CN=aoci-hc-$$; trap 'ci_rm "$T"; podman rm -f -v $CN >/dev/null 2>&1' EXIT
# HC_DIR (default /srv/ao_ci/data) holds the run's scratch dir and the stub broker's Unix socket: keep it SHORT, an AF_UNIX path is limited to about 107 bytes and a long one breaks the stub.
# hrun <name> '<fake.json>' <verb> [arg] : fresh /outbox, /config; /state kept per name (so deliver can follow start); sets RC
hrun() { local n=$1 cfg=$2; shift 2; mkdir -p $T/$n/{config,outbox,state,inbox}; chmod -R 777 $T/$n; printf '%s' "$cfg" > $T/$n/config/fake.json
  podman run --rm --name $CN --network none --read-only --cap-drop ALL --security-opt no-new-privileges --timeout ${HC_TIMEOUT:-60} --tmpfs /tmp \
    -v $T/$n/config:/config:ro -v $T/$n/outbox:/outbox:rw -v $T/$n/state:/state:rw -v $T/$n/inbox:/inbox:ro -v $H:/opt/harness:ro "$IMG_ALPINE" /bin/sh /opt/harness/run "$@" >$T/$n/stdout 2>$T/$n/stderr; RC=$?; }
hrun a '{"sleep":0,"events":4}' ready; [ $RC = 0 ] && grep -q '"ready":true' $T/a/outbox/ready.json && pass "ready: exit 0, /outbox/ready.json says ready" || fail "ready ($RC)"
hrun b '{"sleep":0,"events":4}' start /inbox/msg.json; [ $RC = 0 ] && pass "start: exit 0" || fail "start exit $RC"
for k in session model turns stop_reason verdict summary; do grep -q "\"$k\"" $T/b/outbox/result.json && pass "result.json has $k" || fail "result.json lacks $k"; done
[ "$(wc -l < $T/b/outbox/events.jsonl)" = 4 ] && pass "events.jsonl has the 4 scripted lines" || fail "events.jsonl lines"
ls $T/b/outbox/turn-*.txt >/dev/null 2>&1 && pass "turn-<ts>.txt written" || fail "no turn file"
[ -s $T/b/state/session ] && pass "/state/session holds the session id" || fail "no session id"
hrun b '{"sleep":0}' deliver /inbox/msg.json; [ $RC = 0 ] && pass "deliver with a session: exit 0" || fail "deliver exit $RC"
rm -rf $T/c; hrun c '{"sleep":0}' deliver /inbox/msg.json; [ $RC = 10 ] && pass "deliver with an empty /state/session: exit 10" || fail "deliver without session exit $RC"
hrun d '{}' frobnicate; [ $RC = 2 ] && pass "unknown verb: exit 2" || fail "unknown verb exit $RC"
for code in 2 11 12 13 15; do rm -rf $T/e; hrun e "{\"sleep\":0,\"exit\":$code}" start /inbox/msg.json; [ $RC = $code ] && pass "scripted exit $code comes out as $code" || fail "exit $code gave $RC"; done
rm -rf $T/f; hrun f '{"sleep":0,"result":false}' start /inbox/msg.json; [ $RC = 0 ] && [ ! -e $T/f/outbox/result.json ] && pass "result:false leaves no result.json (the engine must treat exit 0 with no answer as a failure)" || fail "result false"
rm -rf $T/g; hrun g '{"sleep":0,"verdict":"bug","summary":"found one"}' start /inbox/msg.json; grep -q '"verdict":"bug"' $T/g/outbox/result.json && pass "scripted verdict reaches result.json" || fail "verdict"
rm -rf $T/h; HC_TIMEOUT=4 hrun h '{"hang":true}' start /inbox/msg.json; [ $RC != 0 ] && pass "hang: ended by the runtime's own timeout (exit $RC), not by the harness" || fail "hang ended with 0"
rm -rf $T/i; mkdir -p $T/i/{config,outbox,state,inbox}; chmod -R 777 $T/i
podman run --rm --network none --cap-drop ALL -v $T/i/outbox:/outbox:rw -v $H:/opt/harness:ro "$IMG_ALPINE" /bin/sh -c '/bin/sh /opt/harness/run export /outbox/exp; ls /outbox/exp' > $T/i/ls 2>&1
[ "$(sort $T/i/ls | tr '\n' ' ')" = "manifest.json transcript.jsonl transcript.md " ] && pass "export writes transcript.md, transcript.jsonl, manifest.json" || fail "export: $(cat $T/i/ls)"
hrun j '{"sleep":0}' start /inbox/msg.json; hrun j '{}' end; [ $RC = 0 ] && [ -z "$(ls -A $T/j/state)" ] && pass "end deletes the session state" || fail "end"
# SIGTERM: stop a long run; the harness must exit 143
rm -rf $T/k; mkdir -p $T/k/{config,outbox,state,inbox}; chmod -R 777 $T/k; echo '{"sleep":30}' > $T/k/config/fake.json
podman run -d --name $CN --network none --read-only --cap-drop ALL -v $T/k/config:/config:ro -v $T/k/outbox:/outbox:rw -v $T/k/state:/state:rw -v $H:/opt/harness:ro "$IMG_ALPINE" /bin/sh /opt/harness/run start /inbox/msg.json >/dev/null
sleep 2; podman stop -t 5 $CN >/dev/null 2>&1; code=$(podman inspect $CN --format '{{.State.ExitCode}}' 2>/dev/null); podman rm -f -v $CN >/dev/null 2>&1
[ "$code" = 143 ] && pass "SIGTERM: exit 143" || fail "SIGTERM gave exit '$code'"
# the faults of the chaos soak (FAULTS.md): each writes its marker BEFORE it misbehaves, so a checker can prove from the run directory that it happened
rm -rf $T/m; hrun m '{"sleep":0,"fault":"garbage"}' start /inbox/msg.json; [ $RC = 0 ] && [ "$(cat $T/m/outbox/fault.txt)" = garbage ] && ! grep -q '}' $T/m/outbox/result.json && pass "fault garbage: exit 0, result.json is not JSON, marker written" || fail "fault garbage ($RC)"
rm -rf $T/n; hrun n '{"sleep":0,"fault":"lie"}' start /inbox/msg.json; [ $RC = 1 ] && grep -q '"verdict":"pass"' $T/n/outbox/result.json && [ "$(cat $T/n/outbox/fault.txt)" = lie ] && pass "fault lie: the result says pass and the exit is 1" || fail "fault lie ($RC)"
rm -rf $T/o; hrun o '{"sleep":0,"fault":"partial"}' start /inbox/msg.json; [ $RC = 137 ] && [ "$(cat $T/o/outbox/fault.txt)" = partial ] && pass "fault partial: half a result, then exit 137 as if killed" || fail "fault partial ($RC)"
rm -rf $T/p; hrun p '{"sleep":0,"fault":"big"}' start /inbox/msg.json; [ $RC = 0 ] && [ "$(wc -c < $T/p/outbox/result.json)" -gt 10000000 ] && pass "fault big: a result over 10 MB" || fail "fault big ($RC)"
rm -rf $T/q; hrun q '{"sleep":0,"exit":13}' start /inbox/msg.json; [ $RC = 13 ] && [ "$(cat $T/q/outbox/fault.txt)" = exit-13 ] && pass "scripted exit 13 leaves its marker" || fail "exit marker ($RC)"
# received.json (design v3 M4 §6.3, part of the contract): names only, of what the container holds. With nothing given every list is empty; with two skills mounted one each at
# /skills/<name> (nested read-only mounts, no /skills mount of their own: the launcher's layout), tool servers in role.json, a secret file and a named variable, it names exactly those.
rm -rf $T/r; hrun r '{"sleep":0}' start /inbox/msg.json
[ $RC = 0 ] && jq -e '.source=="fake: as seen in the container" and .skills==[] and .tools==[] and .secret_files==[] and .env_names==[]' $T/r/outbox/received.json >/dev/null && pass "received.json with nothing given: every list empty" || fail "received.json, nothing given: $(cat $T/r/outbox/received.json 2>/dev/null)"
rm -rf $T/s; mkdir -p $T/s/{config,outbox,state,inbox,sec} $T/sk/one-skill $T/sk/two-skill $T/sk/not-a-skill; chmod -R 777 $T/s
for k in one-skill two-skill; do printf -- '---\nname: %s\ndescription: d\n---\n' $k > $T/sk/$k/SKILL.md; done; echo v > $T/s/sec/site-password; echo '{"sleep":0}' > $T/s/config/fake.json
printf '%s' '{"agent":"engineer","mcp":[{"name":"site","url":"http://127.0.0.1:8900/mcp/site"},{"args":["a"],"command":"npx","name":"browser"}],"mode":"rw","model":"m"}' > $T/s/config/role.json
podman run --rm --name $CN --network none --read-only --cap-drop ALL --security-opt no-new-privileges --timeout 60 --tmpfs /tmp -e FACTORY_SECRET_ENV=HC_TOKEN,HC_UNSET -e HC_TOKEN=x \
  -v $T/s/config:/config:ro -v $T/s/outbox:/outbox:rw -v $T/s/state:/state:rw -v $T/s/inbox:/inbox:ro -v $T/s/sec:/run/secrets:ro \
  -v $T/sk/one-skill:/skills/one-skill:ro -v $T/sk/two-skill:/skills/two-skill:ro -v $H:/opt/harness:ro "$IMG_ALPINE" /bin/sh -c '/bin/sh /opt/harness/run start /inbox/msg.json; touch /skills/x /skills/one-skill/x 2>/dev/null && echo writable > /outbox/skills-rw.txt; exit 0' >/dev/null 2>&1
jq -e '.skills==["one-skill","two-skill"] and .tools==["site","browser"] and .secret_files==["site-password"] and .env_names==["HC_TOKEN"]' $T/s/outbox/received.json >/dev/null && pass "received.json names the two mounted skills, the role's tool servers, the secret file and the set variable, and nothing else" || fail "received.json: $(cat $T/s/outbox/received.json 2>/dev/null)"
[ ! -e $T/s/outbox/skills-rw.txt ] && pass "the skills are read-only, /skills itself too (nested read-only mounts under a read-only root)" || fail "a skill mount or /skills is writable"
# the evidence the gate of the step asks for (pkg/evidence Brief writes /inbox/ready.md's section "What the gate asks of you" from the gate's own config): with a broker socket the fake does what a competent agent does,
# through the same tools and from the section alone, no workflow node named: each required kind is attached (a screenshot is a real PNG), the reviewer's read is a tool call on another server, the own check is a
# command; a scripted `tool` or "gate_evidence": false keeps the script as it is. A stub broker on a Unix socket records every call (the fake's only way out is curl to that socket).
cat > $T/stub.py <<'PY'
import http.server, os, socketserver, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        b = self.rfile.read(int(self.headers.get('Content-Length', 0))).decode()
        open(sys.argv[2], 'a').write(self.path + ' ' + b + '\n')
        r = b'{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"recorded"}]}}'
        self.send_response(200); self.send_header('Content-Type', 'application/json'); self.send_header('Content-Length', str(len(r))); self.end_headers(); self.wfile.write(r)
    do_GET = do_POST
    def log_message(self, *a): pass
    def address_string(self): return 'unix'
class S(socketserver.UnixStreamServer):
    def get_request(self):
        c, _ = super().get_request(); return c, ('unix', 0)
S(sys.argv[1], H).serve_forever()
PY
# the section "What the gate asks of you" is never written here: pkg/evidence's golden files (testdata/gate_*.golden, written by its Go test from Brief) are the one source; the fixture is the work step's
# lines and the approver's lines in one section, so the one run exercises every marker.
GD=pkg/evidence/testdata
gate_ready="# What you have in this run

MCP server target (each tool is called as mcp__target__ followed by its name): list_items (read), update_item (write)
MCP server project_memory (each tool is called as mcp__project_memory__ followed by its name): recall (read)

$(sed '$d' $GD/gate_work.golden; grep '^- ' $GD/gate_approver.golden)

Skills: none are given in this run.
"
# the image has curl, as the env image of a run does (the alpine of the checks above has none); IMG_CURL names another.
# grun <name> '<fake.json>' <ready.md text> : one start with the stub broker's socket at /run/factory/broker.sock; the calls it received are in $T/<name>/calls
grun() { local n=$1 cfg=$2 rdy=$3; rm -rf $T/$n; mkdir -p $T/$n/{config,outbox,state,inbox,sock}; chmod -R 777 $T/$n; printf '%s' "$cfg" > $T/$n/config/fake.json; printf '%s' "$rdy" > $T/$n/inbox/ready.md; : > $T/$n/calls
  python3 -I $T/stub.py $T/$n/sock/broker.sock $T/$n/calls & local sp=$!; for _ in 1 2 3 4 5 6 7 8 9 10; do [ -S $T/$n/sock/broker.sock ] && break; sleep 0.3; done; chmod 777 $T/$n/sock/broker.sock
  podman run --rm --name $CN --network none --read-only --cap-drop ALL --security-opt no-new-privileges --timeout ${HC_TIMEOUT:-60} --tmpfs /tmp -v $T/$n/config:/config:ro -v $T/$n/outbox:/outbox:rw -v $T/$n/state:/state:rw \
    -v $T/$n/inbox:/inbox:ro -v $T/$n/sock:/run/factory:rw ${GRUN_WORK:+-v $GRUN_WORK:/work:rw} -v $H:/opt/harness:ro "${IMG_CURL:-localhost/aoci-env:1}" /bin/sh /opt/harness/run start /inbox/msg.json >$T/$n/stdout 2>$T/$n/stderr; RC=$?; kill $sp 2>/dev/null; wait $sp 2>/dev/null; }
attached() { grep -c '"name":"attach_evidence"' $T/$1/calls; }
grun u '{"sleep":0}' "$gate_ready"
kinds=$(grep '"name":"attach_evidence"' $T/u/calls | sed 's/.*"kind":"\([a-z_]*\)".*/\1/' | sort | tr '\n' ' ')
[ $RC = 0 ] && [ "$kinds" = "diff report screenshot " ] && pass "gate section: the fake attaches each required kind the gate names (report, screenshot, diff; the two own checks are a read and a command, not files), by the factory tool" || fail "gate section: attach calls ($RC): $kinds"
f=$(ls $T/u/outbox/evidence/*.png 2>/dev/null | head -n 1); [ -n "$f" ] && [ "$(head -c 4 "$f" | tail -c 3)" = PNG ] && pass "the screenshot is a real PNG file under /outbox/evidence" || fail "the screenshot is not a PNG file"
grep -q '^/mcp/target .*"name":"list_items"' $T/u/calls && ! grep -q 'update_item\|^/mcp/project_memory' $T/u/calls && pass "the reviewer's read is one read-class tool call on a server other than the notes server" || fail "the read call: $(cut -c1-120 $T/u/calls | tr '\n' '|')"
grep -q 'result ok' $T/u/outbox/events.jsonl && pass "the own check is a command that ended ok, logged as the real harnesses log it" || fail "no command line in events.jsonl"
grun v '{"sleep":0,"tool":"attach_evidence","tool_title":"scripted"}' "$gate_ready"
[ $RC = 0 ] && [ "$(attached v)" = 1 ] && grep -q '"title":"scripted"' $T/v/calls && pass "a scripted tool wins: one evidence item, the scripted one, and nothing of the gate section" || fail "scripted tool: $(attached v) attach calls ($RC)"
# a work step that is asked for a diff changes code the way a real agent does: it writes a file in /work (the card's clone, branch checked out) and commits it, which is what the product takes back into the
# repository (pkg/gitsync TakeBack: committed work only). Routed on the marker [kind:diff] of the gate section and a writable /work with a repository; a reviewer's /work is read-only and is left alone; a scripted
# tool, "gate_evidence": false or no change asked leaves /work as it is. HEAD must move by exactly one commit that adds a file.
# the work checks run in the image a real run gets: they need what a run's image holds (git, the runtime stack's list), so an image without it ends the run here, never a red check that blames the harness.
# On the box IMG_CURL is unset and the image is localhost/aoci-env:1; a builder off the box who sets another image gets this message, not a different result.
for tool in git; do podman run --rm --network none "${IMG_CURL:-localhost/aoci-env:1}" sh -c "command -v $tool >/dev/null" 2>/dev/null || { echo "harness-contract: the image ${IMG_CURL:-localhost/aoci-env:1} has no $tool, which the work checks need (a run's image has it: images/stacks/runtime/Containerfile); set IMG_CURL to an image that has it, or build localhost/aoci-env:1 from ci/images/env.Containerfile" >&2; exit 2; }; done
mkwork() { rm -rf $T/$1; mkdir -p $T/$1; git -C $T/$1 init -q -b card/X-1 && git -C $T/$1 -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m base; chmod -R 777 $T/$1; }
mkwork wk1; GRUN_WORK=$T/wk1 grun y '{"sleep":0}' "$gate_ready"
[ $RC = 0 ] && [ "$(git -C $T/wk1 rev-list --count HEAD)" = 2 ] && [ -n "$(git -C $T/wk1 diff --name-only HEAD~1 HEAD)" ] && [ -z "$(git -C $T/wk1 status --porcelain)" ] && pass "a work step asked for a diff changes /work and commits it: one new commit with a file, nothing left uncommitted" || fail "work change ($RC): $(git -C $T/wk1 rev-list --count HEAD 2>&1) commits, $(git -C $T/wk1 status --porcelain 2>&1)"
# the real run container has the card's clone owned by another uid than the process (the host's user, mapped) and a read-only root: git would refuse the directory ("dubious ownership") and has no identity;
# the commit must still be made (safe.directory and the identity are given on the command line), and when it cannot be, the run's events say why.
mkwork wk5; podman unshare chown -R 5000:5000 $T/wk5 && GRUN_WORK=$T/wk5 grun y5 '{"sleep":0}' "$gate_ready"
[ $RC = 0 ] && [ "$(git -c safe.directory='*' -C $T/wk5 rev-list --count HEAD)" = 2 ] && pass "a /work owned by another uid: the change is still committed" || fail "foreign-owned /work ($RC): $(git -c safe.directory='*' -C $T/wk5 rev-list --count HEAD 2>&1) commits"
mkwork wk6; rm -rf $T/wk6/.git/objects; GRUN_WORK=$T/wk6 grun y6 '{"sleep":0}' "$gate_ready"
[ $RC = 0 ] && grep -q 'could not commit its change in /work' $T/y6/outbox/events.jsonl && pass "a commit that fails is said in the run's events, not silent" || fail "failed commit not logged ($RC): $(tail -n 3 $T/y6/outbox/events.jsonl 2>&1 | cut -c1-200)"
mkwork wk2; GRUN_WORK=$T/wk2 grun z '{"sleep":0,"gate_evidence":false}' "$gate_ready"; [ $RC = 0 ] && [ "$(git -C $T/wk2 rev-list --count HEAD)" = 1 ] && pass "gate_evidence false: /work is left as it is" || fail "gate_evidence false changed /work"
mkwork wk3; GRUN_WORK=$T/wk3 grun z2 '{"sleep":0,"tool":"attach_evidence","tool_title":"scripted"}' "$gate_ready"; [ $RC = 0 ] && [ "$(git -C $T/wk3 rev-list --count HEAD)" = 1 ] && pass "a scripted tool wins: /work is left as it is" || fail "a scripted tool changed /work"
mkwork wk4; GRUN_WORK=$T/wk4 grun z3 '{"sleep":0}' "# What you have in this run

Skills: none are given in this run.
"; [ $RC = 0 ] && [ "$(git -C $T/wk4 rev-list --count HEAD)" = 1 ] && pass "no gate section: /work is left as it is" || fail "no section changed /work"
grun w '{"sleep":0,"gate_evidence":false}' "$gate_ready"; [ $RC = 0 ] && [ "$(attached w)" = 0 ] && pass "gate_evidence false: the fake attaches nothing by itself" || fail "gate_evidence false: $(attached w) attach calls"
grun x '{"sleep":0}' "# What you have in this run

Skills: none are given in this run.
"; [ $RC = 0 ] && [ "$(attached x)" = 0 ] && ! grep -q '/mcp/target' $T/x/calls && pass "no gate section: no evidence, as before" || fail "no section: $(attached x) attach calls"
# a run is offered submit_result only when its ready.md lists the factory tools (pkg/render: a read-only open-web agent such as the researcher gets none, slice 10C); like an agent, the fake
# submits its verdict only when the tool is offered, and with none it still ends ok with its answer and its stats (a call nobody offered would be refused and end the run with exit 13)
submitted() { grep -c '"name":"submit_result"' $T/$1/calls; }
grun s1 '{"sleep":0}' "# What you have in this run

Factory tools (server factory; each is called as mcp__factory__ followed by the name below):
- submit_result
"; [ $RC = 0 ] && [ "$(submitted s1)" = 1 ] && pass "factory tools listed: the fake submits its verdict once, through the broker" || fail "factory tools listed: $(submitted s1) submit calls ($RC)"
grun s2 '{"sleep":0}' "# What you have in this run

Skills: none are given in this run.
"; [ $RC = 0 ] && [ "$(submitted s2)" = 0 ] && ls $T/s2/outbox/turn-*.txt >/dev/null 2>&1 && [ -s $T/s2/outbox/result.json ] && pass "no factory tools: no submit_result, and the run ends ok with its answer and result.json" || fail "no factory tools: $(submitted s2) submit calls ($RC)"
# the harness is POSIX sh and carries nothing of any model or key; its only network tool is curl, and only to the broker's socket or through the proxy (the ready check)
grep -qiE 'wget|api[_-]?key|bearer|ssh |nc ' $H/run && fail "the fake harness mentions a network tool or a secret" || pass "the fake harness has no key, token or network tool beyond curl"
grep -n 'curl' $H/run | grep -v '^[0-9]*:[[:space:]]*#' | grep -vE -- '--unix-socket|-x "\$HTTPS_PROXY"|command -v curl|curl is missing|curl\)' && fail "curl is used for something other than the broker socket or the proxy" || pass "every curl call goes to the broker socket or through the proxy"
finish
