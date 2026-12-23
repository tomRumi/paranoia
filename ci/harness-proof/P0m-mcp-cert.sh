#!/usr/bin/env bash
# ci/harness-proof/P0m-mcp-cert.sh [services.sh] : the owner's `up` renews the test MCP's certificate and remakes its container together, and nothing else changes either.
# The real up_mcp of the given file (default ci/services.sh) runs in a throwaway tree with its own data and attach folders and a stand-in podman: no container, nothing of the box.
# Red on the code before PAR-46: git show 754d3781c:ci/services.sh > /some/file; ci/harness-proof/P0m-mcp-cert.sh /some/file
set -uo pipefail
src=$(realpath "${1:-$(dirname "$0")/../services.sh}")
cd "$(dirname "$0")/../.."; . ci/lib.sh; . ops/pins.txt
T=$(mktemp -d); sleep 600 & item=$!; trap 'kill $item 2>/dev/null; rm -rf "$T"' EXIT
mkdir -p "$T/ci" "$T/ops" "$T/data/tls" "$T/attach" "$T/box"; cp -r ci/fake "$T/ci/"; cp ops/pins.txt "$T/ops/"
sed "s#^D=/srv/ao_ci/data;#D=$T/data;#; s#^ATT=/srv/ao_ci/stack-attach\b#ATT=$T/attach#" "$src" > "$T/ci/services.sh"
grep -q "^D=$T/data;" "$T/ci/services.sh" && grep -q "^ATT=$T/attach" "$T/ci/services.sh" || { fail "the data and attach folders of $src could not be pointed away from the box: nothing was run"; finish; exit; }
# the stand-in: one container, its state in $BOX
podman() {
  case $1 in
    network) return 0;;
    inspect) [ -f "$BOX/id" ] || return 1
      case "$*" in *Labels*) echo "$(cat "$BOX/running") $(cat "$BOX/label")";; *) echo "$(cat "$BOX/running") $BOXPID $BOXPID";; esac;;
    rm) rm -f "$BOX/id";;
    start) echo true > "$BOX/running";;
    run) case " $* " in
        *" --rm "*) echo "$*" >> "$BOX/asked";;
        *) local a; for a; do case $a in ao.inputs=*) echo "${a#*=}" > "$BOX/label";; esac; done
           echo x >> "$BOX/made"; echo "c$(wc -l < "$BOX/made")" > "$BOX/id"; echo true > "$BOX/running";;
      esac;;
    *) echo "stand-in podman: unexpected $*" >&2; return 1;;
  esac
}
export -f podman; export BOX=$T/box BOXPID=$$
# the input hash as the file under test computes it, to start from a CURRENT container
hash_now() { ( D=$T/data; CODE=$T; eval "$(sed -n '/^inputs() {/,+1p; /^H_mcp() {/p; /^up_mcp() {/,/^}/p' "$T/ci/services.sh")"; H_mcp ); }
cert() { openssl req -x509 -newkey rsa:2048 -nodes -days "$1" -keyout "$T/data/tls/key.pem" -out "$T/data/tls/cert.pem" -subj /CN=mcphost -addext subjectAltName=DNS:mcphost 2>/dev/null && cp "$T/data/tls/cert.pem" "$T/data/tls/ca.pem"; }
seed() { rm -f "$T"/attach/* "$BOX"/*; cert "$1"; echo seeded > "$BOX/id"; echo true > "$BOX/running"; hash_now > "$BOX/label"; }
attach_item() { awk '{print $22}' /proc/$item/stat > "$T/attach/mcp.$item"; }
run() { out=$(env -u AO_ITEM_PID -u STACK_OWNER -u STACK_SRC CI_STACK_SCOPED=1 SERVICES_LOCKED=1 ${2:+STACK_OWNER=1} bash "$T/ci/services.sh" "$1" mcp 2>&1); rc=$?; }
up() { run up owner; }
serial() { openssl x509 -serial -noout -in "$T/data/tls/cert.pem"; }
ends() { openssl x509 -enddate -noout -in "$T/data/tls/cert.pem" | cut -d= -f2; }
state() { echo "$(serial) $(cat "$BOX/id" 2>/dev/null)"; }
lasts() { openssl x509 -checkend $(($1*86400)) -noout -in "$T/data/tls/cert.pem" >/dev/null; }
said() { tr '\n' ';' <<<"$out" | cut -c1-200; }

seed 90; s0=$(state); up
[ $rc = 0 ] && [ "$(state)" = "$s0" ] && pass "0. a 90-day certificate and a current container: up changes neither" || fail "0. exit $rc, $s0 -> $(state): $(said)"
seed 1; s0=$(state); up; s1=$(state)
[ $rc = 0 ] && [ "${s1% *}" != "${s0% *}" ] && [ "${s1##* }" != "${s0##* }" ] && pass "A1. a due certificate under a current container: new serial and new container ($s0 -> $s1)" || fail "A1. exit $rc, $s0 -> $s1: $(said)"
up
[ $rc = 0 ] && [ "$(state)" = "$s1" ] && pass "A1. a second up changes neither" || fail "A1. second up: exit $rc, $s1 -> $(state): $(said)"
grep -q -- '--cacert /ca.pem .*https://mcphost:8443/' "$BOX/asked" 2>/dev/null && pass "the health check asks HTTPS with the certificate" || fail "the health check never asked https://mcphost:8443"
seed 20; e0=$(ends); up
[ $rc = 0 ] && lasts 60 && grep -qF "ends $(ends)" <<<"$out" && pass "A2. 20 days left is due: $e0 -> $(ends), and up prints the new end date" || fail "A2. exit $rc, ends $e0 -> $(ends): $(said)"
seed 1; s0=$(state); run need
[ $rc = 0 ] && [ "$(state)" = "$s0" ] && pass "A4. need with a due certificate changes neither" || fail "A4. need: exit $rc, $s0 -> $(state): $(said)"
seed 1; attach_item; s0=$(state); up
[ $rc = 0 ] && [ "$(state)" = "$s0" ] && grep -q 'waits for the next up' <<<"$out" && pass "A4. up with an item attached changes neither and says the renewal waits" || fail "A4. attached: exit $rc, $s0 -> $(state): $(said)"
# missing stands for ended too: the script asks both with one test (openssl x509 -checkend 0 is false for either)
seed 90; rm "$T/data/tls/cert.pem"; attach_item; id0=$(cat "$BOX/id"); up
[ $rc != 0 ] && [ ! -e "$T/data/tls/cert.pem" ] && [ "$(cat "$BOX/id")" = "$id0" ] && grep -q 'missing or has ended' <<<"$out" && pass "no usable certificate and an item attached: up refuses and changes neither" || fail "no certificate, attached: exit $rc: $(said)"
finish
