#!/usr/bin/env bash
# ops/config/commit.sh DIR MESSAGE : commits the config export's files in the git working copy DIR (the setting config_repo, pkg/configexport Commit), as ao-export. The paths come
# on stdin, NUL-separated: the files written and the ones removed, so whatever else DIR holds (a README, a project's own files) is neither staged nor committed. Prints
# "<commit> made", or "<commit> same" when nothing had changed ("none same" on a repository with no commit yet). The working copy's own hooks, fsmonitor and ssh command are off:
# DIR is the owner's, but a hook there would run as the app. Nothing is pushed.
set -euo pipefail
dir=$1; msg=$2
[ -d "$dir/.git" ] || { echo "commit: $dir is not a git working copy (it has no .git)" >&2; exit 1; }
G() { git --git-dir="$dir/.git" --work-tree="$dir" -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.sshCommand=false -c diff.external= -c core.attributesFile=/dev/null -c core.pager=cat -c user.name=ao-export -c user.email=ao-export@localhost "$@"; }
cd "$dir"
paths=()
while IFS= read -r -d '' p; do
  case $p in /*|*..*) echo "commit: $p is not a path of the config repository" >&2; exit 1 ;; esac
  # a path that is neither there nor tracked (removed before git knew it) has nothing to stage
  if [ -e "$p" ] || G ls-files --error-unmatch -- "$p" >/dev/null 2>&1; then paths+=("$p"); fi
done
# only these paths are staged and committed: what the owner has staged in DIR stays staged, out of this commit
if [ ${#paths[@]} -eq 0 ] || { G add -A -- "${paths[@]}" && G diff --cached --quiet -- "${paths[@]}"; }; then echo "$(G rev-parse -q --verify HEAD || echo none) same"; exit 0; fi
G commit -q --no-verify -m "$msg" -- "${paths[@]}"
echo "$(G rev-parse HEAD) made"
