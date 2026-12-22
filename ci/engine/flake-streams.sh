#!/usr/bin/env bash
# ci/engine/flake-streams.sh : EG6, the flake rule, as it is run by hand beside a soak: every suite 50 runs in a row, the soak's load being the load.
#   stream 1: invariants, movetable, unit (50 each, one after the other; a suite that fails stops only itself, the others go on)
#   stream 2: walk (50 runs of 10,000 steps, a fresh seed each)
#   stream 3: adversarial (50 runs, about 20 min each, on a Postgres of its own: it stops and restarts it)
# Run it under systemd with a CPU cap and a low priority so that it does not starve the soak it runs beside:
#   systemd-run --user --unit=ao-flake -p CPUQuota=200% -p Nice=15 ci/engine/flake-streams.sh
# It runs from a frozen copy of the tree (ci/engine/freeze.sh), never from /srv/ao_ci/src. Logs: /srv/ao_ci/data/eg/flake-s{1,2,3}.log; one directory per suite with the log of a failed
# run in /srv/ao_ci/data/flake/<suite>-load/. Stop: systemctl --user stop ao-flake (it ends the shell jobs; the suites' own Postgres containers are removed with ci/engine/pg.sh down flake-<suite>).
set -uo pipefail
cd /srv/ao_ci/src; . ci/lib.sh
d=$(ci/engine/freeze.sh flake); cd "$d"; . ci/lib.sh
L=/srv/ao_ci/data/eg
s1() { for s in invariants movetable unit; do FLAKE_NOBUSY=1 ci/engine/flake.sh 50 $s load; done; }
s2() { FLAKE_NOBUSY=1 ci/engine/flake.sh 50 walk load; }
s3() { FLAKE_NOBUSY=1 ci/engine/flake.sh 50 adversarial load; }
s1 > $L/flake-s1.log 2>&1 &
s2 > $L/flake-s2.log 2>&1 &
s3 > $L/flake-s3.log 2>&1 &
wait
