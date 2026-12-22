#!/usr/bin/env bash
# Design 6.7: the host never runs git in an agent-writable tree. /work/.git is writable by the agent: a hook, core.fsmonitor or core.sshCommand there would run as the app on the host
# and defeat every wall. Nothing in the product may start git at all until the git sync of slice 5, which works on its own bare repository and not on /work. This gate is that rule:
# no non-test Go file may run a program called git. Shown able to fail on a sample.
# The one exception is the skills store (slice 4): Go calls ops/skills/skills.sh, which runs git only on the bare skills.git it writes and on a clone it has just made; reading an agent's clone back
# is done in a container with no network (takeback). The config commit (ops/config/commit.sh) runs git on the owner's config repository, never an agent's, with its hooks off. The second half of this gate holds the script to that: no `git -C` on an existing directory, no git in a path that is not the bare repository.
set -euo pipefail; cd "$(dirname "$0")/../.."
RE='exec\.Command(Context)?\([^)]*"git"'
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
printf 'package x\nvar _ = exec.Command("git", "status")\n' > "$T/bad.go"; printf 'package x\nvar _ = exec.Command("podman", "ps")\n' > "$T/good.go"
grep -qE -- "$RE" "$T/bad.go" && ! grep -qE -- "$RE" "$T/good.go" || { echo "no-host-git: the gate is broken"; exit 1; }
out=$(grep -rnE --include='*.go' -- "$RE" cmd pkg web 2>/dev/null | grep -v '_test.go' || true)
if [ -n "$out" ]; then echo "$out"; echo "no-host-git: the product starts git; it must not run git in a tree an agent wrote"; exit 1; fi
sk=ops/skills/skills.sh
! grep -nE 'git -C|G -C "\$dir"' "$sk" | grep -v 'checkout -q -B' || { echo "no-host-git: $sk runs git in a directory other than the clone it just made"; exit 1; }
grep -q 'takeback' "$sk" && grep -q 'podman run --rm --network none' "$sk" || { echo "no-host-git: $sk does not read an agent's clone back in a container"; exit 1; }
gs=ops/git/gitsync.sh
# the git sync script (slice 5): git runs on the bare repository (--git-dir) and on directories it just made; an agent's /work is touched only in the helper container (no network, read-only root, no caps)
! grep -nE 'git -C|G -C|--work-tree="?\$work' "$gs" || { echo "no-host-git: $gs runs git in an agent's directory on the host"; exit 1; }
grep -q 'podman run --rm' "$gs" && grep -q -- '--network none' "$gs" && grep -q -- '--read-only' "$gs" && grep -q -- '--cap-drop ALL' "$gs" || { echo "no-host-git: $gs does not do its work in a helper with no network, read-only root and no capabilities"; exit 1; }
! grep -nE '^[^#]*(\bG |\bgit )[^|]*"\$work"' "$gs" | grep -v 'helper\|-v "\$work"' || { echo "no-host-git: $gs names an agent directory in a host git call"; exit 1; }
cc=ops/config/commit.sh
# the config commit (the Settings page's export, setting config_repo): git on the owner's config working copy only, with that copy's hooks, fsmonitor and ssh command off
grep -q 'core.hooksPath=/dev/null' "$cc" && grep -q 'core.fsmonitor=false' "$cc" && grep -q -- '--no-verify' "$cc" || { echo "no-host-git: $cc may run a hook of the config repository"; exit 1; }
echo "no-host-git ok"
