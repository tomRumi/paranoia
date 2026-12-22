#!/usr/bin/env bash
# Outside effects are never reported ok without looking at the outside system (owner, 2026-11-10: M6.3's restore left every static file of the site unreadable while the proof, the connector,
# the engine and the orchestrator all said ok). The look is one generic verb of the connector contract, `health` (design 4.6, pkg/connector/guard.go): the product asks it before and after every
# change and compares; it knows no outside system. So the gate asks two things of any writer, in no project's vocabulary:
#   - a connector that offers restore or publish must implement `health` (it names the verb and answers it); the product's guard refuses one that does not, this catches it at CI time;
#   - a proof or item script that runs a destructive connector verb or a snapshot/restore/publish must ask `health` at least twice, before and after (>= 2 call lines; a definition is not a call).
# Shown able to fail: the scan is first applied to a sample tree holding a writer without the verb or the calls (it must be flagged) and one with them (it must pass).
set -euo pipefail; cd "$(dirname "$0")/../.."
CALL='\b(site_health|site_works|sitehealth|health|health_bad)\(|ao sitehealth|\$\{?[A-Z_]*SITEHEALTH'
WRITER='AO_CONTRACT_DESTRUCTIVE(=|"?[=:,] *"?)1|reset\("(restore|snapshot|publish)|reset(\.sh)?"? +(restore|snapshot|publish)'
scan() { # <root> : prints one line per writer that lacks the call
  local root=$1 f n
  # connectors: executables named connector that implement restore or publish
  while IFS= read -r f; do
    grep -qE '"(restore|publish)"|== *.(restore|publish).' "$f" 2>/dev/null || continue
    grep -qE '"health"|== *.health.' "$f" && grep -qE 'verb *== *.health.|case "health"|"health" *\)|health\) *[(\n]' "$f" 2>/dev/null || echo "$f: connector offers restore/publish and does not implement the health verb (design 4.6)"
  done < <(find "$root/seed" -type f \( -path '*/connector/connector' -o -path '*/connectors/*/connector' \) 2>/dev/null)
  # proofs and item scripts that write
  while IFS= read -r f; do
    n=$(grep -vE '^[[:space:]]*(def |func |#)' "$f" | grep -cE "$CALL" || true)
    [ "$n" -ge 2 ] || echo "$f: runs a destructive verb or snapshot/restore/publish and calls the site-health check $n time(s) (needs before and after)"
  done < <(grep -rlE "$WRITER" "$root/seed" "$root/ci/features" "$root/ci/box" "$root/ci/real" "$root/ops" 2>/dev/null | grep -vE '/(evidence|memory|skills)/|outside-effects\.sh$|test-site-health\.py$|reset\.sh$|/connector$' || true)
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bad/seed/projects/x/connector" "$T/good/seed/projects/x/connector"
cat > "$T/bad/seed/projects/x/connector/connector" <<'S'
#!/usr/bin/env python3
VERBS = ["manifest", "restore", "publish"]
if verb == "publish": do_publish()
S
cat > "$T/bad/seed/projects/x/proof.py" <<'S'
env = dict(os.environ, AO_CONTRACT_DESTRUCTIVE="1")
r = reset("restore", point)
S
sed 's/"publish"\]/"publish", "health"]/; s/^if verb == "publish": do_publish()$/if verb == "health": print(health())\nif verb == "publish": do_publish()/' "$T/bad/seed/projects/x/connector/connector" > "$T/good/seed/projects/x/connector/connector"
printf 'h0 = health()\nenv = dict(os.environ, AO_CONTRACT_DESTRUCTIVE="1")\nh1 = health()\n' > "$T/good/seed/projects/x/proof.py"
[ "$(scan "$T/bad" | wc -l | tr -d ' ')" = 2 ] || { echo "outside-effects: the scan did not flag the sample writers without the call:"; scan "$T/bad"; exit 1; }
[ -z "$(scan "$T/good")" ] || { echo "outside-effects: the scan flagged a sample writer that has the call:"; scan "$T/good"; exit 1; }
out=$(scan "$PWD"); [ -z "$out" ] || { echo "outside-effects: a writer to an outside system has no site-health check before and after:"; echo "$out"; exit 1; }
echo "outside-effects ok ($(find seed -type f \( -path '*/connector/connector' -o -path '*/connectors/*/connector' \) | wc -l | tr -d ' ') connector(s) and the writing proofs checked)"
