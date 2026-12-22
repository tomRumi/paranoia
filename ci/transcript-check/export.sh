#!/usr/bin/env bash
# export.sh <psql-args...> -- <run id>: write one run's stored transcript as "kind<TAB>text" lines (the collected log, ao.log_lines) for check.sh. psql arguments come before `--`.
set -euo pipefail
args=(); while [ "$1" != -- ]; do args+=("$1"); shift; done; shift; run=${1:?run id}
psql "${args[@]}" -qAt -F $'\t' -c "select case kind when 'tool' then 'tool' else kind end, replace(replace(text, E'\\n', ' '), E'\\t', ' ') from ao.log_lines where run_id=$run order by seq"
