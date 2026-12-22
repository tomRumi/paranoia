#!/usr/bin/env bash
# No Bootstrap grid in a web template: app.css defines its own .row (flex, no wrap) and .col (flex column), which collide with Bootstrap's grid (.row with g-*, .col-N and .col-sm|md|lg|xl|xxl(-N)), so a card
# or a form built on the grid crushes at 390 px and at 1440 px. Lay a page out with d-flex / flex-column / flex-lg-row / gap-* utilities, or app.css's own .row and .col.
set -euo pipefail
cd "$(dirname "$0")/../.."
bad=$(grep -rnP --include='*.html' 'class="(?=[^"]*\brow\b)(?=[^"]*\bg[xy]?-[0-5]\b)[^"]*"|class="[^"]*\bcol-(?:auto|\d+|(?:sm|md|lg|xl|xxl)(?:-(?:auto|\d+))?)\b' web 2>/dev/null || true)
if [ -n "$bad" ]; then
  echo "$bad"
  echo "no-bootstrap-grid: the lines above use Bootstrap grid classes; app.css's .row and .col are not the grid (flex, no wrap): use d-flex, flex-column, flex-lg-row and gap-* utilities"
  exit 1
fi
echo "no-bootstrap-grid ok"
