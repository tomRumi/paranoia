#!/usr/bin/env bash
# ci/gates/secrets-selftest.sh [--stand-in] : the secret scan turns a card's check red for what the card brings, and for nothing else. Scratch repositories with tokens built at run time (this file
# holds none) go through the real ci/card-check.sh, ci/quick.sh and ci/gates/secrets.sh. The scanner is GITLEAKS, or /usr/local/lib/paranoia/gitleaks; --stand-in writes a scanner with ONE rule
# instead, which proves the scripts around the scan and not the scan.
set -euo pipefail; cd "$(dirname "$0")/../.."
unset $(git rev-parse --local-env-vars)   # ci/gates/scratch-repo-env.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
if [ "${1:-}" = --stand-in ]; then
  . ops/pins.txt; export GITLEAKS=$T/stand-in
  { printf '#!/usr/bin/env python3\nVERSION = "%s"\n' "$GITLEAKS_VERSION"; cat <<'PY'; } > "$GITLEAKS"
import json, os, re, subprocess, sys
a = sys.argv[1:]
if a[0] == 'version': print(VERSION); sys.exit()
rule, found = re.compile('gh' 'p_[A-Za-z0-9]{36}'), []
def look(commit, file, line, text):
    if rule.search(text): found.append({'Commit': commit, 'File': file, 'StartLine': line, 'RuleID': 'github-pat'})
if a[0] == 'dir':
    for d, _, files in os.walk(a[1]):
        for f in files:
            p = os.path.join(d, f)
            for n, l in enumerate(open(p, errors='replace'), 1): look('', os.path.relpath(p, a[1]), n, l)
else:
    rng = next(x.split('=', 1)[1] for x in a if x.startswith('--log-opts='))
    log = subprocess.run(['git', 'log', '-p', '-U0', '--format=commit %H', rng], capture_output=True, text=True, check=True).stdout
    for l in log.splitlines():
        if l.startswith('commit '): commit = l[7:]
        elif l.startswith('+++ '): file = l[6:]
        elif l.startswith('@@'): n = int(re.search(r'\+(\d+)', l)[1])
        elif l.startswith('+'): look(commit, file, n, l); n += 1
json.dump(found, open(a[a.index('--report-path') + 1], 'w'))
sys.exit(1 if found else 0)
PY
  chmod +x "$GITLEAKS"; echo "secrets-selftest: with a STAND-IN for gitleaks (one rule): the scripts are tested, the scan is not"
fi

# the scratch repository holds the secret scan and no other gate: ci/card-check.sh runs every quick gate it finds, this one too
R=$T/repo; mkdir -p "$R/ci/gates" "$R/ci/features" "$R/ops" "$R/pkg"
cp ci/quick.sh ci/card-check.sh "$R/ci/"; cp ci/gates/secrets.sh ci/gates/secrets.toml "$R/ci/gates/"; cp ops/pins.txt "$R/ops/"
: > "$R/ci/features/features.py"   # no Go package is touched
chmod +x "$R/ci/quick.sh" "$R/ci/card-check.sh"; cd "$R"
git init -q -b main . && git config user.email t@t && git config user.name t
save_all() { git add -A && git commit -q -m "$1"; }
tok="ghp_$(head -c 64 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 36)"
leak() { mkdir -p pkg; printf 'package x\n\nconst token = "%s"\n' "$tok" > pkg/x_test.go; }
save_all main; git update-ref refs/remotes/origin/main HEAD
git checkout -q -b next; leak; save_all "another card's token"; rm pkg/x_test.go; save_all "and out again"; git update-ref refs/remotes/origin/next HEAD

fail() { echo "$out" | tail -n 20; echo "FAIL secrets-selftest: $1"; exit 1; }
check() { rc=0; out=$(ci/card-check.sh "$1" 2>&1) || rc=$?; [[ $out != *"$tok"* ]] || { out=; fail "the value is in the log"; }; }
has() { grep -qF -- "$1" <<<"$(tail -n 12 <<<"$out")" || fail "the end of the log lacks '$1'"; }
card() { git checkout -q -B card next; }

card; mkdir -p pkg; echo clean > pkg/a; save_all clean
check origin/next; [ $rc = 0 ] || fail "A6: a clean card is red for a token that is only in the past of next"
grep -q '^secrets ok (gitleaks .*, and 1 commit(s) of the change, [0-9]*s)' <<<"$out" || fail "a passed scan leaves no line"
check origin/main; [ $rc = 1 ] || fail "A6: the case shows nothing: against main the token of next is not found"
echo "ok   secrets-selftest: a card is judged on its own commits, and a pass says so"

card; leak; save_all "a new test file"; c=$(git rev-parse --short=10 HEAD)
check origin/next; [ $rc = 1 ] || fail "A1: a token in a new test file is not red"
has "$c pkg/x_test.go:3: "; has "build it from parts in the test"; has "1 finding(s)"
echo "ok   secrets-selftest: a token in a new test file is red, with file, line, rule and what to do"

rm pkg/x_test.go; save_all "taken out"
check origin/next; [ $rc = 1 ] || fail "A2: a token added and removed again is not red"
has "$c pkg/x_test.go:3: "
echo "ok   secrets-selftest: a token taken out again is red, with the commit that holds it"

check origin/nowhere; [ $rc = 1 ] || fail "a base that is not there is not red"
has "the base origin/nowhere cannot be found"
echo "ok   secrets-selftest: a base that is not there is red"
