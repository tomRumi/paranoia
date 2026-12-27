#!/usr/bin/env bash
# A script a CI step runs by its path (expect_ok / expect_fail "<name>" <path> ..., ci/lib.sh; a suite script of ci/features.yaml, which ci/features/run.sh runs by path) must be executable in git (mode 100755): run by path, a file without its exec bit
# is "Permission denied", exit 126, on the CI checkout. Found 2026-12-16: ci/wall/squid-refresh.sh was added 100644 and passed every run that started it with `bash`, then went
# red in the broker suite, which runs it by path as ao_ci. Reads the index (git ls-files -s), so a local chmod that was never committed does not count. Shown able to fail on a sample.
set -euo pipefail; cd "$(dirname "$0")/../.."
# bad <index listing> <files...>: each repo path a step runs by path whose index mode is not 100755
bad() { local idx=$1; shift
  { grep -hoE 'expect_(ok|fail) +"[^"]*" +[^ ;|&)"]+' "$@" | sed -E 's/.*" +//'; sed -nE 's/^ +- (ci\/features\/[^ ]+\.sh)( .*)?$/\1/p' ci/features.yaml; } | sort -u | while read -r p; do
    m=$(awk -v p="$p" '$4 == p {print $1}' <<<"$idx"); [ -z "$m" ] || [ "$m" = 100755 ] || echo "$p (mode $m)"; done; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
printf 'expect_ok "a step" ci/x.sh --flag\nexpect_fail "b" ci/y.sh\nexpect_ok "c" bin/ao version\n' > "$T/s.sh"
got=$(bad "$(printf '100644 0 0\tci/x.sh\n100755 0 0\tci/y.sh\n' | tr '\t' ' ')" "$T/s.sh")
[ "$got" = "ci/x.sh (mode 100644)" ] || { echo "run-by-path: the gate is broken on its sample: '$got'"; exit 1; }
out=$(bad "$(git ls-files -s | tr '\t' ' ')" $(git ls-files 'ci/*.sh' 'ops/*.sh'))
[ -z "$out" ] || { echo "$out"; echo "run-by-path: a CI step runs these by path, and they are not executable in git: git update-index --chmod=+x <file>"; exit 1; }
echo "run-by-path ok"
