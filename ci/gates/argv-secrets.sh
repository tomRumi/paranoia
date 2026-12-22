#!/usr/bin/env bash
# No secret on any process's argv (review F9). `ps` shows every argument to every user on the box, so a secret-id, token, key or password passed as an argument is
# exposed for as long as the command runs. Scripts must hand a secret over by stdin, an environment variable or a file descriptor (jq --rawfile <(...), curl -H @<(...),
# bao write ... -, secret_in). This gate rejects the argument shapes that carry one. The box runs a live sampler as well (ci/box/M0.4.sh, section 8).
# It proves it can fail: each rule is first shown to flag a sample line and to leave a safe line alone.
set -euo pipefail; cd "$(dirname "$0")/../.."
RULES=(
  'secret[_-]id=["$]'                                              # bao write auth/approle/login secret_id="..."
  '(password|passwd|api_key|oauth_token|client_secret)=["$]'        # key=value arguments of bao write/kv put, curl --data, psql
  'grep +(-[a-zA-Z]+ +)*-[a-zA-Z]*F[a-zA-Z]* +"?\$'                 # grep -F "$value": use secret_in (the pattern travels as a descriptor)
  '(--arg|--argjson) +[a-zA-Z_]*(pass|pw|secret|token|key|cred)[a-zA-Z_]* +"?\$'   # jq --arg token "$t": use --rawfile
  '-H +["'"'"']?X-Vault-Token'                                      # curl -H "X-Vault-Token: ...": use -H @<(printf ...)
)
scan() { # files... : prints file:line:text of every offending line (comment lines are skipped)
  local f re
  for f in "$@"; do for re in "${RULES[@]}"; do grep -nE -e "$re" "$f" 2>/dev/null | grep -vE '^[0-9]+:[[:space:]]*#' | sed "s|^|$f:|" || true; done; done
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
inT() { ( cd "$T" && "$@" ); }   # samples are read by name inside $T: the random temp path is no input of any rule (live-bypass, #124)
cat > "$T/bad.sh" <<'BAD'
bao write -field=token auth/approle/login role_id="$r" secret_id="$s"
bao write auth/userpass/users/x password="$p"
grep -qF "$value" /var/log/x
jq -n --arg token "$t" '{t:$token}'
curl -H "X-Vault-Token: $t" http://127.0.0.1:8200/v1/x
BAD
cat > "$T/good.sh" <<'GOOD'
# secret_id="$s" in a comment is not a command
jq -Rn --rawfile s /root/openbao/admin-secret-id '{secret_id:$s}' | bao write -field=token auth/approle/login -
secret_in "$value" -q /var/log/x
grep -F -f <(printf '%s\n' "$value") /var/log/x
jq -n --rawfile t <(printf %s "$t") '{t:$t}'
curl -H @<(printf 'X-Vault-Token: %s' "$t") http://127.0.0.1:8200/v1/x
GOOD
bad=$(inT scan bad.sh | wc -l | tr -d ' '); good=$(inT scan good.sh | wc -l | tr -d ' ')
[ "$bad" -ge 5 ] && [ "$good" = 0 ] || { echo "argv-secrets: the gate is broken (flagged $bad of 5 bad samples, $good safe samples)"; inT scan bad.sh good.sh; exit 1; }
files=$(find ci ops harness cmd -type f \( -name '*.sh' -o -path 'harness/*/run' \) ! -path 'ci/gates/argv-secrets.sh' ! -path '*/node_modules/*' 2>/dev/null | sort)
out=$(scan $files)
if [ -n "$out" ]; then echo "$out"; echo "argv-secrets: a secret would be on an argv in the lines above"; exit 1; fi
echo "argv-secrets ok ($(echo "$files" | wc -l) scripts, ${#RULES[@]} rules, each shown to flag a bad sample)"
