#!/usr/bin/env bash
# ci/gates/harness-proof-matches.sh <trees dir> <ao binary> [all|none|name...] : the release's harness proofs hold (v3 M3 §4.6). <trees dir> is a release's harness-trees/
# (<name>/<version>/ and PROOFS.json); every tree's hash is recomputed with the release's own binary (`ao harness hash`, pkg/seed TreeSHA256: what `ao harness install` will compute on
# the target). It fails when a proof did not pass, when a proof names a tree the release does not carry or other bytes than the tree has, and when a harness that must be proven has no
# proof of exactly its bytes. Which must: all (the default, ops/release-build.sh --prove), none (a release built without --prove: its trees ship unproven), or the names given.
# Run by ops/release-build.sh before the tarball is made. With no arguments (ci/checks.sh, which runs every gate after building bin/) it proves itself on the fake harness of this tree:
# its proof passes, and the same tree with ONE mode bit changed fails.
set -euo pipefail; cd "$(dirname "$0")/../.."
check() { # dir ao [all|none|names...] : prints the problems, exit 1 when there are any
  local D=$1 AO=$2 bad="" n v d sha want; shift 2; local req=("${@:-all}")
  [ -f "$D/PROOFS.json" ] && jq -e 'type == "array"' "$D/PROOFS.json" >/dev/null 2>&1 || { echo "harness-proof-matches: $D/PROOFS.json is missing or not a JSON list"; return 1; }
  local -A tree=()
  for d in "$D"/*/*/; do d=${d%/}; [ -d "$d" ] || continue; v=${d##*/}; n=${d%/*}; n=${n##*/}; tree[$n/$v]=$("$AO" harness hash "$d"); done
  while IFS=$'\t' read -r n v sha res; do
    [ "$res" = "ALL PASS" ] || bad+="  the proof of $n $v says '$res', not ALL PASS"$'\n'
    if [ -z "${tree[$n/$v]:-}" ]; then bad+="  a proof names $n $v, which this release does not carry"$'\n'
    elif [ "${tree[$n/$v]}" != "$sha" ]; then bad+="  $n $v: the proof is of tree $sha, the tree in the release is ${tree[$n/$v]} (a changed byte or mode)"$'\n'; fi
  done < <(jq -r '.[] | [.name, .version, .tree_sha256, .result] | @tsv' "$D/PROOFS.json")
  for k in "${!tree[@]}"; do
    n=${k%%/*}; want=0
    case " ${req[*]} " in *" all "*|*" $n "*) want=1;; esac
    [ $want = 1 ] || continue
    jq -e --arg n "$n" --arg v "${k#*/}" --arg t "${tree[$k]}" 'any(.[]; .name==$n and .version==$v and .tree_sha256==$t and .result=="ALL PASS")' "$D/PROOFS.json" >/dev/null \
      || bad+="  $k (tree ${tree[$k]:0:12}) has no proof of exactly its bytes"$'\n'
  done
  for n in "${req[@]}"; do case $n in all|none) ;; *) compgen -G "$D/$n/*/" >/dev/null || bad+="  $n must be proven, and the release carries no $n tree"$'\n';; esac; done
  [ -z "$bad" ] || { printf 'harness-proof-matches: FAILED for %s:\n%s' "$D" "$bad"; return 1; }
  echo "harness-proof-matches ok: ${#tree[@]} tree(s), $(jq length "$D/PROOFS.json") proof(s) in $D"
}
if [ $# -ge 2 ]; then check "$@"; exit; fi
[ $# = 0 ] || { echo "usage: ci/gates/harness-proof-matches.sh <trees dir> <ao binary> [all|none|name...]" >&2; exit 2; }
AO=$PWD/bin/ao; [ -x "$AO" ] || { echo "harness-proof-matches: bin/ao is not built (ci/checks.sh builds it before the gates)"; exit 1; }
S=$(mktemp -d); trap 'rm -rf "$S"' EXIT
mkdir -p "$S/fake/1"; install -m 0755 harness/fake/run "$S/fake/1/run"; printf '{"name":"fake","version":"1","auth":["none"]}\n' > "$S/fake/1/manifest.json"; chmod 0644 "$S/fake/1/manifest.json"
jq -n --arg t "$("$AO" harness hash "$S/fake/1")" '[{name:"fake", version:"1", tree_sha256:$t, suite:"ci/harness-contract/run.sh", result:"ALL PASS"}]' > "$S/PROOFS.json"
check "$S" "$AO" >/dev/null || { echo "harness-proof-matches: the gate refuses a correctly proven tree"; check "$S" "$AO"; exit 1; }
chmod 0775 "$S/fake/1/run"
! check "$S" "$AO" >/dev/null || { echo "harness-proof-matches: the gate passed a tree with one mode bit changed"; exit 1; }
echo "harness-proof-matches ok (self-proof: a proven tree passes, one mode bit changed fails)"
