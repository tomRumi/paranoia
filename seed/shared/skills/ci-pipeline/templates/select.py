#!/usr/bin/env python3
"""Which test suites a change needs, by test-map.json. Run from the repository's root. Python 3.8 or newer, no packages.

  select.py BASE           the commands of the suites, one per line, for the files changed since BASE (a commit or branch);
                           files that are not committed yet count too
  select.py --why BASE     the same with the reason of each suite
  select.py --check        the map holds: every entry names something that is there, is listed once and leads to a suite, every suite exists
                           and is used; files without an entry are named, which is no fault

An entry that ends in / is a folder, any other is one file. The longest matching entry wins. A file without an entry runs everything.
"""
import json, subprocess, sys

def git(*args):
    r = subprocess.run(["git", "-c", "core.quotePath=false", *args], capture_output=True, text=True)
    if r.returncode:
        sys.exit("select: git %s: %s" % (args[0], r.stderr.strip()))
    return [f for f in r.stdout.split("\0") if f]

def fits(name, path):
    return path.startswith(name) if name.endswith("/") else path == name

def entry(m, path):
    """(kind, suites) of the longest entry that fits the path; (None, None) when nobody listed it."""
    best = ("", None, None)
    for kind, names in (("everything", m["everything"]), ("text", m["text_only"]), ("paths", m["paths"])):
        for name in names:
            if fits(name, path) and len(name) > len(best[0]):
                best = (name, kind, names[name] if kind == "paths" else None)
    return best[1], best[2]

def choose(m, files):
    why = {s: "always" for s in m["always"]}
    for f in files:
        kind, suites = entry(m, f)
        if kind == "text":
            continue
        reason = f if kind == "paths" else f + (" runs everything" if kind else " has no entry, so everything runs")
        for s in suites if kind == "paths" else m["suites"]:
            why.setdefault(s, reason)
    return [(s, why[s]) for s in m["suites"] if s in why]

def check(m, files):
    names = [*m["everything"], *m["text_only"], *m["paths"]]
    bad = ["the entry %s matches no file" % n for n in names if not any(fits(n, f) for f in files)]
    bad += ["the entry %s leads to no suite" % n for n, v in m["paths"].items() if not v]
    bad += ["the entry %s is listed twice" % n for n in sorted(set(names)) if names.count(n) > 1]
    used = {s for v in m["paths"].values() for s in v} | set(m["always"])
    bad += ["the suite %s is not defined" % s for s in sorted(used - set(m["suites"]))]
    bad += ["the suite %s is never chosen by a path" % s for s in m["suites"] if s not in used]
    return bad

def main(args):
    with open("test-map.json", encoding="utf-8") as f:
        m = json.load(f)
    if args == ["--check"]:
        files = git("ls-files", "-z")
        bad, loose = check(m, files), [f for f in files if entry(m, f)[0] is None]
        if loose:
            print("no entry, so these run everything (%d): %s" % (len(loose), ", ".join(loose[:10])))
        print("\n".join(bad) or "test-map ok")
        return 1 if bad else 0
    why = "--why" in args
    base = [a for a in args if a != "--why"]
    if len(base) != 1:
        print(__doc__); return 2
    # both sides of a rename count; the comparison starts where the branch left BASE
    files = git("diff", "--name-only", "--no-renames", "-z", base[0] + "...HEAD")
    files += git("diff", "--name-only", "--no-renames", "-z", "HEAD") + git("ls-files", "--others", "--exclude-standard", "-z")
    for s, reason in choose(m, files):
        print("%s\t# %s: %s" % (m["suites"][s], s, reason) if why else m["suites"][s])
    return 0

if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
