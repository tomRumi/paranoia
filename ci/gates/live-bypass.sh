#!/usr/bin/env bash
# Gate: CI code reaches the owner's (live) instance only through the helpers that ask ci/liveguard.sh (post and q in ci/prod/m3lib.sh; as, pgsu and bao_write in ci/box/boxlib-body.sh; the Playwright container).
# This gate refuses what goes round them, in any ci/ script: a raw write by curl to the live port or the tailnet address, a raw psql on the live database or its DSN, a raw `sudo -u ao_app`, a `podman exec` into the
# app's containers, a write to /etc/ao_app/app.env, and a run of ops/openbao/layout.sh (it writes the box vault). A line that calls a guard function is the helper itself and passes. A curl without a body to the live
# port (a read, healthz) passes. Cause it closes: M5.6 and M2.5 wrote the owner's config through helpers that did not ask; a script that does not use the helpers would do the same, unseen.
# Shown able to fail: it refuses samples of each rule and passes samples of the allowed forms before it looks at the tree.
set -euo pipefail; cd "$(dirname "$0")/../.."
GUARD='live_(http|sql|pgsu|as|vault)_ok'
# prep FILES... : "file:line:code" for each code line (a comment is cut off) that does not call a guard function
prep() { local f; for f in "$@"; do awk -v F="$f" -v G="$GUARD" '{ c=$0; sub(/^[[:space:]]*#.*$/,"",c); sub(/[[:space:]]+#[[:space:]].*$/,"",c); if (c ~ /[^[:space:]]/ && c !~ G) print F ":" NR ":" c }' "$f"; done; }
# rule NAME RE1 [RE2 ...] : the lines (from the prepared list on stdin) that match every regex
rule() { local name=$1 out; shift; out=$(cat); local re; for re in "$@"; do out=$(grep -E -- "$re" <<<"$out" || true); done; [ -z "$out" ] || { sed "s|^|live-bypass: $name: |" <<<"$out" | cut -c1-230; return 1; }; }
check() { # prepared list on stdin; prints each refusal; returns 1 when there is one
  local in rc=0; in=$(cat)
  rule "a raw write by curl to the live port or address" '(^|[^0-9.])(8310|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.[0-9]+\.[0-9]+)' 'curl' '(-d |-d@|--data|-F |--form|-T |--upload|-X *(POST|PUT|DELETE|PATCH)|\$PORTAL|\$BASEURL)' <<<"$in" || rc=1
  rule "a raw psql on the live database" 'psql' 'agent_orchestrator' <<<"$in" || rc=1
  rule "a raw psql with the live DSN" 'psql' 'app\.env' <<<"$in" || rc=1
  rule "a raw sudo as ao_app" '(:|[;&|(]) *sudo[^|;]* -u +ao_app' <<<"$in" || rc=1
  rule "a podman exec into the live containers" 'podman +exec' '(ao_app|ao-squid|ao-hms|ao-broker)' <<<"$in" || rc=1
  rule "a write to the live app.env" '(>>? *"?(/etc/ao_app/app\.env|\$\{?ENVF\}?)|(tee|sed -i|cp|mv|install)[^|;]*(/etc/ao_app/app\.env|\$\{?ENVF\}?))' <<<"$in" || rc=1
  rule "a run of ops/openbao/layout.sh" 'ops/openbao/layout\.sh' <<<"$in" || rc=1
  return $rc
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
cat > $T/bad.sh <<'S'
curl -s -d "x=1" http://100.64.0.9:8310/agents/architect/config
curl -s -X POST http://127.0.0.1:8310/cards
psql -h /var/run/postgresql -d agent_orchestrator -c "update ao.users set x=1"
sudo -u postgres psql "$(grep ^AO_DSN= /etc/ao_app/app.env | cut -d= -f2-)" -c x
sudo -u ao_app -H env AO_DSN=x /srv/ao_app/bin/ao seed
sudo -u ao_app podman exec ao-squid squid -k reconfigure
echo "AO_WALLS=1" >> /etc/ao_app/app.env
sed -i 's/a/b/' $ENVF
HERE=$SRC/ops/openbao bash $SRC/ops/openbao/layout.sh
S
cat > $T/good.sh <<'S'
curl -fsS http://127.0.0.1:8310/healthz | jq -r .revision
# curl -d x http://127.0.0.1:8310/cards (a comment)
q() { if [ -n "${M34_PSQL:-}" ]; then live_sql_ok "$1" || return 1; sudo -u postgres psql -d agent_orchestrator -qAt -c "$1"; fi; }
pgsu -d agent_orchestrator -c "select count(*) from ao.cards"
grep ^AO_DSN= /etc/ao_app/app.env | cut -d= -f2-
curl -s -d x http://127.0.0.1:18310/cards
psql -h $PGSOCK -U ao_ci -d ao_ci_x -c "select 1"
S
# The samples are read by their names inside $T, not by its path: mktemp's random name can hold 8310, and a rule sees the file:line prefix too.
nbad=$(cd "$T" && prep bad.sh | check 2>&1 | grep -c '^live-bypass:' || true); ngood=$(cd "$T" && prep good.sh | check 2>&1 | grep -c '^live-bypass:' || true)
[ "$nbad" -ge 9 ] && [ "$ngood" = 0 ] || { echo "live-bypass: the gate is broken (bad samples refused: $nbad of 9 or more, good samples refused: $ngood of 0)"; exit 1; }
# the tree: every shell script and browser script of ci/ (this gate and the guard itself excepted)
files=$(find ci -type f \( -name '*.sh' -o -name '*.js' \) -not -path 'ci/gates/live-bypass.sh' -not -path 'ci/liveguard.sh' -not -path 'ci/engine/*' -not -path 'ci/mockup/*' | sort)
out=$(prep $files | check 2>&1 || true)
if [ -n "$out" ]; then echo "$out"; echo "live-bypass: a script reaches the live instance without the helpers that ask ci/liveguard.sh (use post, q, as, pgsu, bao_write, or run it on a CI instance)"; exit 1; fi
echo "live-bypass ok"
