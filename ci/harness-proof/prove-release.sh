#!/usr/bin/env bash
# ci/harness-proof/prove-release.sh <trees dir> [name...] : the harness contract suites on a release's staged trees (v3 M3 §4.6), as the CI user, and their proofs as PROOFS.json on stdout
# (the suites' own lines go to stderr). <trees dir> is harness-trees/ as ops/release-build.sh stages it (<name>/<version>/, modes normalised); the names default to every harness in it.
# Each tree is proven by its own suite, read-only, on exactly those bytes:
#   fake          ci/harness-contract/run.sh <tree>            podman, the pinned alpine, --network none; no stack, no lock (its container is named for its process)
#   pi, claude    ci/harness-contract/real.sh pi|claude        against the fake provider (no model, no cost), with PROVE_TREES=<trees dir>; it needs the CI stack's net, images, squid
#                                                               and fake parts UP (ci/stack need: this script never creates or recreates a shared container) and takes fake.lock itself
# A proof is written only for a suite that ended "ITEM RESULT: ALL PASS" with exit 0; any other end stops this script (exit 1) with no output, so a release is never built on a half proof.
# Entry: {name, version, tree_sha256, suite, suite_sha256, result, commit, release, ran_at, always}. always (pi, claude) is the skills the harness lists with nothing delivered,
# measured by the suite (ci/harness-contract/skills.sh, PROVE_ALWAYS_OUT); the run page takes it out of what a run reports (design v3 M4 §6.2). suite_sha256 covers every file of the suite. tree_sha256 is `bin/ao harness hash` (pkg/seed TreeSHA256, what `ao harness install` computes)
# of this script's tree (ops/release-build.sh hands over a copy of the release: its ci/, ops/, harness/, pkg/, bin/, REVISION, RELEASE_VERSION).
# Run by: ops/release-build.sh --prove (through HARNESS_PROVER, by default `sudo -n -u ao_ci -H`). On the box the stack is up while the CI runs; for pi and claude this is the one step
# the box's CI performs at release time (its run brings the stack up under the CI lock, then runs this script).
# PROVE_STACK_UP=1: the caller holds the CI lock for this script (ops/autodeploy.sh, the box's own release: its prover is `flock -o` on the CI user's lock), so this script is that run's
# owner: before the first pi or claude suite it brings the parts up on this release's inputs, through the stack's one owner (ci/stack up), from the CI user's own copy of this
# release's ci/ and ops/ (PROVE_STACK_COPY, default /srv/ao_ci/data/release-stack, replaced in place): the fake provider mounts its code from there, so the stack outlives the hand-off.
set -euo pipefail; cd "$(dirname "$0")/../.."
[ "$(id -u)" != 0 ] || { echo "prove-release: runs as the CI user (it owns the test stack and /srv/ao_ci/data), not root" >&2; exit 2; }
T=$(cd "${1:?usage: prove-release.sh <trees dir> [name...]}" && pwd); shift
[ -x bin/ao ] || { echo "prove-release: bin/ao is missing in $PWD (the release's own binary hashes the trees)" >&2; exit 2; }
names=("$@"); [ ${#names[@]} -gt 0 ] || mapfile -t names < <(cd "$T" && find . -mindepth 1 -maxdepth 1 -type d -printf '%P\n' | LC_ALL=C sort)
commit=$(cat REVISION 2>/dev/null || echo unknown); release=$(cat RELEASE_VERSION 2>/dev/null || echo unknown)
log=$(mktemp); always=$(mktemp); trap 'rm -f "$log" "$always"' EXIT
out=()
for n in "${names[@]}"; do
  mapfile -t vs < <(cd "$T" && find "$n" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' 2>/dev/null | LC_ALL=C sort)
  [ ${#vs[@]} = 1 ] || { echo "prove-release: $T/$n must hold exactly one version, it holds ${#vs[@]}" >&2; exit 1; }
  d=$T/$n/${vs[0]}
  case $n in
    fake) suite=ci/harness-contract/run.sh; cmd=(bash ci/harness-contract/run.sh "$d");;
    pi|claude) suite="ci/harness-contract/real.sh $n"; cmd=(env PROVE_TREES="$T" PROVE_ALWAYS_OUT="$always" bash ci/harness-contract/real.sh "$n")
      if [ "${PROVE_STACK_UP:-}" = 1 ]; then S=${PROVE_STACK_COPY:-/srv/ao_ci/data/release-stack}; mkdir -p "$S"
        { rsync -a --delete ci ops "$S/" && (cd "$S" && ci/stack up net images squid fake); } >&2 || { echo "prove-release: the CI stack (net, images, squid, fake) did not come up on this release's inputs" >&2; exit 1; }
        PROVE_STACK_UP=; fi
      ci/stack need net images squid fake >&2 || { echo "prove-release: $n needs the CI stack (net, images, squid, fake) up: the box's CI brings the stack up under its lock and runs this script then" >&2; exit 1; };;
    *) echo "prove-release: no contract suite for a harness named $n" >&2; exit 1;;
  esac
  echo '[]' > "$always"; files=(${suite%% *}); [ "$n" = fake ] || files+=(ci/harness-contract/skills.sh)
  before=$(bin/ao harness hash "$d")
  echo "prove-release: $n ${vs[0]} (tree ${before:0:12}): ${cmd[*]}" >&2
  rc=0; "${cmd[@]}" > "$log" 2>&1 || rc=$?; sed "s/^/  $n: /" "$log" >&2
  [ $rc = 0 ] && grep -qx 'ITEM RESULT: ALL PASS' < <(tail -n 1 "$log") || { echo "prove-release: $n did NOT pass (exit $rc): no proof, no release" >&2; exit 1; }
  after=$(bin/ao harness hash "$d")
  [ "$after" = "$before" ] || { echo "prove-release: the $n tree changed while its suite ran ($before -> $after): no proof" >&2; exit 1; }
  out+=("$(jq -nc --arg n "$n" --arg v "${vs[0]}" --arg t "$after" --arg s "$suite" --arg ss "$(cat "${files[@]}" | sha256sum | cut -d' ' -f1)" \
    --arg c "$commit" --arg r "$release" --arg at "$(date -u +%FT%TZ)" --slurpfile al "$always" \
    '{name:$n, version:$v, tree_sha256:$t, suite:$s, suite_sha256:$ss, result:"ALL PASS", commit:$c, release:$r, ran_at:$at, always:$al[0]}')")
done
printf '%s\n' "${out[@]}" | jq -s .
