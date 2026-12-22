#!/usr/bin/env bash
# A run of a suite on a Postgres of its own must never stop or restart the shared CI Postgres (aoci-pg): the suites name the container through pg_container, which follows PGSOCK. The
# adversarial suite once stopped the shared one while its caller used another, and failed other workers' runs. This gate checks the mapping and that no script names the shared container itself
# (ci/features/ops/rig-proofs.sh is the script that tests the shared Postgres, and kills it on purpose).
set -euo pipefail; cd "$(dirname "$0")/../.."
unset PGSOCK   # the gate judges the defaults; a caller on a Postgres of its own (PGSOCK set) must not turn it red
. ci/lib.sh
[ "$(pg_container)" = aoci-pg ] || { echo "pg-container: the default is not the shared Postgres: $(pg_container)"; exit 1; }
[ "$(PGSOCK=/srv/ao_ci/pg-consol/sock; pg_container)" = aoeg-pg-consol ] || { echo "pg-container: a Postgres of one's own is not mapped to its container"; exit 1; }
bad=$(grep -nE 'podman (stop|restart|kill|rm)[^#|;&]*aoci-pg' ci/engine/*.sh ci/prod/*.sh ci/features/*/*.sh ci/box/*.sh ci/broker/*.sh ci/wall/*.sh 2>/dev/null | grep -v '^ci/features/ops/rig-proofs.sh' || true)
[ -z "$bad" ] || { echo "pg-container: a script stops the shared Postgres by name; use \"\$(pg_container)\":"; echo "$bad"; exit 1; }
echo "pg-container ok"
