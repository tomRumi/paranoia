#!/usr/bin/env bash
# Vendored frontend files must match the pinned sha256 list (web/static/SHA256SUMS). No npm at build or run.
set -euo pipefail
cd "$(dirname "$0")/../../web/static"
sha256sum -c SHA256SUMS --quiet && echo "static-sha ok ($(wc -l < SHA256SUMS) files)"
