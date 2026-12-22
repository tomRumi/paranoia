# sourced by the adversarial suite (ci/engine/*.sh). One database, one run directory, one container label and one port per test.
. ci/lib.sh
export XDG_RUNTIME_DIR=/run/user/$(id -u)
ENG=/srv/ao_ci/data/engine; BIN=${ENGD_BIN:-bin/engd}
# newtest <name> [port] : fresh database with the seed and the adversarial graphs; sets DB DSN RD PORT INST
newtest() {
  T=$1; DB=adv_$(echo "$T" | tr -c 'a-z0-9\n' '_'); PORT=${2:-18100}; INST=adv-$T; RD=$ENG/$T
  ci_rm "$RD"; mkdir -p "$RD"; chmod 777 "$RD"
  podman ps -aq --filter label=ao.instance=$INST | xargs -r podman rm -f -v -t0 >/dev/null 2>&1
  ci_db_new $DB >/dev/null; DSN="$(ci_dsn $DB)"
  AO_DSN="$DSN" SEED=$PWD/seed GRAPHS=$PWD/ci/engine/graphs HARNESS_DIR=$PWD/harness/fake $BIN setup >"$RD/setup.log" 2>&1 || { cat "$RD/setup.log"; return 1; }
}
# engd [ENV=val ...] : start the driver in the background (lock fd closed so it cannot hold the suite lock); sets EPID
engd() { env AO_DSN="$DSN" PORT=$PORT RUNDIR=$RD INSTANCE=$INST "$@" setsid nohup $BIN serve >>"$RD/engd.log" 2>&1 < /dev/null & EPID=$!; }
engd_on() { local port=$1; shift; env AO_DSN="$DSN" PORT=$port RUNDIR=$RD INSTANCE=$INST "$@" setsid nohup $BIN serve >>"$RD/engd-$port.log" 2>&1 < /dev/null & EPID2=$!; }
ekill() { pkill -9 -f "engd serve" 2>/dev/null; pkill -9 -f "bin/engd serve" 2>/dev/null; sleep 0.3; }
# killmine: kill only this test's drivers (their environment has our port)
killmine() { for p in $(pgrep -f "bin/engd[a-z-]* serve"); do tr '\0' '\n' < /proc/$p/environ 2>/dev/null | grep -q "^RUNDIR=$RD\$" && kill -${1:-9} $p 2>/dev/null; done; sleep 0.3; }
api() { curl -s -m 15 "http://127.0.0.1:${PORT}/$1"; }
apic() { curl -s -m 15 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${PORT}/$1"; }
q() { psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$1"; }
newcard() { api "card?project=${2:-adv}&title=$(printf '%s' "$1" | sed 's/ /%20/g')"; }
st() { q "select state from ao.cards where id=$1"; }
detail() { q "select state_detail from ao.cards where id=$1"; }
# until <seconds> <command...> : poll every 0.3 s
until_t() { local end=$((SECONDS+$1)); shift; while [ $SECONDS -lt $end ]; do "$@" && return 0; sleep 0.3; done; return 1; }
is_state() { [ "$(st $1)" = "$2" ]; }
cname() { q "select container_name from ao.runs where card_id=$1 order by id limit 1"; }
starts_of() { grep -c "^$1\$" $RD/starts.log 2>/dev/null || echo 0; }
alive() { podman ps --filter name=^$1\$ --format '{{.Names}}' | grep -q .; }
exists_c() { podman container exists "$1"; }
cleanup_test() { [ -n "${KEEP:-}" ] && { echo "      KEEP set: database $DB and engines left for inspection"; return; }; killmine 9; podman ps -aq --filter label=ao.instance=$INST | xargs -r podman rm -f -v -t0 >/dev/null 2>&1; ci_db_drop $DB; }
runs_is() { [ "$(q "select count(*) from ao.runs where card_id=$1")" = "$2" ]; }
has_run() { [ -n "$(q "select container_name from ao.runs where card_id=$1")" ]; }
settled() { local x; x=$(st $1); [ "$x" = done ] || [ "$x" = blocked ]; }
