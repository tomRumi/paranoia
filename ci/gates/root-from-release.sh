#!/usr/bin/env bash
# LLD 3.2 (W7): root runs nothing from the CI user's tree and touches that tree only as that user. ao_ci owns /srv/ao_ci and runs code nobody has reviewed: a file root runs from
# there is ao_ci's code, and a link ao_ci plants there aims a write, chown, copy or read that root makes anywhere. So root runs, sources and installs only from a release
# (/usr/local/lib/paranoia/<commit>, ops/release.sh), and every command of a root-run script that names a path under /srv/ao_ci runs as ao_ci (`as ao_ci` or `-u ao_ci` before it).
# What counts, per command (split at ; | & and newline, outside quotes; $( ) and ( ) are commands of their own):
#   - every /srv/ao_ci path, $SRC (the CI tree the root halves hand to ao_ci), and every variable assigned one of those (OUT=/srv/ao_ci/..., D=$OUT/x, for f in $OUT/*);
#   - a command that only assigns (OUT=..., export X=..., local x=...) touches nothing; a redirect (> < >>) is root's own open even after `as ao_ci`, and so is `| tee`.
# A line root runs on purpose (the user's home at useradd, the mount unit) or that only the CI user runs carries `# root-ok: <why>`; the count is printed. It reads code, it proves nothing
# about a run; it stops the habit. Shown able to fail on a sample.
set -euo pipefail; cd "$(dirname "$0")/../.."
# the scripts root runs (also read by ci/gates/fence-covers-broker.sh: `--list` prints them and stops)
root=(ops/deploy.sh ops/autodeploy.sh ops/autodeploy-cred.sh ops/release-build.sh ops/harness-stage.sh ops/box.sh ops/backup.sh ops/install.sh ops/install-connectors.sh ops/install-ci-units.sh ops/install-ntfy.sh ops/install-watchdog.sh ops/install-backup.sh ops/nightly-backup.sh ops/install-boxcheck.sh ops/box-check.sh ops/memory/install.sh ops/memory/attach.sh ops/squid/install.sh ops/squid/refresh.sh ops/openbao/*.sh ops/instance.sh ops/build.sh ops/release-recv.sh ci/lock.sh ci/real/M56prod.sh)
for f in ci/box/*.sh; do case $f in ci/box/run.sh|ci/box/M0.4-tunnel.sh|ci/box/M6.3-web.sh) ;; *) root+=("$f");; esac; done   # the Mac side, and the half that runs as ao_ci
[ "${1:-}" != --list ] || { printf '%s\n' "${root[@]}"; exit 0; }
check() { python3 -I - "$@" <<'PY'
import re, sys
PATH_RE = r'/srv/ao_ci'
def lex(line):
    """Split one line into commands. Yields (text, quoted) per command: quoted[i] is True where text[i] is inside quotes. Nested $( ) and ( ) are yielded on their own and stand as X."""
    frames = [[[], [], None]]  # text chars, quoted flags, quote char
    out = []
    i = 0
    def close(f):
        out.append((''.join(f[0]), f[1][:])); f[0].clear(); f[1].clear()
    while i < len(line):
        c = line[i]; f = frames[-1]; q = f[2]
        if q == "'":
            if c == "'": f[2] = None
            f[0].append(c); f[1].append(True); i += 1; continue
        if c == '\\' and i + 1 < len(line):
            f[0].extend(line[i:i+2]); f[1].extend([q is not None] * 2); i += 2; continue
        if c == '$' and line[i+1:i+2] == '(' and line[i+2:i+3] != '(':
            f[0].append('X'); f[1].append(q is not None); frames.append([[], [], None]); i += 2; continue
        if q == '"':
            if c == '"': f[2] = None
            f[0].append(c); f[1].append(True); i += 1; continue
        if c in '\'"':
            f[2] = c; f[0].append(c); f[1].append(True); i += 1; continue
        if c == '#' and (i == 0 or line[i-1] in ' \t;(|&'): break
        if c == '(':
            f[0].append('X'); f[1].append(False); frames.append([[], [], None]); i += 1; continue
        if c == ')' and len(frames) > 1:
            close(f); frames.pop(); i += 1; continue
        if c in ';|&\n':
            close(f); i += 1; continue
        f[0].append(c); f[1].append(False); i += 1
    for f in frames: close(f)
    return out
ASSIGN_ONLY = re.compile(r'''^\s*((export|local|readonly|declare)(\s+-\w+)*\s+)?([A-Za-z_]\w*=("[^"]*"|'[^']*'|\S)*\s*)*$''')
HELPERS = ('ci_tee', 'ci_copy', 'ci_secret_in')   # ci/box/boxlib-body.sh: each runs `as ao_ci` (checked below)
MARK = re.compile(r'(^|[\s(])(as ao_ci|-u ao_ci|' + '|'.join(HELPERS) + r')\s')
def refs(names):
    alt = '|'.join(sorted(names))
    return re.compile(PATH_RE + r'|\$\{?(' + alt + r')\b')
def scan(path):
    lines = []; cont = None
    for l in open(path, errors='replace').read().split('\n'):  # a line that ends in a backslash goes on in the next one: one command, counted at its first line
        if cont is None: lines.append(l); cont = len(lines) - 1 if l.endswith('\\') else None
        else:
            lines[cont] = lines[cont][:-1] + ' ' + l; lines.append('')
            if not l.endswith('\\'): cont = None
    live = [(n, l) for n, l in enumerate(lines, 1) if not re.search(r'#\s*root-ok:\s*\S', l)]
    marked = len(lines) - len(live)
    names = {'SRC'}
    while True:  # the variables that hold a path of the CI tree, to a fixed point
        r = refs(names); new = set(names)
        for _, l in live:
            for text, _q in lex(l):
                for m in re.finditer(r'(?:^|[\s;])(?:(?:export|local|readonly)\s+)?([A-Za-z_]\w*)=("[^"]*"|\S+)', text):
                    if r.search(m.group(2)): new.add(m.group(1))
                for m in re.finditer(r'\bfor\s+([A-Za-z_]\w*)\s+in\s+(.*)$', text):
                    if r.search(m.group(2)): new.add(m.group(1))
        if new == names: break
        names = new
    r = refs(names); bad = []
    for n, l in live:
        for text, quoted in lex(l):
            if ASSIGN_ONLY.match(text): continue
            for m in r.finditer(text):
                p = m.start(); before = text[:p]
                if not quoted[p] and re.search(r'[<>]\s*$', before): bad.append((n, l)); break   # root opens it (a redirect), whoever runs the command
                if not MARK.search(before): bad.append((n, l)); break
    return bad, marked
tot = 0
lib = open('ci/box/boxlib-body.sh').read()
for h in HELPERS:
    if not re.search(r'^' + h + r'\(\) \{[^\n]*\bas ao_ci ', lib, re.M): print(f'ci/box/boxlib-body.sh: {h} does not run as ao_ci')
for path in sys.argv[1:]:
    bad, marked = scan(path); tot += marked
    seen = set()
    for n, l in bad:
        if n not in seen: seen.add(n); print(f'{path}:{n}: {l.strip()[:200]}')
print(f'#marked {tot}')
PY
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
cat > "$T/bad.sh" <<'S'
bash $SRC/ops/deploy.sh
AO=$SRC/bin/ao; $AO version
OUT=/srv/ao_ci/data/out/X; install -d -o ao_ci -g ao_ci $OUT
( cd / && sudo -u ao_ci -H bash -c "cd $SRC && x" ) 2>&1 | tee $OUT/item.log
as ao_ci bash -c "cd $SRC && x" > /srv/ao_ci/data/x.log
as ao_ci bash -c "echo $(cat /srv/ao_ci/k)"
as ao_ci true; rm -f /srv/ao_ci/data/pwout/*.png
for f in $OUT/*.pth; do as ao_ci true; done
M=1 EV=/srv/ao_ci/data/ev bash ci/real/x.sh
S
cat > "$T/good.sh" <<'S'
# /srv/ao_ci/src is the CI tree
as ao_ci bash -c "cd $SRC && ci/run.sh"
bash $REL/ops/deploy.sh
OUT=/srv/ao_ci/data/out/X; as ao_ci install -d $OUT
( cd / && sudo -u ao_ci -H env XDG_RUNTIME_DIR=/run/user/$(id -u ao_ci) bash -c "cd $SRC && x" ) 2>&1 | as ao_ci tee $OUT/item.log | sed 's/^/   /'
CIKEY=$(as ao_ci head -n 1 /srv/ao_ci/.ssh/authorized_keys)
as ao_ci bash -c 'for f in /srv/ao_ci/m/*.pth; do echo $f; done'
useradd -d /srv/ao_ci ao_ci   # root-ok: the home is made here, before the user exists
S
got=$(check "$T/bad.sh" | grep -vc '^#marked' || true); gm=$(check "$T/good.sh")
[ "$got" = 9 ] && [ "$gm" = "#marked 1" ] || { echo "root-from-release: the gate is broken (bad sample: $got of 9 lines found; good sample: $gm)"; check "$T/bad.sh" "$T/good.sh"; exit 1; }
out=$(check "${root[@]}"); marked=$(sed -n 's/^#marked //p' <<<"$out"); out=$(grep -v '^#marked' <<<"$out" || true)
[ -z "$out" ] || { echo "$out"; echo "root-from-release: a script root runs uses or touches the CI user's tree as root; run it from the release (\$REL, or the script's own directory), and touch /srv/ao_ci only as ao_ci (as ao_ci / sudo -u ao_ci)"; exit 1; }
echo "root-from-release ok (${#root[@]} scripts, $marked line(s) marked root-ok)"
