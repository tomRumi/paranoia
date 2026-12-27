#!/usr/bin/env python3
"""ci/offbox/summary.py LIST < go-test.json : the verdict of an off-box run (ci/offbox/test.sh) from `go test -json`.

Prints the packages and tests that ran, passed, failed and skipped, and exits 1 on any failure, on a package that did not build, and on ANY skip that LIST
(ci/offbox/box-tests.txt) does not name with `skip <package dir> <Test>`, and on a test listed there that ran in full (the list must not keep a test that runs off the
box now): off the box a test runs or is excluded by name, never skipped quietly (design v3 §5).
"""
import os
import json
import re
import sys

# Every failure is printed where it is met, and once more at the end by reason: an engineer woken by a red card job is given only the last 100 lines / 8000
# bytes of its log (pkg/engine checks.go), after which ci/card-check.sh still adds its own red gates.
END_BYTES, END_LINES, NAMES_BYTES = 5000, 60, 700
SHORT = "agent_orchestrator/"
# how Go, bash and sh say that a program is not there
MISSING = re.compile(r'''exec: \\?"([^"\\]+)\\?": executable file not found|([^\s:"']+): command not found|(?:\bsh|\.sh): \d+: ([^\s:]+): not found''')
FRAMING = re.compile(r"^\s*(=== (RUN|PAUSE|CONT|NAME)|--- (PASS|FAIL|SKIP))|^(FAIL|ok  )\t|^FAIL$|^dbtest: server ")


def said(chunks):
    lines = [x for x in "".join(chunks).split("\n") if x.strip() and not FRAMING.match(x)]
    return [x if len(x) <= 300 else x[:200] + " ... " + x[-90:] for x in lines]


def telling(lines, built=False):
    """The lines in the order they are worth keeping, and whether that order is the printed one: a build error or a panic says why at its start, the rest at its end."""
    start = 0 if built else next((n for n, x in enumerate(lines) if x.startswith("panic:")), None)
    return (lines[::-1], False) if start is None else (lines[start:], True)


def reason(lines, built):
    """What makes two failures the same one: what they said last, without the places and numbers that differ from test to test."""
    pick, _ = telling(lines, built)
    return tuple(re.sub(r"\w*\d\w*", "#", re.sub(r"^\s*\S+_test\.go:\d+: ", "", x)).strip() for x in [y for y in pick if not y.startswith("# ")][:3])


def missing(failures):
    """One line per program the failed tests did not find, with the tests; it goes last, where the end of the log is sure to be read."""
    need = {}
    for name, lines, _, label in failures:
        for m in MISSING.finditer("\n".join(lines)):
            need.setdefault(next(filter(None, m.groups())), {})[label] = True
    out = []
    for program, tests in sorted(need.items())[:8]:
        line = f"offbox: MISSING PROGRAM {program[:60]}, needed by {', '.join(tests)}"
        out.append(line if len(line) <= 200 else line[:196] + " ...")
    return out


def by_reason(failures, budget):
    """The end of the log: one entry per reason, the widest first, each with its reason; those there is no room for are named."""
    groups = {}
    for name, lines, built, label in failures:
        key = reason(lines, built) if lines else name
        groups.setdefault(key, []).append((name, lines, built, label))
    order = sorted(groups.values(), key=lambda g: (not g[0][2], -len(g)))   # build errors, then by how many
    entries = []
    for g in order:
        name, lines, built, _ = g[0]
        head = name[:200]
        if len(g) > 1:
            names, most = ", ".join(x[3] for x in g[1:]), 400 if built else 120   # a package that did not build has no other line to be named on
            names = names if len(names) <= most else names[:most].rpartition(", ")[0] + ", ..."
            head = f"{name[:200]}  (and {len(g) - 1} more for this reason: {names})"
        entries.append((head, *telling(lines, built)))
    cost = lambda x: len(x.encode()) + 7
    fit, size, rows = 0, 0, 0
    for head, pick, _ in entries:   # an entry is shown only with at least its first telling line
        size, rows = size + cost(head) + sum(map(cost, pick[:1])), rows + 1 + len(pick[:1])
        if size > budget - NAMES_BYTES or rows > END_LINES - 2:
            break
        fit += 1
    room, rows, kept = budget - NAMES_BYTES, END_LINES - 2, {}
    by_size = sorted(range(fit), key=lambda i: sum(map(cost, entries[i][1])))
    spare = room - sum(cost(h) + sum(map(cost, p[:1])) for h, p, _ in entries[:fit])
    spare_rows = rows - sum(1 + len(p[:1]) for _, p, _ in entries[:fit])
    for left, i in zip(range(fit, 0, -1), by_size):   # each gets an equal share of what is left, and what a short one leaves goes to the longer ones
        keep, used = entries[i][1][:1], 0
        for x in entries[i][1][1:]:
            if used + cost(x) > spare // left or len(keep) > spare_rows // left:
                break
            keep, used = keep + [x], used + cost(x)
        spare, spare_rows, kept[i] = spare - used, spare_rows - len(keep[1:]), keep
    for i, (head, _, forward) in enumerate(entries[:fit]):
        print(head)
        for x in kept[i] if forward else kept[i][::-1]:
            print("      " + x)
    rest = [label for g in order[fit:] for _, _, _, label in g]
    if rest:
        names = ", ".join(rest)
        print(f"FAIL  {len(rest)} more, their reasons are higher up in the job's log: {names}"[:NAMES_BYTES - 1])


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
    tests, pkgs, output, pkg_output, built, failed_build = {}, {}, {}, {}, {}, {}
    took, server = {}, ""
    for line in sys.stdin:
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            e = json.loads(line)
        except ValueError:
            continue
        p, t, a = e.get("Package", ""), e.get("Test"), e.get("Action")
        if not server and e.get("Output", "").startswith("dbtest: server "):   # every test process that uses a database says it
            server = e["Output"].strip()
        if a == "build-output":   # why a package did not build
            built.setdefault(e.get("ImportPath", ""), []).append(e.get("Output", ""))
            continue
        if t:
            if a == "output":
                output.setdefault((p, t), []).append(e.get("Output", ""))
            elif a in ("pass", "fail", "skip"):
                tests[(p, t)] = a
        elif a == "output":
            pkg_output.setdefault(p, []).append(e.get("Output", ""))
        elif a in ("pass", "fail", "skip"):
            pkgs[p] = a
            if "Elapsed" in e and a != "skip":
                took[p] = e["Elapsed"]
            if e.get("FailedBuild"):
                failed_build[p] = e["FailedBuild"]
    top = {k: v for k, v in tests.items() if "/" not in k[1]}
    count = lambda d, v: sum(1 for x in d.values() if x == v)
    print(f"offbox: packages {len(pkgs)}: {count(pkgs, 'pass')} ok, {count(pkgs, 'fail')} FAILED, {count(pkgs, 'skip')} without tests")
    print(f"offbox: tests (top level) {len(top)}: {count(top, 'pass')} passed, {count(top, 'fail')} FAILED, {count(top, 'skip')} skipped;"
          f" with subtests {len(tests)}: {count(tests, 'pass')} passed, {count(tests, 'fail')} failed, {count(tests, 'skip')} skipped")
    # near the top: the end of a red log is kept for the failures
    if server:
        print(f"offbox: {server}")
    for p, s in sorted(took.items(), key=lambda x: -x[1]):
        print(f"offbox: {s:7.1f}s  {p.removeprefix(SHORT)}")
    bad, failures = 0, []

    def failed(name, lines=(), built=False, label=""):
        failures.append((name, list(lines), built, label or name.split()[-1]))
        print(name)
        pick, forward = telling(list(lines), built)
        for x in pick[:30] if built else pick[:15] if forward else pick[:15][::-1]:
            print("      " + x)

    for (p, t), a in sorted(tests.items()):
        if a == "fail":
            bad += "/" not in t
            lines = said(output.get((p, t), []))
            if lines or not any(k[0] == p and k[1].startswith(t + "/") and v == "fail" for k, v in tests.items()):
                failed(f"FAIL  {p} {t}", lines, label=f"{p.removeprefix(SHORT)} {t}")
        elif a == "skip":
            why = next((o.strip() for o in output.get((p, t), []) if o.strip() and not o.strip().startswith("=== ") and not o.strip().startswith("--- SKIP")), "")
            ok = (p, t.split("/")[0]) in allow
            word = "SKIP (listed)" if ok else "SKIP NOT LISTED"
            line = f"{word}  {p} {t}: {why[:160]}"
            if ok:
                print(line)
            else:
                bad += 1
                failed(line, label=f"{p.removeprefix(SHORT)} {t}")
    for p, a in sorted(pkgs.items()):
        if a != "fail":
            continue
        short, why = p.removeprefix(SHORT), built.get(failed_build.get(p))
        if why:
            bad += 1
            failed(f"FAIL  {p} (did not build)", said(why), True, short)
            continue
        # a test with output and no result was cut off by a timeout, a panic or an exit: another test's failure in the package must not hide it
        cut = [k for k in output if k[0] == p and k not in tests]
        own = pkg_output.get(p, [])
        if cut or any(o.startswith("panic:") for o in own) or not any(k[0] == p and v == "fail" for k, v in tests.items()):
            bad += 1
            names = ", ".join(t for _, t in cut)
            head = f"FAIL  {p} (failed outside a test" + (f"; did not finish: {names[:150]}" if cut else "") + ")"
            failed(head, said(sum((output[k] for k in cut), []) + own), label=f"{short} {names[:80]}".strip())
    skipped = {(p, t.split("/")[0]) for (p, t), a in tests.items() if a == "skip"}
    for p, t in sorted(allow - skipped):
        if (p, t) in tests:
            bad += 1
            failed(f"LISTED BUT RAN  {p} {t}: take it off ci/offbox/box-tests.txt")
    print(f"offbox: {len(allow & skipped)} test(s) excluded by name (ci/offbox/box-tests.txt)")
    # a run that tested (almost) nothing is not green: a broken copy of the tree or a TestMain that never calls m.Run would otherwise pass (786 top-level tests on 2026-11-18)
    floor = int(os.environ.get("OFFBOX_MIN_TESTS") or "700")
    ran = count(top, "pass") + count(top, "fail")
    if ran < floor:
        bad += 1
        failed(f"TOO FEW  {ran} top-level tests ran, fewer than {floor} (OFFBOX_MIN_TESTS; a narrowed run sets it)")
    if failures:
        last = missing(failures)
        print("offbox: what failed, by reason")
        by_reason(failures, END_BYTES - sum(len(x) + 1 for x in last))
        for x in last:
            print(x)
    print("offbox: GREEN" if bad == 0 else f"offbox: {bad} problem(s)")
    return 0 if bad == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
