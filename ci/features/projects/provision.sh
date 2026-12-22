#!/usr/bin/env bash
# M4.6 on the CI box (backlog M4.6 and "MVP addition: project provisioning"): the New project dialog makes a project complete by itself (project row, memory namespace and token, binding, vault folder with its
# expected-keys listing, journal rows); a failed step is shown on the project page with its words and Retry finishes it; an interrupted creation re-run ends complete and changes nothing the second time;
# readiness refuses a run of an incomplete project; a run in project B is refused reading A's memory and A's vault path, with REAL attempts against a real hms (evidence saved);
# nothing here deletes memory or secrets. Slice 7's T-SECOND makes its project through the dialog.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
export AO_TEST_HMS_BIN=/srv/ao_ci/hms/bin/hms AO_REQUIRE_MEMORY=1   # the isolation test starts an hms of its own from the binary built at the pin; a missing binary is a failure, not a skip
ci/stack need pg hms >/dev/null 2>&1
EV=${EVIDENCE_DIR:-/srv/ao_ci/data/m46-evidence}; mkdir -p $EV; export AO_EVIDENCE_DIR=$EV
out=$(go test -count=1 -v ./web/screens/projects ./pkg/provision ./pkg/ready 2>&1; go test -count=1 -v -run 'TestARunOfOneProject|TestAMemoryMount' ./pkg/broker 2>&1); echo "$out" | grep -E '^(--- |ok|FAIL)' | sed 's/^/      /'
echo "$out" | grep -qE '^(FAIL|--- FAIL)' && { fail "tests"; echo "$out" | grep -vE '^(=== |--- PASS|PASS|ok)' | tail -n 30; } || pass "the dialog, provisioning, readiness and isolation tests are green ($(echo "$out" | grep -c '^--- PASS') tests)"
for t in TestTheDialogMakesAProjectCompleteByItself TestAFailedStepIsShownAndRetryFinishesIt TestAnInterruptedCreationIsFinishedByARerun TestTheDialogRefusesInWordsAndOnlyTheOwnerCreates TestARunOfOneProjectCannotReadAnotherProjectsMemoryOrVault TestARunWithItsMemoryIsReady; do
  echo "$out" | grep -q -- "--- PASS: $t" && pass "$t" || fail "$t did not pass or did not run"
done
echo "$out" | grep -q -- "--- PASS: TestEveryRowFailsWithItsClass/memory_binding_missing" && echo "$out" | grep -q -- "--- PASS: TestEveryRowFailsWithItsClass/project_incomplete" && pass "readiness refuses a run when a part of the project is missing (memory_binding_missing, project_incomplete)" || fail "the readiness rows"
[ -s $EV/M4.6-isolation.txt ] && { pass "the real attempts are saved: $EV/M4.6-isolation.txt ($(wc -l < $EV/M4.6-isolation.txt) lines)"; sed 's/^/      /' $EV/M4.6-isolation.txt | cut -c1-200; } || fail "no isolation evidence was saved"
# the CLI form of the same code, against the real broker: interrupted creation (the token file lost) is finished by a re-run
DB=ao_ci_m46; RD=/srv/ao_ci/data/m46; VPORT=8221; . ci/prod/m4lib.sh; trap m4_down EXIT
m4_up
expect_ok "ao provision makes the project complete" bin/ao provision second-proj SPJ software software
tf=$HMS_TOKENS/ao-p-second-proj.json; [ -f $tf ] && pass "the token file exists for the project's namespace" || fail "no token file"
names() { python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(" ".join(sorted(v["name"] for v in d["tokens"].values())), "|", len(d["tokens"]), "|", " ".join(sorted(d["tokens"])))' $1 2>&1; }
first=$(names $tf); echo "      $first" | cut -c1-140
rm -f $tf
expect_ok "ao provision again after the token file was lost: ends complete" bin/ao provision second-proj SPJ software software
[ -f $tf ] && pass "the token file is back" || fail "the token file was not rewritten"
[ "$(names $tf)" = "$first" ] && pass "the rewritten token file holds the same tokens (the owner's and one per agent: the digests of the first run, taken from the vault, not new ones)" || fail "the token file after the re-run differs: $(names $tf)"
want=$( (echo owner; q "select name from ao.agents where archived_at is null") | LC_ALL=C sort | paste -sd' ')
[ "${first%% |*}" = "$want" ] && pass "the project's tokens are named for the owner and each agent in ao.agents ($want)" || fail "token names: ${first%% |*}, want $want"
w=$(( 1 + $(q "select count(*) from ao.agents where archived_at is null") ))
[ "$(q "select count(*) from ao.secret_refs where bao_path='agent_orchestrator/memory/ao-p-second-proj'")" = "$w" ] && pass "$w token rows in the vault index (the owner's and one run.<agent> per agent), not more, after two runs" || fail "token rows"
[ "$(q "select count(*) from ao.secret_refs where bao_path='agent_orchestrator/memory/ao-p-second-proj' and bao_field like 'run.%'")" = "$(( w - 1 ))" ] && pass "every one of them is a per-agent staged token (run.<agent>), none a shared one" || fail "run tokens"
[ "$(q "select count(*) from ao.project_provision pp join ao.projects p on p.id=pp.project_id where p.slug='second-proj' and status='ok'")" = 2 ] && pass "both steps are ok in the journal table" || fail "steps"
[ "$(q "select count(*) from ao.history where action='project.provision' and summary like '%second-proj%'")" -ge 4 ] && pass "the journal has a row per step per run" || fail "journal rows"
finish
