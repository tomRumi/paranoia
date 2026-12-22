#!/usr/bin/env bash
# M2.2: the broker tests must be able to FAIL. Like ci/wall/breakwall.sh: pkg/naive (-tags breakfixture) switches one rule of the broker off by name; the tests that
# guard it must go RED, and GREEN again with the switch off on the same build. Rules: gwclass (every tool in every mode), sentlast (the call is logged after it is made),
# retry (a lost call is repeated), noroot/blocking/anyfile (pkg/agentfs: a symlink out is followed, a FIFO hangs the open, a FIFO passes as a file), runlive (any run gets its key).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
ci/stack need pg >/dev/null 2>&1
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
export XDG_RUNTIME_DIR=/run/user/$(id -u); . ops/pins.txt
ci/stack need wall >/dev/null 2>&1
export AO_WALL=1 AO_REQUIRE_WALL=1 AO_WALL_DIR=/srv/ao_ci/data/wall AO_WALL_ENV_IMAGE=$(podman image inspect localhost/aoci-env:1 --format '{{index .RepoDigests 0}}') AO_WALL_FAKE=$PWD/harness/fake AO_WALL_PROBE=$PWD/ci/wall/probe AO_WALL_STACK=$PWD/ci/stack AO_WALL_PY_IMAGE=$IMG_PY AO_WALL_REAL_HOST=real.example
LOGD=/srv/ao_ci/data/breakbroker; mkdir -p $LOGD
go test -tags breakfixture -c -o $LOGD/broker.test ./pkg/broker && go test -tags breakfixture -c -o $LOGD/agentfs.test ./pkg/agentfs && go test -tags breakfixture -c -o $LOGD/launcher.test ./pkg/launcher && pass "broker and agentfs tests built with -tags breakfixture" || { fail "build"; finish; }
first_fail() { grep -E '^(    [a-z_]+_test.go|--- FAIL)' "$1" | head -n 1 | cut -c1-150; }
rail() { [ -z "${RAILS:-}" ] || [[ " $RAILS " == *" $1 "* ]] || return 0   # RAILS="a b": only these (ci/features/broker/rails.sh runs the broker's, M2.4.sh the rest)
  local n=$1 re=$2 pk=${3:-broker} t=$LOGD/${3:-broker}.test
  (cd pkg/$pk && AO_NAIVE=$n $t -test.count=1 -test.run "$re" -test.v > $LOGD/$n-red.log 2>&1) && fail "rule $n: GREEN with the rule off ($re): the tests cannot see it" || pass "rule $n: RED with the rule off: $(first_fail $LOGD/$n-red.log)"
  (cd pkg/$pk && AO_NAIVE= $t -test.count=1 -test.run "$re" -test.v > $LOGD/$n-ctl.log 2>&1) && pass "rule $n: control GREEN, same build, rule on" || { fail "rule $n: control RED"; first_fail $LOGD/$n-ctl.log; }
}
rail gwclass  'TestGatewayReadOnlyTable'
rail sentlast 'TestAWriteIsLoggedSentFirst'
rail retry    'TestALostWriteIsUnknownAndNeverRepeated'
rail runlive  'TestRunEnvHandsTheKeyToALiveRunOnly'
rail runenvall 'TestAgentShellFindsNoSecretInARunWhoseKeyTheBrokerHolds'      # the run is handed the credentials of its MCP servers too
rail resultraw 'TestWallResultFileIsReadThroughAgentfs' launcher   # the host reads result.json the old way and follows a symlink out of the outbox
rail romode 'TestReadyAtTheLauncher' broker                  # /work is mounted writable in a ro run: the harness's ready check must see it
rail noroot   'TestHostileFilesAreRefusedAndNeverHang|TestImport' agentfs   # the agent's path is joined to the directory: a symlink out is followed
rail blocking 'TestHostileFilesAreRefusedAndNeverHang' agentfs               # a FIFO is opened the ordinary way: the open waits for a writer
rail anyfile  'TestHostileFilesAreRefusedAndNeverHang' agentfs               # a FIFO or a device passes as a file
finish
