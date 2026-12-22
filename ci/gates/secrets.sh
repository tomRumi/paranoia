#!/usr/bin/env bash
# Gate: no secret in the change. gitleaks (pinned: GITLEAKS_VERSION in ops/pins.txt; a dev box gets it from ops/box.sh at /usr/local/lib/paranoia/gitleaks, or GITLEAKS names another
# binary of that version) with its default rules and this tree's allowlist (ci/gates/secrets.toml) scans
#   - the commits of the change: MERGE_GATES_BASE..HEAD (the merge gates set it), else the merge base with origin/main or forgejo/main when one is there;
#   - the working tree as it would be committed: the tracked files and the untracked ones git does not ignore (the pre-push hook runs every ci/gates/*.sh).
# Forgejo has no secret scanning of its own; its only native hook is a server-side git hook, which is off (DISABLE_GIT_HOOKS) because it runs code on the host.
# A finding prints its file, line and rule, never the value (--redact). No download here: a missing or other gitleaks is red, in words.
# Shown able to fail: a planted token (built at run time, so this file holds none) must be found, and a clean file must pass, before the tree is read.
set -euo pipefail; cd "$(dirname "$0")/../.."
. ops/pins.txt
GL=${GITLEAKS:-/usr/local/lib/paranoia/gitleaks}; CFG=$PWD/ci/gates/secrets.toml
have=$("$GL" version 2>/dev/null || true)
[ "$have" = "$GITLEAKS_VERSION" ] || { echo "secrets: gitleaks $GITLEAKS_VERSION is needed at $GL (have: ${have:-none}); ops/box.sh installs it on a dev box, or set GITLEAKS"; exit 1; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
scan() { # scan <report> <gitleaks args...> : 0 clean, 1 found (the report holds file, line, rule), 2 gitleaks failed
  local r=$1 rc=0; shift
  "$GL" "$@" --config "$CFG" --no-banner --redact=100 --log-level error --report-format json --report-path "$r" >/dev/null 2>"$r.err" || rc=$?
  case $rc in 0) return 0;; 1) return 1;; *) echo "secrets: gitleaks failed (exit $rc): $(head -c 400 "$r.err")"; return 2;; esac
}
show() { python3 -I - "$1" <<'PY'
import json, sys
for x in json.load(open(sys.argv[1])):
    c = x.get('Commit', '')[:10]
    print(f"secrets: {c + ' ' if c else ''}{x['File']}:{x['StartLine']}: {x['RuleID']}")
PY
}
# able to fail
mkdir "$T/bad" "$T/good"; tok="ghp_$(head -c 64 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 36)"
printf 'GITHUB_TOKEN=%s\n' "$tok" > "$T/bad/env.sh"; printf 'GITHUB_TOKEN=$(cat /run/secrets/gh)\n' > "$T/good/env.sh"; unset tok
rc=0; scan "$T/s1.json" dir "$T/bad" || rc=$?; [ $rc = 1 ] || { echo "secrets: the planted token was not found (exit $rc): the scan is broken"; exit 1; }
rc=0; scan "$T/s2.json" dir "$T/good" || rc=$?; [ $rc = 0 ] || { echo "secrets: a clean sample was refused (exit $rc)"; exit 1; }
bad=0
# the working tree, as git would commit it
mkdir "$T/tree"; git ls-files -z -co --exclude-standard | tar --null -T - -cf - 2>/dev/null | tar -xf - -C "$T/tree"
rc=0; (cd "$T/tree" && scan "$T/tree.json" dir .) || rc=$?
case $rc in 0) ;; 1) show "$T/tree.json"; bad=1;; *) exit 1;; esac
# the commits of the change
base=${MERGE_GATES_BASE:-}
if [ -z "$base" ]; then for b in origin/main forgejo/main; do git rev-parse -q --verify "$b^{commit}" >/dev/null && { base=$b; break; }; done; fi
if [ -n "$base" ] && mb=$(git merge-base "$base" HEAD 2>/dev/null) && [ "$mb" != "$(git rev-parse HEAD)" ]; then
  rc=0; scan "$T/git.json" git --log-opts="$mb..HEAD" . || rc=$?
  case $rc in 0) ;; 1) show "$T/git.json"; bad=1;; *) exit 1;; esac
  n=$(git rev-list --count "$mb..HEAD")
else n=0; fi
[ $bad = 0 ] || { echo "secrets: the lines above hold a value gitleaks takes for a secret: move it to the vault (or, for a made-up test value, add the file to ci/gates/secrets.toml with the reason)"; exit 1; }
echo "secrets ok (gitleaks $have: the tree, and $n commit(s) of the change)"
