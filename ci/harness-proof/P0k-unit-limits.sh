#!/usr/bin/env bash
# Proof 0k: the long-running units the 2026-12-07 OOM concerned carry memory bounds (review 2026-12-12 B3): ao, both Forgejo runners and ollama each have MemoryHigh below
# MemoryMax, so one of them that grows is throttled, then killed and restarted by itself, instead of the kernel's global OOM killing whatever it picks (it took claude-rc too).
# The values come from a measurement on a running box. Read from where each unit is written: ops/units/ao.service, the runner scripts' unit text, and the
# drop-in ops/memory/install.sh puts on ollama (which may be the box's own unit from Ollama's script).
# And no package upgrade restarts a runner mid-job: on 2026-12-17 needrestart (after apt dist-upgrade) restarted forgejo-gates-runner and killed a 52-min gates run with no
# reason in its log. Each runner script writes a needrestart override (/etc/needrestart/conf.d) for its own unit; a reboot or the script's own restart picks up new libraries.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
bytes() { local v=$1; case $v in *G) echo $(( ${v%G} * 1073741824 ));; *M) echo $(( ${v%M} * 1048576 ));; *[0-9]) echo "$v";; *) echo 0;; esac; }
for f in ops/units/ao.service ops/forgejo/runner.sh ops/forgejo/gates-runner.sh ops/units/ollama-limits.conf; do
  hi=$(sed -n 's/^MemoryHigh=//p' "$f" | head -n1); mx=$(sed -n 's/^MemoryMax=//p' "$f" | head -n1)
  [ -n "$hi" ] && [ -n "$mx" ] && [ "$(bytes "$hi")" -gt 0 ] && [ "$(bytes "$hi")" -lt "$(bytes "$mx")" ] && pass "$f: MemoryHigh=$hi below MemoryMax=$mx" || fail "$f: MemoryHigh='$hi' MemoryMax='$mx'"
done
grep -q 'ollama-limits.conf' ops/memory/install.sh && pass "ops/memory/install.sh installs the ollama drop-in" || fail "nothing installs ops/units/ollama-limits.conf"
for u in runner:forgejo-runner gates-runner:forgejo-gates-runner; do f=ops/forgejo/${u%%:*}.sh n=${u#*:}
  grep -qF "/etc/needrestart/conf.d/$n.conf" "$f" && grep -qF "qr(^$n\\.service\$)} = 0;" "$f" && pass "$f: needrestart never restarts $n" || fail "$f: no needrestart override for $n"
done
finish
