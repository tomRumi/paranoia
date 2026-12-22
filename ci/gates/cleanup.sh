#!/usr/bin/env bash
# ci/cleanup_test.sh as a gate: ci/cleanup.sh deletes trees, so what it keeps (work/gt, v2-pins, a tree in use, a recently changed tree) is proved on a stand-in tree.
set -euo pipefail; exec "$(dirname "$0")/../cleanup_test.sh"
