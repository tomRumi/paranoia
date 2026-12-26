#!/usr/bin/env bash
# T-GENERIC: no project, site, WordPress or stack names anywhere in Paranoia. The owner's project, its site and its connector live in the owner's config (owner-config, R3), so there is no
# exemption: seed/ and ci/mockup/ are generic like the rest.
set -euo pipefail
cd "$(dirname "$0")/.."
if grep -rIiE -f ci/generic-names.txt . --exclude-dir=vendor --exclude-dir=.git --exclude-dir=bin --exclude=generic-names.txt --exclude=generic-names.sh --exclude=REVISION -n; then
  echo "generic-names: the names above belong in the owner's config (owner-config), not in Paranoia"; exit 1
fi
echo "generic-names ok"
