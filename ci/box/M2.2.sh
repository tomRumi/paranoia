#!/usr/bin/env bash
# M2.2 acceptance, as root on the box, with the REAL users and the REAL OpenBao (read only): the broker under its own user, nothing of it writable by the app, a per-run socket
# that only the run's container (the app's uid) and the broker's user can reach, a grant that ends with its run, ao serve without any token. Scratch database ao_m22 on the
# system Postgres; nothing of the owner's instance (database agent_orchestrator, port 8310) is changed. The vault entry used as the "provider key" is READ, never written.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
exec > >(tee /tmp/m22-box.log) 2>&1
T=/tmp/m22; RUN=/srv/ao_app/run; RK=m22-run-$$; SD=$RUN/$RK; DB=ao_m22; D="host=/var/run/postgresql dbname=$DB"
cleanup() { pkill -u ao_broker -x ao-m22 2>/dev/null; sleep 0.5; rm -rf $T $SD $SD-short $RUN/admin/m22.sock /srv/ao_broker/bin/ao-m22; pgsu -c "DROP DATABASE IF EXISTS $DB" >/dev/null 2>&1; }
cleanup; trap cleanup EXIT
mkdir -p $T; chmod 1777 $T
echo "== 1. the stack the broker needs (fake provider on the host, 127.0.0.1:18201)"
as ao_ci bash -c "cd $SRC && ci/stack up fakehost" >/tmp/m22-build.log 2>&1 && pass "fakehost up" || { fail "fakehost"; tail -n 5 /tmp/m22-build.log; finish; }
install -m 755 $REL/bin/ao $T/ao   # root's build (the release), root-owned: what runs as ao_app and ao_broker below
echo "== 2. the broker's binary and connectors cannot be written by the app (or an escape from a container would run as the broker at the next restart)"
for p in /srv/ao_broker/bin /usr/local/lib/paranoia-live/app/current/broker/connectors /srv/ao_broker/bin/ao-broker; do
  [ -e $p ] || { fail "$p does not exist"; continue; }
  as ao_app test -w $p && fail "ao_app CAN write $p" || pass "sudo -u ao_app test -w $p fails ($(stat -c '%U:%G %a' $p))"
done
as ao_app test -r /srv/ao_broker/approle/broker-secret-id && fail "ao_app can read the broker's AppRole secret-id" || pass "ao_app cannot read the AppRole files"
[ "$(stat -c '%U %a' /srv/ao_broker/approle/broker-secret-id)" = "ao_broker 600" ] && pass "the AppRole files belong to ao_broker, 0600" || fail "approle file owner/mode"
echo "== 3. scratch database, migrated and seeded as ao_app; the broker's binary installed root-owned"
pgsu -c "CREATE DATABASE $DB" -c "GRANT CREATE ON DATABASE $DB TO ao_owner" >/dev/null
as ao_app env AO_DSN="$D" $T/ao migrate | sed 's/^/   /'
as ao_app env AO_DSN="$D" $T/ao seed --projects-dir $REL/ci/fixtures/projects --seed-dir /usr/local/lib/paranoia-live/app/current/app/seed --harness-dir /usr/local/lib/paranoia-live/app/current/app/harness-release/fake --contract-ok | sed 's/^/   /' | head -n 2
install -o root -g ao_broker -m 0755 $REL/bin/ao-broker /srv/ao_broker/bin/ao-m22
bt=$(role_token broker)
VP=agent_orchestrator/services/ci/tester-login; VF=password
[ -n "$(bao_read "$bt" agent_orchestrator services/ci/tester-login password)" ] && pass "the vault entry used as the stand-in provider key exists (read through ao-broker, not shown)" || fail "stand-in key entry missing"
unset bt
cp $REL/ci/box/m22-fixture.sql $T/fixture.sql; chmod 644 $T/fixture.sql
pgsu -d $DB -v runkey=$RK -v sockdir=$SD -v cardno=900 -v vaultpath=$VP -v vaultfield=$VF -v provurl=http://127.0.0.1:18201/v1 -f $T/fixture.sql >/dev/null && pass "one live run with a grant (fixture)" || fail "fixture"
echo "== 4. the broker starts as ao_broker (peer auth on the database, AppRole files) and opens the run's socket"
install -d -o ao_app -g ao_app -m 0755 $RUN/admin; setfacl -m u:ao_broker:rwx $RUN/admin   # as ops/install.sh does
install -d -o ao_app -g ao_app -m 0700 $SD; setfacl -m u:ao_broker:rwx $SD
( cd / && sudo -u ao_broker -H env AO_DSN="$D" AO_BAO_DIR=/srv/ao_broker/approle AO_ADMIN_SOCK=$RUN/admin/m22.sock /srv/ao_broker/bin/ao-m22 >/tmp/m22-broker.log 2>&1 & )
for i in $(seq 1 60); do [ -S $SD/broker.sock ] && break; sleep 0.5; done
[ -S $SD/broker.sock ] && pass "the broker (user $(ps -o user= -C ao-m22 | head -n 1)) opened $RK/broker.sock" || { fail "no socket"; tail -n 5 /tmp/m22-broker.log; finish; }
echo "   socket: $(stat -c '%U:%G %a' $SD/broker.sock); directory: $(stat -c '%U:%G %a' $SD) + ACL for ao_broker"
echo "== 5. who can reach it: the app's container under the full flags, yes; another host user, no"
as ao_ci bash -c "podman save -o $T/env.tar localhost/aoci-env:1" >/dev/null 2>&1; chmod 644 $T/env.tar
as ao_app bash -c "cd /srv/ao_app && { podman image exists localhost/aoci-env:1 || podman load -q -i $T/env.tar; }" >/dev/null 2>&1
ENVIMG=$(as ao_app bash -c "cd /srv/ao_app && podman image inspect localhost/aoci-env:1 --format '{{index .RepoDigests 0}}'")
FLAGS="--rm --name m22-agent --userns keep-id:uid=2001,gid=2001 --user 2001:2001 --read-only --read-only-tmpfs=false --cap-drop ALL --security-opt no-new-privileges --network none --tmpfs /tmp:rw,noexec,nosuid,nodev -v $SD:/run/factory:rw -v $T/cmd.sh:/cmd.sh:ro"
inbox() { printf '%s\n' "$1" > $T/cmd.sh; chmod 644 $T/cmd.sh; as ao_app bash -c "cd /srv/ao_app && podman run $FLAGS $ENVIMG sh /cmd.sh"; }
rdy=$(inbox "curl -s -m 20 --unix-socket /run/factory/broker.sock http://b/ready")
echo "   /ready from the container: $rdy"
echo "$rdy" | jq -e '.ready==true and (.problems|length)==0 and (.checked|join(" ")|test("provider fakeprov"))' >/dev/null && pass "the container reached the socket under the full flags; /ready found the provider secret in the REAL vault" || fail "ready from the container"
rpc() { inbox "curl -s -m 20 --unix-socket /run/factory/broker.sock -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -d '$1' http://b/mcp/factory"; }
ok_call() { echo "$1" | grep -q '"result"' && ! grep -q '"isError":true' < <(echo "$1"); }   # a tool call succeeded: a JSON-RPC result that is not a tool error
call() { rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$1\",\"arguments\":$2}}"; }
out=$(call submit_result '{"verdict":"pass","summary":"root half"}'); ok_call "$out" && pass "factory tool submit_result through the socket, written by the REAL role ao_broker (narrow grants)" || fail "submit_result: ${out:0:200}"
for t in 'ask_owner|{"question":"root half question","why":"root half"}' 'create_card|{"title":"m22 child"}' 'file_decision|{"title":"m22 decision","why":"root half"}' 'write_scope|{"scope_md":"m22 scope"}' 'attach_evidence|{"kind":"report","title":"m22 ev","path":"evidence/x.txt"}'; do
  out=$(call "${t%%|*}" "${t#*|}"); ok_call "$out" && pass "factory tool ${t%%|*} written by ao_broker's narrow grants" || fail "${t%%|*}: ${out:0:200}"; done
[ "$(pgsu -d $DB -c "select (select count(*) from ao.inbox_items where title like 'root half%')::text||(select count(*) from ao.cards where title='m22 child')::text||(select count(*) from ao.decisions where title='m22 decision')::text||(select count(*) from ao.evidence where outbox_path='evidence/x.txt')::text")" = 1111 ] && pass "the rows are there: inbox, card, decision, evidence" || fail "rows"
[ "$(pgsu -d $DB -c "select state||'/'||stage_key||'/'||engine_node from ao.cards where title='m22 card 900'")" = running/build/n3 ] && pass "no tool changed the card's state, stage or node: still what the fixture gave it, running the run (the engine alone changes them)" || fail "card state changed"
for u in ao_ci nobody; do
  out=$( cd / && sudo -u $u -H curl -s -m 5 --unix-socket $SD/broker.sock http://b/ready 2>&1 ); rc=$?
  if grep -q '"ready"' < <(echo "$out"); then fail "host user $u reached the socket: $out"; else pass "host user $u cannot reach the socket (curl rc $rc, no answer)"; fi
  # the control: the same command as the owner of the directory works, so the refusal above is the directory and not a broken command
  [ "$u" = ao_ci ] && { grep -q '"ready"' < <(as ao_app curl -s -m 5 --unix-socket $SD/broker.sock http://b/ready) && pass "control: the same curl as ao_app is answered" || fail "control curl as ao_app"; }
done
echo "== 6. the admin socket: the app gets the run's key (and only for a live run); no other user can ask"
out=$(as ao_app bash -c "curl -s -m 10 -X POST --unix-socket $RUN/admin/m22.sock http://b/runenv/$RK"); echo "$out" | jq -e '.env.PROVIDER_API_KEY|length>5' >/dev/null && pass "runenv gave PROVIDER_API_KEY to ao_app ($(echo "$out" | jq -r '.env.PROVIDER_API_KEY|length') chars, not shown)" || fail "runenv: ${out:0:80}"
out=$( cd / && sudo -u ao_ci -H curl -s -m 5 -X POST --unix-socket $RUN/admin/m22.sock http://b/runenv/$RK 2>&1 ); echo "$out" | grep -q PROVIDER && fail "ao_ci got the key" || pass "ao_ci cannot ask the admin socket"
echo "== 7. the grant ends with its run: a second run, ended by the test"
SD2=$RUN/$RK-short; install -d -o ao_app -g ao_app -m 0700 $SD2; setfacl -m u:ao_broker:rwx $SD2
pgsu -d $DB -v runkey=$RK-short -v sockdir=$SD2 -v cardno=901 -v vaultpath=$VP -v vaultfield=$VF -v provurl=http://127.0.0.1:18201/v1 -f $T/fixture.sql >/dev/null
for i in $(seq 1 40); do [ -S $SD2/broker.sock ] && break; sleep 0.25; done
[ -S $SD2/broker.sock ] && pass "the short run's socket opened" || fail "short run socket never opened"
grep -q '"ready"' < <(as ao_app curl -s -m 5 --unix-socket $SD2/broker.sock http://b/ready) && pass "while the run is live it answers" || fail "while the run is live no answer"
pgsu -d $DB -c "update ao.runs set status='ok', ended_at=now() where run_key='$RK-short'" >/dev/null; sleep 10
[ -S $SD2/broker.sock ] && fail "the socket is still there after the run ended" || pass "the socket is gone after the run ended"
out=$(as ao_app curl -s -m 5 --unix-socket $SD2/broker.sock http://b/ready 2>&1); echo "$out" | grep -q '"ready"' && fail "a call after the run ended was answered" || pass "a raw call after the run ended gets no answer"
rm -rf $SD2
echo "== 8. ao serve holds no token: not in its environment, not in a file it can read"
pid=$(systemctl show -p MainPID --value ao.service)
if [ "${pid:-0}" -gt 1 ]; then
  tr '\0' '\n' < /proc/$pid/environ | grep -iE 'hvs\.|secret_id|role_id|BAO_TOKEN|VAULT_TOKEN' >/dev/null && fail "ao serve's environment holds a vault credential" || pass "ao serve (pid $pid, user $(ps -o user= -p $pid)) has no vault token or AppRole value in its environment"
  bad=0; for f in $(find /srv/ao_app /etc/ao_app /usr/local/lib/paranoia-live/app/current/etc -maxdepth 3 -type f -size -200k 2>/dev/null | grep -v '/runs/' | head -n 400); do
    for pat in "$(cat /srv/ao_broker/approle/broker-secret-id)" "$(cat /srv/ao_broker/approle/writer-secret-id)"; do secret_in "$pat" -q "$f" 2>/dev/null && { bad=1; echo "   FOUND an AppRole secret-id in $f"; }; done; grep -qE 'hvs\.[A-Za-z0-9]{20}' "$f" 2>/dev/null && { bad=1; echo "   FOUND a vault token shape in $f"; }
  done
  [ $bad = 0 ] && pass "no AppRole secret-id and no vault token in any file under /srv/ao_app or /etc/ao_app" || fail "a credential in the app's files"
else echo "   ao.service is not running: section 8 not run"; fail "ao.service not running"; fi
echo "== 9. no secret in any output"
secret_in "$(cat /srv/ao_broker/approle/broker-secret-id)" -q /tmp/m22-box.log /tmp/m22-broker.log && fail "secret-id in the output" || pass "the AppRole secret-id is in neither the output nor the broker's log"
finish
