#!/usr/bin/env python3
"""ci/offbox/summary.py LIST < go-test.json : the verdict of an off-box run (ci/offbox/test.sh) from `go test -json`.

Prints the packages and tests that ran, passed, failed and skipped, and exits 1 on any failure, on a package that did not build, and on ANY skip that LIST
(ci/offbox/box-tests.txt) does not name with `skip <package dir> <Test>`, and on a test listed there that ran in full (the list must not keep a test that runs off the
box now): off the box a test runs or is excluded by name, never skipped quietly (design v3 §5).
"""
import os
import json
import sys


def allowed_skips(path):
    out = set()
    with open(path) as f:
        for line in f:
            w = line.split()
            if len(w) >= 4 and w[0] == "skip":
                out.add(("agent_orchestrator/" + w[1], w[2]))
    return out


def main():
    allow = allowed_skips(sys.argv[1])
    tests, pkgs, output = {}, {}, {}
    for line in sys.stdin:
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            e = json.loads(line)
        except ValueError:
            continue
        p, t, a = e.get("Package", ""), e.get("Test"), e.get("Action")
        if t:
            if a == "output":
                output.setdefault((p, t), []).append(e.get("Output", ""))
            elif a in ("pass", "fail", "skip"):
                tests[(p, t)] = a
        elif a in ("pass", "fail", "skip"):
            pkgs[p] = a
    top = {k: v for k, v in tests.items() if "/" not in k[1]}
    count = lambda d, v: sum(1 for x in d.values() if x == v)
    print(f"offbox: packages {len(pkgs)}: {count(pkgs, 'pass')} ok, {count(pkgs, 'fail')} FAILED, {count(pkgs, 'skip')} without tests")
    print(f"offbox: tests (top level) {len(top)}: {count(top, 'pass')} passed, {count(top, 'fail')} FAILED, {count(top, 'skip')} skipped;"
          f" with subtests {len(tests)}: {count(tests, 'pass')} passed, {count(tests, 'fail')} failed, {count(tests, 'skip')} skipped")
    bad = 0
    for (p, t), a in sorted(tests.items()):
        if a == "fail" and "/" not in t:
            bad += 1
            print(f"FAIL  {p} {t}")
            for o in output.get((p, t), [])[-15:]:
                print("      " + o.rstrip())
        elif a == "skip":
            why = next((o.strip() for o in output.get((p, t), []) if o.strip() and not o.strip().startswith("=== ") and not o.strip().startswith("--- SKIP")), "")
            ok = (p, t.split("/")[0]) in allow
            if not ok:
                bad += 1
            print(f"{'SKIP (listed)' if ok else 'SKIP NOT LISTED'}  {p} {t}: {why[:160]}")
    for p, a in sorted(pkgs.items()):
        if a == "fail" and not any(k[0] == p and v == "fail" for k, v in tests.items()):
            bad += 1
            print(f"FAIL  {p} (did not build, or failed outside a test)")
    skipped = {(p, t.split("/")[0]) for (p, t), a in tests.items() if a == "skip"}
    for p, t in sorted(allow - skipped):
        if (p, t) in tests:
            bad += 1
            print(f"LISTED BUT RAN  {p} {t}: take it off ci/offbox/box-tests.txt")
    print(f"offbox: {len(allow & skipped)} test(s) excluded by name (ci/offbox/box-tests.txt)")
    # a run that tested (almost) nothing is not green: a broken copy of the tree or a TestMain that never calls m.Run would otherwise pass (786 top-level tests on 2026-11-18)
    floor = int(os.environ.get("OFFBOX_MIN_TESTS") or "700")
    ran = count(top, "pass") + count(top, "fail")
    if ran < floor:
        bad += 1
        print(f"TOO FEW  {ran} top-level tests ran, fewer than {floor} (OFFBOX_MIN_TESTS; a narrowed run sets it)")
    print("offbox: GREEN" if bad == 0 else f"offbox: {bad} problem(s)")
    return 0 if bad == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
