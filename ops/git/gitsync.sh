#!/usr/bin/env bash
# How work moves between agents (design 9.4, backlog M5.3). A project that keeps its work in git has a bare repository, <dir>/<project>.git, which only this script and the people who run it touch,
# with hooks off and every object checked (transfer.fsckObjects). An agent's /work is one clone per agent per card. The host NEVER runs git in an agent-writable tree: everything that reads
# or writes one happens in a short-lived helper container with no network, no capabilities, a read-only root and no secrets (gate ci/gates/no-host-git.sh holds this file to that).
#   gitsync.sh init <bare> [<source-dir>]            make the bare repository (main; the files of <source-dir>, if given, as its first commit). Idempotent.
#   gitsync.sh prepare <bare> <work> <image> <branch>  BEFORE a wake: in a helper (<work> rw, the bare repository read-only) clone it into <work> if it is empty, fetch <branch> from it and bring the
#                                                    clone up to it (a fast-forward, else a merge); with no such branch yet, start it. main is fetched too, as origin/main: the run reads it as it is now. A conflict stops: exit 3, "CONFLICT file file ..." on stdout, nothing changed.
#   gitsync.sh takeback <bare> <work> <image> <branch>  AFTER an rw wake: in a helper (<work> read-only) bundle <branch>; then, here, fetch THAT ONE ref from the bundle into the bare repository
#                                                    (a bundle is data: no hook runs, objects are checked, nothing else in it is taken). Work that is NOT on <branch> (uncommitted or untracked files, commits on another branch, an unreadable /work)
#                                                    is an error, exit 7, in words: the run's work is not taken back, and the engine blocks the card with that sentence.
#   gitsync.sh diff <bare> <branch>                  what <branch> changes against main, read from the bare repository only (no agent tree, no external diff or text conversion; output capped at 200000 bytes, and then its last line says so).
#                                                    With no such branch yet, nothing: the card has changed no file. The product's own record of the changed files (design 6.6 evidence kind files).
#   gitsync.sh update <bare> <branch>                before the code host's CI is read, and before a publish: main brought into <branch>, on the bare repository only (git merge-tree: no tree
#                                                    on disk). Prints the branch's head; nothing when the branch is missing or holds nothing beyond main. A conflict: exit 3, "CONFLICT" and then
#                                                    one file per line, and the branch stays as it was.
#   gitsync.sh has <bare> <rev>                      exit 0 when the bare repository holds the commit <rev> (the product asks before it goes to the code host for it).
#   gitsync.sh snapshot <bare> <work> <image> [<rev>]  an agent's /work with no card (a chat, a check): in a helper, clone the repository into <work> if it is empty and put the tree at <rev> (a full
#                                                    commit id), with no <rev> at main, as a detached head. The tree is reset every time (nothing in it is kept, nothing is ever taken back). A <rev> the repository does not hold: exit 10.
#   prepare, takeback and snapshot exit 9 when <image> is not on this box.
# A project whose repository is on the code host (LLD 4.2) keeps <bare> as the host's working copy. git talks to the host HERE, on <bare> only (the helpers keep --network none); the token
# comes in the environment (GIT_CONFIG_* = http.extraHeader), never on a command line:
#   gitsync.sh pull <bare> <url> <branch> [<base>]   BEFORE prepare: make <bare> if missing; main from the host's <base> (default main; the host is main's one source); the host's <branch>, when it has one, brought
#                                                    into <bare> if it is ahead (a <bare> that is ahead keeps its commits: the next push sends them). Both moved on: exit 8, in words. An empty <branch>: main only.
#   gitsync.sh push <bare> <url> <branch> [<base>]   AFTER takeback: <branch> to the host, never forced (a host that moved on refuses it, in git's words).
# A push the host refused leaves the box's branch kept under refs/unpushed/ (this box only, never pushed):
#   gitsync.sh keep <bare> <branch> <ref>           <ref> := what <branch> holds
#   gitsync.sh setaside <bare> <branch> <ref>       drop <branch> while it is exactly what <ref> keeps, so the next pull takes the host's
#   gitsync.sh kept <bare>                          the kept refs
#   gitsync.sh forget <bare> <ref>                  drop one kept ref (its card is Done)
set -euo pipefail
export GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
G() { git -c http.followRedirects=false -c core.hooksPath=/dev/null -c core.fsmonitor=false -c protocol.file.allow=always -c transfer.fsckObjects=true "$@"; }
# the helper: the same flags for both directions. HOME is a tmpfs; the configuration that matters comes from the environment and beats whatever a hostile .git/config says.
helper() { # <podman run arguments after the flags: mounts, -e, the image, the command>
  podman run --rm --name "aogit-$(date +%s)-$$-$RANDOM" --label ao.git=1 --timeout 120 --network none --read-only --cap-drop ALL --security-opt no-new-privileges --userns keep-id:uid=2001,gid=2001 --user 2001:2001 \
    --memory 512m --pids-limit 128 --tmpfs /tmp:rw,noexec,nosuid,size=64m -e HOME=/tmp \
    -e GIT_CONFIG_NOSYSTEM=1 -e GIT_TERMINAL_PROMPT=0 -e GIT_AUTHOR_NAME=agent_orchestrator -e GIT_AUTHOR_EMAIL=paranoia@localhost -e GIT_COMMITTER_NAME=agent_orchestrator -e GIT_COMMITTER_EMAIL=paranoia@localhost \
    -e GIT_CONFIG_COUNT=5 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0='*' -e GIT_CONFIG_KEY_1=core.hooksPath -e GIT_CONFIG_VALUE_1=/dev/null \
    -e GIT_CONFIG_KEY_2=core.fsmonitor -e GIT_CONFIG_VALUE_2=false -e GIT_CONFIG_KEY_3=protocol.file.allow -e GIT_CONFIG_VALUE_3=always -e GIT_CONFIG_KEY_4=core.sshCommand -e GIT_CONFIG_VALUE_4=false \
    "$@"
}
# a helper image that is not on this box is exit 9 (prepare and takeback), said in words before podman is asked to start it: podman would try to pull a localhost image and fail on the network
needimage() { podman image exists "$1" || { echo "the image $1 is not built on this box" >&2; exit 9; }; }
mkbare() { [ -d "$1" ] || { mkdir -p "$1"; G init -q --bare -b main "$1"; G --git-dir="$1" config core.hooksPath /dev/null; G --git-dir="$1" config transfer.fsckObjects true; }; }
cmd=${1:?usage: gitsync.sh init|prepare|takeback|snapshot|update|has|diff|pull|push|keep|setaside|kept|forget ...}; shift
case $cmd in
init)
  bare=$1; src=${2:-}
  mkbare "$bare"
  if [ -n "$src" ] && ! G --git-dir="$bare" rev-parse -q --verify refs/heads/main >/dev/null 2>&1; then
    w=$(mktemp -d); idx=$(mktemp -u); trap 'rm -rf "$w" "$idx"' EXIT
    cp -R "$src"/. "$w"/; rm -rf "$w/.git"
    export GIT_INDEX_FILE=$idx
    G --git-dir="$bare" --work-tree="$w" add -A -f . >/dev/null
    tree=$(G --git-dir="$bare" write-tree)
    c=$(G --git-dir="$bare" -c user.name=agent_orchestrator -c user.email=paranoia@localhost commit-tree "$tree" -m "seed: the project's first files")
    G --git-dir="$bare" update-ref refs/heads/main "$c"
  fi
  echo "$bare" ;;
prepare)
  bare=$1; work=$2; image=$3; branch=$4; needimage "$image"
  helper -v "$work":/work:rw -v "$bare":/repo:ro -e B="$branch" "$image" sh -c '
    set -e; cd /work
    if [ ! -e .git ]; then git clone -q --no-hardlinks /repo . 2>/tmp/err || { echo "cannot clone the project repository into /work: $(tr "\n" " " </tmp/err)" >&2; exit 4; }; fi
    git ls-remote --exit-code /repo "refs/heads/$B" >/dev/null 2>/tmp/err && has=1 || { rc=$?; [ "$rc" = 2 ] || { echo "cannot read the project repository: $(tr "\n" " " </tmp/err)" >&2; exit 5; }; has=0; }
    if [ "$has" = 1 ]; then
      git fetch -q /repo "+refs/heads/$B:refs/remotes/origin/$B"
      if git show-ref -q --verify "refs/heads/$B"; then
        git checkout -q "$B" 2>/dev/null || { echo "CONFLICT $(git status --porcelain | cut -c4- | tr "\n" " ")"; exit 3; }
        if ! git merge -q --no-edit "origin/$B" >/dev/null 2>&1; then
          f=$(git diff --name-only --diff-filter=U | tr "\n" " "); [ -n "$f" ] || f=$(git status --porcelain | cut -c4- | tr "\n" " ")
          git merge --abort >/dev/null 2>&1 || true; echo "CONFLICT $f"; exit 3
        fi
      else
        git checkout -q -B "$B" "origin/$B" 2>/dev/null || { echo "CONFLICT $(git status --porcelain | cut -c4- | tr "\n" " ")"; exit 3; }
      fi
    else
      git checkout -q -B "$B"
    fi
    # main as the project has it now (pull made it the code host main): a run reads the merged result with git show origin/main:PATH, no network needed (the Live check after a publish)
    # a repository made without --from has no main yet: nothing to fetch then
    if git ls-remote --exit-code /repo refs/heads/main >/dev/null 2>/tmp/err; then
      git fetch -q /repo "+refs/heads/main:refs/remotes/origin/main" 2>/tmp/err || { echo "cannot read main of the project repository: $(tr "\n" " " </tmp/err)" >&2; exit 5; }
    else
      [ $? -eq 2 ] || { echo "cannot read main of the project repository: $(tr "\n" " " </tmp/err)" >&2; exit 5; }
    fi' ;;
takeback)
  bare=$1; work=$2; image=$3; branch=$4; needimage "$image"; out=$(mktemp -d); chmod 777 "$out"; trap 'rm -rf "$out"' EXIT
  # The helper first checks that nothing the agent did is left outside the card's branch (exit 7, in words): a take-back that ships only the branch and says nothing about the rest ends
  # "ok" for a run whose work the next agent never sees (slice-5 recheck N1). Only then is the branch bundled.
  helper -v "$work":/in:ro -v "$out":/out:rw -e B="$branch" "$image" sh -c '
    cd /in
    git rev-parse --git-dir >/dev/null 2>/out/err || { echo "the agent copy of the project is not a readable git repository: $(tr "\n" " " </out/err)" >&2; exit 7; }
    git rev-parse -q --verify "refs/heads/$B" >/dev/null || { echo "the card branch $B is missing from the agent copy of the project, so its work cannot be taken back" >&2; exit 7; }
    dirty=$(git --no-optional-locks status --porcelain 2>/out/err) || { echo "cannot read the state of the agent copy of the project: $(tr "\n" " " </out/err)" >&2; exit 7; }
    stray=$(git rev-list --branches HEAD --not "refs/heads/$B" 2>/out/err | wc -l) || stray=0
    if [ -n "$dirty" ] || [ "$stray" -gt 0 ]; then
      m="the agent left work that is not on the card branch $B (commit it there):"
      [ -z "$dirty" ] || m="$m uncommitted changes in: $(printf "%s\n" "$dirty" | head -n 10 | cut -c4- | tr "\n" " ")"
      [ "$stray" -eq 0 ] || m="$m $stray commit(s) not on $B (the checkout is on $(git branch --show-current | grep . || echo a detached head))"
      echo "$m" >&2; exit 7
    fi
    git bundle create /out/x.bundle "refs/heads/$B" >/dev/null 2>/out/err || { echo "cannot bundle $B: $(tr "\n" " " </out/err)" >&2; exit 6; }'
  G --git-dir="$bare" fetch -q "$out/x.bundle" "refs/heads/$branch:refs/heads/$branch"; echo "$branch" ;;
update)
  bare=$1; branch=$2
  h=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/$branch^{commit}") || exit 0
  m=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/main^{commit}")
  if G --git-dir="$bare" merge-base --is-ancestor "$h" "$m"; then exit 0; fi   # nothing beyond main
  # printed: the head, and after it the commit of main that this update brought in, if it did
  if G --git-dir="$bare" merge-base --is-ancestor "$m" "$h"; then
    b=""   # our own merge at the tip (its push may have failed last time) is still said
    if [ "$(G --git-dir="$bare" log -1 --format='%ce %s' "$h")" = "paranoia@localhost Merge main into $branch" ]; then b=$(G --git-dir="$bare" rev-parse -q --verify "$h^2") || b=""; fi
    echo "$h $b"; exit 0
  fi
  rc=0; out=$(G --git-dir="$bare" merge-tree --write-tree --name-only --no-messages "$h" "$m") || rc=$?
  if [ "$rc" = 1 ]; then echo CONFLICT; printf '%s\n' "$out" | tail -n +2; exit 3; fi
  [ "$rc" = 0 ] || exit "$rc"
  c=$(G --git-dir="$bare" -c user.name=agent_orchestrator -c user.email=paranoia@localhost commit-tree "$out" -p "$h" -p "$m" -m "Merge main into $branch")
  G --git-dir="$bare" update-ref "refs/heads/$branch" "$c" "$h"
  echo "$c $m" ;;
has)
  [[ $2 =~ ^[0-9a-f]{7,40}$ ]] || exit 1
  G --git-dir="$1" cat-file -e "$2^{commit}" 2>/dev/null ;;
snapshot)
  bare=$1; work=$2; image=$3; rev=${4:-}; needimage "$image"
  [ -z "$rev" ] || [[ $rev =~ ^[0-9a-f]{7,40}$ ]] || { echo "$rev is not a commit id" >&2; exit 2; }
  helper -v "$work":/work:rw -v "$bare":/repo:ro -e R="$rev" "$image" sh -c '
    set -e; cd /work
    if [ ! -e .git ]; then git clone -q --no-hardlinks /repo . 2>/tmp/err || { echo "cannot clone the project repository into /work: $(tr "\n" " " </tmp/err)" >&2; exit 4; }; fi
    git fetch -q /repo "+refs/heads/main:refs/remotes/origin/main" 2>/tmp/err || { echo "cannot read main of the project repository: $(tr "\n" " " </tmp/err)" >&2; exit 5; }
    t=${R:-origin/main}
    git cat-file -e "$t^{commit}" 2>/dev/null || { echo "the project repository does not hold the revision $R" >&2; exit 10; }
    git checkout -q -f --detach "$t" && git clean -qfdx' ;;
diff)
  bare=$1; branch=$2
  G --git-dir="$bare" rev-parse -q --verify "refs/heads/$branch" >/dev/null 2>&1 || exit 0
  G --git-dir="$bare" diff --no-ext-diff --no-textconv --no-color --binary "refs/heads/main...refs/heads/$branch" | {
    # the rest is read too: git must not meet a closed pipe, which pipefail makes a failure of the whole record
    head -c 200000; more=$(head -c 1 | wc -c); cat >/dev/null
    [ "$more" -eq 0 ] || printf '\n[cut: this record holds the first 200000 bytes of the change; the branch holds all of it]\n'; } ;;
pull)
  bare=$1; url=$2; branch=$3; base=${4:-main}; mkbare "$bare"
  G --git-dir="$bare" fetch -q --no-tags "$url" "+refs/heads/$base:refs/heads/main"   # the host's base branch is main here
  rc=2; [ -z "$branch" ] || { rc=0; G --git-dir="$bare" ls-remote --exit-code "$url" "refs/heads/$branch" >/dev/null || rc=$?; }
  [ "$rc" = 0 ] || [ "$rc" = 2 ] || exit "$rc"   # 2: the host has no such branch yet (or none was asked for)
  if [ "$rc" = 0 ]; then
    G --git-dir="$bare" fetch -q --no-tags "$url" "+refs/heads/$branch:refs/remotes/host/$branch"
    r=$(G --git-dir="$bare" rev-parse "refs/remotes/host/$branch")
    if ! l=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/$branch"); then G --git-dir="$bare" update-ref "refs/heads/$branch" "$r"
    elif G --git-dir="$bare" merge-base --is-ancestor "$l" "$r"; then G --git-dir="$bare" update-ref "refs/heads/$branch" "$r" "$l"
    elif ! G --git-dir="$bare" merge-base --is-ancestor "$r" "$l"; then
      echo "the card branch $branch on the code host and the copy on this box have both moved on: a person has to settle it (on the host: ${r:0:12}, here: ${l:0:12})" >&2; exit 8
    fi
  fi
  echo "$branch" ;;
push)
  bare=$1; url=$2; branch=$3
  G --git-dir="$bare" push -q --no-verify "$url" "refs/heads/$branch:refs/heads/$branch"; echo "$branch" ;;
keep)     # <bare> <branch> <ref>: remember in <ref> what <branch> holds (the host refused its push)
  G --git-dir="$1" update-ref "$3" "refs/heads/$2" ;;
setaside) # <bare> <branch> <ref>: drop <branch> only while it is still what <ref> keeps
  G --git-dir="$1" update-ref -d "refs/heads/$2" "$3" ;;
kept)     # <bare>
  G --git-dir="$1" for-each-ref --format='%(refname)' refs/unpushed ;;
forget)   # <bare> <ref>: nothing outside refs/unpushed/
  [[ $2 == refs/unpushed/* ]] || { echo "$2 is not a kept ref" >&2; exit 2; }
  G --git-dir="$1" update-ref -d "$2" ;;
*) echo "unknown command $cmd" >&2; exit 2 ;;
esac
