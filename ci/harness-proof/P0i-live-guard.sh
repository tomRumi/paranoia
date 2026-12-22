#!/usr/bin/env bash
# M0.6 proof 0i: CI code cannot change the owner's (live) instance. The owner's agent models were set to Haiku, low effort, 40 turns by ci/real/M56prod.sh (login m56-114a0f, 10 Nov), a second login set the reviewer
# (12 Nov) and ci/box/M2.5.sh seeded m25-* agents: every CI write helper took any BASE or the live database and wrote. ci/liveguard.sh now refuses, in words, a write to config on the live instance and lets reads and work routes pass.
# Nothing here touches the owner's instance. "Live" for the helpers is a port (8310) or the database name; the proof uses a stand-in HTTP server on 127.0.0.2:8310 (the app binds 127.0.0.1 and the tailnet address only,
# so it is free; the proof stops when it cannot bind it) that records every request, and a sudo stand-in that records the command a SQL or `ao` helper would run. A write that reaches either one is a write that
# would have gone through. On a tree without the guard the writes reach them: RED. With the guard they do not, and reads and work routes still do: GREEN.
set -o pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
T=$(mktemp -d); SP=; trap '[ -n "$SP" ] && kill $SP 2>/dev/null; rm -rf "$T"' EXIT
LIVE=127.0.0.2:8310; mkdir -p $T/bin; SUDOLOG=$T/sudo.log; : > $SUDOLOG
printf '#!/bin/sh\nprintf "%%s\\n" "$*" >> %s\n' "$SUDOLOG" > $T/bin/sudo; chmod +x $T/bin/sudo
cat > $T/standin.py <<'PY'
import http.server,sys
seen=[]
class H(http.server.BaseHTTPRequestHandler):
    def reply(s):
        if s.path=='/_seen': b='\n'.join(seen).encode()
        elif s.path=='/_whoami': b=b'standin'
        else:
            n=int(s.headers.get('Content-Length') or 0); s.rfile.read(n); seen.append(s.command+' '+s.path); b=b'ok'
        s.send_response(200); s.send_header('Content-Type','text/html'); s.send_header('Content-Length',str(len(b))); s.end_headers(); s.wfile.write(b)
    do_GET=do_POST=do_PUT=do_DELETE=reply
    def log_message(s,*a): pass
http.server.HTTPServer(('127.0.0.2',8310),H).serve_forever()
PY
python3 $T/standin.py & SP=$!; sleep 1
[ "$(curl -s -m 3 http://$LIVE/_whoami)" = standin ] && pass "the stand-in answers on $LIVE (a live port; it is not the owner's instance)" || { fail "the stand-in is not what answers on $LIVE (port taken?): nothing is sent"; finish; exit; }
seen() { curl -s -m 3 http://$LIVE/_seen; }
echo "== 1. HTTP: the helper CI items use (post, ci/prod/m3lib.sh)"
( export WALLLLM_LOCKED=1 BASE=http://$LIVE LOGIN=x PASSWORD=x RD=$T JAR=$T/jar; . ci/prod/m3lib.sh
  post -d "provider=anthropic-max&model=claude-haiku-4-5&effort=low&max_turns=40" $BASE/agents/architect/config 2>$T/err1; echo " [post rc=$?]"
  post -d "to=backlog&cmd=p0i" $BASE/cards/CHK-1/move 2>$T/err2 >/dev/null
  get /board/check >/dev/null ) 2>&1 | sed 's/^/   /'
s=$(seen)
grep -qx 'POST /agents/architect/config' <<<"$s" && fail "a write to a config route (an agent's Config) reached the live port" || pass "a write to /agents/architect/config on the live port never left the helper"
grep -q 'REFUSED' $T/err1 && pass "and it said so: $(head -c 150 $T/err1)" || fail "no refusal in words"
grep -qx 'POST /cards/CHK-1/move' <<<"$s" && pass "a work route (a card move) still goes through" || fail "a card move did not reach the live port"
grep -qx 'GET /board/check' <<<"$s" && pass "a read still goes through" || fail "a read did not reach the live port"
echo "== 2. SQL: q with M34_PSQL (the deployed database), pgsu on the deployed database, the scratch database"
( export WALLLLM_LOCKED=1 BASE=http://$LIVE LOGIN=x PASSWORD=x RD=$T JAR=$T/jar M34_PSQL=1; . ci/prod/m3lib.sh; PATH=$T/bin:$PATH
  q "update ao.agent_versions set model=model where false" >/dev/null 2>$T/err3
  q "select count(*) from ao.cards" >/dev/null; q "update ao.users set disabled_at=now() where login='p0i-nobody'" >/dev/null ) 2>&1 | sed 's/^/   /'
grep -q 'agent_versions' $SUDOLOG && fail "q ran a write to the config table ao.agent_versions on the deployed database" || pass "q refused the write to ao.agent_versions: $(head -c 120 $T/err3)"
grep -q 'select count' $SUDOLOG && grep -q 'disabled_at' $SUDOLOG && pass "q still runs a read and a write to a work table (a throwaway login disabled)" || fail "q refused a read or a work-table write"
: > $SUDOLOG
( . ci/box/boxlib-body.sh; PATH=$T/bin:$PATH
  pgsu -d agent_orchestrator -c "with e as (select id from ao.envs where name='template') insert into ao.env_versions(env_id) select id from e" 2>$T/err4
  pgsu -d agent_orchestrator -c "select count(*) from ao.agents"; pgsu -d ao_m02 -c "insert into ao.env_versions(env_id) values (1)" ) 2>&1 | sed 's/^/   /'
grep -q 'agent_orchestrator.*env_versions' $SUDOLOG && fail "pgsu ran a write to ao.env_versions on the deployed database" || pass "pgsu refused the write to ao.env_versions on the deployed database: $(head -c 120 $T/err4)"
grep -q 'agent_orchestrator.*select count' $SUDOLOG && grep -q 'ao_m02.*env_versions' $SUDOLOG && pass "pgsu still reads the deployed database and writes a scratch database" || fail "pgsu refused a read or a scratch write"
echo "== 3. the ao CLI as ao_app"
: > $SUDOLOG
( . ci/box/boxlib-body.sh; PATH=$T/bin:$PATH
  as ao_app bash -c 'cd /srv/ao_app && ./bin/ao seed --seed-dir /srv/ao_app/seed' 2>$T/err5
  as ao_app bash -c 'cd /srv/ao_app && ./bin/ao memory seed --seed-dir /srv/ao_app/mseed' 2>$T/err6
  as ao_app env AO_DSN="host=/var/run/postgresql dbname=ao_m22" bash -c 'cd /srv/ao_app && ./bin/ao seed --seed-dir /tmp/x' ) 2>&1 | sed 's/^/   /'
grep -q 'seed-dir /srv/ao_app/seed' $SUDOLOG && fail "ao seed ran as ao_app on the deployed database" || pass "ao seed on the deployed database was refused: $(head -c 120 $T/err5)"
grep -q 'mseed' $SUDOLOG && fail "ao memory seed ran as ao_app on the deployed database" || pass "ao memory seed on the deployed database was refused: $(head -c 100 $T/err6)"
grep -q 'ao_m22' $SUDOLOG && pass "ao seed on a scratch database still runs" || fail "ao seed on a scratch database was refused"
echo "== 3b. the box vault (bao_write): a write to a provider entry, and the CI machine login's own entry"
: > $T/vault.log
( . ci/box/boxlib-body.sh; export BAO_ADDR=http://$LIVE
  echo '{"api_key":"x"}' | bao_write tok agent_orchestrator providers/openrouter 2>$T/err7; echo "{\"login\":\"ci-tester\"}" | bao_write tok agent_orchestrator services/ci/tester-login >/dev/null ) 2>&1 | sed 's/^/   /'
s=$(seen)
grep -q 'POST /v1/agent_orchestrator/data/providers/openrouter' <<<"$s" && fail "a write to the live vault's provider entry reached it" || pass "a write to providers/openrouter never left the helper: $(head -c 100 $T/err7)"
grep -q 'POST /v1/agent_orchestrator/data/services/ci/tester-login' <<<"$s" && pass "the CI machine login's own vault entry is still written" || fail "the CI login's entry was refused"
echo "== 4. the browser (ci/pw/run.sh against the stand-in on the live port)"
ci/stack need playwright >/dev/null 2>&1
out=$(BASE=http://$LIVE LOGIN=x PASSWORD=x BROWSER=chromium ci/pw/run.sh t_liveguard.js 2>&1); echo "$out" | grep -E '^(PASS|FAIL|ITEM)|REFUSED' | sed 's/^/   /'
echo "$out" | grep -q 'ITEM RESULT: ALL PASS' && pass "the browser: read ok, work route ok, config write refused" || fail "the browser let a config write through, or the run failed"
finish
