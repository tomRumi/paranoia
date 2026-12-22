#!/usr/bin/env bash
# The feature map holds (ci/features.yaml): every tracked path belongs to exactly one of the 13 features, every entry names a file, no entry is listed twice, every suite script is listed once and exists.
# Nothing else is mechanical: whether a feature's tests still match its behaviour is the reviewer's call.
set -euo pipefail; cd "$(dirname "$0")/../.."
python3 -I ci/features/features.py check
