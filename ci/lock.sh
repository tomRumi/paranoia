#!/usr/bin/env bash
# ci/lock.sh <command...> : run the command holding the one CI lock (/srv/ao_ci/ci.lock). ci/run.sh items, ci/run-all, the flake stream and the root halves (ci/box/run.sh) all go through it,
# so two runs never overlap (two root halves once destroyed each other's CI database). A second run says so and waits (CI_LOCK_WAIT seconds, default 1800), then refuses.
# The lock is this process's own file descriptor, closed in the command (9>&-): a daemon that outlives the run cannot hold it. This process lives as long as the run does: it is the unit's main
# process under ao-ci*.service, and when the unit is stopped (systemctl stop, or TimeoutStartSec) it passes the signal on and keeps the lock until the command is gone AND the unit's cgroup holds
# nothing but itself (systemd has TERMed all of it, KillMode=control-group, and KILLs what is left at TimeoutStopSec). A bare `flock -o` lost the lock the moment systemd TERMed it, while the
# run it had started went on, unlocked, for hours.
# A run started from a login (ssh: ci/run.sh, ci/box/run.sh) is in the session's cgroup, which the hang-up of the session does not wait for: the lock went with the first TERM while the run's
# work lived on (seen: locktest.out). So outside a service, this script first starts itself as a transient service (systemd-run, the system's for root, the user's otherwise), and the rest
# of this comment is true of that service. The login only waits for it; a hang-up or a Ctrl-C stops the service, whole (the lock stays till all of it is gone); a login killed outright leaves
# the run going, holding the lock to its end.
# `ci/lock.sh --held` says (exit status) whether the caller is already below the holder. CI_LOCKED=<pid> marks a run that already holds the lock: the pid of the lock.sh that took it. It is honoured only from a process below that pid, while that process lives and the lock is held;
# any other CI_LOCKED (a leftover, a guess, 1) is ignored and the lock is taken. CI_LOCK_FILE names another lock file (the proof of this script, ci/harness-proof/P0c).
# Root and the CI user never write in each other's tree (LLD 3.2), so each has a lock of its own: the CI user's /srv/ao_ci/ci.lock, root's /run/paranoia/ci.lock (CI_ROOT_LOCK), in a directory
# of root's. A root run (ci/box/run.sh) takes its own, then has the CI user take the CI user's for it: this script once more, as ao_ci, with --hold. That one waits in words like any run,
# writes the CI user's holder record, says "held", and keeps the lock until root closes its stdin; a stop signal does not end it, root does, once nothing of its run is left. So a root half
# and a CI run never overlap, two root halves never overlap, and root opens no file of the CI user's.
me=$(readlink -f "$0")
if [ "$(id -u)" = 0 ]; then L=${CI_ROOT_LOCK:-/run/paranoia/ci.lock}; else L=${CI_LOCK_FILE:-/srv/ao_ci/ci.lock}; fi; H=$L.holder   # root-ok: as root L is root's own lock; the CI user's path is opened by the CI user only
below() { # is process $1 the process $2, or below it?
  local q=$1 n=0
  while [ -n "$q" ] && [ "$q" -gt 1 ] && [ $n -lt 64 ]; do [ "$q" = "$2" ] && return 0; q=$(sed 's/^.*) //' /proc/$q/stat 2>/dev/null | cut -d' ' -f2); n=$((n+1)); done; return 1
}
take() { # the lock on fd 9: wait in words (CI_LOCK_WAIT seconds, default 1800), then refuse
  [ -e "$L" ] || : >> "$L"; exec 9< "$L"
  flock -n 9 || echo "ci.lock: another CI run holds $L; waiting for it (up to ${CI_LOCK_WAIT:-1800}s). Holder: $(who)" >&2
  flock -w "${CI_LOCK_WAIT:-1800}" -E 75 9; local rc=$?
  [ "$rc" = 0 ] || { [ "$rc" = 75 ] && echo "ci.lock: still held after ${CI_LOCK_WAIT:-1800}s; refusing to run '$1' over another CI run. Holder: $(who)" >&2; exit $rc; }
}
who() { if [ ! -e "$L" ] || ( flock -n 8 ) 8< "$L" 2>/dev/null; then echo free; else cat "$H" 2>/dev/null || echo "held (no holder record)"; fi; }
holds() { # is CI_LOCKED the pid of a live lock.sh above this process, with the lock held?
  local p=${CI_LOCKED:-}
  case $p in ""|*[!0-9]*) return 1;; esac
  tr '\0' ' ' < /proc/$p/cmdline 2>/dev/null | grep -q 'lock\.sh' || return 1
  [ "$p" != $$ ] && below $$ "$p" || return 1
  [ -e "$L" ] && ! ( flock -n 8 ) 8< "$L" 2>/dev/null
}
[ "${1:-}" = --held ] && { holds; exit; }   # ci/lock.sh --held : does this process already run below the holder? (ci/run.sh and ci/run-all ask before they take the lock)
[ "${1:-}" = --who ] && { who; exit; }
if [ "${1:-}" = --hold ]; then   # the CI user's half of a root run (see above): CI_HOLD_REC is root's holder record
  [ "$(id -u)" != 0 ] || { echo "ci.lock: --hold runs as the CI user" >&2; exit 2; }
  take "${2:-root run}"; printf '%s\n' "${CI_HOLD_REC:-job=root}" > "$H.$$" && mv -f "$H.$$" "$H"
  trap '' TERM INT HUP; echo held; cat >/dev/null   # cat inherits the ignored signals; it ends when root closes the pipe
  rm -f "$H"; exit 0
fi
holds && exec "$@"
unset CI_LOCKED
cg=$(sed -n 's/^0:://p' /proc/self/cgroup)
case $cg in *.service) ;; *)
  export CI_MAX=${CI_MAX:-3h}
  u=ao-ci-run-$$; sd=(systemd-run --quiet --pipe --wait --collect --unit=$u --same-dir -p TimeoutStopSec=2min -p Type=notify -p NotifyAccess=all -p TimeoutStartSec=infinity -p RuntimeMaxSec=$CI_MAX); ctl=(systemctl)
  [ "$(id -u)" = 0 ] || { sd+=(--user); ctl+=(--user); }
  for v in $(compgen -e); do case $v in _|SHLVL|PWD|OLDPWD|INVOCATION_ID|JOURNAL_STREAM|MANAGERPID|NOTIFY_SOCKET|LISTEN_*|SYSTEMD_*) ;; *[!A-Za-z0-9_]*) ;; *) sd+=("--setenv=$v");; esac; done
  "${sd[@]}" "$me" "$@" <&0 & w=$!
  trap '"${ctl[@]}" stop $u.service 2>/dev/null' TERM INT HUP
  rc=; while [ -z "$rc" ]; do wait $w; r=$?; kill -0 $w 2>/dev/null || rc=$r; done
  exit $rc;;
esac
[ "$(id -u)" != 0 ] || install -d -o root -g root -m 0755 "$(dirname "$L")"
take "$1"
job=${CI_JOB:-${1##*/}}; unit=${cg##*/}; max=${CI_MAX:-}   # a unit has no CI_MAX: its own TimeoutStartSec is the bound
if [ -z "$max" ]; then [ "$(id -u)" = 0 ] && c=systemctl || c="systemctl --user"; max=$($c show "$unit" -p TimeoutStartUSec --value 2>/dev/null); fi
secs=$(systemd-analyze timespan "${max:-infinity}" 2>/dev/null | sed -n 's/^ *μs: *//p'); secs=$(( ${secs:-0} / 1000000 ))
rec=$(printf 'job=%s commit=%s start=%s max=%s unit=%s' "$job" "$(cut -c1-12 "$(dirname "$me")/../REVISION" 2>/dev/null || echo unknown)" "$(date -u +%FT%TZ)" "${max:-none}" "$unit")
printf '%s\n' "$rec" > "$H.$$" && mv -f "$H.$$" "$H"
hpid=
if [ "$(id -u)" = 0 ]; then   # and the CI user's lock, taken and held for root by the CI user (--hold)
  coproc HOLD { cd / && exec sudo -u ao_ci -H env CI_HOLD_REC="root: $rec" CI_LOCK_WAIT="${CI_LOCK_WAIT:-1800}" ${CI_LOCK_FILE:+CI_LOCK_FILE="$CI_LOCK_FILE"} "$me" --hold "$1" 9>&-; }
  hpid=$HOLD_PID; hin=${HOLD[0]}; hout=${HOLD[1]}
  ok=; IFS= read -r ok <&$hin
  [ "$ok" = held ] || { exec {hout}>&-; wait $hpid; rc=$?; rm -f "$H"; exit $(( rc ? rc : 75 )); }
fi
release() { [ -z "$hpid" ] || { exec {hout}>&- {hin}<&-; wait $hpid 2>/dev/null; }; rm -f "$H"; }
systemd-notify --ready 2>/dev/null   # READY starts the RuntimeMaxSec clock of the transient service; elsewhere there is nobody to tell
# The run must not hold the unit's notify socket (NotifyAccess=all): `podman run` tells it MAINPID=<its conmon>, the unit's main process then IS that conmon, and when the container exits systemd ends the whole unit,
# TERMing lock.sh and the run ("STOPPED ... from outside", no "Stopping" line in the journal; 13 Nov, chain-fn-r3d after 21, 52 and 48 s, each right as a Playwright container ended; ci/harness-proof/P0c3 part 6).
t0=$SECONDS
stopped=
if [ -n "$hpid" ]; then env -u NOTIFY_SOCKET CI_LOCKED=$$ "$@" 9>&- {hout}>&- {hin}<&- <&0 & pid=$!   # the run gets neither lock's descriptor: a daemon it leaves cannot hold one
else env -u NOTIFY_SOCKET CI_LOCKED=$$ "$@" 9>&- <&0 & pid=$!; fi   # -u NOTIFY_SOCKET: see the comment above the READY line. <&0: a background command would get /dev/null (ci/box/run.sh feeds `bash -s` its script on stdin)
trap 'stopped=1; kill -TERM $pid 2>/dev/null' TERM INT HUP
rc=
while [ -z "$rc" ]; do wait $pid; r=$?; kill -0 $pid 2>/dev/null || rc=$r; done
if [ -n "$stopped" ]; then   # stopped from outside: the lock stays until nothing of the run's unit is left
  el=$((SECONDS - t0))
  if [ "$secs" -gt 0 ] && [ "$el" -ge $((secs - 1)) ]; then echo "ci.lock: STOPPED after $max: $job" >&2; rc=124
  else echo "ci.lock: STOPPED after ${el}s (max ${max:-none}), from outside: $job" >&2; [ "$rc" = 0 ] && rc=143; fi
  cg=$(sed -n 's/^0:://p' /proc/self/cgroup)
  left() { local p; n=0; mapfile -t ps < /sys/fs/cgroup$cg/cgroup.procs 2>/dev/null; for p in "${ps[@]}"; do [ "$p" = $$ ] && continue; [ -n "$hpid" ] && below "$p" "$hpid" && continue; n=$((n+1)); done; }   # this process and the CI user's holder are not the run
  case $cg in *.service) while left; [ "$n" -gt 0 ]; do sleep 0.3; done;; esac
fi
release
exit $rc
