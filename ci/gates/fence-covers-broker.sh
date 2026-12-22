#!/usr/bin/env bash
# R38: the fence (FJ_FENCE of ops/forgejo/repo.sh, the protected file patterns of main) must cover everything the broker's binary is built from and everything root runs.
# Checked: every file of every package in `go list -deps ./cmd/ao-broker` that is in this module (its directory, not below, and what it embeds), go.mod, go.sum, vendor/**,
# and the root-run list below plus the scripts ci/gates/root-from-release.sh checks. Matched as Forgejo matches (models/git/protected_branch.go: lower case, split at ';',
# glob.Compile(p, '.', '/')): `**` is any text, `*` and `?` stop at '/' and at '.'. Each uncovered path is named. It reads repo.sh, not the live Forgejo (that drift is
# fence_diff's). Shown able to fail on a sample.
set -euo pipefail; cd "$(dirname "$0")/../.."
export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOPATH=${GOPATH:-/srv/ao_ci/gopath} GOFLAGS=-mod=vendor GOPROXY=off
fence=$(sed -n 's/^FJ_FENCE=\${FJ_FENCE:-\(.*\)}$/\1/p' ops/forgejo/repo.sh)
[ -n "$fence" ] || { echo "fence-covers-broker: no FJ_FENCE default found in ops/forgejo/repo.sh"; exit 1; }
# what root runs or installs, and what the broker executes (connectors); globs over this tree
ROOTRUN='ops/deploy.sh ops/autodeploy*.sh ops/version.sh ops/release-build.sh ops/harness-stage.sh ops/install*.sh ops/config-export-role.sh ops/units/** ops/openbao/** ops/squid/** ops/memory/** ci/liveguard.sh ci/live-writes.txt ci/lib.sh seed/projects/*/connector/** connectors/**'
closure=$(go list -deps -f '{{if .Module}}{{if .Module.Main}}{{.Dir}}|{{join .EmbedFiles "|"}}{{end}}{{end}}' ./cmd/ao-broker)
extra=$(ci/gates/root-from-release.sh --list)
check() { python3 -I - "$@" <<'PY'
import glob, os, re, sys
fence, rootrun, closure, extra = sys.argv[1], sys.argv[2].split(), sys.argv[3], sys.argv[4].split()
def rx(p):  # gobwas/glob with separators '.' and '/', as Forgejo compiles a pattern
    out, i, depth = '', 0, 0
    while i < len(p):
        c = p[i]
        if p.startswith('**', i): out += '.*'; i += 2; continue
        if c == '*': out += '[^./]*'
        elif c == '?': out += '[^./]'
        elif c == '{': out += '(?:'; depth += 1
        elif c == '}' and depth: out += ')'; depth -= 1
        elif c == ',' and depth: out += '|'
        elif c == '[':
            j = p.index(']', i); body = p[i+1:j]; out += '[' + ('^' + body[1:] if body.startswith('!') else body) + ']'; i = j + 1; continue
        else: out += re.escape(c)
        i += 1
    return re.compile(out + r'\Z')
pats = [rx(p.strip()) for p in fence.lower().split(';') if p.strip()]
covered = lambda f: any(p.match(f.lower().strip()) for p in pats)
files = set()
here = os.getcwd()
for line in closure.splitlines():
    d, *emb = line.split('|'); d = os.path.relpath(d, here)
    files.update(os.path.join(d, n) for n in os.listdir(d) if os.path.isfile(os.path.join(d, n)))
    files.update(os.path.join(d, e) for e in emb if e)
files.update(f for f in ('go.mod', 'go.sum') if os.path.exists(f))
for r, _, ns in os.walk('vendor'): files.update(os.path.join(r, n) for n in ns)
for g in rootrun + extra: files.update(f for f in glob.glob(g, recursive=True) if os.path.isfile(f))
bad = sorted(f for f in files if not covered(f))
for f in bad: print(f'not in the fence: {f}')
print(f'#checked {len(files)}')
PY
}
# the sample: the matcher must read the patterns as Forgejo does (a '*' stops at '.'), and an uncovered path must be named
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; mkdir -p "$T/a/b" "$T/s/x/connector/t" "$T/o"; touch "$T/a/b/c.go" "$T/s/x/connector/t/run" "$T/o/export-role.sh" "$T/o/release.sh" "$T/o/x.sh"
got=$(cd "$T" && check 'a/**;s/*/connector/**;o/export-*;o/release*.sh' 'a/** s/** o/*' '' '' | grep -v '^#checked' || true)
[ "$got" = $'not in the fence: o/export-role.sh\nnot in the fence: o/x.sh' ] || { echo "fence-covers-broker: the gate is broken (sample gave: ${got:-nothing})"; exit 1; }
out=$(check "$fence" "$ROOTRUN" "$closure" "$extra"); n=$(sed -n 's/^#checked //p' <<<"$out"); out=$(grep -v '^#checked' <<<"$out" || true)
[ -z "$out" ] || { echo "$out"; echo "fence-covers-broker: these paths are built into the broker or run by root but no pattern of FJ_FENCE (ops/forgejo/repo.sh) covers them: a bot merge could change them. Add a pattern."; exit 1; }
echo "fence-covers-broker ok ($n files, $(wc -l <<<"$closure" | tr -d ' ') packages of the broker's closure)"
