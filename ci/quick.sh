#!/usr/bin/env bash
# ci/quick.sh : the gates of ci/gates/ that take seconds, several at a time, for whoever is about to hand in or push a change: an agent in the project's container, or a person. About a minute.
# It is no replacement for the merge gates: the slow gates (SLOW) and the suites run on the pull request to main (ci/merge-gates.sh). What this place cannot run is known BEFORE a gate starts (away)
# and is said as NOT RUN; a gate that started and did not end ok is red, whatever it printed.
# usage: ci/quick.sh [GATE...]     without names: every quick gate. Exit 1 when one is red.
set -uo pipefail; cd "$(dirname "$0")/.."
SLOW=" merge-gates-selftest scratch-repo-env observed-step7 tracked-files version-fits "   # version-fits is no slow one: it judges the pull request to main, never one card
O=$(mktemp -d); trap 'rm -rf "$O"' EXIT; export O
away() { # GATE : why it cannot run here; nothing when it can
  case $1 in
    cleanup|connector-source|item-comments) command -v podman >/dev/null || echo "needs podman, or the programs of the CI box" ;;
    secrets|secrets-selftest) [ -n "${GITLEAKS:-}" ] || [ -x /usr/local/lib/paranoia/gitleaks ] || echo "needs gitleaks (not at /usr/local/lib/paranoia/gitleaks, and GITLEAKS is not set)" ;;
    owner-words|install-one-url) command -v node >/dev/null || echo "needs node" ;;
    harness-proof-matches) [ -x bin/ao ] || echo "needs bin/ao (ci/checks.sh builds it before the gates)" ;;
    journeys-selftest) ( . ops/pins.txt; podman image exists "$PW_IMAGE_REF" ) >/dev/null 2>&1 || echo "needs podman with the pinned Playwright image" ;;
  esac; }
gofmt_all() { local f; command -v gofmt >/dev/null || { echo "gofmt is not on the PATH"; return 1; }; f=$(git ls-files -z -- '*.go' ':!vendor/' | xargs -0 gofmt -l); [ -z "$f" ] || { echo "not formatted (gofmt -w):"; echo "$f"; return 1; }; }
one() { # GATE : its output in $O/GATE, its verdict in $O/GATE.v
  local g=$1 rc=0 why; why=$(away "$g"); [ -z "$why" ] || { echo "NOT RUN  $g: $why" >"$O/$g.v"; return; }
  if [ "$g" = gofmt ]; then gofmt_all >"$O/$g" 2>&1 || rc=$?; else timeout 300 bash "ci/gates/$g.sh" >"$O/$g" 2>&1 || rc=$?; fi
  [ $rc != 124 ] || echo "not done in 300 s" >>"$O/$g"
  if [ $rc = 0 ]; then echo ok >"$O/$g.v"; else { echo "RED      $g"; if [ "$g" = secrets ]; then head -n 8 "$O/$g"; else tail -n 6 "$O/$g"; fi | sed 's/^/           /'; } >"$O/$g.v"; fi; }
export -f one away gofmt_all
if [ $# -gt 0 ]; then printf '%s\n' "$@"; else echo gofmt; for f in ci/gates/*.sh; do g=$(basename "$f" .sh); case "$SLOW" in *" $g "*) ;; *) echo "$g" ;; esac; done; fi | xargs -P "${QUICK_JOBS:-3}" -I{} bash -c 'one {}'
cat "$O"/*.v | grep -v '^ok$' || true
grep -h '^secrets ok' "$O/secrets" 2>/dev/null || true   # the one gate whose pass is shown: a green log must show that the scan ran
n=$(grep -lx ok "$O"/*.v | wc -l); r=$(grep -l '^RED' "$O"/*.v | wc -l); echo "quick gates: $n ok, $r red, $(grep -l '^NOT RUN' "$O"/*.v | wc -l) not run here; on the pull request to main:$SLOW"
[ "$r" = 0 ]
