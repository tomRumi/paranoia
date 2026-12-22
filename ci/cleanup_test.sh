#!/usr/bin/env bash
# ci/cleanup_test.sh: ci/cleanup.sh on a stand-in tree (AO_CI_ROOT, no podman). It must keep what is in use or persistent and delete what is old:
#   work/gt (persistent, no lock, old mtime)  kept      | a soak dir with a live process inside (cwd in a subdir)  kept
#   work/v2-pins                              kept      | a really old dir                                         deleted
#   data/hc.* (the harness contract's run trees, container-written): an old one deleted, one in use or new kept, any other data/ entry kept
#   ci_rm (ci/rm.sh, the one remover of container-written trees) removes a tree and a missing path alike
#   a dir whose top mtime is old but whose tree changed just now (ctime; rsync -a keeps old mtimes)  kept
# Age is the newest ctime in the tree, so the test cannot back-date it: "old" is AO_CI_KEEP_DAYS=0.00005 (about 4 s) and a sleep. The first scenario backs the mtime off too,
# which is all the old rule looked at. Exit 1 when a case differs.
set -uo pipefail; cd "$(dirname "$0")/.."
r=$(mktemp -d); bad=0; pids=()
trap 'for p in "${pids[@]:-}"; do kill "$p" 2>/dev/null; done; rm -rf "$r"' EXIT
old() { touch -d '30 days ago' "$@"; }
mkdir -p "$r/data/hc.old/sub" "$r/data/hc.live/sub" "$r/data/exp.keep" "$r/work/gt/sub" "$r/work/v2-pins" "$r/work/run-old/sub" "$r/soak/live/sub" "$r/soak/old"
echo x > "$r/work/gt/sub/f"; echo x > "$r/work/v2-pins/f"; echo x > "$r/work/run-old/sub/f"; echo x > "$r/soak/old/f"; echo x > "$r/soak/live/sub/f"
echo x > "$r/data/hc.old/sub/f"; echo x > "$r/data/hc.live/sub/f"; echo x > "$r/data/exp.keep/f"
( cd "$r/soak/live/sub" && exec sleep 120 ) & pids+=($!)
( cd "$r/data/hc.live/sub" && exec sleep 120 ) & pids+=($!)
old "$r/work/gt" "$r/work/v2-pins" "$r/soak/live" "$r/work/run-old" "$r/soak/old" "$r/data/hc.old" "$r/data/hc.live" "$r/data/exp.keep"   # the top-level mtimes, as the old rule judged them
sleep 6
mkdir -p "$r/work/rsynced/sub" "$r/data/hc.new"; echo x > "$r/work/rsynced/sub/f"; old "$r/work/rsynced" "$r/work/rsynced/sub" "$r/work/rsynced/sub/f"   # touched just now (ctime), mtime 30 days back
AO_CI_ROOT=$r AO_CI_NO_PODMAN=1 AO_CI_KEEP_DAYS=0.00005 bash ci/cleanup.sh >/dev/null 2>"$r/err"
chk() { local want=$1 path=$2 name=$3 have=gone; [ -e "$r/$path" ] && have=kept; if [ "$have" = "$want" ]; then echo "ok   $name ($have)"; else echo "FAIL $name: $have, want $want"; bad=1; fi; }
chk kept work/gt "work/gt, old mtime"
chk kept soak/live "soak dir with a live process inside"
chk kept work/v2-pins "work/v2-pins"
chk gone work/run-old "a really old work dir"
chk gone soak/old "a really old soak dir"
chk kept work/rsynced "old mtime, tree changed just now"
chk gone data/hc.old "a really old harness-contract run tree"
chk kept data/hc.live "a harness-contract run tree with a live process inside"
chk kept data/hc.new "a harness-contract run tree made just now"
chk kept data/exp.keep "a data/ entry that is not a harness-contract run tree"
# ci_rm: the one remover of trees a container wrote (podman unshare rm, then plain rm); it needs nothing but a path, and a missing one is no error
mkdir -p "$r/rmtest/a/b"; echo x > "$r/rmtest/a/b/f"; chmod 500 "$r/rmtest/a"
if ( . ci/rm.sh && ci_rm "$r/rmtest" "$r/no-such-dir" ) 2>"$r/rmerr" && [ ! -e "$r/rmtest" ]; then echo "ok   ci_rm removes a read-only tree and ignores a missing path"; else echo "FAIL ci_rm: $(cat "$r/rmerr" 2>/dev/null)"; chmod -R u+w "$r/rmtest" 2>/dev/null; bad=1; fi
[ -s "$r/err" ] && { echo "stderr:"; sed 's/^/  /' "$r/err"; }
[ $bad = 0 ] && echo "cleanup_test ok" || echo "cleanup_test FAILED"
exit $bad
