# sourced by the root halves ci/box/M6.1.sh and ci/box/M6.3.sh (after boxlib-body.sh): the one copy of how a project's connector is installed root-owned and run by the broker as ao_broker.
#   cx_install CONNDIR DEST SLUG    ops/install-connectors.sh of a connectors directory (<name>/connector) into DEST; DEST, DEST/SLUG and the connector are root's and ao_app cannot write them
#   cx_broker_start BIN DSN SOCK DEST WORK LOG [NAME=value ...]   the broker as ao_broker on the admin socket (extra words are more environment, e.g. AO_BAO_DIR for the vault)
#   cx_call SOCK SLUG VERB [JSON]   what the engine's AdminClient does (pkg/broker/adminclient.go Call): POST /connector/<slug>/<verb>; prints the answer and `HTTP <code>`.
#                                   CX_CALLER (default ao_app) is the user who calls, CX_MAX (default 30) the client's limit in seconds.
cx_install() {
  local src=$1 dest=$2 slug=$3 p
  bash $REL/ops/install-connectors.sh "$src" "$dest" >/dev/null
  install -d -o ao_broker -g ao_broker -m 0700 /srv/ao_broker/connector-work
  for p in $dest $dest/$slug $dest/$slug/connector; do
    [ "$(stat -c %U $p)" = root ] && pass "$p belongs to root ($(stat -c '%U:%G %a' $p))" || fail "$p owner"
    as ao_app test -w $p && fail "ao_app CAN write $p" || pass "sudo -u ao_app test -w $p fails"
  done
}
cx_broker_start() {
  local bin=$1 dsn=$2 sock=$3 dest=$4 work=$5 log=$6; shift 6
  ( cd / && sudo -u ao_broker -H env AO_DSN="$dsn" AO_ADMIN_SOCK=$sock AO_CONNECTOR_DIR=$dest AO_CONNECTOR_WORK=$work "$@" $bin >$log 2>&1 & )
  local i; for i in $(seq 1 60); do (cd / && sudo -u ao_broker test -S $sock) && break; sleep 0.5; done   # asked as the broker, who makes it (the directory may be another user's)
}
cx_call() { as ${CX_CALLER:-ao_app} curl -s -m ${CX_MAX:-30} --unix-socket $1 -w '\nHTTP %{http_code}' -d "${4:-}" http://b/connector/$2/$3; }
