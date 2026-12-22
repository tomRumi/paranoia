#!/usr/bin/env bash
# M5.6 checkpoint, the logic of the script on the CI instance (no model call): a no-op card in the check project goes through Refinement, Build and QA to Done with the stand-in model, both owner gates answered
# by a stand-in, the roles on their seeded texts, and the evidence rows checked against tool_calls. The REAL run, on the deployed instance with real models, is ci/box/M5.6.sh (started by a person after the
# slice end: it uses the owner's Max subscription), which runs the same ci/real/M56prod.sh.
set -uo pipefail; cd "$(dirname "$0")/../../.."
DB=ao_ci_m56; PORT=8424; RD=/srv/ao_ci/data/m56; INST=ao-ci-m56; NETFIRST=221; NETLAST=230
M3_MEMORY=1 M56_MEMORY=1   # the stand-in model on an instance WITH memory (the CI hms): the start recall and "learned nothing" are seen on a real flow (M7.0 additions, D17)
export M3_MEMORY M56_MEMORY
. ci/prod/m3lib.sh; trap m3_cleanup EXIT; m3_boot
llm submit
q "update ao.agent_versions set provider_id=(select id from ao.providers where name='fake-llm'), model='fake-model', harness_name='pi' where id in (select current_version_id from ao.agents where name in ('architect','engineer','tester'))" >/dev/null 2>&1
export BASE LOGIN PASSWORD DB RD JAR M56_FAKE=1 M56_HARNESS=pi M56_PROVIDER=fake-llm M56_MODEL=fake-model WAITRUN=180 EVIDENCE_DIR=$RD/ev
bash ci/real/M56prod.sh
