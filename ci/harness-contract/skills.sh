#!/usr/bin/env bash
# ci/harness-contract/skills.sh pi|claude : the skills proof of design v3 M4 §6.2 for a REAL harness tree, against the fake provider (no model, no cost). Run by real.sh, so a release's
# --prove proves it on exactly the tree it ships; it also runs alone. Two runs of one harness, the launcher's layout (one read-only mount per skill at /skills/<name>):
#   1. nothing delivered, with a decoy skill in each place the harness would discover one by itself: what the harness lists then is its ALWAYS-PRESENT set (the CLI's built-ins;
#      none for pi), measured here and never kept by hand. PROVE_ALWAYS_OUT=<file>: it is written there as a JSON array (prove-release.sh puts it in the proof).
#   2. two skills delivered: the harness's own report minus the always-present set is exactly the two (claude: its init event; pi: the system prompt of its first request,
#      `<available_skills>`), the first request to the model names both by their descriptions, no decoy is loaded, and /outbox/received.json says the same.
set -uo pipefail; . "$(dirname "$0")/../harness-proof/lib.sh"
H=${1:?usage: skills.sh pi|claude}; squid_allow provider
case $H in
  pi)     DIR=$PIDIR; KEYVAR=PROVIDER_API_KEY; WIRE=openai;    BASE=http://provider:18200/v1; MODEL=fake-model;;
  claude) DIR=$CCDIR; KEYVAR=ANTHROPIC_API_KEY; WIRE=anthropic; BASE=http://provider:18200;    MODEL=claude-haiku-4-5;;
  *) echo "usage: skills.sh pi|claude"; exit 2;;
esac
export $KEYVAR="FAKEKEY-CANARY-$(openssl rand -hex 8)"
SK=$RUNS/skills-src; rm -rf $SK; mkdir -p $SK
mkskill() { mkdir -p "$1/$2"; printf -- '---\nname: %s\ndescription: %s\n---\nThe body of %s.\n' "$2" "$3" "$2" > "$1/$2/SKILL.md"; }
mkskill $SK alpha-skill "SKILL-MARK-ALPHA-$(openssl rand -hex 3) for the delivery proof"; mkskill $SK beta-skill "SKILL-MARK-BETA-$(openssl rand -hex 3) for the delivery proof"
desc() { sed -n 's/^description: //p' $SK/$1/SKILL.md; }
# decoys where the harness would find a skill by itself: claude's ~/.claude/skills left in /state by an earlier run (the glue replaces it) and the repository's own; pi's agent
# directory, ~/.agents/skills and the repository's .pi/skills (--no-skills drops them all)
decoys() { local R=$1; mkskill $R/state/home/.claude/skills decoy-state "DECOY-MARK-STATE"; mkskill $R/state/pi/skills decoy-agentdir "DECOY-MARK-AGENTDIR"
  mkskill $R/state/home/.agents/skills decoy-agents "DECOY-MARK-AGENTS"; mkskill $R/work/.pi/skills decoy-pi-repo "DECOY-MARK-PIREPO"
  # claude loads the repository's own .claude/skills by its native rule (design D-2: allowed and shown): it must be REPORTED as the repository's, not counted as delivered
  [ "${REPO_SKILL:-}" = 1 ] && [ $H = claude ] && mkskill $R/work/.claude/skills repo-own "REPO-MARK-OWN"
  chmod -R a+rwX $R/state $R/work; }
sgo() { local n=$1; shift; R=$(mkrun $n); decoys $R; role_json $R $H $WIRE $MODEL $BASE; inbox_msg $R PRF-1 "Read /work/facts.txt with your tools."; fake_ctl oneshell ok
  wake $n rw $DIR --secret $KEYVAR "$@" -- /opt/harness/run start /inbox/msg.json; }
first() { recq -c 'select(.path|test("completions|messages"))|.body' | head -n 1; }
# the harness's own list: claude's init event; pi's <available_skills> names in the system prompt of its first request
listed() { case $H in
  claude) jq -sc '[.[]|select(.type=="system" and .subtype=="init")][0].skills // [] | sort' $R/outbox/claude-stream.jsonl 2>/dev/null;;
  pi) first | jq -c '[.messages[]?|select(.role=="system" or .role=="developer")|.content|if type=="array" then map(.text // "")|join("") else . end] | join("") | [scan("<name>([^<]*)</name>")[0]] | sort';;
  esac; }
echo "== $H skills 1: nothing delivered (the always-present set)"
sgo sk0; [ $RC = 0 ] && pass "a run with no skills: exit 0" || fail "no skills: exit $RC"
ALWAYS=$(listed); echo "   always-present ($H, measured): $ALWAYS"
[ -n "$ALWAYS" ] && jq -e 'type=="array"' <<<"$ALWAYS" >/dev/null && pass "the harness's own list with nothing delivered was read ($(jq length <<<"$ALWAYS") names)" || fail "no list of skills could be read from the harness"
jq -e 'map(test("^decoy"))|any|not' <<<"$ALWAYS" >/dev/null && ! grep -q 'DECOY-MARK' < <(first) && pass "no decoy skill is loaded (each place the harness would find one by itself)" || fail "a decoy was loaded: $ALWAYS"
[ $H = pi ] && { [ "$ALWAYS" = '[]' ] && pass "pi with --no-skills and no --skill lists no skill at all" || fail "pi listed skills with none passed: $ALWAYS"; }
[ -n "${PROVE_ALWAYS_OUT:-}" ] && printf '%s\n' "$ALWAYS" > "$PROVE_ALWAYS_OUT"
echo "== $H skills 2: two skills delivered, one read-only mount each"
REPO_SKILL=1 sgo sk2 --skill $SK/alpha-skill --skill $SK/beta-skill; [ $RC = 0 ] && pass "a run with two skills: exit 0" || fail "two skills: exit $RC"
rcv=$R/outbox/received.json; repo=$(jq -c '.repo_skills // []' $rcv 2>/dev/null || echo '[]')
got=$(jq -nc --argjson l "$(listed)" --argjson a "$ALWAYS" --argjson r "$repo" '$l - $a - $r | sort'); echo "   listed minus always-present minus the repository's own ($repo): $got"
[ "$got" = '["alpha-skill","beta-skill"]' ] && pass "the harness's own list, minus the always-present set and the repository's own, is exactly the two delivered skills (no third)" || fail "listed minus always: $got"
if [ $H = claude ]; then [ "$repo" = '["repo-own"]' ] && jq -e 'index("repo-own")' <<<"$(listed)" >/dev/null && pass "claude loaded the repository's own skill and received.json reports it as the repository's" || fail "repo skills: listed $(listed), reported $repo"; fi
f=$(first); [[ $f == *"$(desc alpha-skill)"* && $f == *"$(desc beta-skill)"* ]] && pass "the first request to the model names both skills by their descriptions" || fail "the first request lacks a delivered skill's description"
grep -q 'DECOY-MARK' <<<"$f" && fail "the first request carries a decoy skill" || pass "the first request carries no decoy skill"
jq -e --argjson a "$ALWAYS" '(.skills - $a - (.repo_skills // []) | sort)==["alpha-skill","beta-skill"] and (.source|length>0) and (.env_names|index("'$KEYVAR'")) and (.secret_files==[])' $rcv >/dev/null && pass "received.json ($(jq -r .source $rcv)) names the two skills, the key's variable by name, no secret file" || fail "received.json: $(cat $rcv 2>/dev/null)"
grep -q . < <(secret_in "${!KEYVAR}" -l $rcv 2>/dev/null) && fail "received.json holds the key's value" || pass "received.json holds no value"
echo "   real model calls in this file: 0 (the fake provider)"
finish
