#!/usr/bin/env bash
# Design 6.7: every host read of a file an agent wrote goes through pkg/agentfs (os.Root, regular files only, size caps). In the packages that read run directories a plain
# os.ReadFile / os.Open / ioutil.ReadFile is therefore a finding: it follows a symlink to an AppRole file, hangs on a FIFO, loads a file the size of the disk.
# Shown able to fail: the rule is first applied to a sample that breaks it and one that does not.
set -euo pipefail; cd "$(dirname "$0")/../.."
RE='(os\.ReadFile|os\.Open|ioutil\.ReadFile|os\.OpenFile)\('
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
inT() { ( cd "$T" && "$@" ); }   # samples are read by name inside $T: the random temp path is no input of any rule (live-bypass, #124)
printf 'package x\nvar _ = os.ReadFile("a")\n' > "$T/bad.go"; printf 'package x\n// os.ReadFile("a") in a comment\nvar _ = tree.ReadFile("a", 1)\n' > "$T/good.go"
scan() { grep -HnE -- "$RE" "$@" 2>/dev/null | grep -vE '^[^:]*:[0-9]+:[[:space:]]*//' || true; }
[ -n "$(inT scan bad.go)" ] && [ -z "$(inT scan good.go)" ] || { echo "agentfs-only: the gate is broken"; exit 1; }
files=$(for f in $(ls pkg/launcher/*.go pkg/broker/*.go 2>/dev/null | grep -v _test.go); do grep -q '^//go:build breakfixture' $f || echo $f; done)   # the rail build's own files are the old way on purpose
out=$(scan $files)
if [ -n "$out" ]; then echo "$out"; echo "agentfs-only: read files of the run directories through pkg/agentfs"; exit 1; fi
echo "agentfs-only ok"
