#!/usr/bin/env bash
# PAR-286: the CI user ao_ci, and a container it starts, open no connection to a private network. The wall is ops/forgejo/gates-runner.sh's.
#   ci/features/ops/ci-network.sh [rig|server]     (neither: both)
# rig     no root: a network namespace of its own with a second one as the other machine, which really answers. It loads the text gates-runner.sh prints, never a copy.
#         `unshare -Urn` maps one id; where the system forbids that namespace, `podman unshare` is used, which has the container ids too and proves the range.
# server  as ao_ci on the CI server, on the host, in a container with the host's network and in a normal one. Red, never skipped, where the wall is missing.
#         Refused = TCP "connection refused" (IPv4: "no route to host") and UDP "not permitted", within 0.5 s; a later answer or a time limit is red.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export PATH=$PATH:/usr/sbin:/sbin
INSTALLER=ops/forgejo/gates-runner.sh

# probe: "PROTO ADDRESS PORT" arguments, one line each: PROTO ADDRESS PORT OPEN|REFUSED|SLOW|SILENT|NOROUTE|... It reads from stdin, so a container or another id needs no file.
read -r -d '' PROBE <<'PY'
import errno, socket, sys, time
def one(proto, host, port):
    t = time.monotonic()
    def refused():
        return "REFUSED" if time.monotonic() - t < 0.5 else "SLOW"
    try:
        fam, _, _, _, addr = socket.getaddrinfo(host, int(port), type=socket.SOCK_STREAM if proto == "tcp" else socket.SOCK_DGRAM)[0]
        s = socket.socket(fam, socket.SOCK_STREAM if proto == "tcp" else socket.SOCK_DGRAM)
        s.settimeout(3 if proto == "tcp" else 1)
        t = time.monotonic()
        if proto == "tcp":
            s.connect(addr)
            s.settimeout(0.5)
            try:  # a forwarder (pasta) may accept first and reset when its own connect is refused
                return "OPEN" if s.recv(1) else refused()
            except socket.timeout:
                return "OPEN"
        if fam == socket.AF_INET:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        s.sendto(b"x", addr)
        s.recvfrom(1)
        return "OPEN"
    except socket.timeout:
        return "SILENT"
    except (ConnectionRefusedError, ConnectionResetError, PermissionError):
        return refused()
    except OSError as e:
        if e.errno == errno.EHOSTUNREACH:  # the wall's ICMP answer to an IPv4 TCP connect; a missing machine says it too, but only after seconds
            return refused()
        return "NOROUTE" if e.errno in (errno.ENETUNREACH, errno.EADDRNOTAVAIL) else "ERR-%s" % errno.errorcode.get(e.errno, e.errno)
for i in range(1, len(sys.argv), 3):
    p, h, n = sys.argv[i:i + 3]
    print(p, h, n, one(p, h, n), flush=True)
PY
# expect LABEL WANT OUTPUT: every line of the probe's output says WANT
expect() {
  local bad; bad=$(awk -v w="$2" '$4!=w' <<<"$3")
  if [ -n "$3" ] && [ -z "$bad" ]; then pass "$1: $(grep -c . <<<"$3") address(es) $2"; else fail "$1: wanted $2: $(tr '\n' ';' <<<"${bad:-no output}")"; fi
}

# ---------- the rig (inside the namespace)
rig_inside() {
  local T P spid v4 v6 a
  T=$(mktemp -d); trap 'kill ${P:-} ${spid:-} 2>/dev/null; rm -rf "$T"' RETURN
  ip link set lo up
  unshare -n sleep 120 & P=$!; sleep 0.5
  ip link add v0 type veth peer name v1 netns $P && ip link set v0 up && nsenter -t $P -n ip link set v1 up && nsenter -t $P -n ip link set lo up || { fail "rig: no second namespace"; return; }
  v4="10.77.0 172.16.77 192.168.77 100.64.77 169.254.169 198.51.100"   # ours .1, the peer's .2 (the metadata address is .254)
  for a in $v4; do ip addr add $a.1/24 brd + dev v0; nsenter -t $P -n ip addr add $a.2/24 brd + dev v1; done
  nsenter -t $P -n ip addr add 169.254.169.254/24 dev v1
  for a in fd77: 2001:db8:77:; do ip -6 addr add $a:1/64 dev v0 nodad; nsenter -t $P -n ip -6 addr add $a:2/64 dev v1 nodad; done
  ip -6 addr add fe80::1/64 dev v0 nodad; nsenter -t $P -n ip -6 addr add fe80::2/64 dev v1 nodad
  ip route add 239.0.0.0/8 dev v0
  cat > "$T/peer.py" <<'PY'
import socket, struct, threading, time
def tcp(fam, port):
    l = socket.socket(fam); l.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if fam == socket.AF_INET6: l.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    l.bind(("", port)); l.listen(50); held = []
    while True: held.append(l.accept())
def udp(fam, port):
    s = socket.socket(fam, socket.SOCK_DGRAM)
    if fam == socket.AF_INET6: s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    s.bind(("", port))
    if fam == socket.AF_INET:
        try: s.setsockopt(socket.IPPROTO_IP, socket.IP_ADD_MEMBERSHIP, socket.inet_aton("239.1.1.1") + socket.inet_aton("10.77.0.2"))
        except OSError: pass
    while True:
        _, who = s.recvfrom(100); s.sendto(b"y", who)
for f in (socket.AF_INET, socket.AF_INET6):
    for p in (53, 8443):
        for fn in (tcp, udp): threading.Thread(target=fn, args=(f, p), daemon=True).start()
time.sleep(100)
PY
  nsenter -t $P -n python3 -I "$T/peer.py" & spid=$!
  python3 -I "$T/peer.py" & spid="$spid $!"; sleep 1
  local walled=() open=() resolver=()
  for a in 10.77.0.2 172.16.77.2 192.168.77.2 100.64.77.2 169.254.169.254 fd77::2 fe80::2%v0 ::ffff:10.77.0.2; do walled+=(tcp $a 8443 udp $a 8443); done
  walled+=(udp 10.77.0.255 8443 udp 255.255.255.255 8443 udp 239.1.1.1 8443 udp ff02::1%v0 8443)
  for a in 10.77.0.1 fd77::1 fe80::1%v0 127.0.0.1 ::1 198.51.100.2 2001:db8:77::2; do open+=(tcp $a 8443); done
  resolver=(tcp 10.77.0.2 53 udp 10.77.0.2 53)
  ask() { python3 -I - "$@" <<<"$PROBE"; }
  ip route add 255.255.255.255/32 dev v0
  expect "rig, no rule: the other machine answers" OPEN "$(ask "${walled[@]}")"
  printf 'nameserver 10.77.0.2\nnameserver 198.51.100.2\n' > "$T/resolv"
  # Tailscale's own rule on a box of a tailnet: a 100.64/10 source that is not from tailscale0 is dropped, so a TCP reset made in the other machine's name never arrives
  nft -f - <<'NFT' || { fail "rig: no Tailscale rule"; return; }
table inet ts {
  chain in {
    type filter hook input priority filter; policy accept;
    ip saddr 100.64.77.1 iifname "lo" accept
    ip saddr 100.64.0.0/10 iifname != "tailscale0" drop
  }
}
NFT
  local ids=(100000:65536); [ "$1" = podman ] && ids=(1:1000)
  bash $INSTALLER --print-rules --resolv "$T/resolv" 0 "${ids[@]}" > "$T/wall.nft"
  nft -f "$T/wall.nft" && nft -f "$T/wall.nft" && pass "rig: the installer's rules load, and load again over themselves" || { fail "rig: nft refused the installer's rules"; return; }
  expect "rig, with the wall: private, metadata, multicast and broadcast" REFUSED "$(ask "${walled[@]}")"
  expect "rig, with the wall: own addresses, loopback and public addresses" OPEN "$(ask "${open[@]}")"
  expect "rig, with the wall: the resolver's port 53, TCP and UDP" OPEN "$(ask "${resolver[@]}")"
  expect "rig, with the wall: another port of the resolver" REFUSED "$(ask tcp 10.77.0.2 8443 udp 10.77.0.2 8443)"
  if [ "$1" = podman ]; then
    as() { local u=$1; shift; setpriv --reuid=$u --regid=$u --clear-groups python3 -I - "$@" <<<"$PROBE"; }
    expect "rig, a container id (1) is walled" REFUSED "$(as 1 tcp 10.77.0.2 8443 tcp fd77::2 8443)"
    expect "rig, an id outside the range is not (control)" OPEN "$(as 2000 tcp 10.77.0.2 8443 tcp fd77::2 8443)"
  else echo "note: this namespace maps one id; the container range is proven by the server half"; fi
}
rig() {
  local how
  command -v nft >/dev/null && command -v ip >/dev/null || { fail "rig: nft or ip is not installed"; return; }
  if unshare -Urn ip link set lo up 2>/dev/null; then how=(unshare -Urn); set -- unshare
  elif podman unshare unshare -n ip link set lo up 2>/dev/null; then how=(podman unshare unshare -n); set -- podman
  else fail "rig: no network namespace (neither unshare -Urn nor podman unshare)"; return; fi
  local out; out=$("${how[@]}" bash "$SELF" rig-inside "$1" 2>&1); echo "$out"
  FAILS=$((FAILS + $(grep -c '^FAIL' <<<"$out"))); grep -q 'rig, with the wall: another port' <<<"$out" || fail "rig: it did not run to its end"
}

# ---------- the server half (as ao_ci on the CI server)
server() {
  [ "$(id -un)" = ao_ci ] || { skip "server half: it runs as ao_ci on the CI server"; return; }
  . ops/pins.txt
  local T net peer url hp own a iface spec=() u6=()
  T=$(mktemp -d /srv/ao_ci/data/cinet.XXXXXX); net=aoci-wallcheck-$$ peer=$net-peer
  trap 'podman rm -f -v $peer >/dev/null 2>&1; podman network rm $net >/dev/null 2>&1; rm -rf "$T"' RETURN
  on_host() { python3 -I - "$@" <<<"$PROBE"; }
  on_id() { podman unshare setpriv --reuid=1 --regid=1 --clear-groups python3 -I - "$@" <<<"$PROBE"; }
  in_hostnet() { podman run --rm -i --network host "$IMG_PY" python3 -I - "$@" <<<"$PROBE"; }
  in_normal() { podman run --rm -i "$IMG_PY" python3 -I - "$@" <<<"$PROBE"; }

  own=$(ip -o addr show | awk '{sub(/\/.*/, "", $4); print $4}')
  iface=$(ip -o route show default | awk '{for (i=1;i<NF;i++) if ($i=="dev") {print $(i+1); exit}}')
  for a in 10.255.255.1 172.31.255.1 192.168.255.1 100.100.255.1 169.254.169.254 fd00:ec2::254 fd7a:115c:a1e0::ffff "fe80::ffff:1%$iface"; do
    [[ $'\n'$own$'\n' == *$'\n'"${a%\%*}"$'\n'* ]] || spec+=(tcp "$a" 8443 udp "$a" 8443)
  done
  spec+=(udp 239.1.1.1 8443 udp 255.255.255.255 8443)
  local where out noroute
  for where in on_host on_id in_hostnet; do
    out=$($where "${spec[@]}" 2>"$T/err"); noroute=$(awk '$4=="NOROUTE"' <<<"$out")
    [ -z "$noroute" ] || echo "note: $where: no route at all, so the rule is not asked (the rig proves it): $(awk '{print $1" "$2}' <<<"$noroute" | tr '\n' ';')"
    expect "server, $where: private and metadata addresses" REFUSED "$(awk '$4!="NOROUTE"' <<<"$out")"
  done
  # a normal container: pasta connects for it. A refused TCP shows; a refused datagram may be dropped inside, so UDP is printed, not judged, unless something answers
  out=$(in_normal "${spec[@]}" 2>"$T/err")
  expect "server, in_normal: TCP to private and metadata addresses" REFUSED "$(awk '$1=="tcp" && $4!="NOROUTE"' <<<"$out")"
  echo "note: UDP from a normal container (REFUSED = told at once, SILENT = dropped without a word): $(awk '$1=="udp" {print $2"="$4}' <<<"$out" | tr '\n' ' ')"
  grep -q '^udp .* OPEN$' <<<"$out" && fail "server, in_normal: a UDP packet to a private address was answered"

  # what must stay reachable
  url=$(sed -n 's/^ *url: *//p' /etc/forgejo-gates-runner/gates-config.yaml | head -n 1); hp=${url#*://}; hp=${hp%%/*}
  local fjh=${hp%:*} fjp=${hp##*:}; [ "$fjh" != "$hp" ] || fjp=443
  fjh=${fjh#[}; fjh=${fjh%]}
  [ -n "$fjh" ] || fail "server: no Forgejo address in the runner's config"
  for where in on_host on_id in_hostnet in_normal; do
    local reach=(tcp "$fjh" "$fjp" tcp deb.debian.org 443) what="Forgejo and the Internet by name"
    if [ $where = in_normal ] && [[ $fjh == 127.* || $fjh == ::1 || $fjh == localhost ]]; then
      echo "note: in_normal: Forgejo's address $fjh is loopback, which there is the container itself: left out"
      reach=(tcp deb.debian.org 443) what="the Internet by name"
    fi
    expect "server, $where: $what" OPEN "$($where "${reach[@]}" 2>"$T/err")"
  done
  python3 -I -m http.server --bind 127.0.0.1 0 >"$T/http.log" 2>&1 & local hpid=$!
  sleep 1; a=$(ss -Hltnp 2>/dev/null | grep "pid=$hpid," | awk '{print $4}' | sed 's/.*://')
  expect "server: a test service on the server itself" OPEN "$(on_host tcp 127.0.0.1 "${a:-0}")"
  kill $hpid 2>/dev/null
  podman network create $net >/dev/null 2>&1 && podman run -d --name $peer --network $net "$IMG_PY" python3 -m http.server 8080 >/dev/null 2>&1; sleep 2
  expect "server: a container reaches its own container network" OPEN "$(podman run --rm -i --network $net "$IMG_PY" python3 -I - tcp $peer 8080 <<<"$PROBE" 2>"$T/err")"
  local r; r=$(sed -n 's/^ *ip6\? daddr \([^ {]*\) tcp dport 53 accept$/\1/p' /etc/paranoia/ci-wall.nft 2>/dev/null)
  if [ -n "$r" ]; then for a in $r; do expect "server: port 53 of the resolver $a" OPEN "$(on_host tcp "$a" 53)"; done
  else echo "note: no resolver lies in a refused range: no exception on this server"; fi

  # Tailscale would connect for whoever reaches its socket
  if command -v tailscale >/dev/null; then
    local sock=/run/tailscale/tailscaled.sock
    local ask='import socket,sys
s=socket.socket(socket.AF_UNIX)
try: s.connect(sys.argv[1]); print("unix socket - OPEN")
except PermissionError: print("unix socket - REFUSED")
except OSError as e: print("unix socket -", e.errno)'
    expect "server: ao_ci does not reach Tailscale's socket" REFUSED "$(python3 -I -c "$ask" $sock)"
    expect "server: a container id does not reach Tailscale's socket" REFUSED "$(podman unshare setpriv --reuid=1 --regid=1 --clear-groups python3 -I -c "$ask" $sock)"
    timeout 10 tailscale status >/dev/null 2>&1 && fail "server: tailscale status answers ao_ci" || pass "server: tailscale status fails as ao_ci"
    timeout 10 tailscale nc 100.100.255.1 8443 </dev/null >"$T/nc" 2>&1; local rc=$?
    [ $rc != 0 ] && [ $rc != 124 ] && pass "server: tailscale nc fails as ao_ci: $(head -n 1 "$T/nc" | cut -c1-140)" || fail "server: tailscale nc as ao_ci ended $rc"
  else echo "note: no Tailscale on this server"; fi
}

SELF=$PWD/ci/features/ops/ci-network.sh
case ${1:-} in
  rig-inside) rig_inside "$2"; exit 0;;
  rig) rig;;
  server) server;;
  '') rig; server;;
  *) echo "usage: $0 [rig|server]"; exit 2;;
esac
finish
