#!/usr/bin/env python3
"""ci/features/features.py: the one reader of ci/features.yaml (see its header). Run from the repository root.
  check                     the map holds: every tracked path in exactly one feature, every entry names a file, no entry twice, every suite script listed once and present
  owner PATH...             the feature (and the role: code, tests, ui_tests) of each path
  select [BASE]             the suites a change needs, one per line (<feature>-backend, <feature>-ui), from `git diff BASE...HEAD` (BASE default main, then origin/main). A suite runs when a path its
                            feature OWNS changed, or its map entry changed (ci/features.yaml, old and new); a package only reached by imports or data reads has its Go tests run by `fast`, not its scripts
  packages [BASE]           the Go packages ci/card-check.sh tests: those of the steps file's `fast` step, on one line
  suite NAME [--full]       what suite NAME runs: one `go <packages>` line, then one `script <path>` line per script (--full adds the nightly scripts)
  card-steps BASE [--files F...]  the steps file of a card's own check (ci/merge-gates.sh scripts): only the listed suite scripts added, changed or renamed since BASE, no Go tests
  steps [BASE] [--old-map FILE] [--files F...]  a chain steps file (ci/chain.sh): the gates first, then harness-contract, fast (go vet and go test of the touched Go packages and of every package that
                            imports one, transitively; a test-only import stops at its importer), then the selected suites. --files: the changed files are given (no git; the selftest's synthetic lists);
                            --old-map: the map before the change, for a given ci/features.yaml (none: every suite)
"""
import os, re, subprocess, sys

MAP = 'ci/features.yaml'
SUITE_KEYS = {'backend': ('go', 'change', 'nightly'), 'ui': ('change', 'nightly')}


def parse(text):
    """The small YAML this file uses: maps by two-space indent, `key: [a, b]`, `key: scalar`, `- item` lists of scalars, `#` comments (after a space or at the start). A key twice is refused: a union merge can make one."""
    lines = []
    for raw in text.split('\n'):
        line = re.sub(r'(^|\s)#.*$', '', raw).rstrip()
        if line.strip():
            lines.append((len(line) - len(line.lstrip(' ')), line.strip()))
    pos = 0

    def scalar(v):
        if v.startswith('[') and v.endswith(']'):
            return [x.strip() for x in v[1:-1].split(',') if x.strip()]
        return v

    def block(indent):
        nonlocal pos
        if pos < len(lines) and lines[pos][1].startswith('- '):
            out = []
            while pos < len(lines) and lines[pos][0] == indent and lines[pos][1].startswith('- '):
                out.append(lines[pos][1][2:].strip()); pos += 1
            return out
        out = {}
        while pos < len(lines) and lines[pos][0] == indent:
            key, _, val = lines[pos][1].partition(':')
            if not _:
                raise SystemExit('%s: not a key line: %r' % (MAP, lines[pos][1]))
            pos += 1
            if key.strip() in out:
                raise SystemExit('%s: the key %r is there twice (a merge that kept both sides?)' % (MAP, key.strip()))
            val = val.strip()
            if val:
                out[key.strip()] = scalar(val)
            elif pos < len(lines) and lines[pos][0] > indent:
                out[key.strip()] = block(lines[pos][0])
            else:
                out[key.strip()] = None
        return out

    doc = block(0)
    if pos != len(lines):
        raise SystemExit('%s: bad indent at %r' % (MAP, lines[pos][1]))
    return doc


def load():
    return parse(open(MAP).read())


def scripts(feat, kind, full=True):
    """[(path, also_on features)] of one suite."""
    s = (feat.get(kind) or {})
    out = []
    for tier in ('change', 'nightly') if full else ('change',):
        for line in s.get(tier) or []:
            parts = line.split()
            out.append((parts[0], [p[1:] for p in parts[1:] if p.startswith('+')]))
    return out


def entries(doc):
    """[(entry, feature, role)] of every path entry; a suite's scripts are entries of their feature (role tests or ui_tests)."""
    out = [(e, None, 'not_code') for e in doc.get('not_code') or []]
    for name, f in doc['features'].items():
        for role in ('code', 'tests', 'ui_tests'):
            out += [(e, name, role) for e in f.get(role) or []]
        out += [(p, name, 'tests') for p, _ in scripts(f, 'backend')]
        out += [(p, name, 'ui_tests') for p, _ in scripts(f, 'ui')]
    return out


def matches(entry, path):
    rx = '^' + re.escape(entry).replace(r'\*', '[^/]+')
    return re.match(rx + ('' if entry.endswith('/') else '$'), path) is not None


def owner(ents, path):
    best = None
    for e, feat, role in ents:
        if matches(e, path) and (best is None or len(e) > len(best[0])):
            best = (e, feat, role)
    return best


def tracked():
    return subprocess.run(['git', 'ls-files'], capture_output=True, text=True, check=True).stdout.split()


def form(doc, text):
    """What keeps a union merge of the map honest: one entry per line, and every list key there, so that the first entry of an empty list goes under its own key."""
    bad = ['a [a, b] list (write one `- entry` per line): %s' % l.strip()[:80] for l in text.split('\n') if re.match(r'^[^#]*:\s*\[', l)]
    for name, f in doc['features'].items():
        bad += ['%s lacks the key %s' % (name, k) for k in ('code', 'tests', 'ui_tests') if k not in f]
        bad += ['%s-%s lacks the key %s' % (name, kind, k) for kind, keys in SUITE_KEYS.items() for k in keys if k not in (f.get(kind) or {})]
    return bad


def check(doc, text=None):
    ents, bad = entries(doc), form(doc, open(MAP).read() if text is None else text)
    seen = {}
    for e, feat, role in ents:
        if e in seen:
            bad.append('listed twice: %s (%s and %s)' % (e, seen[e], feat))
        seen[e] = feat
    files = tracked()
    for e, feat, role in ents:
        if not any(matches(e, f) for f in files):
            bad.append('names no tracked file: %s (%s)' % (e, feat))
    for f in files:
        if owner(ents, f) is None:
            bad.append('in no feature: %s' % f)
    listed = {p for p, _, _ in ents if p.startswith('ci/features/') and p.endswith('.sh')}
    for f in files:
        if re.match(r'^ci/features/[^/]+/[^/]+\.sh$', f) and f not in listed:
            bad.append('a suite script no suite lists: %s' % f)
    for name, f in doc['features'].items():
        for kind in ('backend', 'ui'):
            for p, also in scripts(f, kind):
                if not p.startswith('ci/features/%s/' % name):
                    bad.append('%s-%s lists a script of another feature: %s' % (name, kind, p))
                for a in also:
                    if a not in doc['features']:
                        bad.append('%s: +%s is no feature' % (p, a))
    names = list(doc['features'])
    if len(names) != 13:
        bad.append('%d features, the map has 13' % len(names))
    for b in bad:
        print('features-map: ' + b)
    return not bad


def changed(base):
    for b in ([base] if base else []) + ['main', 'origin/main']:
        r = subprocess.run(['git', 'merge-base', b, 'HEAD'], capture_output=True, text=True)
        if r.returncode == 0:
            mb = r.stdout.strip()
            out = subprocess.run(['git', 'diff', '--name-only', '--no-renames', mb, 'HEAD'], capture_output=True, text=True, check=True).stdout.split()
            return b, mb, out
    return None, None, None


def hit_roles(ents, files):
    """feature -> the roles of its changed paths."""
    hit = {}
    for f in files:
        if f == MAP:   # the map selects by what its edit changed (map_changed), not by the feature that happens to own the file
            continue
        o = owner(ents, f)
        if o and o[1]:
            hit.setdefault(o[1], set()).add(o[2])
    return hit


LIT = re.compile(r'"((?:\.\./)+[^"\s]*)"(\s*\+)?')                # "../../seed"; a literal of nothing but ../ segments that a `+` goes on from ("../../"+name) is a prefix of a name built at run time, not a path
UPS = re.compile(r'(?:\.\./)+$')
JOIN = re.compile(r'"\.\."(?:\s*,\s*"[^"\n]*")+')                # filepath.Join("..", "..", "seed")


def data_readers(dirs, root):
    """{path in the repo: the packages whose Go files (tests too) name it}: a string literal of a relative path ("../../seed", Join("..", "..", "ops")) that resolves to a tracked file or directory.
    A test reads such files at run time, outside its package, so a change there changes what the package's tests see."""
    files, out = tracked(), {}
    for d in dirs:
        pkg = './' + os.path.relpath(d, root)
        for fn in os.listdir(d):
            if not fn.endswith('.go'):
                continue
            src = open(os.path.join(d, fn), errors='replace').read()
            lits = [m.group(1) for m in LIT.finditer(src) if not (m.group(2) and UPS.match(m.group(1)))] + [os.path.join(*re.findall(r'"([^"\n]*)"', m)) for m in JOIN.findall(src)]
            for lit in lits:
                r = os.path.normpath(os.path.join(os.path.relpath(d, root), lit)).rstrip('/')
                if not r.startswith('..') and r != '.' and any(f == r or f.startswith(r + '/') for f in files):
                    out.setdefault(r, set()).add(pkg)
    return out


def go_graph():
    """(packages, importers, readers, test_importers) of the module, from `go list` (native: no hand list). Packages are './dir'; importers[p] = the packages whose non-test code imports p;
    test_importers[p] = the packages that import p only from their _test.go files (a package that imports p in both is in importers)."""
    def go(*a):
        r = subprocess.run(['go'] + list(a), capture_output=True, text=True)
        if r.returncode:
            raise SystemExit('features.py: go %s failed: %s' % (' '.join(a), r.stderr.strip()[-300:]))
        return r.stdout
    mod = go('list', '-m').strip()
    rel = lambda p: '.' + p[len(mod):] if p == mod or p.startswith(mod + '/') else None
    pkgs, importers, test_importers = set(), {}, {}
    readers = data_readers(go('list', '-f', '{{.Dir}}', './...').split(), os.getcwd())
    for row in go('list', '-f', '{{.ImportPath}}|{{join .Imports " "}}|{{join .TestImports " "}} {{join .XTestImports " "}}', './...').splitlines():
        p, _, imps = row.partition('|')
        prod, _, test = imps.partition('|')
        pkgs.add(rel(p))
        for i in prod.split():
            if rel(i):
                importers.setdefault(rel(i), set()).add(rel(p))
        for i in test.split():
            if rel(i):
                test_importers.setdefault(rel(i), set()).add(rel(p))
    test_importers = {i: ps - importers.get(i, set()) for i, ps in test_importers.items()}
    return pkgs, importers, readers, test_importers


# The CI rig: what no feature owns by name. A change here is a change to everything the gates run, so it selects every suite and every package, like go.mod does.
# One source: the fence in ops/forgejo/repo.sh (FJ_FENCE, the only definition of the protected paths). The rig is its ci/ paths, except what the gates and the root halves run on their own:
# ci/gates/ (every gate runs on every change), ci/box/ (root halves), ci/real/ (real-model proofs) and ci/pw/ (UI tests, except PW_SHARED), and except a path the map names
# (a suite script, a UI test: an entry that is a file, not a directory, so the feature owns it and a change selects that feature's suites) and the map itself (map_changed).
NOT_RIG = ('ci/gates/', 'ci/box/', 'ci/real/', 'ci/pw/')
# ci/pw/** is in the fence, but a UI test selects its own suite by the feature map (ci/features.yaml ui_tests); only the files every UI suite loads are the rig.
PW_SHARED = ('ci/pw/lib.js', 'ci/pw/run.sh')


def fence_patterns():
    src = open(os.environ.get('FENCE_FILE') or os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..', 'ops', 'forgejo', 'repo.sh'), errors='replace').read()
    m = re.search(r'FJ_FENCE=\$\{FJ_FENCE:-([^}\n]*)\}', src)
    if not m:
        raise SystemExit('features.py: ops/forgejo/repo.sh has no FJ_FENCE default')
    return m.group(1).split(';')


def glob_re(pat):
    """Forgejo's glob: `**` crosses "/", a `*` stops at "/" and ".". A pattern with no glob also names the directory of that name."""
    out = re.escape(pat).replace(r'\*\*', '\0').replace(r'\*', '[^/.]*').replace('\0', '.*')
    return re.compile('(?:' + out + ')(?:/.*)?$')


def rig_matchers():
    return [glob_re(p) for p in fence_patterns() if p.startswith('ci/') and not p.startswith(NOT_RIG)] + [glob_re(p) for p in PW_SHARED]


def script_set(doc):
    """The suite scripts the map lists: the only rig paths a feature owns. Whatever else the map names under the rig stays rig."""
    return {p for n, f in doc['features'].items() for k in ('backend', 'ui') for p, _ in scripts(f, k)}


def everything(files, own):
    rig = rig_matchers()
    return any(f in ('go.mod', 'go.sum') or f.startswith('vendor/') or (f != MAP and any(r.match(f) for r in rig) and f not in own) for f in files)


def feature_sig(f):
    """A feature's map entry without its title, lists sorted: what a change to the map can change."""
    def norm(v):
        if isinstance(v, dict):
            return {k: n for k, n in ((k, norm(x)) for k, x in v.items() if k != 'title') if n}   # an empty list, a bare key and no key are the same
        return sorted(v) if isinstance(v, list) else v
    return norm(f)


def map_changed(old, new):
    """The features whose map entry differs between the old map and the new (paths, tests, packages, scripts, +links): their suites run, under the old and the new map alike (a path that moved
    from one feature to another changes both). A not_code entry that came or went changes the feature that owned that path before or after. A comment or a title selects nothing."""
    out = {n for n in new['features'] if feature_sig(old['features'].get(n)) != feature_sig(new['features'][n])}
    for e in set(old.get('not_code') or []) ^ set(new.get('not_code') or []):
        for d in (old, new):
            o = owner([x for x in entries(d) if x[2] != 'not_code'], e)
            if o:
                out.add(o[1])
    return out


def touched(files, pkgs, readers=None, own=()):
    """The Go packages a change touches: the nearest package above each changed file, and the packages that read a changed file at run time (data_readers); go.mod, go.sum, vendor/ and the CI rig touch them all."""
    if everything(files, own):
        return set(pkgs)
    out = set()
    for f in files:
        d = os.path.dirname(f)
        while d:
            if './' + d in pkgs:
                out.add('./' + d); break
            d = os.path.dirname(d)
        for r, ps in (readers or {}).items():
            if f == r or f.startswith(r + '/'):
                out |= ps
    return out


def reach(graph, files, own=()):
    """(touched packages, touched + every package that imports one of them, transitively). A package that imports one only from its tests is reached (its tests run) but passes nothing on."""
    pkgs, importers, readers, test_importers = graph
    t = touched(files, pkgs, readers, own)
    seen, todo = set(t), list(t)
    while todo:
        for q in importers.get(todo.pop(), ()):
            if q not in seen:
                seen.add(q); todo.append(q)
    return t, seen | {q for p in seen for q in test_importers.get(p, ())}


def every_suite(doc):
    return [(s, None) for n, f in doc['features'].items() for s in ('%s-backend' % n, '%s-ui' % n)
            if (f.get(s.rpartition('-')[2]) or {}).get('go') or scripts(f, s.rpartition('-')[2], full=False)]


def select(doc, files, old=None):
    """[(suite, only)]: only is None (the whole suite) or the scripts that run because another feature they test (+feature) changed. A suite runs when a path its feature owns changed, or when the
    feature's map entry changed (ci/features.yaml in files: old is the map before; none: every suite). A Go package reached through imports or data reads is not a reason: `fast` runs its Go tests
    (fast_step), and the suite's scripts follow ownership."""
    ents, feats = entries(doc), doc['features']
    if everything(files, script_set(doc)) or (MAP in files and old is None):
        return every_suite(doc)
    hit = hit_roles(ents, files)
    moved = set()
    if MAP in files:   # a path's owner is read under the old map too: a path the new map hands to another feature (or to not_code) still selects the feature it left
        moved = map_changed(old, doc)
        for n, roles in hit_roles(entries(old), files).items():
            hit.setdefault(n, set()).update(roles)
    out = []
    for name, f in feats.items():
        for kind in ('backend', 'ui'):
            sc = scripts(f, kind, full=False)
            if not ((f.get(kind) or {}).get('go') or sc):
                continue
            roles = hit.get(name, set())
            if (roles if kind == 'backend' else roles & {'code', 'ui_tests'}) or name in moved:
                out.append(('%s-%s' % (name, kind), None))
                continue
            only = [p for p, al in sc if any('code' in hit.get(a, ()) for a in al)]
            if only:
                out.append(('%s-%s' % (name, kind), only))
    return out


def suite(doc, name, full):
    feat, _, kind = name.rpartition('-')
    f = doc['features'].get(feat)
    if f is None or kind not in ('backend', 'ui'):
        raise SystemExit('no suite %s (<feature>-backend or <feature>-ui; features: %s)' % (name, ' '.join(doc['features'])))
    print('go ' + ' '.join((f.get(kind) or {}).get('go') or []))
    for p, _ in scripts(f, kind, full):
        print('script ' + p)


GATES_FIRST = ['ci/deps.sh', 'ci/imports.sh', 'ci/generic-names.sh', 'ci/tracked-files.sh', 'ci/role-lint.sh']
# fast: the Go half of ci/checks.sh on the change only (the same go test environment: the git image required; packages on half the cores, since on all of them the tests that hold a time limit went red one after another, 2026-12-27), no -count=1 (Go's cache reruns what changed). Never `./...` (owner rule: only the modules a change touches).
# It brings the Postgres up as the owner (`ci/stack up pg`, as ci/run.sh does), not only attaches: a change to the part's own definition (ci/services.sh up_pg) makes the running one
# stale, and `need` refused it before anything recreated it (2026-12-18, PR 143).
FAST_TEST = 'ci/stack up pg >/dev/null && AO_TEST_GIT_IMAGE=localhost/ao-tools-build:1 AO_REQUIRE_GIT_IMAGE=1 go test -p $(( ($(nproc) + 1) / 2 )) -timeout 40m %s && echo FAST OK'


def test_packages(doc, files, graph):
    """(touched packages, the packages whose Go tests a change needs): the touched ones, every package that imports one, and those of the features the change touches."""
    t, reached = reach(graph, files, script_set(doc))
    hit = hit_roles(entries(doc), files)
    return t, reached | {p for n in hit for p in (doc['features'][n].get('backend') or {}).get('go') or []}


def fast_step(doc, files, graph):
    """The `fast` step line, or None when no Go package is touched or reached (a docs-only change runs the gates only). gofmt and go vet: the touched packages; go test: those, every package
    that imports one (go list), and the Go packages of the features the change touches."""
    t, pkgs = test_packages(doc, files, graph)
    if not pkgs:
        return None
    gofiles = [f for f in files if f.endswith('.go') and not f.startswith('vendor/') and os.path.exists(f)]
    cmd = ('gofmt -l %s | grep . && exit 1; ' % ' '.join(gofiles)) if gofiles else ''
    cmd += ('go vet %s && ' % ' '.join(sorted(t))) if t else ''
    return 'fast|2400|pass|' + cmd + FAST_TEST % ' '.join(sorted(pkgs))


def old_map(mb, path=None):
    """The map before the change (parsed), from a file or from the merge base; None when there is none."""
    if path:
        return parse(open(path).read())
    if not mb:
        return None
    r = subprocess.run(['git', 'show', '%s:%s' % (mb, MAP)], capture_output=True, text=True)
    return parse(r.stdout) if r.returncode == 0 else None


def steps(doc, base, given=None, old_path=None):
    graph = go_graph()
    if given is not None:
        b, mb, files = 'the given files', 'none', given
    else:
        b, mb, files = changed(base)
    old = old_map(mb if given is None else None, old_path) if files is not None and MAP in files else None
    out = ['# made by ci/features/features.py steps: the gates first, then harness-contract, fast, then the suites the change needs']
    if files is None:   # no base: everything is touched
        files = ['go.mod'] + tracked()
        sel = every_suite(doc)
        out.append('# no base found (%s, main, origin/main): every suite' % base)
    else:
        sel = select(doc, files, old)
        out.append('# %d files changed against %s (merge base %s): %s' % (len(files), b, mb[:12], ' '.join(n + ('(' + ','.join(os.path.basename(p) for p in o) + ')' if o else '') for n, o in sel) or 'no suite'))
    for g in GATES_FIRST:
        out.append('g-%s|600|pass|%s' % (os.path.basename(g)[:-3], g))
    for g in sorted(os.listdir('ci/gates')):
        if g.endswith('.sh'):   # integrity too: the chain's tree is a clone, the one place it can measure (a synced copy has no .git and fails it)
            out.append('g-%s|600|pass|bash ci/gates/%s' % (g[:-3], g))
    out.append('g-connector-tests|600|pass|ci/connector-tests.sh')
    out.append('harness-contract|900|pass|ci/harness-contract/run.sh harness/fake')
    fast = fast_step(doc, files, graph)
    if fast:
        out.append(fast)
    for s, only in sel:
        out.append('%s|5400|pass|go build -o bin/ ./cmd/... && ci/stack up >/dev/null && ci/features/run.sh %s%s' % (s, s, ''.join(' ' + p for p in only or [])))
    print('\n'.join(out))


def card_steps(doc, base, given=None):
    """One step per suite that has a script of the branch's own (card-<suite>; its nightly scripts in card-<suite>-full), with no Go tests. No fallback base: a base that is not there is a failure."""
    if given is None:
        r = subprocess.run(['git', 'merge-base', base, 'HEAD'], capture_output=True, text=True)
        if r.returncode:
            print('features.py: no merge base of %s and HEAD %s' % (base, r.stderr.strip()), file=sys.stderr); return 1
        given = subprocess.run(['git', 'diff', '--name-only', '--no-renames', r.stdout.strip(), 'HEAD'], capture_output=True, text=True, check=True).stdout.split()
    files = set(given)
    out = ['# the suite scripts this branch adds or changes']
    for name, f in doc['features'].items():
        for kind in ('backend', 'ui'):
            change = scripts(f, kind, full=False)
            for full, tier in ((False, change), (True, [s for s in scripts(f, kind) if s not in change])):
                mine = [p for p, _ in tier if p in files and p.startswith('ci/features/') and os.path.isfile(p)]
                if mine:
                    out.append('card-%s-%s%s|5400|pass|go build -o bin/ ./cmd/... && ci/stack up >/dev/null && ci/features/run.sh %s-%s%s --no-go %s'
                               % (name, kind, '-full' if full else '', name, kind, ' --full' if full else '', ' '.join(mine)))
    out += ['# %s changed: the scripts that use it do not run here; they run on the pull request to main' % p for p in sorted(files) if re.match(r'ci/features/[^/]+/lib/', p)]
    print('\n'.join(out))
    return 0


def main(a):
    if not a:
        print(__doc__); return 2
    doc = load()
    if a[0] == 'check':
        ok = check(doc)
        print('features-map ok (%d features)' % len(doc['features']) if ok else 'features-map FAILED')
        return 0 if ok else 1
    if a[0] == 'owner':
        ents = entries(doc)
        for p in a[1:]:
            o = owner(ents, p); print('%s %s' % (p, ('%s %s' % (o[1], o[2])) if o else 'NONE'))
        return 0
    if a[0] == 'packages':   # what ci/card-check.sh tests; no base: everything
        _, _, files = changed(a[1] if len(a) > 1 else None)
        print('./...' if files is None else ' '.join(sorted(test_packages(doc, files, go_graph())[1]))); return 0
    if a[0] == 'select':
        b, mb, files = changed(a[1] if len(a) > 1 else None)
        if files is None:
            print('no base', file=sys.stderr); return 1
        print('\n'.join(n + ''.join(' ' + p for p in o or []) for n, o in select(doc, files, old_map(mb) if MAP in files else None))); return 0
    if a[0] == 'suite':
        suite(doc, a[1], '--full' in a); return 0
    if a[0] == 'card-steps' and len(a) > 1:
        return card_steps(doc, a[1], a[a.index('--files') + 1:] if '--files' in a else None)
    if a[0] == 'steps':
        given = a[a.index('--files') + 1:] if '--files' in a else None
        om = a[a.index('--old-map') + 1] if '--old-map' in a else None
        steps(doc, a[1] if len(a) > 1 and a[1] not in ('--files', '--old-map') else None, given, om); return 0
    print(__doc__); return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
