#!/usr/bin/env bash
# M4.5 on the CI box (backlog M4.5, T-RECALL): every question of the seed (the factory facts and the guinea-pig project's) asked of the CI hms through its own `recall` tool over MCP, the way a run asks, over the seeded
# namespaces of a CI instance (ci/recall/score.py): plain, and with layer:"memory" (D5). The score is the baseline, stored in the evidence directory; under 60% first position is a FLAG that opens a fix item, not a failed gate
# (backlog). What fails here is a question whose marker is in no seed note (the test would be unable to see the right answer) or a scorer that did not run.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
DB=ao_ci_m45; RD=/srv/ao_ci/data/m45; VPORT=8219; . ci/prod/m4lib.sh; trap m4_down EXIT
SD=$(owner_seed); trap 'm4_down; [ "$SD" = "$PWD/seed" ] || rm -rf "$SD"' EXIT; GP=$(guinea_pig "$SD"); export RECALL_SEED=$SD   # the seed with the owner's guinea-pig project laid on it (ci/lib.sh); without owner config, seed/ and no guinea pig
[ -n "$GP" ] || skip_owner "the guinea-pig project's questions (the factory facts are asked all the same)"
SD="$SD" python3 - <<'PY' && pass "every question's marker is in a seed note of its scope (the answer exists)" || fail "a marker is in no note"
import json, glob, os, sys
def notes(g): return "".join(open(f).read().lower() for p in ([g] if isinstance(g, str) else g) for f in glob.glob(p))
bad = 0
for q, g in [("seed/shared/recall-questions.json", ["seed/shared/memory/*.md", "seed/shared/defaults/*.md"])] + [(f, f.rsplit("/", 1)[0] + "/memory/*.md") for f in glob.glob(os.environ["SD"] + "/projects/*/recall-questions.json")]:
    t = notes(g)
    for x in json.load(open(q))["questions"]:
        if x["marker"].lower() not in t: print("MARKER NOT IN ANY NOTE:", x["marker"]); bad += 1
sys.exit(bad)
PY
m4_up
[ -n "$GP" ] && expect_ok "the guinea-pig project is made (memory, vault folder)" bin/ao provision $GP GUI software software
expect_ok "ao memory seed" bin/ao memory seed --seed-dir "$SD" --projects-dir "$PWD/ci/fixtures/projects"
EV=${EVIDENCE_DIR:-$RD/evidence}; mkdir -p $EV
res=$(ci/recall/run.sh $MEMURL/mcp http://127.0.0.1:$VPORT $EV 2>&1); echo "$res" | tail -n 36 | sed 's/^/      /'
echo "$res" | grep -q '^RECALL BASELINE' && pass "the scorer ran over the seeded memory of the CI hms: $(echo "$res" | grep '^RECALL BASELINE' | cut -c1-120)" || fail "the scorer did not produce a baseline"
n=$(python3 -c "import json;print(json.load(open('$EV/recall-baseline.json'))['questions'])" 2>/dev/null); want=$(python3 -c "import json,glob;print(sum(len(json.load(open(f))['questions']) for f in ['seed/shared/recall-questions.json']+glob.glob('$SD/projects/*/recall-questions.json')))"); [ "$n" = "$want" ] && pass "$want questions were asked (every question in the seed's recall-questions.json files)" || fail "questions asked: ${n:-none}"
echo "$res" | grep -q '^RECALL FLAG' && echo "      FLAG: under 60% first position: a fix item is opened (not a failed gate)"
cp $EV/recall-baseline.json /srv/ao_ci/data/recall-baseline-latest.json 2>/dev/null
finish
