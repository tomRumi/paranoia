# sourced by ci/features/memory/memory-hms.sh, ci/features/runs/skills.sh and ci/features/projects/provision.sh (slice 4): the CI instance with memory and skills. Not executable on purpose (ci/run-all runs every executable file of ci/prod/). Before sourcing: DB, RD, VPORT.
# m4_up makes a fresh database seeded from seed/, the CI instance's OWN hms (ci/stack need hms, built at the pin by ci/box/memory-ci.sh), a stand-in vault that keeps writes in memory (ci/fake/vault.py with
# FAKE_VAULT_WRITABLE=1: the memory tokens and a project's vault folder), a skills store, and the real broker with its admin socket; the broker writes hms's token files into HMS_TOKENS (D2). m4_down takes all of it away. No secret is on an argv.
. ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
HM=/srv/ao_ci/hms; MEMURL=http://127.0.0.1:18766; HMS_TOKENS=$HM/tokens   # the CI hms (ci/services.sh up_hms) reads its token files from here; the brokers of the CI instances write them
m4_down() { for f in vault broker; do [ -f $RD/$f.pid ] && kill -TERM $(cat $RD/$f.pid) 2>/dev/null; done; sleep 1; ci_db_drop $DB; }
m4_up() {
  mkdir -p $RD; find $RD -mindepth 1 -delete
  [ -x $HM/bin/hms ] || { fail "no CI hms at $HM/bin/hms: ops/hms-sync.sh, then ci/box/run.sh memory-ci (ops/slice-end.sh does)"; finish; exit 1; }
  ci/stack need pg >/dev/null 2>&1; expect_ok "the CI hms answers on 18766 (its own home and token directory, ci/stack need hms)" ci/stack need hms
  go build -o bin/ ./cmd/... || { fail "build"; finish; exit 1; }
  expect_ok "fresh CI database" ci_db_new $DB
  export AO_DSN="$(ci_dsn $DB)"
  AO_MEMORY_URL=$MEMURL expect_ok "ao seed (harness, agents, the fixture projects check, demo and second; the CI memory connected)" bin/ao seed --seed-dir "$PWD/seed" --projects-dir "$PWD/ci/fixtures/projects" --harness-dir "$PWD/harness/fake" --contract-ok
  mkdir -p $RD/bao; for f in broker-role-id broker-secret-id writer-role-id writer-secret-id; do echo stand-in > $RD/bao/$f; done
  FAKE_VAULT_WRITABLE=1 setsid nohup python3 ci/fake/vault.py $VPORT >> $RD/vault.log 2>&1 < /dev/null & echo $! > $RD/vault.pid
  AO_BAO_ADDR=http://127.0.0.1:$VPORT AO_BAO_DIR=$RD/bao AO_DSN="$AO_DSN" AO_ADMIN_SOCK=$RD/admin.sock AO_MEMORY_URL=$MEMURL AO_MEMORY_TOKENS_DIR=$HMS_TOKENS \
    setsid nohup bin/ao-broker >> $RD/broker.log 2>&1 < /dev/null & echo $! > $RD/broker.pid
  local i; for i in $(seq 1 40); do [ -S $RD/admin.sock ] && break; sleep 0.5; done
  [ -S $RD/admin.sock ] && pass "the broker is up with its admin socket, the stand-in vault and the CI memory" || { fail "broker did not start"; tail -n 5 $RD/broker.log; }
  export AO_ADMIN_SOCK=$RD/admin.sock AO_MEMORY_URL=$MEMURL AO_SKILLS_DIR=$RD/skills AO_SKILLS_SCRIPT=$PWD/ops/skills/skills.sh AO_BAO_MOUNT=agent_orchestrator
}
q() { psql -h $PGSOCK -U ao_ci -d $DB -qAt -c "$1"; }
