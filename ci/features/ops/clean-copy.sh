#!/usr/bin/env bash
# M0.1 acceptance: green from a clean copy; a new import, a project word in pkg/, a tagged seed text each fail; build needs no network.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
src=$PWD; T=$(mktemp -d /srv/ao_ci/data/m01.XXXXXX); trap 'rm -rf "$T"' EXIT
fresh() { rm -rf "$T/c"; mkdir "$T/c"; rsync -a --exclude bin --exclude REVISION "$src/" "$T/c/"; }
word=$(printf 'word%s' press)          # built at run time so this file stays generic itself
fresh;             expect_ok   "clean copy: ci/checks.sh is green" "$T/c/ci/checks.sh"
fresh; mkdir -p "$T/c/pkg/contract"; printf 'package contract\nimport _ "golang.org/x/text/unicode/norm"\n' > "$T/c/pkg/contract/plant.go"
expect_fail "planted import of a module not marked direct fails ci/deps.sh" "$T/c/ci/deps.sh"
expect_fail "same plant fails ci/imports.sh (package may import nothing)" "$T/c/ci/imports.sh"
fresh; sed -i '/pgservicefile/d' "$T/c/ci/allowed-deps.txt"
expect_fail "module removed from ci/allowed-deps.txt fails ci/deps.sh" "$T/c/ci/deps.sh"
fresh; printf 'package contract\n// %s\n' "$word" > "$T/c/pkg/contract/w.go"
expect_fail "planted project word in pkg/ fails ci/generic-names.sh" "$T/c/ci/generic-names.sh"
fresh; mkdir -p "$T/c/seed/projects/x"; printf 'This project is about %s.\n' "$word" > "$T/c/seed/projects/x/note.md"
expect_ok   "same word under seed/projects/x/ is allowed" "$T/c/ci/generic-names.sh"
fresh; mkdir -p "$T/c/seed/agents"; printf 'Use the mcp__<server>__<tool> naming.\n' > "$T/c/seed/agents/engineer.md"
expect_fail "seed role text with an angle-bracket tag fails ci/role-lint" "$T/c/ci/role-lint.sh"
fresh; mkdir -p "$T/c/seed/agents"; printf 'Use the mcp__server__tool naming.\n' > "$T/c/seed/agents/engineer.md"
expect_ok   "same text without angle brackets passes ci/role-lint" "$T/c/ci/role-lint.sh"
fresh; printf 'x := "sk-or-%s"\n' v1-abcdef > "$T/c/pkg/contract/k.txt"
expect_fail "secret-looking value fails the canary gate" "$T/c/ci/gates/canary.sh"
fresh; offline_build() { podman run --rm --network none --userns keep-id -v "$T/c":/w:rw -v /usr/local/lib/paranoia/go:/go:ro -v "$T/gocache":/gc:rw -w /w \
    -e GOFLAGS=-mod=vendor -e GOPROXY=off -e CGO_ENABLED=0 -e GOCACHE=/gc -e GOPATH=/gp -e HOME=/tmp "$IMG_ALPINE" /go/bin/go build -o /tmp/ao ./cmd/ao; }
mkdir -p "$T/gocache"; . ops/pins.txt
expect_ok "build with no network at all (podman --network none, GOPROXY=off, vendor)" offline_build
finish
