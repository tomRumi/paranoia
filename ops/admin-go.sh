# sourced by ops/vendor.sh and ops/fmt.sh. The Mac has no Go; the box's CI user runs unreviewed code, so nothing of its trees or its output may come back into this checkout.
# admin_go '<shell command>' : this working tree as it is (tracked files with their edits, untracked ones not ignored; vendor/ left out) is unpacked in a fresh scratch directory of the box's
# admin user (no sudo), the command runs there with root's Go (/usr/local/lib/paranoia/go, read only for the admin) and the admin's own caches, and the directory is removed. Its stdout is the
# command's; messages go to stderr.
wt_tree() { # a git tree of the working tree, made in a scratch index (the real index is not touched)
  local i rc=0; i=$(mktemp); cp "$(git rev-parse --git-path index)" "$i"
  { GIT_INDEX_FILE=$i git add -A . && GIT_INDEX_FILE=$i git rm -r -q --cached --ignore-unmatch vendor && GIT_INDEX_FILE=$i git write-tree; } || rc=$?
  rm -f "$i"; return $rc
}
admin_go() {
  [ -n "${BOX_ADMIN:-}" ] || . "$(git rev-parse --show-toplevel)/ops/box-env.sh"   # the box's ssh names
  local tree; tree=$(wt_tree)
  git archive --format=tar "$tree" | ssh "$BOX_ADMIN" "set -e; d=\$(mktemp -d); trap 'chmod -R u+w \"\$d\"; rm -rf \"\$d\"' EXIT; cd \"\$d\"; tar -x
    export PATH=/usr/local/lib/paranoia/go/bin:/usr/bin:/bin GOCACHE=\$HOME/.cache/ao-go/build GOMODCACHE=\$HOME/.cache/ao-go/mod GOPATH=\$HOME/.cache/ao-go/path GOTOOLCHAIN=local CGO_ENABLED=0
    $1"
}
