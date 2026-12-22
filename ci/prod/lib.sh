# sourced by ci/prod/t*.sh: the adversarial engine scenarios of ci/engine/suite.sh, run on the REAL launcher of M2.1 (own --internal network per run, the egress proxy, the flags
# of design 6.2) and the REAL broker of M2.2 (a per-run socket the fake harness calls a factory tool over). The scenarios themselves are the suite's functions, unchanged: what
# changes is the launcher under them and a broker process beside each engine. Every run that ends well says its verdict over its socket (the fake harness calls submit_result).
. ci/engine/lib.sh
. ci/engine/suite.sh   # defines t1a ... a19 without running them
export LAUNCHER=walls
digest() { podman image inspect "$1" --format '{{index .RepoDigests 0}}'; }
ENV_REF=$(digest localhost/aoci-env:1); export ENV_IMAGE=${ENV_REF%@*} ENV_DIGEST=${ENV_REF#*@}
_newtest=$(declare -f newtest | tail -n +2); eval "_orig_newtest() $_newtest"
newtest() { _orig_newtest "$@" || return 1; ADMIN_SOCK=$RD/admin.sock; broker_up; }
engd() { env AO_DSN="$DSN" PORT=$PORT RUNDIR=$RD INSTANCE=$INST LAUNCHER=walls ADMIN_SOCK=$ADMIN_SOCK SOCKET_ROOT=$RD/socks "$@" setsid nohup $BIN serve >>"$RD/engd.log" 2>&1 < /dev/null & EPID=$!; }
engd_on() { local port=$1; shift; env AO_DSN="$DSN" PORT=$port RUNDIR=$RD INSTANCE=$INST LAUNCHER=walls ADMIN_SOCK=$ADMIN_SOCK SOCKET_ROOT=$RD/socks "$@" setsid nohup $BIN serve >>"$RD/engd-$port.log" 2>&1 < /dev/null & EPID2=$!; }
# the broker of this test: its own process, so that killing the engine leaves it up (test 1a)
broker_up() { mkdir -p $RD/socks; AO_DSN="$DSN" AO_ADMIN_SOCK=$ADMIN_SOCK setsid nohup bin/ao-broker >>"$RD/broker.log" 2>&1 < /dev/null & BPID=$!; echo $BPID > $RD/broker.pid
  until_t 20 test -S $ADMIN_SOCK || { echo "      the broker did not open its admin socket"; return 1; }; }
broker_dead() { kill -9 $(cat $RD/broker.pid 2>/dev/null) 2>/dev/null; }
wall_nets_gone() { for n in $(podman network ls --filter label=ao.instance=$INST --format '{{.Name}}'); do o=$(podman network inspect $n --format '{{range .Subnets}}{{.Subnet}}{{end}}' | cut -d. -f1-3); podman network disconnect $n aoci-wall-squid >/dev/null 2>&1; podman network rm $n >/dev/null 2>&1; rm -f /srv/ao_ci/data/wall/lists/$o.list; done; }
cleanup_test() { [ -n "${KEEP:-}" ] && { echo "      KEEP set: database $DB, broker and engines left for inspection"; return; }
  killmine 9; broker_dead; podman ps -aq --filter label=ao.instance=$INST | xargs -r podman rm -f -v -t0 >/dev/null 2>&1; wall_nets_gone; ci_db_drop $DB; }
# a run's socket: the file the broker serves for it
sock_of() { q "select socket_dir from ao.runs where card_id=$1 order by id limit 1"; }
