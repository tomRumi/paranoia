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
have=$("$GL" version 2>/dev/null || true); have=${have#v}   # a release binary says 8.30.1, a build from the tag may say v8.30.1
[ "$have" = "$GITLEAKS_VERSION" ] || { echo "secrets: gitleaks $GITLEAKS_VERSION is needed at $GL (have: ${have:-none}); ops/box.sh installs it on a dev box, or set GITLEAKS"; exit 1; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
scan() { # scan <report> <gitleaks args...> : 0 clean, 1 found (the report holds file, line, rule), 2 gitleaks failed
  local r=$1 rc=0; shift
  "$GL" "$@" --config "$CFG" --no-banner --redact=100 --log-level error --report-format json --report-path "$r" >/dev/null 2>"$r.err" || rc=$?
  case $rc in 0) return 0;; 1) return 1;; *) echo "secrets: gitleaks failed (exit $rc): $(head -c 400 "$r.err")"; return 2;; esac
}
show() { python3 -I - "$@" <<'PY'
import json, sys
found = {}   # (file, line, rule) -> the commits that hold it: one line for the tree and the history, no commit dropped
for report in sys.argv[1:]:
    for x in json.load(open(report)):
        c = found.setdefault((x['File'], x['StartLine'], x['RuleID']), [])
        if x.get('Commit') and x['Commit'][:10] not in c: c.append(x['Commit'][:10])
# the advice stands first: a caller that keeps only the start of this output still has the total and what to do
print(f"secrets: {len(found)} finding(s): gitleaks takes a value for a secret (it is not shown here)")
print("secrets: a real secret: put it in the vault and replace it, it counts as leaked")
print("secrets: a made-up value: build it from parts in the test, or ask for a line in ci/gates/secrets.toml")
print("secrets: already committed? Take it out of the branch's history too, not only out of the file")
for (f, line, rule), c in sorted(found.items(), key=lambda i: not i[1]):
    print(f"secrets: {' '.join(c) + ' ' if c else ''}{f}:{line}: {rule}")
PY
}
# able to fail
mkdir "$T/bad" "$T/good"; tok="ghp_$(head -c 64 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 36)"
printf 'GITHUB_TOKEN=%s\n' "$tok" > "$T/bad/env.sh"; printf 'GITHUB_TOKEN=$(cat /run/secrets/gh)\n' > "$T/good/env.sh"; unset tok
rc=0; scan "$T/s1.json" dir "$T/bad" || rc=$?; [ $rc = 1 ] || { echo "secrets: the planted token was not found (exit $rc): the scan is broken"; exit 1; }
rc=0; scan "$T/s2.json" dir "$T/good" || rc=$?; [ $rc = 0 ] || { echo "secrets: a clean sample was refused (exit $rc)"; exit 1; }
# a base that was given and is not there would scan no commit and say ok
given=${MERGE_GATES_BASE:-}
if [ -n "$given" ] && ! git merge-base "$given" HEAD >/dev/null 2>&1; then echo "secrets: the base $given cannot be found, so the commits of the change cannot be scanned"; exit 1; fi
found=()
# the working tree, as git would commit it
mkdir "$T/tree"; git ls-files -z -co --exclude-standard | tar --null -T - -cf - 2>/dev/null | tar -xf - -C "$T/tree"
rc=0; (cd "$T/tree" && scan "$T/tree.json" dir .) || rc=$?
case $rc in 0) ;; 1) found+=("$T/tree.json");; *) exit 1;; esac
# the commits of the change
base=$given
if [ -z "$base" ]; then for b in origin/main forgejo/main; do git rev-parse -q --verify "$b^{commit}" >/dev/null && { base=$b; break; }; done; fi
if [ -n "$base" ] && mb=$(git merge-base "$base" HEAD 2>/dev/null) && [ "$mb" != "$(git rev-parse HEAD)" ]; then
  rc=0; scan "$T/git.json" git --log-opts="$mb..HEAD" . || rc=$?
  case $rc in 0) ;; 1) found+=("$T/git.json");; *) exit 1;; esac
  n=$(git rev-list --count "$mb..HEAD")
else n=0; fi
[ ${#found[@]} = 0 ] || { show "${found[@]}"; exit 1; }
echo "secrets ok (gitleaks $have: the tree, and $n commit(s) of the change, ${SECONDS}s)"
