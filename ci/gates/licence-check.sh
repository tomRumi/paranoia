#!/usr/bin/env bash
# Fail on AGPL, SSPL or an unknown licence among vendored modules.
set -euo pipefail
cd "$(dirname "$0")/../.."
[ -f vendor/modules.txt ] || { echo "licence-check ok (no vendor)"; exit 0; }
rc=0
for m in $(awk '/^# /{print $2}' vendor/modules.txt | sort -u); do
  f=$(ls vendor/$m/LICENSE* vendor/$m/LICENCE* vendor/$m/COPYING* 2>/dev/null | head -1 || true)
  if [ -z "$f" ]; then echo "licence-check: $m has no licence file in vendor/"; rc=1; continue; fi
  if grep -qiE 'GNU AFFERO|Server Side Public License' "$f"; then echo "licence-check: $m is AGPL/SSPL"; rc=1; continue; fi
  if   grep -qE 'Permission is hereby granted, free of charge' "$f"; then k=MIT
  elif grep -qE 'Redistribution and use in source and binary forms' "$f"; then k=BSD
  elif grep -qE 'Apache License' "$f"; then k=Apache
  elif grep -qE 'Permission to use, copy, modify, and/or distribute' "$f"; then k=ISC
  elif grep -qE 'Mozilla Public License' "$f"; then k=MPL
  else echo "licence-check: $m has an unknown licence ($f)"; rc=1; continue; fi
  echo "  $m $k"
done
[ $rc = 0 ] && echo "licence-check ok"; exit $rc
