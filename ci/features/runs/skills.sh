#!/usr/bin/env bash
# M4.2 on the CI box (backlog M4.2, skills): the skills store (seeding is a commit only when skills differ, an export per commit, the take-back of a skill_write clone through a container with no network and
# main untouched), the mounts (/skills read-only, /skills-new only when given), the run row's skills_commit, ready.md's list and the readiness row, and `ao skills seed` end to end on a CI instance:
# the shared skills for the roles listed per role, the guinea-pig project's own skill (copied from the owner's skill) in skills.git and listed for that project. The real run that READS it is M4.3's.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
DB=ao_ci_m42; RD=/srv/ao_ci/data/m42; VPORT=8217; . ci/prod/m4lib.sh; trap m4_down EXIT
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres" AO_REQUIRE_GIT_IMAGE=1 AO_TEST_GIT_IMAGE=${AO_TEST_GIT_IMAGE:-localhost/ao-tools-build:1}
podman image exists "$AO_TEST_GIT_IMAGE" && pass "the git helper image $AO_TEST_GIT_IMAGE is on the box" || fail "no git helper image $AO_TEST_GIT_IMAGE"
m4_up
SD=$(owner_seed); trap '[ "$SD" = "$PWD/seed" ] || rm -rf "$SD"; m4_down' EXIT   # the seed with the owner's guinea-pig project laid on it (ci/lib.sh), or seed/
GP=$(guinea_pig "$SD"); GP=${GP:-guinea}; GS=$(ls -d $SD/projects/$GP/skills/*/ 2>/dev/null | head -n 1 | xargs -r basename)   # the owner's guinea-pig project and its own skill, or a project of this item's own with none
expect_ok "the guinea-pig project ($GP) is made through the same code as the dialog" bin/ao provision $GP GP software software
sk=$(bin/ao skills seed --seed-dir "$SD" 2>&1); echo "$sk" | sed 's/^/      /'
echo "$sk" | grep -q 'skills.git main is at' && pass "skills.git main is seeded" || fail "no head"
[ "$(q "select array_to_string(av.skills,',') from ao.agents a join ao.agent_versions av on av.id=a.current_version_id where a.name='reviewer'")" = "sw-dev,engine-hardening,agent-factory-practices,ci-pipeline" ] && pass "reviewer lists sw-dev, engine-hardening, agent-factory-practices, ci-pipeline" || fail "reviewer list"
[ "$(q "select array_to_string(av.skills,',') from ao.agents a join ao.agent_versions av on av.id=a.current_version_id where a.name='engineer'")" = "sw-dev,ci-pipeline" ] && pass "engineer lists sw-dev, ci-pipeline" || fail "engineer list"
[ "$(q "select array_to_string(av.skills,',') from ao.agents a join ao.agent_versions av on av.id=a.current_version_id where a.name='tester'")" = "engine-hardening,ci-pipeline" ] && pass "tester lists engine-hardening, ci-pipeline" || fail "tester list"
[ "$(q "select array_to_string(ev.skills,',') from ao.projects p join ao.envs e on e.project_id=p.id join ao.env_versions ev on ev.id=e.current_version_id where p.slug='$GP'")" = "$GS" ] && pass "the guinea-pig project lists exactly the skills its folder holds (${GS:-none})" || fail "project list"
head=$(AO_SKILLS_DIR=$AO_SKILLS_DIR ops/skills/skills.sh head $AO_SKILLS_DIR/skills.git); dir=$(ops/skills/skills.sh export $AO_SKILLS_DIR/skills.git $AO_SKILLS_DIR/export)
for s in sw-dev engine-hardening agent-factory-practices ci-pipeline $GS; do [ -f $dir/$s/SKILL.md ] && pass "main at ${head:0:12} holds $s/SKILL.md" || fail "$s is not in main"; done
sk2=$(bin/ao skills seed --seed-dir "$SD" 2>&1); [ "$(echo "$sk2" | head -n 1)" = "$(echo "$sk" | head -n 1)" ] && pass "seeding twice leaves main at the same commit" || fail "the head moved on a second seed"
echo "$sk2" | grep -c 'left as it is' | xargs -I{} echo "      second run: {} lists left as they are"
finish
