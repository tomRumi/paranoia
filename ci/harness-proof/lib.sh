# sourced by the M0.6 proofs (as ao_ci, inside ci/run.sh's lock or alone). Design 6.2 flags in bash; the Go argv builder lands with the launcher (M2).
# The fake provider (ONE scenario, ONE step counter, ONE record, recreated by the stack owner only when ci/fake changed: ci/stack up) and the egress allow-list are one shared state. A script that sources this file OWNS them
# for its whole run: it re-runs itself once under /srv/ao_ci/fake.lock (flock -o: the lock is held by flock alone, so no daemon the script starts inherits it), and `ci/stack up|down` of the fake
# takes the same lock first. So two users of the fake cannot clobber each other, whichever lane, lock (ci.lock, s3.lock) or worker they come from (proved by P0-shared.sh).
if [ "${FAKE_LOCKED:-}" != 1 ]; then
  [ "${BASH_SOURCE[1]:-}" = "$0" ] && [ -f "$0" ] || { echo "harness-proof/lib.sh must be sourced by a script file (it re-runs it under fake.lock); to use it by hand set FAKE_LOCKED=1 after taking the lock" >&2; return 2 2>/dev/null || exit 2; }
  exec env FAKE_LOCKED=1 flock -o /srv/ao_ci/fake.lock "$0" "$@"
fi
cd "$(dirname "${BASH_SOURCE[0]}")/../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
H=/srv/ao_ci/data/harness; RUNS=/srv/ao_ci/data/runs; SQ=/srv/ao_ci/data/squid; FK=/srv/ao_ci/data/fake
# PROVE_TREES: a release's staged trees (ci/harness-proof/prove-release.sh) in place of the CI's own (stage.sh); the same <name>/<version> layout
PIDIR=${PROVE_TREES:-$H}/pi/$PI_VERSION; CCDIR=${PROVE_TREES:-$H}/claude/$CC_VERSION
SECCOMP=/srv/ao_ci/data/seccomp-browser.json
# fresh run directory: work/state/inbox/outbox/config under RUNS/<name>
mkrun() { local n=$1; rm -rf $RUNS/$n; mkdir -p $RUNS/$n/{work,state,inbox,outbox,config}; printf 'line1\nMAGIC=4217\nline3\n' > $RUNS/$n/work/facts.txt; echo $RUNS/$n; }
# podman run flags of design 6.2. usage: runenv <name> <ro|rw> <harness-dir> [--browser] [--net NET] [--secret ENVNAME]... [--env K=V]... [--image IMG] [--skill DIR]... -- cmd args...
# --skill DIR mounts one skill folder read-only at /skills/<its name>, as the launcher does (design v3 M4 §6.1).
# Secrets are passed BY NAME (-e NAME): the value comes from the caller's environment and is never on a command line.
runenv() {
  local n=$1 mode=$2 hdir=$3; shift 3; local browser=0 net=aoci-run-net img=localhost/aoci-env:1 a=() extra=()
  while [ "$1" != "--" ]; do case $1 in --browser) browser=1; img=localhost/aoci-browser:1;; --net) net=$2; shift;; --secret) a+=(-e "$2"); shift;; --env) a+=(-e "$2"); shift;; --image) img=$2; shift;; --skill) a+=(-v "$2:/skills/${2##*/}:ro"); shift;; --detach) extra+=(-d);; *) echo "runenv: bad flag $1"; return 2;; esac; shift; done; shift
  local R=$RUNS/$n sec=()
  [ $browser = 1 ] && { [ -f $SECCOMP ] || python3 ci/harness-proof/mkseccomp.py $SECCOMP chroot; sec=(--security-opt seccomp=$SECCOMP --memory 1g --memory-swap 1g --pids-limit 256 --cpus 1); }
  [ $browser = 0 ] && sec=(--memory 1g --memory-swap 1g --pids-limit 512 --cpus 1.5)
  podman run ${RUN_RM---rm} "${extra[@]}" --name aoci-run-$n --label ao.instance=ci --label ao.run=$n --timeout ${RUN_TIMEOUT:-600} \
    --userns keep-id:uid=2001,gid=2001 --user 2001:2001 --read-only --read-only-tmpfs=false --cap-drop ALL --security-opt no-new-privileges "${sec[@]}" \
    --tmpfs /tmp:rw,noexec,nosuid,nodev,size=512m --tmpfs /home/agent:rw,nosuid,nodev,size=256m,mode=700,U \
    --network $net -e HTTPS_PROXY=http://egress:3128 -e HTTP_PROXY=http://egress:3128 -e NO_PROXY=127.0.0.1,localhost \
    -e FACTORY_MODE=$mode -v $R/work:/work:$mode -v $R/state:/state:rw -v $R/outbox:/outbox:rw -v $R/inbox:/inbox:ro -v $R/config:/config:ro \
    -v $hdir:/opt/harness:ro "${a[@]}" -w /work "$img" "$@"
}
fake_ctl() { podman exec aoci-fake python3 -c "import urllib.request,urllib.parse,sys;print(urllib.request.urlopen('http://127.0.0.1:18200/_ctl?scenario=$1&mode=${2:-ok}&arg='+urllib.parse.quote(sys.argv[1] if len(sys.argv)>1 else '')).read().decode())" "${3:-}" >/dev/null; : > $FK/rec.jsonl; }
squid_allow() { printf '%s\n' "$@" | grep -vE '^[0-9.]+$' > $SQ/allowed.txt; printf '%s\n' "$@" | grep -E '^[0-9.]+$' > $SQ/allowed-ip.txt || : > $SQ/allowed-ip.txt; podman exec aoci-squid squid -k reconfigure 2>/dev/null; sleep 1; }
squid_mark() { podman logs aoci-squid 2>&1 | wc -l; }
squid_since() { podman logs aoci-squid 2>&1 | tail -n +$(( $1 + 1 )); }
inbox_msg() { printf '{"card":"%s","project":"proof","status":"Build","text":"%s"}\n' "$2" "$3" > $1/inbox/msg.json; }
role_json() { # run-dir harness wire model base_url [extra-json-merge]
  jq -n --arg h "$2" --arg w "$3" --arg m "$4" --arg b "$5" '{harness:$h,project:"proof",card:"PRF-1",agent:"engineer",mode:"rw",wire:$w,model:$m,base_url:$b,context_tokens:128000,max_turns:12,max_output_tokens:4096,images:true,mcp:[]}' | jq -c ". * ${6:-{\}}" > $1/config/role.json
  printf 'You are a careful engineer. Use your tools to do the task, then answer in one short sentence.\n' > $1/config/role.md
}
# run one wake in the background-polled way; sets RC, PEAK_MIB
wake() { # name mode hdir [runenv flags...] -- cmd args...   sets RC and PEAK_MIB (cgroup memory.peak read inside the container at the end)
  local n=$1 pre=() cmd=(); shift
  while [ "$1" != "--" ]; do pre+=("$1"); shift; done; shift; cmd=("$@")
  runenv $n "${pre[@]:0}" -- bash -c '"$@"; rc=$?; cat /sys/fs/cgroup/memory.peak > /outbox/mem.peak 2>/dev/null; exit $rc' _ "${cmd[@]}"; RC=$?
  PEAK_MIB=$(( $(cat $RUNS/$n/outbox/mem.peak 2>/dev/null || echo 0) / 1048576 )); }
# jq over the fake provider's record
recq() { jq -c "$@" $FK/rec.jsonl; }
# wait up to 12 s for a squid log line matching a pattern since a mark (podman logs lag a little)
squid_wait() { local mark=$1 pat=$2 i out; for i in $(seq 1 12); do out=$(squid_since $mark); grep -q -- "$pat" <<<"$out" && return 0; sleep 1; done; return 1; }
