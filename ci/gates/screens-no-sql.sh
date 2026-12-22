#!/usr/bin/env bash
# Design v3 M3 §2.3: a screen that has moved to services reaches the database only through them. web/core imports pgx, so the import fence alone
# would let such a screen run SQL through it; this gate fails on pgx, a .DB selector, a string literal that starts with SQL, or a name in the ao schema, in those screens' Go files (tests included).
# Shown able to fail: the scan is first applied to planted samples that break the rule and one that does not.
set -euo pipefail; cd "$(dirname "$0")/../.."
SCREENS=(web/screens/integrations web/screens/environment)   # screens on services; add a screen here when it moves
FILES=(web/screens/setup/agents.go web/screens/setup/instructions.go web/screens/setup/projsettings.go web/screens/setup/connector.go web/screens/setup/buildlimits.go web/screens/setup/neverhosts.go web/screens/setup/configrepo.go web/screens/alerts/notifsave.go web/screens/chat/deputysave.go)   # files of a screen that is moving one object at a time (design v3 M5 and §5: agents, instructions, project settings, instance settings); add a file here when it is emptied of SQL
NOTEST=(web/screens/workflows)   # screens on services whose _test.go files still read and plant rows through the pool, as a browser test checks what a page wrote; their non-test files are held to the rule (design v3 M5)
# SQL is matched without regard to case but by its shape, so UI copy ("Select a provider", "Update Paranoia") passes: a string that opens with a
# statement word and goes on to a clause word (an UPDATE only by its SET: "Update from template" is a button), or any name in the schema every query uses (ao.<table>), which also catches a query built by
# concatenation or spread over a raw string's lines. The .DB selector is matched as written (a lowercase .db is a file name, not the pool).
RE_SQL='jackc/pgx|["`][[:space:]]*((select|insert|delete|with)\b[^"`]*\b(from|into|set|where|values|returning)|update\b[^"`]*\bset)\b|\bao\.[a-z_]+'
RE_DB='\.DB\b'
nocomment() { grep -vE '^[^:]*:[0-9]+:[[:space:]]*//' || true; }
scan() { { grep -HniE -- "$RE_SQL" "$@" 2>/dev/null || true; grep -HnE -- "$RE_DB" "$@" 2>/dev/null || true; } | nocomment; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
inT() { ( cd "$T" && "$@" ); }   # samples are read by name inside $T: the random temp path is no input of any rule (live-bypass, #124)
printf 'package x\nvar q = `SELECT 1 FROM settings`\n' > "$T/sql.go"
printf 'package x\nvar q = "select id from ao.cards"\n' > "$T/lower.go"
printf 'package x\nvar q = "update cards set x=1"\n' > "$T/noschema.go"
printf 'package x\nvar q = "FROM ao.history WHERE " + x\n' > "$T/concat.go"
printf 'package x\nvar q = `\n\t\tSELECT id\n\t\tFROM ao.history`\n' > "$T/multi.go"
printf 'package x\nimport "github.com/jackc/pgx/v5"\n' > "$T/pgx.go"
printf 'package x\nfunc f(d Deps) { d.Core.DB.Exec(nil, "") }\n' > "$T/db.go"
printf 'package x\n// SELECT in a comment, "SELECT FROM ao.x" in one too\nvar s = "Select a provider"\nvar u = "Update Paranoia"\nvar u2 = "Update from template"\nvar d = "Delete this project"\nvar w = "With a token"\nvar f = "state.db"\nvar t = svc.Credentials.List\n' > "$T/good.go"
for f in sql lower noschema concat multi pgx db; do [ -n "$(inT scan $f.go)" ] || { echo "screens-no-sql: the gate is broken (missed $f.go)"; exit 1; }; done
[ -z "$(inT scan good.go)" ] || { echo "screens-no-sql: the gate is broken (flags good.go)"; exit 1; }
files=(); for d in "${SCREENS[@]}"; do [ -d "$d" ] && while IFS= read -r f; do files+=("$f"); done < <(find "$d" -name '*.go'); done
missing=0; for f in "${FILES[@]}"; do if [ -f "$f" ]; then files+=("$f"); else echo "screens-no-sql: listed file $f does not exist (renamed or removed: update FILES)"; missing=1; fi; done
[ "$missing" = 0 ] || exit 1
for d in "${NOTEST[@]}"; do [ -d "$d" ] && while IFS= read -r f; do files+=("$f"); done < <(find "$d" -name '*.go' ! -name '*_test.go'); done
out=$([ ${#files[@]} -eq 0 ] || scan "${files[@]}")
if [ -n "$out" ]; then echo "$out"; echo "screens-no-sql: these screens and files reach the database through their services only"; exit 1; fi
echo "screens-no-sql ok"
