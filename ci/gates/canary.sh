#!/usr/bin/env bash
# No secret-looking value or test canary in the repo or in saved CI output.
set -euo pipefail
cd "$(dirname "$0")/../.."
roots=(.); [ -d /srv/ao_ci/data/out ] && roots+=(/srv/ao_ci/data/out)
if grep -rIEn -f ci/canary-patterns.txt "${roots[@]}" --exclude-dir=vendor --exclude-dir=.git --exclude-dir=bin --exclude=canary-patterns.txt --exclude=canary.sh --exclude='*.canary'; then
  echo "canary: secret-like value found above"; exit 1
fi
echo "canary ok"
