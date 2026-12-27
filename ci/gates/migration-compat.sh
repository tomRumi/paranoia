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
# A new file whose number is not above the highest of the base would be refused by a database that is there already (pkg/store checkGaps). Its lines name it by the file name: the update
# that gives it another number (ops/git/gitsync.sh renumber) follows that, and not a bare number.
# low <base-list> <here-list> <list the branch started from>: the new files of here-list whose number is not above the base's highest; one that takes the number of a file the branch removed is a rename
low() {
  awk 'FNR == 1 { i++ } { n = $0; sub(/.*\//, "", n); n += 0 }
    i == 1 { base[$0] = 1; if (n > top) top = n; next } i == 2 { here[$0] = 1; hn[$0] = n; next } { old[$0] = 1; on[$0] = n }
    END { for (f in old) if (!(f in here)) gone[on[f]] = 1
          for (f in here) if (!(f in base) && !(f in old) && hn[f] <= top && !(hn[f] in gone)) printf "  %s (the base holds %04d)\n", f, top }' "$@" | sort
}
files() { grep -E '^migrations/[0-9][^/]*\.sql$' || :; }
list() { git ls-tree --name-only "$1" migrations/ | files; }
[ -n "$(low <(echo migrations/0005_a.sql) <(printf 'migrations/0005_a.sql\nmigrations/0004_b.sql\n') <(:))" ] || { echo "migration-compat: its own sample of a number below the base's highest was not refused"; exit 1; }
[ -n "$(printf 'a.md\tsee 0771\n' | bash ops/git/gitsync.sh barenumbers 0771_a.sql)" ] && [ -z "$(printf 'a.go\tos.Chmod(f, 0771)\n' | bash ops/git/gitsync.sh barenumbers 0771_a.sql)" ] ||
  { echo "migration-compat: its own samples of a bare number and of a file mode were not judged as they must be"; exit 1; }
# MIGRATION_BASE (ci/card-check.sh): the commit of the base that the branch already holds, so that a card that waits for its CI is not refused for what the update will settle
ref=${MIGRATION_BASE:-}
if [ -z "$ref" ]; then for r in origin/next origin/main; do ! git rev-parse -q --verify "$r^{commit}" >/dev/null 2>&1 || { ref=$r; break; }; done; fi
[ -n "$ref" ] || echo "NOT RUN  migration-compat, the numbers already on next: no origin/next and no origin/main here"
handed="A card that is handed in already needs nothing: Paranoia gives the new number when it brings main into the branch."
dup=$( { ls migrations/[0-9]*.sql; [ -z "$ref" ] || git ls-tree --name-only "$ref" migrations/ | grep -E '^migrations/[0-9][^/]*\.sql$'; } | clashes )
[ -z "$dup" ] || { printf 'migration-compat: two migrations share a number (in this tree, or here and on %s); renumber the later branch'"'"'s file above the highest number. %s\n%s\n' "${ref:-this tree}" "$handed" "$dup"; exit 1; }
if [ -n "$ref" ]; then
  from=$(git merge-base HEAD "$ref" 2>/dev/null) || from=$ref
  here=$(ls migrations/[0-9]*.sql)
  late=$(low <(list "$ref") <(echo "$here") <(list "$from"))
  [ -z "$late" ] || { printf 'migration-compat: a new migration must have a number above the highest on %s: a database that ran that one refuses a lower file. Renumber it above. %s\n%s\n' "$ref" "$handed" "$late"; exit 1; }
  new=$(comm -23 <(sort <<<"$here") <(cat <(list "$ref") <(list "$from") | sort -u) | sed 's|.*/||')
  if [ -n "$new" ] && [ "${MIGRATION_SETTLED:-}" != 1 ]; then   # ci/merge-gates.sh: on the pull request to main no number changes any more
    bare=$( { git -c core.quotePath=false diff --no-color --no-ext-diff --no-textconv --no-renames --no-prefix -U0 "$from" -- |
          awk '/^diff /{h=1} h && /^\+\+\+ /{p=substr($0,5); sub(/\t$/,"",p); next} /^@@/{h=0; next} !h && /^\+/{print p "\t" substr($0,2)}'
        git -c core.quotePath=false ls-files --others --exclude-standard | while IFS= read -r f; do grep -I '' -- "$f" | P="$f" awk '{print ENVIRON["P"] "\t" $0}' || :; done
      } | bash ops/git/gitsync.sh barenumbers $new)
    [ -z "$bare" ] || { printf 'migration-compat: these lines name a new migration by its bare number. Use the file'"'"'s name (with or without .sql), "migration NNNN" or "version=NNN": the update that gives it another number follows only those:\n%s\n' "$(head -n 20 <<<"$bare" | cut -c1-160)"; exit 1; }
  fi
fi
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
