#!/usr/bin/env bash
# How work moves between agents (design 9.4, backlog M5.3). A project that keeps its work in git has a bare repository, <dir>/<project>.git, which only this script and the people who run it touch,
# with hooks off and every object checked (transfer.fsckObjects). An agent's /work is one clone per agent per card. The host NEVER runs git in an agent-writable tree: everything that reads
# or writes one happens in a short-lived helper container with no network, no capabilities, a read-only root and no secrets (gate ci/gates/no-host-git.sh holds this file to that).
#   gitsync.sh init <bare> [<source-dir>]            make the bare repository (main; the files of <source-dir>, if given, as its first commit). Idempotent.
#   gitsync.sh prepare <bare> <work> <image> <branch> [ro]  BEFORE a wake: in a helper (<work> rw, the bare repository read-only) clone it into <work> if it is empty, fetch <branch> from it and bring the
#                                                    clone up to it (a fast-forward, else a merge); with no such branch yet, start it. main is fetched too, as origin/main: the run reads it as it is now. A conflict stops: exit 3, "CONFLICT file file ..." on stdout, nothing changed.
#                                                    With "ro" (a run that only reads) the clone follows <branch>, a rewritten one too; uncommitted changes and commits the branch never had stay. Prints <branch>'s commit when HEAD is it (with "ro": and no tracked file is changed), else nothing.
#   gitsync.sh takeback <bare> <work> <image> <branch>  AFTER an rw wake: in a helper (<work> read-only) bundle <branch>; then, here, fetch THAT ONE ref from the bundle into the bare repository
#                                                    (a bundle is data: no hook runs, objects are checked, nothing else in it is taken). The bundle holds only what the bare repository does not. Work that is NOT on <branch> (uncommitted or untracked files, commits on another branch, an unreadable /work)
#                                                    is an error, exit 7, in words: the run's work is not taken back, and the engine blocks the card with that sentence.
#                                                    With "committed" (a run ended for filling the disk, which could not tidy up) the branch is taken all the same; what is left beside it: exit 13, in words.
#   gitsync.sh diff <bare> <branch>                  what <branch> changes against main, read from the bare repository only (no agent tree, no external diff or text conversion; output capped at 200000 bytes, and then its last line says so).
#                                                    With no such branch yet, nothing: the card has changed no file. The product's own record of the changed files (design 6.6 evidence kind files).
#   gitsync.sh update <bare> <branch>                before the code host's CI is read, and before a publish: main brought into <branch>, on the bare repository only (git merge-tree: no tree
#                                                    on disk). Prints the branch's head; nothing when the branch is missing or holds nothing beyond main. A conflict: exit 3, "CONFLICT" and then
#                                                    one file per line, and the branch stays as it was. The merge rules (.gitattributes) are main's: a bare repository reads none by itself,
#                                                    and a branch cannot bring its own. Needs git 2.41 or newer (--attr-source).
#                                                    A new numbered file of the branch whose number main holds already, or a lower one, is renamed in that same merge (renumber): one line
#                                                    "old<TAB>new" each follows the head. When that cannot be done for certain: exit 12, "UNNUMBERED" and the reason, and the branch stays as it was.
#   gitsync.sh renumber <bare> <main> <tree>         the tree an update commits for <tree>, git's clean merge with <main>, and after it one "old<TAB>new" line per renamed file. Numbered files
#                                                    are those .gitattributes on <main> marks `numbered` (NNNN_name). Those <tree> adds whose number is not above the highest <main> holds in that
#                                                    folder take the next free ones, in their order. On the lines the branch wrote, the file's name (with or without its ending), "migration NNNN"
#                                                    and "version=NNN" follow. Unclear (exit 12, the reason on stdout): a bare number there, two folders, a removed or renamed numbered file of
#                                                    <main>, two new files with one number, an odd name or a link, or a git without `check-attr --source`.
#   gitsync.sh barenumbers <file-name>...            of the "path<TAB>line" lines on stdin, those that name one of these new files by its bare number in a way renumber does not follow: in a
#                                                    document, a comment or quotes, and not beside a word for a file mode (the gate ci/gates/migration-compat.sh asks the same before a hand-in).
#   gitsync.sh head <bare> <branch>                  the commit <branch> holds; nothing when the branch is missing or holds nothing beyond main.
#   gitsync.sh unseen <bare> <head> [<seen>]         the commits of <head> that nobody who saw <seen> has seen, one "sha<TAB>author<TAB>subject" a line: all beyond <seen> and main but clean merges of
#                                                    main (two parents, one of them main's, the tree exactly what git merges by itself, or what renumber makes of that). No <seen>, or one <head> does not build on: everything beyond main.
#   gitsync.sh compare <bare>                        which cards change the same place as the first one. stdin, NUL-ended records: "C <key>", then "P <from> <to> <path>" for each place that card names
#                                                    (0 0: the whole file). Per card two commits on main, kept in a temporary object folder: main with each named place replaced by a line holding the
#                                                    card's key, and main with what card/<key> changed so far. The first card's places are merged with both of every other; a file git cannot merge is
#                                                    one line "X<TAB>key<TAB>file". "F<TAB>path": a place of the first card that is no file on main (a folder). Paths and numbers are data, never run.
#   gitsync.sh handmerge <bare> <head> <seen>        when every commit of <head> beyond <seen> and main is a merge of main: what those merges settled by hand (the difference to what git merges by
#                                                    itself). Exit 14 when that is not so, or not all of it can be shown (no commit, a binary or -diff file, a conflict settled without a line, over 20000 bytes).
#   gitsync.sh tip <bare>                           the commit time of main; nothing when there is no main.
#   gitsync.sh has <bare> <rev>                      exit 0 when the bare repository holds the commit <rev> (the product asks before it goes to the code host for it).
#   gitsync.sh snapshot <bare> <work> <image> [<rev>]  an agent's /work with no card (a chat, a check): in a helper, clone the repository into <work> if it is empty and put the tree at <rev> (a full
#                                                    commit id), with no <rev> at main, as a detached head, and print that commit. The tree is reset every time (nothing in it is kept, nothing is ever taken back). A <rev> the repository does not hold: exit 10.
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
# The helpers of one project take turns when they write to <bare>: a lock on <bare>.lock (nothing may delete that file), held for the write only and gone with the process that holds it. A helper
# that only reads, or finds nothing to write, does not wait. It waits until just before its caller's time is up (AO_GIT_DEADLINE, epoch seconds), then exit 11, in words.
set -euo pipefail
export GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
G() { git -c maintenance.auto=false -c http.followRedirects=false -c core.hooksPath=/dev/null -c core.fsmonitor=false -c protocol.file.allow=always -c transfer.fsckObjects=true "$@"; }
# the helper: the same flags for both directions. HOME is a tmpfs; the configuration that matters comes from the environment and beats whatever a hostile .git/config says.
helper() { # <podman run arguments after the flags: mounts, -e, the image, the command>
  podman run --rm --name "aogit-$(date +%s)-$$-$RANDOM" --label ao.git=1 --timeout 120 --network none --read-only --cap-drop ALL --security-opt no-new-privileges --userns keep-id:uid=2001,gid=2001 --user 2001:2001 \
    --memory 512m --pids-limit 128 --tmpfs /tmp:rw,noexec,nosuid,size=64m -e HOME=/tmp \
    -e GIT_CONFIG_NOSYSTEM=1 -e GIT_TERMINAL_PROMPT=0 -e GIT_AUTHOR_NAME=agent_orchestrator -e GIT_AUTHOR_EMAIL=paranoia@localhost -e GIT_COMMITTER_NAME=agent_orchestrator -e GIT_COMMITTER_EMAIL=paranoia@localhost \
    -e GIT_CONFIG_COUNT=5 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0='*' -e GIT_CONFIG_KEY_1=core.hooksPath -e GIT_CONFIG_VALUE_1=/dev/null \
    -e GIT_CONFIG_KEY_2=core.fsmonitor -e GIT_CONFIG_VALUE_2=false -e GIT_CONFIG_KEY_3=protocol.file.allow -e GIT_CONFIG_VALUE_3=always -e GIT_CONFIG_KEY_4=core.sshCommand -e GIT_CONFIG_VALUE_4=false \
    "$@"
}
# inmain <bare> <commit> <main>: the parent of a two-parent merge of main that git merges by itself to the very same tree, or that renumber turns into it (its renames follow, a line
# each); fails for any other commit (author and message are never trusted)
inmain() {
  local bare=$1 c=$2 m=$3 p t n=0 main=""
  read -ra p <<<"$(G --git-dir="$bare" rev-list --parents -1 "$c")"
  [ "${#p[@]}" = 3 ] || return 1
  for t in "${p[1]}" "${p[2]}"; do
    if G --git-dir="$bare" merge-base --is-ancestor "$t" "$m"; then n=$((n+1)); main=$t; fi
  done
  [ "$n" = 1 ] || return 1
  # merge-tree prints a tree on a conflict too: only its exit status says the merge is clean
  t=$(G --git-dir="$bare" --attr-source="$main" merge-tree --write-tree --no-messages "${p[1]}" "${p[2]}" 2>/dev/null) || return 1
  local want r; want=$(G --git-dir="$bare" rev-parse "$c^{tree}") || return 1
  if [ "$t" = "$want" ]; then echo "$main"; return 0; fi
  r=$(bash "$0" renumber "$bare" "$main" "$t") || return 1
  [ "${r%%$'\n'*}" = "$want" ] || return 1
  echo "$main"; echo "${r#*$'\n'}"
}
# a helper image that is not on this box is exit 9 (prepare and takeback), said in words before podman is asked to start it: podman would try to pull a localhost image and fail on the network
needimage() { podman image exists "$1" || { echo "the image $1 is not built on this box" >&2; exit 9; }; }
# lock <bare>: this process's turn to write, held until it ends (or tidy closes it). Silent while it waits: TakeBack reads a wordless exit 1 as "the branch has moved on".
lock() {
  mkdir -p "$(dirname "$1")"; exec 9>>"$1.lock"
  local now rc=0 w; now=$(date +%s); w=$(( ${AO_GIT_DEADLINE:-$((now + 142))} - now - 2 )); [ "$w" -gt 0 ] || w=0
  flock -w "$w" -E 11 9 || rc=$?
  [ "$rc" != 11 ] || echo "another helper of this project was still writing to the shared repository; this one changed nothing" >&2
  [ "$rc" = 0 ] || exit "$rc"
}
# tidy <bare>: end the turn, then git's own background tidy, which G keeps the writing commands from starting: a child would inherit the lock. git before 2.47 has no --detach and detaches by itself.
tidy() {
  exec 9>&-
  local rc=0; G --git-dir="$1" maintenance run --auto --quiet --detach >/dev/null 2>&1 || rc=$?
  [ "$rc" != 129 ] || G --git-dir="$1" maintenance run --auto --quiet >/dev/null 2>&1 || :
}
# mkbare <bare>, with the lock held: made aside and renamed, so a helper that is killed leaves no half-made repository and a reader never sees one
mkbare() { [ -d "$1" ] || { rm -rf "$1.new"; G init -q --bare -b main "$1.new"; G --git-dir="$1.new" config core.hooksPath /dev/null; G --git-dir="$1.new" config transfer.fsckObjects true; mv -T "$1.new" "$1"; }; }
cmd=${1:?usage: gitsync.sh init|prepare|takeback|snapshot|update|renumber|barenumbers|head|unseen|compare|handmerge|tip|has|diff|pull|push|keep|setaside|kept|forget ...}; shift
case $cmd in
init)
  bare=$1; src=${2:-}
  lock "$bare"; mkbare "$bare"
  if [ -n "$src" ] && ! G --git-dir="$bare" rev-parse -q --verify refs/heads/main >/dev/null 2>&1; then
    w=$(mktemp -d); idx=$(mktemp -u); trap 'rm -rf "$w" "$idx"' EXIT
    cp -R "$src"/. "$w"/; rm -rf "$w/.git"
    export GIT_INDEX_FILE=$idx
    G --git-dir="$bare" --work-tree="$w" add -A -f . >/dev/null
    tree=$(G --git-dir="$bare" write-tree)
    c=$(G --git-dir="$bare" -c user.name=agent_orchestrator -c user.email=paranoia@localhost commit-tree "$tree" -m "seed: the project's first files")
    G --git-dir="$bare" update-ref refs/heads/main "$c"
  fi
  tidy "$bare"; echo "$bare" ;;
prepare)
  bare=$1; work=$2; image=$3; branch=$4; needimage "$image"
  helper -v "$work":/work:rw -v "$bare":/repo:ro -e B="$branch" -e RO="${5:-}" "$image" sh -c '
    set -e; cd /work
    if [ ! -e .git ]; then git clone -q --no-local /repo . 2>/tmp/err || { echo "cannot clone the project repository into /work: $(tr "\n" " " </tmp/err)" >&2; exit 4; }; fi
    git ls-remote --exit-code /repo "refs/heads/$B" >/dev/null 2>/tmp/err && has=1 || { rc=$?; [ "$rc" = 2 ] || { echo "cannot read the project repository: $(tr "\n" " " </tmp/err)" >&2; exit 5; }; has=0; }
    clean() { [ -z "$(git status --porcelain --untracked-files=no)" ]; }
    if [ "$has" = 1 ]; then
      old=$(git rev-parse -q --verify "refs/remotes/origin/$B" || :)   # what this clone was last given
      git fetch -q /repo "+refs/heads/$B:refs/remotes/origin/$B"
      if git show-ref -q --verify "refs/heads/$B"; then
        git checkout -q "$B" 2>/dev/null || { echo "CONFLICT $(git status --porcelain | cut -c4- | tr "\n" " ")"; exit 3; }
        # a read-only run follows the branch, a rewritten one included, unless the clone holds work the branch never had: that stays, and no commit is printed
        if [ -n "$RO" ] && clean && { git merge-base --is-ancestor HEAD "origin/$B" || git merge-base --is-ancestor HEAD "${old:-origin/$B}"; }; then
          git reset -q --keep "origin/$B" 2>/dev/null || { echo "CONFLICT $(git status --porcelain | cut -c4- | tr "\n" " ")"; exit 3; }
        elif ! git merge -q --no-edit "origin/$B" >/dev/null 2>&1; then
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
    fi
    if [ "$has" = 1 ] && [ "$(git rev-parse HEAD)" = "$(git rev-parse "origin/$B")" ] && { [ -z "$RO" ] || clean; }; then
      git rev-parse HEAD
    fi' ;;
takeback)
  bare=$1; work=$2; image=$3; branch=$4; committed=${5:-}; needimage "$image"; out=$(mktemp -d); chmod 777 "$out"; trap 'rm -rf "$out"' EXIT
  # What the box holds already (the newest commits of main and of the branch, either of which may be missing): the bundle leaves out those the copy has too. A file: too long for one argument.
  : >"$out/have"
  for r in main "$branch"; do
    if G --git-dir="$bare" rev-parse -q --verify "refs/heads/$r^{commit}" >/dev/null; then G --git-dir="$bare" rev-list -n 1000 "refs/heads/$r" >>"$out/have"; fi
  done
  # The helper first checks that nothing the agent did is left outside the card's branch (exit 7, in words): a take-back that ships only the branch and says nothing about the rest ends
  # "ok" for a run whose work the next agent never sees (slice-5 recheck N1). Only then is the branch bundled.
  # The agent's .git/config is active in the helper (a filter runs at `git status`), so anything in $out may be of its making: what is left comes on the helper's output, never in a file.
  left=$(helper -v "$work":/in:ro -v "$out":/out:rw -e B="$branch" -e C="$committed" "$image" sh -c '
    cd /in
    git rev-parse --git-dir >/dev/null 2>/out/err || { echo "the agent copy of the project is not a readable git repository: $(tr "\n" " " </out/err)" >&2; exit 7; }
    git rev-parse -q --verify "refs/heads/$B" >/dev/null || { echo "the card branch $B is missing from the agent copy of the project, so its work cannot be taken back" >&2; exit 7; }
    dirty=$(git --no-optional-locks status --porcelain 2>/out/err) || { echo "cannot read the state of the agent copy of the project: $(tr "\n" " " </out/err)" >&2; exit 7; }
    stray=$(git rev-list --branches HEAD --not "refs/heads/$B" 2>/out/err | wc -l) || stray=0
    if [ -n "$dirty" ] || [ "$stray" -gt 0 ]; then
      m="the agent left work that is not on the card branch $B (commit it there):"
      [ -z "$dirty" ] || m="$m uncommitted changes in: $(printf "%s\n" "$dirty" | head -n 10 | cut -c4- | tr "\n" " ")"
      [ "$stray" -eq 0 ] || m="$m $stray commit(s) not on $B (the checkout is on $(git branch --show-current | grep . || echo a detached head))"
      [ -n "$C" ] || { echo "$m" >&2; exit 7; }
      echo "$m"
    fi
    git cat-file --batch-check="%(objectname) %(objecttype)" </out/have 2>/dev/null | sed -n "s/^\([0-9a-f]*\) commit\$/^\1/p" >/tmp/not
    # nothing new is an empty bundle, which git refuses: the last commit goes then, so that the fetch below still makes or checks the branch
    if [ "$(git rev-list --count "refs/heads/$B" --stdin </tmp/not 2>/dev/null)" = 0 ]; then set -- -1; else set -- --stdin; fi
    git bundle create /out/x.bundle "refs/heads/$B" "$@" </tmp/not >/dev/null 2>/out/err || { echo "cannot bundle $B: $(tr "\n" " " </out/err)" >&2; exit 6; }' | { head -c 65536; cat >/dev/null; })
  # git fetch follows a link, and a file that names a repository: only a bundle that is a plain file is fetched from
  first=""; [ -L "$out/x.bundle" ] || [ ! -f "$out/x.bundle" ] || IFS= read -r -n 32 first <"$out/x.bundle" || :
  [[ $first == "# v"[23]" git bundle" ]] || { echo "cannot bundle $branch: the helper left no bundle" >&2; exit 6; }
  lock "$bare"   # only now: the helper above may take as long as it has, and it only reads the repository
  G --git-dir="$bare" fetch -q "$out/x.bundle" "refs/heads/$branch:refs/heads/$branch"; tidy "$bare"
  [ -z "$left" ] || { echo "what it committed on $branch is in the project's repository; the rest stays in its own copy: $left" >&2; exit 13; }
  echo "$branch" ;;
update)
  bare=$1; branch=$2
  # printed: the head, and after it the commit of main that this update brought in, if it did
  settled() { # ends the script when there is nothing to write; else h and m are the two heads
    h=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/$branch^{commit}") || exit 0
    m=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/main^{commit}")
    if G --git-dir="$bare" merge-base --is-ancestor "$h" "$m"; then exit 0; fi   # nothing beyond main
    if G --git-dir="$bare" merge-base --is-ancestor "$m" "$h"; then
      b=$(inmain "$bare" "$h" "$m") || b=""   # a clean merge of main at the tip (its push may have failed last time) is still said
      echo "$h $b"; exit 0
    fi
  }
  settled; lock "$bare"; settled
  rc=0; out=$(G --git-dir="$bare" --attr-source="$m" merge-tree --write-tree --name-only --no-messages "$h" "$m") || rc=$?
  if [ "$rc" = 1 ]; then echo CONFLICT; printf '%s\n' "$out" | tail -n +2; exit 3; fi
  [ "$rc" = 0 ] || exit "$rc"
  r=$(bash "$0" renumber "$bare" "$m" "$out") || { rc=$?; [ "$rc" != 12 ] || printf 'UNNUMBERED\n%s\n' "$r"; exit "$rc"; }
  c=$(G --git-dir="$bare" -c user.name=agent_orchestrator -c user.email=paranoia@localhost commit-tree "${r%%$'\n'*}" -p "$h" -p "$m" -m "Merge main into $branch")
  G --git-dir="$bare" update-ref "refs/heads/$branch" "$c" "$h"
  echo "$c $m"
  [[ $r != *$'\n'* ]] || echo "${r#*$'\n'}" ;;
renumber)
  bare=$1; m=$2; t=$3; export LC_ALL=C
  # without the mark on main, the tree stays git's own
  rc=0; G --git-dir="$bare" grep -qE '(^|[[:space:]])numbered([[:space:]]|$)' "$m" -- ':(glob)**/.gitattributes' || rc=$?
  if [ "$rc" = 1 ]; then echo "$t"; exit 0; fi
  [ "$rc" = 0 ] || exit "$rc"
  w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
  unclear() { echo "$*"; exit 12; }
  declare -A mode=() sha=() onmain=() marked=() top=() clash=() gone=()
  G --git-dir="$bare" ls-tree -r -z "$t" >"$w/t"; G --git-dir="$bare" ls-tree -r -z "$m" >"$w/m"
  while IFS= read -r -d '' e; do p=${e#*$'\t'}; read -r mo _ o <<<"${e%%$'\t'*}"; mode[$p]=$mo; sha[$p]=$o; done <"$w/t"
  while IFS= read -r -d '' e; do onmain[${e#*$'\t'}]=1; done <"$w/m"
  { [ ${#sha[@]} = 0 ] || printf '%s\0' "${!sha[@]}"; for p in "${!onmain[@]}"; do [ -n "${sha[$p]:-}" ] || printf '%s\0' "$p"; done; } >"$w/paths"
  G --git-dir="$bare" check-attr --source="$m" --stdin -z numbered <"$w/paths" >"$w/attr" 2>"$w/err" || unclear "this server's git cannot read which files are numbered (check-attr --source): $(tr '\n' ' ' <"$w/err")"
  while IFS= read -r -d '' p && IFS= read -r -d '' _ && IFS= read -r -d '' v; do [ "$v" != set ] || marked[$p]=1; done <"$w/attr"
  folder() { local d=.; [[ $1 != */* ]] || d=${1%/*}; printf %s "$d"; }
  num() { local n=${1##*/}; [[ $n =~ ^([0-9]{1,9})_ ]] && printf %s "${BASH_REMATCH[1]}"; }
  added=()
  for p in "${!marked[@]}"; do
    d=$(folder "$p")
    if [ -z "${onmain[$p]:-}" ]; then added+=("$p")
    elif n=$(num "$p"); then
      [ $((10#$n)) -le "${top[$d]:-0}" ] || top[$d]=$((10#$n))
      [ -n "${sha[$p]:-}" ] || gone["$d/$((10#$n))"]=1
    fi
  done
  # a file that only takes the place, under the same number, of one the branch removed is a rename, not a second use of the number
  for p in "${added[@]}"; do d=$(folder "$p"); if n=$(num "$p") && [ $((10#$n)) -le "${top[$d]:-0}" ] && [ -z "${gone[$d/$((10#$n))]:-}" ]; then clash[$d]=1; fi; done
  # no number has to change: nothing else about the files matters here (the project's own checks judge them)
  if [ ${#clash[@]} = 0 ]; then echo "$t"; exit 0; fi
  [ ${#clash[@]} = 1 ] || unclear "new numbered files in more than one folder need a new number: ${!clash[*]}"
  dir=("${!clash[@]}"); dir=${dir[0]}
  for p in "${!marked[@]}"; do [ -n "${sha[$p]:-}" ] || [ "$(folder "$p")" != "$dir" ] || unclear "the branch removes or renames $p, a numbered file that main holds"; done
  : >"$w/new"
  for p in "${added[@]}"; do
    [ "$(folder "$p")" = "$dir" ] || continue
    [[ ${p##*/} =~ ^[0-9]{1,9}_[A-Za-z0-9_.-]+$ && $p != *[$'\t\n']* && ${mode[$p]} == 100* ]] || unclear "$p is not a plain file named NNNN_name"
    printf '%d %s\n' "$((10#$(num "$p")))" "$p" >>"$w/new"
  done
  next=${top[$dir]}; last=""; : >"$w/moved"
  while read -r n p; do
    [ "$n" != "$last" ] || unclear "two new files in $dir have the number $n"
    last=$n
    if [ "$n" -gt "$next" ]; then next=$n; continue; fi
    next=$((next + 1)); old=$(num "$p"); base=${p##*/}
    printf '%s\t%s\t%s\n' "$p" "${p%"$base"}$(printf '%0*d' "${#old}" "$next")${base#"$old"}" "$next" >>"$w/moved"
  done < <(sort -n "$w/new")
  declare -A to=(); map=(); names=()
  while IFS=$'\t' read -r p q _; do to[$p]=$q; map+=("${p##*/}" "${q##*/}"); names+=("${p##*/}"); done <"$w/moved"
  G --git-dir="$bare" diff --no-ext-diff --no-textconv --no-renames --numstat -z --diff-filter=AM "$m" "$t" >"$w/changed"
  : >"$w/lines"; : >"$w/drop"; : >"$w/put"
  while IFS=$'\t' read -r -d '' plus _ p; do
    q=${to[$p]:-$p}; blob=${sha[$p]}
    if [ "$plus" != - ] && [[ ${mode[$p]} == 100* ]]; then
      # the lines the branch wrote, as "first-last" ranges of the merged file
      ranges=$(G --git-dir="$bare" diff --no-ext-diff --no-textconv --no-renames --text -U0 "$m" "$t" -- ":(literal)$p" |
        sed -n 's/^@@ [^+]*+\([0-9,]*\) @@.*/\1/p' | awk -F, '{ n = NF > 1 ? $2 : 1; if (n > 0) printf "%d-%d ", $1, $1 + n - 1 }')
      G --git-dir="$bare" cat-file blob "$blob" >"$w/in"
      perl -e '($p, $r) = splice @ARGV, 0, 2; @r = map { [split /-/] } split " ", $r; while (<STDIN>) { chomp; for $x (@r) { if ($. >= $x->[0] && $. <= $x->[1]) { print "$p\t$_\n"; last } } }' "$p" "$ranges" <"$w/in" >>"$w/lines"
      # one pass over each line, so that a new name is not read again as another file's old one
      perl -e '
        my @r = map { [split /-/] } split " ", shift; my (%stem, %num);
        while (my ($a, $b) = splice @ARGV, 0, 2) { my ($x) = $a =~ /^(\d+)/; my ($y) = $b =~ /^(\d+)/; $num{$x} = [$y, $y + 0]; s/\.[^.]*$// for $a, $b; $stem{$a} = $b }
        my $s = join "|", map quotemeta, sort { length $b <=> length $a } keys %stem; my $n = join "|", keys %num; my $v = join "|", map { $_ + 0 } keys %num;
        my %short = map { ($_ + 0 => $num{$_}[1]) } keys %num;
        binmode STDIN; binmode STDOUT;
        while (my $l = <STDIN>) {
          $l =~ s{(?<!\w)($s)(?!\w)|\b([Mm]igration )($n)\b|\b(version=)($v)\b}{defined $1 ? $stem{$1} : defined $2 ? "$2$num{$3}[0]" : "$4$short{$5}"}ge
            if grep { $. >= $_->[0] && $. <= $_->[1] } @r;
          print $l }' "$ranges" "${map[@]}" <"$w/in" >"$w/out"
      cmp -s "$w/in" "$w/out" || blob=$(G --git-dir="$bare" hash-object -w --no-filters --stdin <"$w/out")
    fi
    [ "$q" != "$p" ] || [ "$blob" != "${sha[$p]}" ] || continue
    [ "$q" = "$p" ] || printf '0 %040d\t%s\0' 0 "$p" >>"$w/drop"
    printf '%s %s\t%s\0' "${mode[$p]}" "$blob" "$q" >>"$w/put"
  done <"$w/changed"
  bad=$(bash "$0" barenumbers "${names[@]}" <"$w/lines")
  [ -z "$bad" ] || unclear "a line of the branch names its new file by the bare number, which the update does not follow (use the file's name): $(head -n 5 <<<"$bad" | cut -c1-200 | tr '\t\n' '  ')"
  export GIT_INDEX_FILE=$w/index
  G --git-dir="$bare" read-tree "$t"
  cat "$w/drop" "$w/put" | G --git-dir="$bare" update-index -z --index-info
  G --git-dir="$bare" write-tree
  cut -f1,2 "$w/moved" ;;
barenumbers)
  perl -e '
    my @names = @ARGV;
    while (my $l = <STDIN>) {
      chomp $l; my ($path, $text) = split /\t/, $l, 2; my $rest = $text // next;
      for (@names) { my ($n) = /^(\d+)_/ or next; (my $stem = $_) =~ s/\.[^.]*$//; my $v = $n + 0;
        $rest =~ s/(?<!\w)\Q$stem\E(?!\w)/ /g; $rest =~ s/\b[Mm]igration $n\b/ /g; $rest =~ s/\bversion=$v\b/ /g }
      next if $rest =~ /chmod|umask|mkdir|writefile|openfile|permission|\bperms?\b|mode(?!l)|\binstall\s+-|\s-m\s/i;
      for (@names) { my ($n) = /^(\d+)_/ or next;
        next unless $rest =~ /(?<!\w)$n(?!\w)/;
        if ($path =~ /\.(md|txt)$/i || $rest =~ /(["\x27])$n\1/ || $rest =~ m{(//|#|--|/\*|^\s*\*).*?(?<!\w)$n(?!\w)}) { print "$path: $text\n"; last }
      }
    }' "$@" ;;
head)
  bare=$1; branch=$2
  h=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/$branch^{commit}") || exit 0
  G --git-dir="$bare" merge-base --is-ancestor "$h" refs/heads/main || echo "$h" ;;
unseen)
  bare=$1; h=$2; seen=${3:-}
  [[ $h =~ ^[0-9a-f]{40}$ ]] && [[ -z $seen || $seen =~ ^[0-9a-f]{40}$ ]] || { echo "not a commit id" >&2; exit 2; }
  m=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/main^{commit}")
  say() { G --git-dir="$bare" log --no-walk=unsorted --format='%H%x09%an%x09%s' "$@"; }
  if [ -n "$seen" ] && G --git-dir="$bare" cat-file -e "$seen^{commit}" 2>/dev/null && G --git-dir="$bare" merge-base --is-ancestor "$seen" "$h"; then
    list=$(G --git-dir="$bare" rev-list "$h" "^$seen" "^$m")
    for c in $list; do inmain "$bare" "$c" "$m" >/dev/null || say "$c"; done
  else
    # rewritten, reset to something else, or never seen: all of it; a branch reset to an older commit of main still names its head
    list=$(G --git-dir="$bare" rev-list "$h" "^$m")
    say ${list:-$h}
  fi ;;
tip)
  G --git-dir="$1" log -1 --format=%ct refs/heads/main 2>/dev/null || : ;;
has)
  [[ $2 =~ ^[0-9a-f]{7,40}$ ]] || exit 1
  G --git-dir="$1" cat-file -e "$2^{commit}" 2>/dev/null ;;
snapshot)
  bare=$1; work=$2; image=$3; rev=${4:-}; needimage "$image"
  [ -z "$rev" ] || [[ $rev =~ ^[0-9a-f]{7,40}$ ]] || { echo "$rev is not a commit id" >&2; exit 2; }
  helper -v "$work":/work:rw -v "$bare":/repo:ro -e R="$rev" "$image" sh -c '
    set -e; cd /work
    if [ ! -e .git ]; then git clone -q --no-local /repo . 2>/tmp/err || { echo "cannot clone the project repository into /work: $(tr "\n" " " </tmp/err)" >&2; exit 4; }; fi
    git fetch -q /repo "+refs/heads/main:refs/remotes/origin/main" 2>/tmp/err || { echo "cannot read main of the project repository: $(tr "\n" " " </tmp/err)" >&2; exit 5; }
    t=${R:-origin/main}
    # the clone holds what a branch or tag reaches; a commit the box has beyond that is fetched by its full id
    if [ -n "$R" ] && ! git cat-file -e "$t^{commit}" 2>/dev/null; then
      if f=$(git --git-dir=/repo rev-parse -q --verify "$R^{commit}"); then git fetch -q /repo "$f" 2>/tmp/err || { echo "cannot read $R of the project repository: $(tr "\n" " " </tmp/err)" >&2; exit 5; }; fi
    fi
    git cat-file -e "$t^{commit}" 2>/dev/null || { find . -mindepth 1 -delete; echo "the project repository does not hold the revision $R" >&2; exit 10; }
    git checkout -q -f --detach "$t" && git clean -qfdx && git rev-parse HEAD' ;;
compare)
  shopt -s inherit_errexit
  export LC_ALL=C # a name pkg/contract lets through must not be a control character here: one refused name fails the whole comparison
  bare=$(cd "$1" && pwd)
  d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
  # every record is checked before git sees any of it: a place is a file name and two line numbers
  refuse() { echo "not a place: $1" >&2; exit 2; }
  keys=()
  while IFS= read -r -d '' rec || [ -n "$rec" ]; do
    case $rec in
    "C "*)
      k=${rec#C }; [[ $k =~ ^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$ ]] || refuse "the card key"
      keys+=("$k"); : >"$d/places${#keys[@]}" ;;
    "P "*)
      [ "${#keys[@]}" -gt 0 ] || refuse "a place before its card"
      r=${rec#P }; from=${r%% *}; r=${r#* }; to=${r%% *}; path=${r#* }
      [[ $from =~ ^[0-9]{1,9}$ && $to =~ ^[0-9]{1,9}$ ]] || refuse "the line numbers"
      from=$((10#$from)); to=$((10#$to))
      [ "$from" -le "$to" ] && { [ "$from" -gt 0 ] || [ "$to" = 0 ]; } || refuse "the line numbers"
      [ -n "$path" ] && [ "${#path}" -le 500 ] && [[ $path != [/-]* && $path != */ && $path != *[[:cntrl:]:]* ]] || refuse "the file name"
      case /$path/ in *//* | */./* | */../* | */.[Gg][Ii][Tt]/*) refuse "the file name" ;; esac
      printf '%s\t%s\t%s\n' "$path" "$from" "$to" >>"$d/places${#keys[@]}" ;;
    *) refuse "an unknown record" ;;
    esac
  done
  [ "${#keys[@]}" -gt 0 ] || refuse "no card"
  mkdir "$d/objects"
  export GIT_OBJECT_DIRECTORY="$d/objects" GIT_ALTERNATE_OBJECT_DIRECTORIES="$bare/objects" GIT_INDEX_FILE="$d/index" GIT_LITERAL_PATHSPECS=1
  g() { G --git-dir="$bare" "$@"; }
  m=$(g rev-parse -q --verify "refs/heads/main^{commit}") || { echo "the shared repository has no main" >&2; exit 2; }
  kind() { g cat-file -t "$m:$1" 2>/dev/null || :; }
  commit() { g -c user.name=agent_orchestrator -c user.email=paranoia@localhost commit-tree "$1" -p "$m" -m compare; }
  # placed <card number>: main with the card's places replaced
  placed() {
    local i=$1 path type mode q marker total from to a b end sha err
    marker="<<${keys[i-1]} changes this>>"
    g read-tree "$m"
    cut -f1 "$d/places$i" | LC_ALL=C sort -u >"$d/paths"
    while IFS= read -r path <&3; do
      type=$(kind "$path"); q=$path
      while [ -z "$type" ] && [[ $q == */* ]]; do q=${q%/*}; [ "$(kind "$q")" != blob ] || type=under; done
      if [ "$type" = tree ] || [ "$type" = under ]; then
        [ "$i" != 1 ] || printf 'F\t%s\n' "$path" >&4
        continue
      fi
      mode=$(g ls-tree --format='%(objectmode)' "$m" -- "$path")
      case $mode in "" | 160000) mode=100644 ;; esac
      P=$path awk -F'\t' '$1 == ENVIRON["P"] { print $2 "\t" $3 }' "$d/places$i" | sort -k1,1n -k2,2n >"$d/ranges"
      total=0
      if [ "$type" = blob ]; then g cat-file blob "$m:$path" >"$d/old"; total=$(awk 'END { print NR }' "$d/old"); fi
      if [ "$total" = 0 ] || grep -q '^0'$'\t' "$d/ranges"; then
        printf '%s\n' "$marker" >"$d/new"
      else
        : >"$d/sed"; a=0; b=0; end=""
        while IFS=$'\t' read -r from to; do
          if [ "$from" -gt "$total" ]; then end=1; continue; fi
          [ "$to" -le "$total" ] || to=$total
          if [ "$a" != 0 ] && [ "$from" -le $((b + 1)) ]; then [ "$to" -le "$b" ] || b=$to; continue; fi
          [ "$a" = 0 ] || printf '%s,%sc\\\n%s\n' "$a" "$b" "$marker" >>"$d/sed"
          a=$from; b=$to
        done <"$d/ranges"
        [ "$a" = 0 ] || printf '%s,%sc\\\n%s\n' "$a" "$b" "$marker" >>"$d/sed"
        # first, so that it is queued also when the last line is replaced
        { [ -z "$end" ] || printf '$a\\\n%s\n' "$marker"; cat "$d/sed"; } >"$d/script"
        LC_ALL=C sed -f "$d/script" "$d/old" >"$d/new"
      fi
      sha=$(g hash-object -w --no-filters "$d/new")
      # a name git takes into no tree (git~1, ".git ") can be in no branch either: left out, or it fails every comparison of the project
      if ! err=$(g update-index --add --replace --cacheinfo "$mode,$sha,$path" 2>&1); then
        [[ $err == *"Invalid path"* ]] || { echo "$err" >&2; exit 2; }
      fi
    done 3<"$d/paths"
    commit "$(g write-tree)"
  }
  # changed <card number>: main with what the card's branch changed so far, conflict markers and all; nothing without such a branch
  changed() {
    local h out rc=0
    h=$(g rev-parse -q --verify "refs/heads/card/${keys[$1-1]}^{commit}") || return 0
    ! g merge-base --is-ancestor "$h" "$m" || return 0
    out=$(g --attr-source="$m" merge-tree --write-tree --no-messages "$m" "$h") || rc=$?
    [ "$rc" -le 1 ] || exit "$rc"
    commit "${out%%$'\n'*}"
  }
  exec 4>&1
  mine=$(placed 1)
  for ((i = 2; i <= ${#keys[@]}; i++)); do
    theirs=$(placed "$i"); done_=$(changed "$i")
    for other in $theirs $done_; do
      rc=0; g --attr-source="$m" merge-tree --write-tree --name-only --no-messages -z "$mine" "$other" >"$d/out" || rc=$?
      [ "$rc" -le 1 ] || exit "$rc"
      [ "$rc" = 0 ] || tail -z -n +2 "$d/out" | while IFS= read -r -d '' f; do
        f=${f%"~$mine"}; f=${f%"~$other"} # a file against a folder: git's made-up name for the file
        printf 'X\t%s\t%s\n' "${keys[i-1]}" "${f//[[:cntrl:]]/?}"; done
    done
  done ;;
handmerge)
  bare=$(cd "$1" && pwd); h=$2; seen=$3
  [[ $h =~ ^[0-9a-f]{40}$ && $seen =~ ^[0-9a-f]{40}$ ]] || { echo "not a commit id" >&2; exit 2; }
  d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
  # nothing is written to the repository: what git has to make for the comparison goes to a folder that is thrown away
  mkdir "$d/objects"
  export GIT_OBJECT_DIRECTORY="$d/objects" GIT_ALTERNATE_OBJECT_DIRECTORIES="$bare/objects"
  g() { G --git-dir="$bare" "$@"; }
  m=$(g rev-parse -q --verify "refs/heads/main^{commit}")
  g merge-base --is-ancestor "$seen" "$h" 2>/dev/null || exit 14
  list=$(g rev-list --topo-order --reverse "$h" "^$seen" "^$m")
  [ -n "$list" ] || exit 14
  had=" $seen "; : >"$d/hand"
  for c in $list; do
    read -ra p <<<"$(g rev-list --parents -1 "$c")"
    [ "${#p[@]}" = 3 ] || exit 14
    n=0; side=""
    for t in "${p[1]}" "${p[2]}"; do
      if g merge-base --is-ancestor "$t" "$m"; then n=$((n+1)); main=$t; else side=$t; fi
    done
    # one side is main's, the other what was seen or a merge of main on top of it
    [ "$n" = 1 ] && [[ $had == *" $side "* ]] || exit 14
    had+="$c "
    if r=$(inmain "$bare" "$c" "$m"); then
      [[ $r != *$'\n'* ]] || printf 'Renamed by the update in %.12s:\n%s\n' "$c" "${r#*$'\n'}" >>"$d/hand"
      continue
    fi
    rc=0; g --attr-source="$main" merge-tree --write-tree --name-only --no-messages -z "${p[1]}" "${p[2]}" >"$d/auto" || rc=$?
    [ "$rc" -le 1 ] || exit "$rc"
    auto=$(head -z -n 1 "$d/auto" | tr -d '\0')
    g --attr-source="$main" diff --no-ext-diff --no-textconv --no-renames --numstat -z "$auto" "$c" >"$d/num"
    ! grep -qz $'^-\t-\t' "$d/num" || exit 14
    # a conflict that left no line of difference was settled all the same, and nothing would show how
    while IFS=$'\t' read -r -d '' plus minus f; do [ "$plus$minus" = 00 ] || printf '%s\0' "$f"; done <"$d/num" >"$d/lines"
    tail -z -n +2 "$d/auto" >"$d/conflicts"
    while IFS= read -r -d '' f; do
      [[ $f != *$'\n'* ]] && grep -qzxF -e "$f" "$d/lines" || exit 14
    done <"$d/conflicts"
    printf 'Settled by hand in the merge %.12s:\n' "$c" >>"$d/hand"
    g --attr-source="$main" diff --no-ext-diff --no-textconv --no-renames --no-color "$auto" "$c" >>"$d/hand"
  done
  # the brief quotes all of it: more than it can hold is checked in full
  [ "$(wc -c <"$d/hand")" -le 20000 ] || exit 14
  cat "$d/hand" ;;
diff)
  bare=$1; branch=$2
  G --git-dir="$bare" rev-parse -q --verify "refs/heads/$branch" >/dev/null 2>&1 || exit 0
  G --git-dir="$bare" diff --no-ext-diff --no-textconv --no-color --binary "refs/heads/main...refs/heads/$branch" | {
    # the rest is read too: git must not meet a closed pipe, which pipefail makes a failure of the whole record
    head -c 200000; more=$(head -c 1 | wc -c); cat >/dev/null
    [ "$more" -eq 0 ] || printf '\n[cut: this record holds the first 200000 bytes of the change; the branch holds all of it]\n'; } ;;
pull)
  bare=$1; url=$2; branch=$3; base=${4:-main}
  # what the host has, asked before the turn
  adv=$(G --git-dir="$bare" ls-remote "$url" "refs/heads/$base" ${branch:+"refs/heads/$branch"})
  at() { awk -v r="$1" '$2 == r { print $1 }' <<<"$adv"; }   # the exact name: ls-remote matches the end of one
  hb=$(at "refs/heads/$base"); hr=""; [ -z "$branch" ] || hr=$(at "refs/heads/$branch")
  # nothing to write: main is the host's base branch, and the host has no card branch or ours holds it
  current() {
    [ -n "$hb" ] && [ "$(G --git-dir="$bare" rev-parse -q --verify refs/heads/main 2>/dev/null)" = "$hb" ] &&
      { [ -z "$hr" ] || G --git-dir="$bare" merge-base --is-ancestor "$hr" "refs/heads/$branch" 2>/dev/null; }
  }
  if current; then echo "$branch"; exit 0; fi
  lock "$bare"
  if current; then echo "$branch"; exit 0; fi   # another helper brought it while this one waited
  mkbare "$bare"
  # the host's base branch is main here; one fetch for both, to keep the turn short
  G --git-dir="$bare" fetch -q --no-tags "$url" "+refs/heads/$base:refs/heads/main" ${hr:+"+refs/heads/$branch:refs/remotes/host/$branch"}
  if [ -n "$hr" ]; then
    r=$(G --git-dir="$bare" rev-parse "refs/remotes/host/$branch")
    if ! l=$(G --git-dir="$bare" rev-parse -q --verify "refs/heads/$branch"); then G --git-dir="$bare" update-ref "refs/heads/$branch" "$r"
    elif G --git-dir="$bare" merge-base --is-ancestor "$l" "$r"; then G --git-dir="$bare" update-ref "refs/heads/$branch" "$r" "$l"
    elif ! G --git-dir="$bare" merge-base --is-ancestor "$r" "$l"; then
      echo "the card branch $branch on the code host and the copy on this box have both moved on: a person has to settle it (on the host: ${r:0:12}, here: ${l:0:12})" >&2; exit 8
    fi
  fi
  tidy "$bare"; echo "$branch" ;;
push)
  bare=$1; url=$2; branch=$3
  G --git-dir="$bare" push -q --no-verify "$url" "refs/heads/$branch:refs/heads/$branch"; echo "$branch" ;;
keep)     # <bare> <branch> <ref>: remember in <ref> what <branch> holds (the host refused its push)
  lock "$1"; G --git-dir="$1" update-ref "$3" "refs/heads/$2" ;;
setaside) # <bare> <branch> <ref>: drop <branch> only while it is still what <ref> keeps
  lock "$1"; G --git-dir="$1" update-ref -d "refs/heads/$2" "$3" ;;
kept)     # <bare>
  G --git-dir="$1" for-each-ref --format='%(refname)' refs/unpushed ;;
forget)   # <bare> <ref>: nothing outside refs/unpushed/
  [[ $2 == refs/unpushed/* ]] || { echo "$2 is not a kept ref" >&2; exit 2; }
  lock "$1"; G --git-dir="$1" update-ref -d "$2" ;;
*) echo "unknown command $cmd" >&2; exit 2 ;;
esac
