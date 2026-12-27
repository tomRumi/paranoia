#!/usr/bin/env bash
# ci/services.sh up|need|down|health [name...]  -- the test stack, owned by user ao_ci. Images by digest (ops/pins.txt). Called through ci/stack, never by an item:
#   up / down  the OWNER's verbs (ci/stack up|down: ci/run.sh and ci/run-all call them once, under the CI lock, before any item runs). STACK_OWNER=1 is set by ci/stack only; without it up/down refuse.
#              `up` leaves a part alone when its container runs with the same ao.inputs label (a hash of the image digest, the config, the code it mounts); it recreates only when those inputs
#              changed, and then only when no other item is attached to the part (ci/stack-attach registry), because a shared container is never recreated under a running item.
#   Every container is judged by its processes (alive(): State.Pid and State.ConmonPid exist), never by podman's "Running": see alive(). Only this script starts a shared container (ci/gates/stack-owner.sh), in a scope of
#   its own: a container started from a unit that ends loses its supervisor (conmon) with the unit and is dead while podman says "running" (ci/harness-proof/P0g).
#   need       what an item calls (ci/stack need <part>...): the same code path, but it creates and recreates nothing. It starts a stopped container that was made from these inputs (the same container,
#              the id does not change) and otherwise fails in words ("run ci/stack up"). It records the item (AO_ITEM_PID) as attached to the part.
# Services: pg (Postgres 18 container, Unix socket on a bind mount), playwright (podman image + pinned playwright-core, run per test),
# net (internal run network 10.91.1.0/24), images (aoci-env, aoci-browser), squid (egress, alias egress), fake (fake provider, alias provider:18200), mcp (test MCP, alias mcphost:8080).
# probe-NAME: an instance of the proofs of the stack itself (see its function), never in the default set.
# Not in the default set, started by its item: fakehost (M2.2: the fake provider on 127.0.0.1:18201 for the broker), wall (M2.1: the real squid.conf and cmd/aclhelper as aoci-wall-squid, a stand-in outside host).
# Added by the item that first needs them: squid and fake provider (M0.6), bao (M2.2), hms (M7.0), mcp (M0.6).
set -euo pipefail
case "${1:-}" in up|down) [ "${STACK_OWNER:-}" = 1 ] || { echo "ci/services.sh $1 creates or removes the shared stack, and only its owner does that: ci/stack $1 (ci/run.sh and ci/run-all call it, once, under the CI lock). An item attaches with ci/stack need <part>." >&2; exit 2; };; esac
# The daemons this starts (conmon, pasta) outlive the run that started them, so they must not sit in that run's cgroup: podman puts conmon and pasta in the cgroup of the systemd service it is called from
# (ao-ci.service), and stopping that service would kill them under the stack. A scope of its own (`systemd-run --user --scope`) is what systemd offers for this; the stack is the part of the CI that is
# shared and long-lived, the run is not (ci/harness-proof/P0c proves both).
[ -n "${CI_STACK_SCOPED:-}" ] || { export XDG_RUNTIME_DIR=/run/user/$(id -u); exec env CI_STACK_SCOPED=1 systemd-run --user --scope --quiet --collect "$0" "$@"; }
# The fake provider is shared state with users that hold it for a whole proof (ci/harness-proof/lib.sh, fake.lock): an up or down of it waits for them, and takes that lock BEFORE this one (the users
# call this script while holding theirs, with FAKE_LOCKED=1, and are not made to wait for themselves).
case "${1:-}" in up|down) case " ${*:2} " in *" fake "*|"  ") [ "${FAKE_LOCKED:-}" = 1 ] || exec env FAKE_LOCKED=1 flock -o /srv/ao_ci/fake.lock "$0" "$@";; esac;; esac
# One start at a time (ci/run-all runs items in three lanes that each ask for the stack): the lock is held by flock itself and closed before the command runs (-o), so the daemons started below
# do not inherit it. A second caller waits, then finds the service healthy and starts nothing.
[ "${SERVICES_LOCKED:-}" = 1 ] || exec env SERVICES_LOCKED=1 flock -o /srv/ao_ci/services.lock "$0" "$@"
cd "$(dirname "$0")/.."; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
# The shared Postgres is on DISK: the 256 MB tmpfs is for the disk-full fault tests, which fill it on purpose, and it filled under ordinary parallel test runs (twice); a server on it stopped for every worker.
D=/srv/ao_ci/data; PGSOCK=$D/pgsock; PGDATA=/srv/ao_ci/pgdata; TOOLS=/srv/ao_ci/tools
cmd=${1:-health}; shift || true
all="pg playwright net images squid fake mcp"; names=${*:-$all}   # hms (M7.0) is not in the default set: ci/box/run.sh memory-ci builds it, and ci/stack up adds it where it was built
CODE=${STACK_SRC:-$PWD}   # the tree whose code the containers mount and whose config they read (ci/harness-proof/P0f points it at a copy, to change an input)
ATT=/srv/ao_ci/stack-attach   # who is attached to which part: one file <part>.<pid of the item>; see others_attached
# --- idempotence by input hash. A container carries the label ao.inputs=<hash of its inputs>. `up` leaves a running container with the same label alone; the id does not change.
inputs() { # strings, files and directories -> one short hash. A path counts by its CONTENT (never its name), so a copy of the tree with the same files has the same hash.
  { for a in "$@"; do if [ -d "$a" ]; then (cd "$a" && find . -type f ! -name '*.pyc' | LC_ALL=C sort | xargs -r sha256sum); elif [ -f "$a" ]; then sha256sum < "$a"; else printf '%s\n' "$a"; fi; done; } | sha256sum | cut -c1-16; }
lbl() { podman inspect -f '{{.State.Running}} {{index .Config.Labels "ao.inputs"}}' "$1" 2>/dev/null; }
# podman's "running" is a record, not a fact: when conmon (the process that supervises a container and writes its exit) or the container's main process is killed behind podman's back, `podman inspect` goes on
# saying Running=true and `podman exec` answers "cannot exec in a stopped container" (aoci-wall-squid, 2026-11-12). The owner judges by the processes: State.Pid and State.ConmonPid of `podman inspect` must exist.
pidup() { [ -d "/proc/$1" ] && [ "$(sed 's/^.*) //; s/ .*//' "/proc/$1/stat" 2>/dev/null)" != Z ]; }   # the process exists and is not a zombie (/proc, not kill -0: a container that runs as another uid of the user's range is not ours to signal)
alive() { local r; r=$(podman inspect -f '{{.State.Running}} {{.State.Pid}} {{.State.ConmonPid}}' "$1" 2>/dev/null) || return 1; set -- $r; [ "$1" = true ] && [ "${2:-0}" -gt 0 ] && [ "${3:-0}" -gt 0 ] && pidup "$2" && pidup "$3"; }
current() { local h=$1 n; shift; for n; do [ "$(lbl "$n")" = "true $h" ] && alive "$n" || return 1; done; }     # every named container runs on its processes, made from inputs $h
made_from() { local h=$1 n; shift; for n; do case "$(lbl "$n")" in "true $h") alive "$n" || return 1;; "false $h") ;; *) return 1;; esac; done; }   # every named container exists, made from inputs $h, and is stopped or really running: one that podman calls running with a process gone is NOT startable (podman start does nothing), it is recreated
started() { podman start "$@" >/dev/null 2>&1 || return 1; local n; for n; do alive "$n" || return 1; done; }   # a stopped container started again only counts when it runs: one whose bind-mount source is gone (a finished merge job's tree, after a reboot or a killed test) never starts, and is recreated (2026-12-18: aoci-mcp after the reboot held PR 143's gate 17 min)
dead_words() { local n pids p gone; for n; do   # a sentence for each container of a part that is not really up
    if ! podman container exists "$n" 2>/dev/null; then echo "$n does not exist"; continue; fi
    pids=$(podman inspect -f '{{.State.Pid}} {{.State.ConmonPid}}' "$n" 2>/dev/null); gone=""; for p in $pids; do [ "$p" -gt 0 ] && pidup "$p" || gone="$gone $p"; done
    if [ -n "$gone" ]; then echo "$n: podman says $(podman inspect -f '{{.State.Status}}' "$n"), but its process$gone (State.Pid, ConmonPid) no longer exists"; else alive "$n" || echo "$n is not running"; fi; done; }
rmc() { local t=$1; shift; podman rm -f -v -t "$t" "$@" >/dev/null 2>&1 || true; }   # THE removal of a shared container: -v takes its anonymous volumes with it (an image that declares VOLUME makes one per container; ci/harness-proof/P0e proves it on a probe)
wait_for() { local f=$1 i; for i in $(seq 1 120); do "$f" >/dev/null 2>&1 && return 0; sleep 0.5; done; echo "$f: no answer"; return 1; }   # 60 s: a restarted wall squid on a loaded box took longer than 20 s (TestWallSquidKilledFailsClosed red twice in the merge gate on PR 113, 2026-11-29; green on a quiet box)
others_attached() { # part : the pids of live items, other than the caller's own item, attached to the part (dead ones are forgotten)
  local f pid n=""; for f in $ATT/$1.*; do [ -e "$f" ] || continue; pid=${f##*.}
    # alive AND the same process: the file holds the item's start time, so a pid the kernel gave to another process (after a reboot, or a long uptime) does not count
    # (2026-12-18: a gate run killed by the reboot left pg.310271; the pid came back as a squid and refused to let the next gate recreate pg)
    if kill -0 "$pid" 2>/dev/null && [ "$(cat "$f" 2>/dev/null)" = "$(pstart "$pid")" ]; then [ "$pid" = "${AO_ITEM_PID:-}" ] || n="$n $pid"; else rm -f "$f"; fi; done; echo $n; }
pstart() { awk '{print $22}' "/proc/$1/stat" 2>/dev/null; }   # a process's start time (clock ticks since boot): with the pid, it names one process for good
attach() { [ -z "${AO_ITEM_PID:-}" ] || { mkdir -p $ATT; pstart "$AO_ITEM_PID" > $ATT/$1.$AO_ITEM_PID; }; }
ctrs_of() { case $1 in pg) echo aoci-pg;; squid) echo aoci-squid;; fake) echo aoci-fake;; mcp) echo aoci-mcp;; fakehost) echo aoci-fakehost;; wall) echo aoci-wall-squid aoci-wall-back aoci-wall-back2 aoci-wall-llm;; probe-*) echo aoci-$1;; esac; }   # the containers of a part: what `alive` is asked of (none for playwright, net, images, hms)
stale() { echo "stack part $1 is not up on this tree's inputs ($(dead_words $(ctrs_of "$1") | tr '\n' ';')), and an item never creates or recreates a shared container: ci/stack up (the owner: ci/run.sh and ci/run-all run it before the items) brings it" >&2; return 1; }
may_recreate() { local o; [ "${STACK_OWNER:-}" = 1 ] || { stale "$1"; return 1; }
  o=$(others_attached "$1"); [ -z "$o" ] && return 0
  echo "REFUSED: stack part $1 has to be recreated (its inputs changed) but item(s) with pid$o are attached to it; a shared container is never recreated under a running item. Run ci/stack up when nothing is attached." >&2; return 1; }

# The release's Go tests run here, many at once and each with its own connections; a connection is a process, so processes and memory go with max_connections (as ci/offbox/test.sh).
H_pg() { inputs "$IMG_PG" "$(declare -f up_pg)"; }
up_pg() {
  local h; h=$(H_pg)
  if current $h aoci-pg; then :
  elif made_from $h aoci-pg && started aoci-pg; then :   # killed by a test: the same container is started again, its data is on disk
  else may_recreate pg || return 1
    rmc 2 aoci-pg
    mkdir -p "$PGSOCK" "$PGDATA"; chmod 700 "$PGSOCK" "$PGDATA"
    podman run -d --name aoci-pg --label ao.instance=ci --label ao.inputs=$h --userns keep-id:uid=$(id -u),gid=$(id -g) --user $(id -u):$(id -g) \
      --network none --memory 1g --pids-limit 400 \
      -e POSTGRES_USER=ao_ci -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_INITDB_ARGS="--auth-local=trust" -e PGDATA=/pgdata \
      -v "$PGDATA":/pgdata:rw -v "$PGSOCK":/var/run/postgresql:rw "$IMG_PG" \
      postgres -c listen_addresses= -c unix_socket_directories=/var/run/postgresql -c archive_mode=on -c archive_command=/bin/true -c fsync=off -c max_connections=300 >/dev/null
  fi
  for i in $(seq 1 90); do
    l=$(podman logs aoci-pg 2>&1 || true)   # the image's first start runs a temporary server; wait for the real one
    if grep -q 'init process in progress' < <(echo "$l") && ! grep -q 'init process complete' < <(echo "$l"); then sleep 1; continue; fi
    psql -h "$PGSOCK" -U ao_ci -d postgres -qAt -c 'select 1' >/dev/null 2>&1 && return 0; sleep 1; done
  echo "pg did not come up"; podman logs aoci-pg | tail -n 5; return 1
}
up_playwright() {
  podman image exists "$PW_IMAGE_REF" && grep -q "\"version\": \"$PW_CORE_VERSION\"" $TOOLS/pw/node_modules/playwright-core/package.json 2>/dev/null && return 0
  [ "${STACK_OWNER:-}" = 1 ] || { stale playwright; return 1; }
  podman image exists "$PW_IMAGE_REF" || podman pull -q "$PW_IMAGE_REF" >/dev/null
  if ! grep -q "\"version\": \"$PW_CORE_VERSION\"" $TOOLS/pw/node_modules/playwright-core/package.json 2>/dev/null; then   # wrong or no playwright-core: install the pinned one
    rm -rf $TOOLS/pw/node_modules/playwright-core; mkdir -p $TOOLS/pw && t=$(mktemp) && curl -4 -fsSL "$PW_CORE_TARBALL" -o "$t"
    [ "$(openssl dgst -sha512 -binary "$t" | base64 -w0)" = "$PW_CORE_SHA512_B64" ] || { echo "playwright-core sha512 mismatch"; rm -f "$t"; return 1; }
    mkdir -p $TOOLS/pw/node_modules/playwright-core && tar -xzf "$t" -C $TOOLS/pw/node_modules/playwright-core --strip-components=1; rm -f "$t"
  fi
}
down_pg() { rmc 2 aoci-pg; rm -rf "$PGDATA" "$PGSOCK"; }
down_playwright() { :; }
health_pg() { psql -h "$PGSOCK" -U ao_ci -d postgres -qAt -c "select 'pg '||current_setting('server_version')||' archive_mode='||current_setting('archive_mode')"; }
health_playwright() {
  podman run --rm --network none -v $TOOLS/pw:/w:ro "$PW_IMAGE_REF" node -e "
    const pw=require('/w/node_modules/playwright-core');
    (async()=>{const o=['playwright-core '+require('/w/node_modules/playwright-core/package.json').version];
    for(const [n,t,a] of [['chromium',pw.chromium,['--no-sandbox']],['firefox',pw.firefox,[]],['webkit',pw.webkit,[]]]){const b=await t.launch(n==='chromium'?{channel:'chromium',args:a}:{});o.push(n+' '+b.version());await b.close()}
    console.log(o.join(', '))})().catch(e=>{console.log('ERR '+e.message);process.exit(1)})"
}

SQ=$D/squid; FK=$D/fake
up_net() { podman network exists aoci-run-net && return 0; [ "${STACK_OWNER:-}" = 1 ] || { stale net; return 1; }; podman network create --internal --subnet 10.91.1.0/24 aoci-run-net >/dev/null; }
health_net() { podman network inspect aoci-run-net --format 'aoci-run-net internal={{.Internal}} {{range .Subnets}}{{.Subnet}}{{end}}'; }
down_net() { podman network rm -f aoci-run-net >/dev/null 2>&1 || true; }
up_images() {
  [ "${STACK_OWNER:-}" = 1 ] || { podman image exists localhost/aoci-env:1 && podman image exists localhost/aoci-browser:1 && return 0; stale images; return 1; }
  podman image exists localhost/aoci-env:1 || podman build -q -t localhost/aoci-env:1 -f ci/images/env.Containerfile ci/images >/dev/null
  for cf in seed/projects/*/*.Containerfile ci/fixtures/projects/*/*.Containerfile; do [ -f "$cf" ] || continue; n=aoci-$(basename "$cf" .Containerfile):1
    podman image exists localhost/$n || podman build -q -t localhost/$n -f "$cf" ci/images >/dev/null; done
  podman image exists localhost/aoci-browser:1 || podman build -q -t localhost/aoci-browser:1 -f ci/images/browser.Containerfile ci/images >/dev/null
}
down_images() { :; }
health_images() { for i in aoci-env aoci-browser; do podman image inspect localhost/$i:1 --format "$i {{.Id}} {{.Size}}" | cut -c1-60; done; }
up_squid() {
  up_net || return 1
  local nsl conf h
  nsl=$(awk '/^nameserver/{print $2}' /run/systemd/resolve/resolv.conf 2>/dev/null | grep -v ':' | tr '\n' ' ')
  conf=$(cat <<'CONF'
http_port 3128
acl Safe_ports port 80 443 8080 8443 8765 18200
acl SSL_ports port 443 8443
acl allowed dstdomain "/etc/squid/allowed.txt"
acl allowed_ip dst "/etc/squid/allowed-ip.txt"
# memory-rag listens on host loopback and the docker-bridge address 172.30.20.1 only, and answers 421 to any other Host header.
# Native squid answer: a peer for the name `memrag` with forceddomain, so the Host header it sees is 127.0.0.1:8765. No change to memory-rag.
cache_peer 172.30.20.1 parent 8765 0 no-query no-digest originserver login=PASS name=memrag forceddomain=127.0.0.1:8765
acl memrag_dom dstdomain memrag
cache_peer_access memrag allow memrag_dom
cache_peer_access memrag deny all
never_direct allow memrag_dom
http_access deny !Safe_ports
http_access deny CONNECT !SSL_ports
http_access allow allowed
http_access allow allowed_ip
http_access deny all
pinger_enable off
# Squid resolves outside names itself, against the host's real upstream resolvers: the run network's own DNS (aardvark) answers NXDOMAIN for them.
# Names inside the run network come from /etc/hosts (podman --add-host), static addresses.
@@DNSLINE@@
forwarded_for delete
via off
cache deny all
logformat fci %ts %>a %rm %ru %Ss/%>Hs
access_log stdio:/dev/stdout fci
pid_filename /run/squid.pid
visible_hostname aoci-egress
CONF
)
  conf="${conf//@@DNSLINE@@/dns_nameservers $nsl}"; h=$(inputs "$IMG_SQUID" "$conf" "$(declare -f up_squid)")
  if current $h aoci-squid; then return 0   # the allow-lists (allowed.txt) are runtime state of the proofs, not an input: squid re-reads them on `squid -k reconfigure`
  elif made_from $h aoci-squid && started aoci-squid; then :
  else may_recreate squid || return 1
    mkdir -p $SQ; [ -f $SQ/allowed.txt ] || printf 'provider\nmcphost\n' > $SQ/allowed.txt
    [ -f $SQ/allowed-ip.txt ] || : > $SQ/allowed-ip.txt
    printf '%s\n' "$conf" > $SQ/squid.conf
    rmc 2 aoci-squid
    dns=(); for ns in $(awk '/^nameserver/{print $2}' /run/systemd/resolve/resolv.conf 2>/dev/null | grep -v ':'); do dns+=(--dns "$ns"); done   # the host's real upstream resolvers: aardvark forwards unknown names to them (internal networks have no upstream)
    podman run -d --name aoci-squid --label ao.instance=ci --label ao.inputs=$h --network aoci-run-net:alias=egress --network podman "${dns[@]}" --add-host provider:10.91.1.10 --add-host mcphost:10.91.1.11 \
      -v $SQ/squid.conf:/etc/squid/squid.conf:ro -v $SQ/allowed.txt:/etc/squid/allowed.txt:ro -v $SQ/allowed-ip.txt:/etc/squid/allowed-ip.txt:ro "$IMG_SQUID" >/dev/null
  fi
  wait_for health_squid
}
down_squid() { rmc 2 aoci-squid; }
health_squid() { podman exec aoci-squid squid -k check 2>&1 && echo "squid answers; allowed: $(tr '\n' ' ' < $SQ/allowed.txt)"; }
H_fake() { inputs "$IMG_PY" "$CODE/ci/fake" "$(declare -f up_fake)"; }   # it serves the code in ci/fake: recreated when that code changed, not at every start (a proof clears its own record: fake_ctl)
up_fake() {
  up_net || return 1
  local h; h=$(H_fake)
  current $h aoci-fake && return 0
  if made_from $h aoci-fake && started aoci-fake; then wait_for health_fake; return; fi
  may_recreate fake || return 1
  mkdir -p $FK; chmod 777 $FK
  rmc 1 aoci-fake
  podman run -d --name aoci-fake --label ao.instance=ci --label ao.inputs=$h --network aoci-run-net:alias=provider,ip=10.91.1.10 --userns keep-id:uid=2001,gid=2001 --user 2001:2001 \
      -v "$CODE/ci/fake":/app:ro -v $FK:/rec:rw -e FAKE_REC=/rec/rec.jsonl "$IMG_PY" python3 /app/fake_provider.py 18200 >/dev/null
  wait_for health_fake
}
down_fake() { rmc 1 aoci-fake; }
health_fake() { podman run --rm --network aoci-run-net localhost/aoci-env:1 curl -fsS http://10.91.1.10:18200/_stats; }   # direct, so the squid allow-list of the last proof does not matter
H_mcp() { inputs "$IMG_PY" "$CODE/ci/fake" "$D/tls/cert.pem" "$(declare -f up_mcp)"; }
mcp_cert_lasts() { openssl x509 -checkend "$1" -noout -in $D/tls/cert.pem >/dev/null 2>&1; }   # seconds; false when the certificate is missing
# The test certificate lasts 90 days and the owner's `up` replaces it when fewer than 30 are left, BEFORE it asks whether the container is current: a running container never renewed it
# (PAR-46; a certificate that expired turned P3c, MCP over HTTPS, red on 2026-12-04). The server reads it only at its start, so the two change together or not at all: `need` never renews,
# and while another item is attached a certificate that still holds waits for the next `up`.
up_mcp() {
  up_net || return 1
  local h renew="" month=$((30*86400))
  if [ $cmd = up ] && ! mcp_cert_lasts $month; then
    if mcp_cert_lasts 0 && [ -n "$(others_attached mcp)" ]; then echo "mcp: the test certificate has under 30 days left and an item is attached: the renewal waits for the next up"; else renew=1; fi
  fi
  h=$(H_mcp)
  if [ -z "$renew" ] && current $h aoci-mcp; then :
  elif [ -z "$renew" ] && made_from $h aoci-mcp && started aoci-mcp; then wait_for health_mcp || return 1
  else
    mcp_cert_lasts 0 || echo "mcp: the test certificate is missing or has ended"
    may_recreate mcp || return 1
    if ! mcp_cert_lasts $month; then mkdir -p $D/tls; chmod 755 $D/tls
      openssl req -x509 -newkey rsa:2048 -nodes -days 90 -keyout $D/tls/key.pem -out $D/tls/cert.pem -subj "/CN=mcphost" -addext "subjectAltName=DNS:mcphost" 2>/dev/null || { echo "mcp: openssl could not make the test certificate"; return 1; }
      chmod 644 $D/tls/*.pem; cp $D/tls/cert.pem $D/tls/ca.pem; fi
    h=$(H_mcp)   # the certificate may just have been made
    rmc 1 aoci-mcp
    podman run -d --name aoci-mcp --label ao.instance=ci --label ao.inputs=$h --network aoci-run-net:alias=mcphost,ip=10.91.1.11 --userns keep-id:uid=2001,gid=2001 --user 2001:2001 \
        -v "$CODE/ci/fake":/app:ro -v $D/tls:/tls:ro "$IMG_PY" python3 /app/testmcp.py both 8080 8443 >/dev/null
    wait_for health_mcp || return 1
  fi
  [ $cmd != up ] || echo "mcp: the test certificate ends $(openssl x509 -enddate -noout -in $D/tls/cert.pem 2>/dev/null | cut -d= -f2)"
}
down_mcp() { rmc 1 aoci-mcp; }
health_mcp() {   # both ports: a bad certificate on 8443 is not seen over HTTP
  podman run --rm --network aoci-run-net localhost/aoci-env:1 curl -fsS -o /dev/null -w 'page.html http %{http_code}' http://10.91.1.11:8080/page.html \
    && podman run --rm --network aoci-run-net -v $D/tls/ca.pem:/ca.pem:ro localhost/aoci-env:1 curl -fsS -o /dev/null -w ', https %{http_code}' --cacert /ca.pem --resolve mcphost:8443:10.91.1.11 https://mcphost:8443/page.html; }

# --- the wall stack of M2.1 (design 6.3): the real squid.conf with the external ACL helper, an outside network with two stand-in "outside" hosts, per-run networks made by the launcher
WL=$D/wall
WALLC="aoci-wall-squid aoci-wall-back aoci-wall-back2 aoci-wall-llm"
# the wall stack is one part of five containers with one hash: the code it mounts (ci/wall, ci/fake), the proxy's config, the ACL helper by its SOURCE (the binary differs with the -ldflags of the build
# that made it, the program does not), the images and this function
H_wall() { inputs "$IMG_PY" "$IMG_SQUID" "$CODE/ci/wall" "$CODE/ci/fake" "$CODE/ops/squid/squid.conf" "$CODE/cmd/aclhelper" "$(awk '/^nameserver/{print $2}' /run/systemd/resolve/resolv.conf 2>/dev/null | grep -v ':' | tr '\n' ' ')" "$(declare -f up_wall)"; }
up_wall() {
  local h nsl; h=$(H_wall)
  if current $h $WALLC; then return 0
  elif made_from $h $WALLC && started $WALLC; then wait_for health_wall; return; fi
  may_recreate wall || return 1
  [ -x bin/aclhelper ] || { echo "bin/aclhelper is not built (go build -o bin/ ./cmd/...)"; return 1; }
  mkdir -p $WL/lists $WL/bin; chmod 755 $WL $WL/lists $WL/bin; install -m 755 bin/aclhelper $WL/bin/aclhelper
  podman network exists aoci-wall-out || podman network create --subnet 10.91.2.0/24 --label ao.instance=ci aoci-wall-out >/dev/null
  nsl=$(awk '/^nameserver/{print $2}' /run/systemd/resolve/resolv.conf 2>/dev/null | grep -v ':' | tr '\n' ' ')
  { sed "s#@DNSLINE@#dns_nameservers $nsl#" "$CODE/ops/squid/squid.conf"; } > $WL/squid.conf
  # the stand-in outside world: one server, three names (allowed.wall.test, denied.wall.test and any other) so that reachability is never the reason for a 403
  # the stand-in is on a private address, which squid refuses unless private-ok.conf names it: it names 10.91.2.20 only. 10.91.2.21 answers too and is NOT named: the name private.wall.test
  # leads there, and a request for it must get 403 from the private-address rule and not an answer (T-WALL).
  # 10.91.2.22 is the stand-in model provider of slice 3 (the fake provider as llm.wall.test:8080): a run reaches it through squid like it reaches a real provider
  printf 'acl private_ok dst 10.91.2.20/32\nacl private_ok dst 10.91.2.22/32\n' > $WL/private-ok.conf
  rmc 1 $WALLC   # (the proxy first would leave the run networks attached to a removed container: down_wall's order is for a down, this is a rebuild of the part)
  for ip in 20 21; do
    podman run -d --name aoci-wall-back$([ $ip = 21 ] && echo 2) --label ao.instance=ci --label ao.inputs=$h --network aoci-wall-out:ip=10.91.2.$ip --userns keep-id:uid=2001,gid=2001 --user 2001:2001 \
      -v "$CODE/ci/wall":/app:ro "$IMG_PY" python3 /app/backend.py 8080 >/dev/null
  done
  mkdir -p $D/walllm; chmod 777 $D/walllm
  podman run -d --name aoci-wall-llm --label ao.instance=ci --label ao.inputs=$h --network aoci-wall-out:ip=10.91.2.22 --userns keep-id:uid=2001,gid=2001 --user 2001:2001 \
    -v "$CODE/ci/fake":/app:ro -v $D/walllm:/rec:rw -e FAKE_REC=/rec/rec.jsonl "$IMG_PY" python3 /app/fake_provider.py 8080 >/dev/null   # 8080: squid's Safe_ports
  # no --rm: a kill and start keeps the networks attached (S7)
  podman run -d --name aoci-wall-squid --label ao.instance=ci --label ao.inputs=$h --network aoci-wall-out:ip=10.91.2.10 \
      --add-host allowed.wall.test:10.91.2.20 --add-host denied.wall.test:10.91.2.20 --add-host docs.wall.test:10.91.2.20 --add-host private.wall.test:10.91.2.21 --add-host llm.wall.test:10.91.2.22 \
      -v $WL/private-ok.conf:/etc/squid/private-ok.conf:ro -v $WL/squid.conf:/etc/squid/squid.conf:ro -v $WL/bin/aclhelper:/etc/squid/aclhelper:ro -v $WL/lists:/etc/squid/lists:ro "$IMG_SQUID" >/dev/null
  for i in $(seq 1 20); do podman exec aoci-wall-squid squid -k check >/dev/null 2>&1 && return 0; sleep 1; done
  echo "wall squid did not come up"; podman logs aoci-wall-squid 2>&1 | tail -n 5; return 1
}
down_wall() {
  # run networks first (the launcher's own), by this instance's label only
  for n in $(podman network ls --filter label=ao.instance=ci-wall --format '{{.Name}}' 2>/dev/null); do podman network disconnect $n aoci-wall-squid >/dev/null 2>&1; podman network rm $n >/dev/null 2>&1; done
  rmc 1 aoci-wall-squid aoci-wall-back aoci-wall-back2 aoci-wall-llm
}
health_wall() { podman exec aoci-wall-squid squid -k check 2>&1 && echo "wall squid answers; lists: $(ls $WL/lists | wc -l)"; }

# --- fakehost (M2.2): the same fake provider, reachable from the HOST on 127.0.0.1:18201 (the broker's readiness call is made from the host, not from a run network)
H_fakehost() { inputs "$IMG_PY" "$CODE/ci/fake" "$(declare -f up_fakehost)"; }
up_fakehost() {
  local h; h=$(H_fakehost); current $h aoci-fakehost && return 0
  if made_from $h aoci-fakehost && started aoci-fakehost; then wait_for health_fakehost; return; fi
  may_recreate fakehost || return 1
  rmc 1 aoci-fakehost; mkdir -p $D/fakehost; chmod 777 $D/fakehost
  podman run -d --name aoci-fakehost --label ao.instance=ci --label ao.inputs=$h -p 127.0.0.1:18201:18200 --userns keep-id:uid=2001,gid=2001 --user 2001:2001 \
      -v "$CODE/ci/fake":/app:ro -v $D/fakehost:/rec:rw -e FAKE_REC=/rec/rec.jsonl "$IMG_PY" python3 /app/fake_provider.py 18200 >/dev/null
  for i in $(seq 1 20); do curl -fsS -m 2 http://127.0.0.1:18201/_stats >/dev/null 2>&1 && return 0; sleep 0.5; done; echo "fakehost did not answer"; return 1
}
down_fakehost() { rmc 1 aoci-fakehost; }
health_fakehost() { curl -fsS -m 3 http://127.0.0.1:18201/_stats; }

# --- hms (M7.0): the CI instance's OWN harness-memory service, built by root from the source at the pin (ci/box/memory-ci.sh), with a home and a token directory of its own under /srv/ao_ci/hms: the CI
# brokers write the token files there (AO_MEMORY_TOKENS_DIR), the notes are what the CI items learn. 127.0.0.1:18766, a transient user unit named aoci-hms, found and ended by name. Vectors are on,
# the embedder is the box's Ollama (nomic-embed-text), as for the real one. The unit runs the binary built at the pin: after a rebuild (the file under the running process is replaced) `up` restarts it.
HM=/srv/ao_ci/hms
up_hms() {
  [ -x $HM/bin/hms ] || { echo "no $HM/bin/hms: run ops/hms-sync.sh, then ci/box/run.sh memory-ci"; return 1; }
  local pid; pid=$(systemctl --user show aoci-hms.service -p MainPID --value 2>/dev/null || echo 0)
  if health_hms >/dev/null 2>&1 && [ "${pid:-0}" -gt 0 ] && ! grep -q ' (deleted)$' < <(readlink /proc/$pid/exe 2>/dev/null); then return 0; fi   # answering, on the binary that is on disk: left alone (its home is its own state)
  [ "${STACK_OWNER:-}" = 1 ] || { stale hms; return 1; }
  systemctl --user stop aoci-hms.service >/dev/null 2>&1 || true
  systemd-run --user --quiet --unit aoci-hms --collect -p WorkingDirectory=$HM/home \
    -E HMS_HOME=$HM/home -E HMS_TOKENS_DIR=$HM/tokens -E HMS_EMBED_URL=http://127.0.0.1:11434 -E HOME=$HM/home \
    $HM/bin/hms serve -addr 127.0.0.1:18766
  for i in $(seq 1 40); do health_hms >/dev/null 2>&1 && return 0; sleep 0.5; done
  echo "aoci-hms did not answer"; journalctl --user -u aoci-hms --no-pager 2>/dev/null | tail -n 5; return 1
}
down_hms() { systemctl --user stop aoci-hms.service >/dev/null 2>&1 || true; }
health_hms() { curl -fsS -m 3 http://127.0.0.1:18766/healthz; }

# --- probe-NAME (the proofs of the stack itself: M0.6 P0e, P0f): a minimal part of one's own, through the SAME owner functions as the real parts (inputs hash, current/made_from, may_recreate, the attach
# registry as part "probe-NAME", rmc). A test that changes infrastructure does it on an instance of its own and never on the shared one, which other lanes use at that moment. Not in the default set. It mounts
# $CODE/ci/fake (so STACK_SRC changes its input, as for the fake), declares an anonymous volume of its own (the leak P0e looks for) and is on no network: nothing else sees it.
probe_ok() { case $1 in ""|*[!a-z0-9]*) echo "probe-NAME: lower-case letters and digits only (the name is part of the attach file name, which ends in .<pid>)" >&2; return 1;; esac; }
H_probe() { inputs "$IMG_PY" "$CODE/ci/fake" "$(declare -f up_probe)"; }
up_probe() {
  probe_ok "$1" || return 1
  local h c=aoci-probe-$1; h=$(H_probe)
  current $h $c && return 0
  if made_from $h $c && started $c; then return; fi
  may_recreate probe-$1 || return 1
  rmc 1 $c
  podman run -d --name $c --label ao.instance=ci --label ao.inputs=$h --network none -v "$CODE/ci/fake":/app:ro -v /probe-anon "$IMG_PY" python3 -c 'import time; time.sleep(10**9)' >/dev/null
}
down_probe() { probe_ok "$1" && rmc 1 aoci-probe-$1; }
health_probe() { probe_ok "$1" && grep -q 'running=true' < <(podman inspect -f 'aoci-probe-'$1' running={{.State.Running}} inputs={{index .Config.Labels "ao.inputs"}}' aoci-probe-$1) && echo "probe $1 runs"; }

rc=0
for n in $names; do
  f=$n; arg=""; case $n in probe-*) f=probe; arg=${n#probe-};; esac   # probe-NAME: one instance of the proofs' own
  case $cmd in
    up|need) echo "== $cmd $n"; if "up_$f" $arg; then attach "$n"; else rc=1; fi;;
    down) echo "== $cmd $n"; if o=$(others_attached "$n"); [ -n "$o" ]; then echo "REFUSED: stack part $n has item(s) with pid$o attached; a shared part is never taken away under a running item." >&2; rc=1; else "down_$f" $arg || rc=1; fi;;
    health) dead=$(dead_words $(ctrs_of "$n")); if [ -n "$dead" ]; then echo "FAIL $n: $(echo "$dead" | tr '\n' ';')"; rc=1   # the processes first: an answer from a stale socket or a cached record is not health
            elif out=$(health_$f $arg 2>&1); then echo "OK   $n: $out"; else echo "FAIL $n: $out"; rc=1; fi;;
    *) echo "usage: ci/services.sh up|need|down|health [part...]  (through ci/stack)"; exit 2;;
  esac
done
exit $rc
