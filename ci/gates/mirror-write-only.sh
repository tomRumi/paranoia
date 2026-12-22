#!/usr/bin/env bash
# Design v3 M4 §8, §11: since 0731 a project's skills and slot answers live on its env version (env_versions.skills, .slots). projects.skills and projects.mcp_slots are the mirror
# the binary before 0731 reads on a rollback: written in one place (store.MakeEnvCurrent), read nowhere, dropped by M7's contract migration. This gate fails on any other Go
# file of the product (tests excluded: they may check the mirror) that names them. pkg/configexport/format.go may name mcp_slots: the key of an export from before 0731 (a file
# format, not the column). Shown able to fail: the scan is first applied to planted samples that read the mirror and one that does not.
set -euo pipefail; cd "$(dirname "$0")/../.."
ALLOWED='^(pkg/store/projenv\.go|pkg/configexport/format\.go):'
# A string literal (raw or quoted) that names ao.projects (or projects.skills / projects.mcp_slots) and holds a \bskills\b or \bmcp_slots\b word, whatever the alias (projects., p., pr., none), is a read of the
# mirror, per literal and not per file (a file may name ao.projects in one statement and read env_versions.skills in another). Not counted: comment lines, ev./av. and the alias of any ao.env_versions /
# ao.agent_versions in the same literal, a quoted json key 'skills', a /skills path.
PYSCAN=$(cat <<'PY'
import re,sys
LIT=re.compile(r'`[^`]*`|"(?:[^"\\\n]|\\.)*"')
EX=re.compile(r'\b(ev|av)\.(skills|slots)\b'); W=re.compile(r'\b(skills|mcp_slots)\b'); P=re.compile(r'ao\.projects|\bprojects\.(skills|mcp_slots)\b')
VER=re.compile(r'ao\.(?:env_versions|agent_versions)\s+(?:AS\s+)?([a-z_]\w*)'); PATH=re.compile(r'/skills\b')
for f in sys.argv[2:]:
    if re.search(sys.argv[1], f+":"): continue
    s="".join(l if not l.lstrip().startswith("//") else "\n" for l in open(f).read().splitlines(True))
    for m in LIT.finditer(s):
        t=m.group(0)
        if not P.search(t): continue
        for a in set(VER.findall(t)): t=re.sub(r'\b%s\.(skills|slots)\b'%a,"",t)
        t=PATH.sub("",EX.sub("",t)).replace("'skills'","")
        if W.search(t): print("%s:%d: %s" % (f, s[:m.start()].count("\n")+1, m.group(0).split("\n")[0][:110]))
PY
)
scan() { python3 -I -c "$PYSCAN" "$ALLOWED" "$@"; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
inT() { ( cd "$T" && "$@" ); }   # samples are read by name inside $T: the random temp path is no input of any rule (live-bypass, #124)
printf 'package x\nvar q = `SELECT mcp_slots FROM ao.projects`\n' > "$T/slots.go"
printf 'package x\nvar q = "SELECT av.skills || coalesce(p.skills,0) FROM ao.projects p"\n' > "$T/skills.go"
printf 'package x\nvar q = "SELECT skills FROM ao.projects"\n' > "$T/bare.go"
printf 'package x\nvar q = "SELECT pr.skills FROM ao.projects pr"\n' > "$T/alias.go"
printf 'package x\nvar q = "SELECT 1 FROM ao.projects WHERE projects.skills = 1"\n' > "$T/qualified.go"
printf 'package x\n// mcp_slots in a comment\nvar q = "SELECT ev.slots, ev.skills, av.skills FROM ao.env_versions ev JOIN ao.projects p ON p.id=ev.project_id"\n' > "$T/good.go"
for f in slots skills qualified bare alias; do [ -n "$(inT scan $f.go)" ] || { echo "mirror-write-only: the gate is broken (missed $f.go)"; exit 1; }; done
[ -z "$(inT scan good.go)" ] || { echo "mirror-write-only: the gate is broken (flags good.go)"; exit 1; }
out=$(find cmd pkg web -name '*.go' ! -name '*_test.go' -print0 | xargs -0 python3 -I -c "$PYSCAN" "$ALLOWED")
if [ -n "$out" ]; then echo "$out"; echo "mirror-write-only: projects.skills and projects.mcp_slots are a mirror for a rollback: read env_versions.skills and .slots (store.SlotAnswersSQL, store.RunSkillsSQL)"; exit 1; fi
echo "mirror-write-only ok"
