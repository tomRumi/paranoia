#!/usr/bin/env bash
# M0.4 acceptance, as root on the box. Secrets only travel through environment variables, stdin and fd paths, never argv or output.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
exec > >(tee /tmp/m04-box.log) 2>&1
export BAO_ADDR=http://127.0.0.1:8200
umask 077; BODY=$(mktemp); rm -f "$BODY"   # response bodies hold real values: mode 600, removed on every exit
THROW=_m04-$(openssl rand -hex 4)                # every KV test entry lives under this name, and is destroyed at the end
PROBE=m04-probe-$(openssl rand -hex 4)           # every policy, user and mount this test creates has this name
admin_token() { admin_login; }   # the secret-id travels on stdin (boxlib-body.sh), never on argv
sweep() { # removes the KV entries of any earlier or current run, whole (metadata delete: no versions left behind for the owner to see), and any probe object. Names are matched strictly.
  local at; at=$(admin_token); local m k c
  for m in agent_orchestrator projects owner; do
    for k in $(BAO_TOKEN=$at bao kv list -mount=$m -format=json 2>/dev/null | jq -r '.[]' | grep -E '^_m04(-[0-9a-f]+)?/$'); do
      for c in $(BAO_TOKEN=$at bao kv list -mount=$m -format=json "$k" 2>/dev/null | jq -r '.[]'); do BAO_TOKEN=$at bao kv metadata delete -mount=$m "$k$c" >/dev/null; done; done; done
  for k in $(BAO_TOKEN=$at bao kv list -mount=owner -format=json session/ 2>/dev/null | jq -r '.[]' | grep -E '^_m04-[0-9a-f]+$'); do BAO_TOKEN=$at bao kv metadata delete -mount=owner "session/$k" >/dev/null; done
  for k in $(BAO_TOKEN=$at bao policy list | grep -E '^m04-probe-[0-9a-f]+$'); do BAO_TOKEN=$at bao policy delete "$k" >/dev/null; done
  for k in $(BAO_TOKEN=$at bao list -format=json auth/userpass/users 2>/dev/null | jq -r '.[]' | grep -E '^m04-probe-[0-9a-f]+$'); do BAO_TOKEN=$at bao delete "auth/userpass/users/$k" >/dev/null; done
  for k in $(BAO_TOKEN=$at bao secrets list -format=json | jq -r 'keys[]' | grep -E '^m04-probe-[0-9a-f]+/$'); do BAO_TOKEN=$at bao secrets disable "$k" >/dev/null; done; }
trap 'rm -f "$BODY" "${AW:-/nonexistent}/run"; sweep' EXIT
sweep
# review F9: from here to the end a sampler watches the argv of every process on the box. Its list holds the values this test can reach (the AppRole secret-ids, the owner's
# password, the keys and tokens it compares); a sample that shows any of them, or `secret_id=`, is a failure. The list is a file of mode 600 and is removed at the end.
PAT=$(mktemp); { cat /root/openbao/admin-secret-id; echo; cat /srv/ao_broker/approle/broker-secret-id; echo; cat /srv/ao_broker/approle/writer-secret-id; echo
  factory-secret get _owner/openbao-ui password; echo; factory-secret get _shared/openrouter/api-key api_key; echo; factory-secret get _shared/tester/claude-token value; echo
  factory-secret get _shared/tester/memory-token value; echo; factory-secret get _shared/tester/memory-token-site value; echo; } | grep -v '^$' > "$PAT"
argv_watch_start "$PAT"; rm -f "$PAT"; argv_watch_control
fingerprint() { # names and versions of every real entry in all four mounts, every policy text, every user with its policies, every mount, every AppRole. No value is read.
  local at; at=$(admin_token); ( export BAO_TOKEN=$at
    walk() { local d=$2 k; for k in $(bao kv list -mount=$1 -format=json "$d" 2>/dev/null | jq -r '.[]'); do case $k in */) walk "$1" "$d$k";; *) echo "$1/$d$k $(bao kv metadata get -mount=$1 -format=json "$d$k" | jq -r '.data.current_version|tostring')";; esac; done; }
    for m in factory agent_orchestrator projects owner; do walk $m ""; done
    for p in $(bao policy list | grep -vx root); do echo "policy $p $(bao policy read "$p" | sha256sum | cut -c1-16)"; done
    for u in $(bao list -format=json auth/userpass/users | jq -r '.[]'); do echo "user $u $(bao read -format=json auth/userpass/users/$u | jq -c '.data.token_policies')"; done
    bao secrets list -format=json | jq -r 'keys[]'; bao audit list -format=json | jq -r 'keys[]'; bao list -format=json auth/approle/role | jq -r '.[]' ) | sha256sum | cut -c1-16; }
api() { # token method path : body from stdin when POST/PUT. prints http code; body in "$BODY"
  local t=$1 m=$2 p=$3
  case $m in GET|LIST) ;; *) case $p in auth/*|sys/*) ;; *) live_vault_ok "$p" || { echo refused-live-write; return 1; };; esac;; esac   # a write to the box vault's KV mounts: only a vault: route of ci/live-writes.txt (ci/liveguard.sh)
  if [ "$m" = GET ] || [ "$m" = DELETE ] || [ "$m" = LIST ]; then curl -s -o "$BODY" -w '%{http_code}' -X $m -H @<(printf 'X-Vault-Token: %s' "$t") $BAO_ADDR/v1/$p
  else curl -s -o "$BODY" -w '%{http_code}' -X $m -H @<(printf 'X-Vault-Token: %s' "$t") -d @- $BAO_ADDR/v1/$p; fi; }
approle_token() { # role-id-file secret-id-file
  jq -Rn --rawfile r "$1" --rawfile s "$2" '{role_id:($r|rtrimstr("\n")),secret_id:($s|rtrimstr("\n"))}' | curl -s -d @- $BAO_ADDR/v1/auth/approle/login | jq -r '.auth.client_token // empty'; }
echo "== 1. UI on, loopback only, unsealed by itself"
grep -qE '^ui +=+ +true' /etc/openbao/openbao.hcl && pass "ui = true in /etc/openbao/openbao.hcl" || fail "ui not true"
grep -q 'address         = "127.0.0.1:8200"' /etc/openbao/openbao.hcl && pass "listener address unchanged: 127.0.0.1:8200" || fail "listener address"
[ "$(ss -ltn | grep -c ':8200 ')" = 1 ] && grep -q '127.0.0.1:8200' < <(ss -ltn) && pass "port 8200 is bound on loopback only" || fail "8200 exposure"
[ "$(curl -s -o /dev/null -w '%{http_code}' $BAO_ADDR/ui/)" = 200 ] && pass "UI answers on 127.0.0.1:8200/ui/ (HTTP 200)" || fail "ui"
st=$(curl -s $BAO_ADDR/v1/sys/seal-status | jq -c '{initialized,sealed,type}'); echo "   seal-status: $st"; [ "$(echo "$st" | jq -r .sealed)" = false ] && pass "unsealed ($(echo "$st" | jq -r .type) seal unseals by itself on start; service started $(systemctl show openbao -p ActiveEnterTimestamp --value))" || fail "sealed"
echo "== 2. the old mount is not touched"
export BAO_TOKEN=$(admin_login)
[ -n "$BAO_TOKEN" ] && pass "logged in as AppRole admin through sudo (policies: $(bao token lookup -format=json | jq -r '.data.policies|join(",")'))" || fail "admin login"
snap() { walk() { local d=$1; for k in $(bao kv list -mount=factory -format=json "$d" 2>/dev/null | jq -r '.[]'); do case $k in */) walk "$d$k";; *) echo "$d$k $(bao kv metadata get -mount=factory -format=json "$d$k" | jq -r '.data.current_version|tostring')";; esac; done; }; walk ""; }
before=$(snap | sha256sum | cut -c1-16); nk=$(snap | wc -l)
# The baseline of every real object is taken first and compared at the end: this check writes only its own throwaway entries (it no longer runs ops/openbao/layout.sh, which writes the box vault: the owner runs that; ci/liveguard.sh).
real_before=$(fingerprint); echo "   real entries, policies, users, mounts: fingerprint $real_before (compared at the end)"
bao kv get -mount=agent_orchestrator -format=json providers/openrouter | jq -e '.data.data | has("api_key")' >/dev/null && bao kv get -mount=agent_orchestrator -format=json providers/anthropic | jq -e '.data.data | has("oauth_token")' >/dev/null && pass "providers/openrouter holds api_key and providers/anthropic holds oauth_token" || fail "a provider entry lacks its field"
after=$(snap | sha256sum | cut -c1-16); echo "   old mount factory/: $nk keys, name+version hash before $before after $after"
[ "$before" = "$after" ] && pass "old mount 'factory' unchanged (keys and versions identical)" || fail "old mount changed"
echo "-- bao secrets list"; bao secrets list | sed 's/^/   /'
for m in agent_orchestrator projects owner; do bao secrets list -format=json | jq -e --arg m "$m/" '.[$m].type=="kv" and .[$m].options.version=="2"' >/dev/null && pass "mount $m/ is KV v2" || fail "mount $m"; done
echo "-- bao policy list"; bao policy list | sed 's/^/   /'
echo "-- bao audit list"; bao audit list -detailed | sed 's/^/   /'
bao audit list -format=json | jq -e 'to_entries|map(select(.value.type=="file"))|length>0' >/dev/null && pass "a file audit device exists" || fail "no file audit device"
for f in ao-read ao-write projects-read projects-write ao-owner-ui owner-ui owner-session; do diff <(bao policy read $f | grep -v '^#') <(grep -v '^#' $REL/ops/openbao/$f.hcl) >/dev/null && pass "policy $f equals ops/openbao/$f.hcl" || fail "policy $f differs from the repo file"; done
for r in ao-broker ao-secret-writer; do bao read -format=json auth/approle/role/$r | jq -e '.data.token_bound_cidrs[0]=="127.0.0.1"' >/dev/null && pass "AppRole $r exists, bound to 127.0.0.1 ($(bao read -format=json auth/approle/role/$r | jq -r '.data.token_policies|join(",")'))" || fail "approle $r"; done
echo "== 3. role files: owned by ao_broker, mode 0600, not readable by ao_app or ao_ci"
stat -c '   %U:%G %a %n' /srv/ao_broker/approle/*
[ "$(stat -c '%U %a' /srv/ao_broker/approle/broker-secret-id)" = "ao_broker 600" ] && pass "broker-secret-id is ao_broker:600" || fail "perm"
for u in ao_app ao_ci; do (cd / && sudo -u $u test -r /srv/ao_broker/approle/broker-secret-id) && fail "$u can read the AppRole secret" || pass "$u cannot read the AppRole secret"; done
echo "== 4. what the roles can do (broker reads, writer writes blind, nobody else touches owner/)"
unset BAO_TOKEN
bt=$(approle_token /srv/ao_broker/approle/broker-role-id /srv/ao_broker/approle/broker-secret-id); wt=$(approle_token /srv/ao_broker/approle/writer-role-id /srv/ao_broker/approle/writer-secret-id)
[ -n "$bt" ] && [ -n "$wt" ] && pass "both AppRoles log in from their files (token lengths ${#bt}, ${#wt})" || fail "approle login"
c=$(api "$bt" GET agent_orchestrator/data/providers/openrouter); [ "$c" = 200 ] && pass "ao-broker reads agent_orchestrator/providers/openrouter (HTTP $c)" || fail "broker read $c"
got=$(jq -r '.data.data.api_key' "$BODY" | tr -d '\n' | sha256sum | cut -d' ' -f1); want=$(factory-secret hash _shared/openrouter/api-key api_key)
[ "$got" = "$want" ] && pass "copied openrouter key equals the old value (sha256 compare, value not shown)" || fail "copy differs"
got=$(api "$bt" GET agent_orchestrator/data/providers/anthropic >/dev/null; jq -r '.data.data.oauth_token' "$BODY" | tr -d '\n' | sha256sum | cut -d' ' -f1); want=$(factory-secret hash _shared/tester/claude-token value)
[ "$got" = "$want" ] && pass "copied Claude token equals the old value (sha256 compare)" || fail "claude copy differs"
c=$(printf '{"data":{"x":"1"}}' | api "$bt" POST agent_orchestrator/data/providers/evil); [ "$c" = 403 ] && pass "ao-broker may not write (HTTP 403)" || fail "broker write $c"
c=$(api "$bt" GET factory/data/_shared/openrouter/api-key); [ "$c" = 403 ] && pass "ao-broker has nothing on the old mount factory/ (HTTP 403)" || fail "old mount $c"
canary="m04-$(openssl rand -hex 6)"; echo "   test entries live under the throwaway name $THROW"
c=$(printf '{"data":{"value":"%s"}}' "$canary" | api "$wt" POST projects/data/$THROW/write-check); [ "$c" = 200 ] || [ "$c" = 204 ] && pass "ao-secret-writer writes projects/$THROW/write-check (HTTP $c)" || fail "writer write $c"
c=$(api "$wt" GET projects/data/$THROW/write-check); [ "$c" = 403 ] && pass "ao-secret-writer cannot read a value back (HTTP 403)" || fail "writer read $c"
c=$(api "$wt" GET projects/metadata/$THROW/write-check); [ "$c" = 200 ] && pass "ao-secret-writer sees name and versions (metadata HTTP 200)" || fail "writer metadata $c"
c=$(api "$bt" GET projects/data/$THROW/write-check); [ "$c" = 200 ] && [ "$(jq -r .data.data.value "$BODY")" = "$canary" ] && pass "ao-broker reads what the writer wrote" || fail "broker read after write $c"
echo "-- owner/ is closed to every machine role"
for who in "ao-broker:$bt" "ao-secret-writer:$wt"; do n=${who%%:*}; t=${who#*:}
  [ -n "$t" ] || { fail "no token for $n"; continue; }
  for op in "GET owner/data/x" "POST owner/data/x" "LIST owner/metadata/" "DELETE owner/data/x" "GET owner/metadata/x"; do m=${op% *}; p=${op#* }
    c=$(printf '{"data":{"v":"1"}}' | api "$t" $m $p); [ "$c" = 403 ] && pass "$n refused on $m $p (HTTP 403)" || fail "$n got HTTP $c on $m $p"; done
done
echo "-- owner/ against EVERY other identity: each AppRole role and each userpass user, by the policies it carries (a token is minted per policy set; nothing is read from any role's own secret)"
export BAO_TOKEN=$(admin_login)
nroles=0
for r in $(bao list -format=json auth/approle/role | jq -r '.[]'); do
  pols=$(bao read -format=json auth/approle/role/$r | jq -r '.data.token_policies[]'); [ "$r" = admin ] && continue
  args=(); for p in $pols; do args+=(-policy=$p); done
  tk=$(bao token create -no-default-policy -ttl=2m -field=token "${args[@]}"); nroles=$((nroles+1))
  bad=0; for op in "GET owner/data/x" "POST owner/data/x" "LIST owner/metadata/" "DELETE owner/data/x" "GET owner/metadata/x"; do m=${op% *}; pp=${op#* }
    c=$(printf '{"data":{"v":"1"}}' | api "$tk" $m $pp); [ "$c" = 403 ] || { bad=1; echo "   role $r got HTTP $c on $m $pp"; }; done
  [ $bad = 0 ] && pass "AppRole '$r' (policies: $(echo $pols | tr ' ' ',')) is refused on all 5 owner/ operations" || fail "AppRole '$r' can reach owner/"
done
[ $nroles -ge 3 ] && pass "$nroles non-admin AppRoles checked (not a fixed list: every role the server has)" || fail "only $nroles roles found"
for u in $(bao list -format=json auth/userpass/users | jq -r '.[]'); do [ "$u" = owner ] && continue
  pols=$(bao read -format=json auth/userpass/users/$u | jq -r '.data.token_policies[]'); args=(); for p in $pols; do args+=(-policy=$p); done
  tk=$(bao token create -no-default-policy -ttl=2m -field=token "${args[@]}"); c=$(api "$tk" GET owner/data/x); [ "$c" = 403 ] && pass "userpass user '$u' is refused on owner/" || fail "userpass user '$u' got HTTP $c on owner/"; done
# Break-glass, documented in PATHS.md: AppRole `admin` (policy factory-admin = path *) can read owner/. It is the root-only login (/root/openbao/admin-*-id), not a machine role: no service and no agent has it.
c=$(api "$BAO_TOKEN" GET owner/metadata/); [ "$c" = 200 ] || [ "$c" = 404 ] && pass "documented break-glass: root's AppRole 'admin' is NOT refused on owner/ (HTTP $c); its files are root-only:" || fail "admin unexpectedly refused (HTTP $c): update PATHS.md"
stat -c '   %U:%G %a %n' /root/openbao/admin-role-id /root/openbao/admin-secret-id
(cd / && for u in ao_app ao_broker ao_ci; do sudo -u $u test -r /root/openbao/admin-secret-id 2>/dev/null && fail "$u can read the admin AppRole secret" || pass "$u cannot read the admin AppRole secret"; done)
echo "-- AppRole owner-session: owner/session/ and nothing else (the owner's decision 2026-11-18)"
bao read -format=json auth/approle/role/owner-session | jq -e '.data.token_policies==["owner-session"] and .data.token_no_default_policy==true and .data.token_bound_cidrs[0]=="127.0.0.1"' >/dev/null && pass "AppRole owner-session exists: policy owner-session only (no default policy), bound to 127.0.0.1" || fail "approle owner-session"
st=$(bao token create -no-default-policy -ttl=2m -policy=owner-session -field=token)
c=$(printf '{"data":{"value":"%s"}}' "$canary" | api "$st" POST owner/data/session/$THROW); [ "$c" = 200 ] && pass "owner-session writes owner/session/$THROW (HTTP $c)" || fail "owner-session write $c"
c=$(api "$st" GET owner/data/session/$THROW); [ "$c" = 200 ] && [ "$(jq -r .data.data.value "$BODY")" = "$canary" ] && pass "owner-session reads it back" || fail "owner-session read $c"
c=$(api "$st" LIST owner/metadata/session/); [ "$c" = 200 ] && pass "owner-session lists owner/session/ (HTTP $c)" || fail "owner-session list $c"
bad=0; for op in "GET owner/data/x" "LIST owner/metadata/" "POST owner/data/$THROW/x" "GET agent_orchestrator/data/providers/openrouter" "LIST projects/metadata/" "GET sys/mounts" "LIST sys/policies/acl" "LIST auth/approle/role"; do m=${op% *}; p=${op#* }
  c=$(printf '{"data":{"v":"1"}}' | api "$st" $m $p); [ "$c" = 403 ] || { bad=1; echo "   owner-session got HTTP $c on $m $p"; }; done
[ $bad = 0 ] && pass "owner-session is refused outside owner/session/ (the rest of owner/, the other mounts, sys/, auth/)" || fail "owner-session reaches beyond owner/session/"
c=$(api "$st" DELETE owner/metadata/session/$THROW); [ "$c" = 204 ] && pass "owner-session deletes its entry, all versions (HTTP $c)" || fail "owner-session delete $c"
unset BAO_TOKEN st
echo "== 5. the owner's UI user"
user=owner
tok=$(factory-secret get _owner/openbao-ui password | jq -Rs '{password:(.|rtrimstr("\n"))}' | curl -s -d @- $BAO_ADDR/v1/auth/userpass/login/$user | jq -r '.auth.client_token // empty')
[ -n "$tok" ] && pass "owner logs in with userpass (password read from the old _owner/openbao-ui, not shown)" || fail "owner login"
c=$(printf '{"data":{"value":"%s"}}' "$canary" | api "$tok" POST owner/data/$THROW/owner-check); [ "$c" = 200 ] && pass "owner writes owner/$THROW/owner-check (HTTP $c)" || fail "owner write $c"
c=$(api "$tok" GET owner/data/$THROW/owner-check); [ "$c" = 200 ] && [ "$(jq -r .data.data.value "$BODY")" = "$canary" ] && pass "owner reads it back: only the owner's UI user can" || fail "owner read $c"
for m in agent_orchestrator projects; do c=$(printf '{"data":{"value":"%s"}}' "$canary" | api "$tok" POST $m/data/$THROW/owner-check); [ "$c" = 200 ] && pass "owner writes $m/ too (HTTP $c)" || fail "owner $m $c"; done
# The owner's UI user is full admin by the owner's decision (policy owner-ui, path "*", 2026-11-04). A permission test must never aim at a live object: an earlier version here
# overwrote the live policy ao-read and the live user owner's password. So: the decision itself is asserted from its data, and the powers are exercised on objects this run creates, under a name no real object can have.
ops=$(factory-secret get _owner/openbao-ui password | jq -Rs '{password:(.|rtrimstr("\n"))}' | curl -s -d @- $BAO_ADDR/v1/auth/userpass/login/$user | jq -r '.auth.token_policies|join(",")')
case ",$ops," in *,owner-ui,*) pass "owner carries policy owner-ui (policies: $ops): full admin, the owner's decision" ;; *) fail "owner does not carry owner-ui: $ops" ;; esac
probe() { case "$2" in */$PROBE|*/$PROBE/*) ;; *) echo "REFUSED: probe aimed at a real object: $2"; fail "probe guard: $2"; return 1;; esac; api "$tok" "$1" "$2"; }
c=$(jq -n --arg n "$PROBE" '{policy:("path \"\($n)/*\" { capabilities = [\"read\"] }")}' | probe PUT sys/policies/acl/$PROBE); [ "$c" = 204 ] || [ "$c" = 200 ] && pass "owner creates a throwaway policy (HTTP $c)" || fail "owner policy create $c"
c=$(jq -n --rawfile p <(openssl rand -hex 24) '{password:($p|rtrimstr("\n")),token_policies:"default"}' | probe POST auth/userpass/users/$PROBE); [ "$c" = 204 ] || [ "$c" = 200 ] && pass "owner creates a throwaway userpass user (HTTP $c)" || fail "owner user create $c"
c=$(printf '{"type":"kv","options":{"version":"2"}}' | probe POST sys/mounts/$PROBE); [ "$c" = 204 ] || [ "$c" = 200 ] && pass "owner enables a throwaway mount (HTTP $c)" || fail "owner mount create $c"
c=$(api "$tok" GET sys/audit); [ "$c" = 200 ] && pass "owner reads the audit device list (HTTP 200; read only: devices are declared in openbao.hcl, not made by API)" || fail "owner audit read $c"
for p in sys/mounts/$PROBE auth/userpass/users/$PROBE sys/policies/acl/$PROBE; do c=$(probe DELETE $p); [ "$c" = 204 ] || [ "$c" = 200 ] && pass "owner removes $p (HTTP $c)" || fail "owner remove $p $c"; done
sweep
for m in agent_orchestrator projects owner; do bao_left=$(BAO_TOKEN=$(admin_token) bao kv list -mount=$m -format=json 2>/dev/null | jq -r '.[]' | grep -c '^_m04' ); [ "$bao_left" = 0 ] && pass "no test entry left in $m/ (names and versions destroyed)" || fail "$bao_left test entries left in $m/"; done
real_after=$(fingerprint); [ "$real_before" = "$real_after" ] && pass "real entries, policies, users, mounts, AppRoles unchanged by the whole test ($real_after)" || fail "a real object changed: before $real_before after $real_after"
c=$(factory-secret get _owner/openbao-ui password | jq -Rs '{password:(.|rtrimstr("\n"))}' | curl -s -o /dev/null -w '%{http_code}' -d @- $BAO_ADDR/v1/auth/userpass/login/$user); [ "$c" = 200 ] && pass "the owner's stored password still logs in after the test" || fail "owner login after test $c"
c=$(api "$bt" GET agent_orchestrator/data/providers/openrouter); [ "$c" = 200 ] && pass "the broker still reads its key after the test (policy ao-read intact)" || fail "broker read after test $c"
echo "== 6. audit log shows requests, not values"
sleep 1; n=$(grep -c "$THROW/" /var/log/openbao/audit.log); echo "   audit lines naming $THROW/ (this run only): $n"; [ "$n" -ge 10 ] && pass "file audit log recorded the requests" || fail "audit lines $n"
secret_in "$canary" -q /var/log/openbao/audit.log && fail "canary value in audit log" || pass "written values are not in the audit log (hmac only)"
echo "== 7. no secret in this output"
for v in "$(factory-secret get _owner/openbao-ui password)" "$(factory-secret get _shared/openrouter/api-key api_key)" "$(factory-secret get _shared/tester/claude-token value)" "$(factory-secret get _shared/tester/memory-token value)" "$(factory-secret get _shared/tester/memory-token-site value)"; do secret_in "$v" -q /tmp/m04-box.log && fail "a secret value is in the output" || :; done; pass "no secret value of the owner login, the openrouter key, the Claude token or the memory tokens is in this output"
echo "== 8. no secret on any argv while this test ran (review F9)"
argv_watch_stop; read -r aw_n aw_h aw_c <<< "$AW_RESULT"; echo "   process-list samples: $aw_n; samples showing a secret value or 'secret_id=': $aw_h; control marker seen: $aw_c"
[ "${aw_n:-0}" -ge 100 ] && [ "${aw_c:-0}" -ge 1 ] && pass "the sampler ran ($aw_n samples) and saw its control marker ($aw_c times): it can see an argv" || fail "the argv sampler did not work (samples ${aw_n:-0}, control ${aw_c:-0})"
[ "${aw_h:-1}" = 0 ] && pass "no process had a secret value or secret_id= on its argv during the whole test" || fail "$aw_h samples showed a secret on an argv"
echo "   open the UI: ssh -L 8200:127.0.0.1:8200 <the box's admin ssh host>, http://127.0.0.1:8200/ui/ , user 'owner'"
finish
