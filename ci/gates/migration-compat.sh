#!/usr/bin/env bash
# LLD 5.2 (W6): every migration file from 0720 on says whether the binary before it can read the schema it leaves: a line `-- compat: additive` (only new nullable or defaulted
# columns, tables and indexes; nothing dropped, renamed or retyped) or `-- compat: breaking`. The runner records it (pkg/store Migrate); a binary runs on a database ahead of it
# only by additive migrations, so ops/deploy.sh rolls back the binaries alone after an additive release and leaves a breaking one to the owner (the pre-deploy backup).
# The files below 0720 are history and count as breaking; they are not relabelled.
set -euo pipefail; cd "$(dirname "$0")/../.."
UNDO=750   # from here on the undo notes also take the version row away: without it a later upgrade would skip the step (2026-12-24: 0756, 0757 and 0758 lacked it)
FIRST=720   # the first number the rule holds: the rule came with 0720; main's 0711-0715 are below it
# Two migrations with one number: the runner takes the number as the version, so the second one would never run (or run in an order nobody chose). Two branches that each took the next free number meet
# here: the files of this tree are read together with those already on next (origin/next; in a clone whose base is next under another name, origin/main), so a card learns it before its merge.
clashes() { sort -u | awk '{ n=$0; sub(/.*\//,"",n); n+=0; if (n in f) print "  " f[n] " and " $0; else f[n]=$0 }'; }
[ -n "$(printf 'migrations/0001_a.sql\nmigrations/0001_b.sql\n' | clashes)" ] || { echo "migration-compat: its own sample of two migrations with one number was not refused"; exit 1; }
ref=; for r in origin/next origin/main; do ! git rev-parse -q --verify "$r^{commit}" >/dev/null 2>&1 || { ref=$r; break; }; done
[ -n "$ref" ] || echo "NOT RUN  migration-compat, the numbers already on next: no origin/next and no origin/main here"
dup=$( { ls migrations/[0-9]*.sql; [ -z "$ref" ] || git ls-tree --name-only "$ref" migrations/ | grep -E '^migrations/[0-9][^/]*\.sql$'; } | clashes )
[ -z "$dup" ] || { printf 'migration-compat: two migrations share a number (in this tree, or here and on %s); renumber the later branch'"'"'s file to the next free number:\n%s\n' "${ref:-this tree}" "$dup"; exit 1; }
bad=""
for f in migrations/[0-9]*.sql; do
  v=$(basename "$f"); v=$((10#${v%%_*}))
  [ "$v" -ge $FIRST ] || continue
  n=$(grep -cxE -- '-- compat: (additive|breaking)' "$f" || true)
  [ "$n" = 1 ] || bad+="  $f: $n lines '-- compat: additive' or '-- compat: breaking' (want exactly one)"$'\n'
  [ "$v" -lt $UNDO ] || grep -qE "^-- down: DELETE FROM (ao\.)?schema_version WHERE version=$v;" "$f" || bad+="  $f: no line '-- down: DELETE FROM ao.schema_version WHERE version=$v;'"$'\n'
done
[ -z "$bad" ] || { printf 'migration-compat: a migration from %04d on must say once whether the binary before it can read its schema, and how it is undone:\n%s' $FIRST "$bad"; exit 1; }
echo "migration-compat ok"
