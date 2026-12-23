#!/usr/bin/env bash
# The skills store of the product (design 9.3, backlog M4.2): a bare git repository `skills.git` that only this script writes, and read-only exports of one commit that runs mount at /skills.
# Git is the native store for skills (history, branches, review by merge); this script is the only place the product runs git, and only on the bare repository and on directories it just made or
# is told about as DATA, never in a tree an agent wrote: a run's /skills-new clone is read back by `takeback`, in a short-lived container with no network (design 9.4, 6.7).
#   skills.sh seed <repo> <source-dir>...   put the skills of the source directories (each holds <skill>/SKILL.md) on main when they differ from main's head; prints the head commit.
#                                           A skill this box added, changed or removed itself is left as it is;
#                                           one the product wrote and no longer ships is removed
#   skills.sh head <repo>                   the commit main is at
#   skills.sh export <repo> <exportdir> [<commit>]  git archive of main's head (or of the commit, which the repository must hold) into <exportdir>/<commit>/ (once per commit); prints that directory
#   skills.sh clone <repo> <dir> <branch> <image>  a fresh clone of main on a new branch skill/<card>/<agent>, for a run with skill_write; <image> is the take-back's, which must be
#                                           on this box before the run is given a clone it could not hand back
#   skills.sh takeback <repo> <dir> <image> fetch the branch the agent committed in <dir> into the bare repository, by a bundle made inside a container (no network, <dir> read only)
#   clone and takeback exit 9, in words, when <image> is not on this box.
#   skills.sh save <repo> <skill> <file> <who>  one skill's SKILL.md (the file's bytes) as a new commit on main, by <who> (the person who saved it on the Skills page); prints the commit.
#                                           main is moved only from the head it was read at, so a save that raced another write fails instead of dropping it
#   skills.sh log <repo> <skill>            the commits of main that changed <skill>/SKILL.md, newest first: commit, who, unix time, subject (tab separated)
#   skills.sh restore <repo> <url> <commit> a box without skills gets them back (R23): a bare clone of <url> (every branch) with main at <commit>, the commit an export names; a repository
#                                           already at that commit is left, any other one is refused (a restore never replaces skills that are there); prints the commit
#   skills.sh probe <url> <ref>             a read-only check of a skill source: git ls-remote on the branch, the same address rules, token and no-redirect rules as mirror; prints the
#                                           commit <ref> is at. Nothing is fetched or written: the mirror and the source's head stay as they are
#   skills.sh mirror <repo> <url> <ref>     a skill source (design v3 M3 §6.2): a read-only mirror of the git repository at <url> (https, or http to this box's loopback), cloned
#                                           --mirror the first time and fetched --prune after; prints the commit <ref> (a branch) is at. A token for a private repository comes in
#                                           the environment as SKILLS_GIT_TOKEN, once, and reaches git as an http.extraHeader of this call (never a command line, never the mirror's
#                                           config); no other transport than http(s) is allowed, and nothing in the mirror is checked out or run
set -euo pipefail
export GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
G() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c protocol.file.allow=always "$@"; }
seeder=agent_orchestrator
author=(-c user.name="$seeder" -c user.email="paranoia@localhost")
cmd=${1:?usage: skills.sh seed|head|export|clone|takeback|save|log|restore|mirror|probe ...}; shift
needimage() { podman image exists "$1" || { echo "the image $1 is not built on this box" >&2; exit 9; }; }
skill_name() { [[ $1 =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] || { echo "$cmd: $1 is not a skill name" >&2; exit 1; }; }
# lift DIR: a repository may keep its skills in folders (skills/<category>/<name>/SKILL.md, as the owner's library does): each skill below the top is moved up to DIR/<name>,
# so it is listed and mounted by its own folder's name like a skill at the top. A SKILL.md inside a skill stays part of that skill; two skills with one name are refused.
# The paths are the remote's data: read NUL-separated, and every part must be a plain name (a line break or '..' once moved a folder from outside DIR, PR #80 review).
lift() {
  local d=$1 f s a n p ok skills=() moves=()
  while IFS= read -r -d '' f; do skills+=("${f#./}"); done < <(cd "$d" && find . -mindepth 2 -maxdepth 4 -type f -name SKILL.md -printf '%h\0' | sort -z)
  for s in "${skills[@]}"; do
    [[ $s == */* ]] || continue
    ok=1; IFS=/ read -r -a p <<<"$s"; for n in "${p[@]}"; do [[ $n =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ && $n != *..* ]] || ok=0; done
    [[ $s == *$'\n'* ]] && ok=0
    [ $ok = 1 ] || continue
    a=$(dirname "$s"); while [ "$a" != . ] && [ ! -f "$d/$a/SKILL.md" ]; do a=$(dirname "$a"); done
    [ "$a" = . ] && moves+=("$s")
  done
  for s in "${moves[@]}"; do
    n=${s##*/}
    [[ $s != "$n"/* ]] || { echo "export: the skill $s has the name of the folder it is in; rename one in the repository" >&2; return 1; }
    [ ! -e "$d/$n" ] || { echo "export: two skills are named $n ($s and another); rename one in the repository" >&2; return 1; }
    mv -- "$d/$s" "$d/$n" || return 1
  done
}
# clash REPO COMMIT NAME: whether a new skill NAME beside those of the commit would break lift above (a skill in a folder has the name) or swallow a folder of skills.
clash() {
  local f d a
  G --git-dir="$1" cat-file -e "$2:$3/SKILL.md" 2>/dev/null && return 1
  while IFS= read -r -d '' f; do
    [[ $f == */*/SKILL.md ]] || continue
    d=${f%/SKILL.md}
    a=${d%/*}; while [[ $a == */* ]] && ! G --git-dir="$1" cat-file -e "$2:$a/SKILL.md" 2>/dev/null; do a=${a%/*}; done
    G --git-dir="$1" cat-file -e "$2:$a/SKILL.md" 2>/dev/null && continue
    [[ ${d##*/} == "$3" || $d == "$3"/* ]] && return 0
  done < <(G --git-dir="$1" ls-tree -r -z --name-only "$2")
  return 1
}
case $cmd in
seed)
  repo=$1; shift
  [ -d "$repo" ] || { mkdir -p "$repo"; G init -q --bare -b main "$repo"; }
  repo=$(cd "$repo" && pwd)
  w=$(mktemp -d); idx=$w.idx; trap 'rm -rf "$w" "$idx"' EXIT
  for s in "$@"; do for d in "$s"/*/; do [ -f "$d/SKILL.md" ] || continue; mkdir -p "$w/$(basename "$d")"; cp -R "$d". "$w/$(basename "$d")/"; done; done
  rm -rf "$w/.git"; export GIT_INDEX_FILE=$idx
  # main starts from what it holds, and is moved only from the head that was read: a save made meanwhile makes the seed start again, it is never dropped
  for try in 1 2 3 4 5; do
    old=$(G --git-dir="$repo" rev-parse -q --verify refs/heads/main || true)
    rm -f "$idx"; [ -z "$old" ] || G --git-dir="$repo" read-tree "$old"
    for d in "$w"/*/; do
      [ -f "$d/SKILL.md" ] || continue; n=$(basename "$d")
      if [ -n "$old" ]; then
        # what this box changed or removed itself is its own: the product replaces only what it wrote last
        by=$(G --git-dir="$repo" log -1 --format=%an "$old" -- "$n")
        [ -z "$by" ] || [ "$by" = "$seeder" ] || continue
        if clash "$repo" "$old" "$n"; then echo "seed: $n is left out: a skill in a folder has this name" >&2; continue; fi
        G --git-dir="$repo" ls-files -z -- "$n/" | G --git-dir="$repo" --work-tree="$w" update-index -z --force-remove --stdin
      fi
      G -C "$w" --git-dir="$repo" --work-tree="$w" add -f -- "$n" >/dev/null
    done
    # a skill the product wrote and no longer ships goes (seed directories with no skill at all are a broken checkout: nothing goes)
    if [ -n "$old" ] && compgen -G "$w/*/SKILL.md" >/dev/null; then
      while IFS= read -r -d '' n; do
        [ ! -f "$w/$n/SKILL.md" ] && G --git-dir="$repo" cat-file -e "$old:$n/SKILL.md" 2>/dev/null || continue
        [ "$(G --git-dir="$repo" log -1 --format=%an "$old" -- "$n")" = "$seeder" ] || continue
        G --git-dir="$repo" ls-files -z -- "$n/" | G --git-dir="$repo" --work-tree="$w" update-index -z --force-remove --stdin
      done < <(G --git-dir="$repo" ls-tree -z --name-only "$old")
    fi
    tree=$(G --git-dir="$repo" write-tree)
    if [ -n "$old" ] && [ "$(G --git-dir="$repo" rev-parse "$old^{tree}")" = "$tree" ]; then echo "$old"; exit 0; fi
    c=$(G --git-dir="$repo" "${author[@]}" commit-tree "$tree" ${old:+-p "$old"} -m "seed: skills from the product's seed directories")
    if G --git-dir="$repo" update-ref refs/heads/main "$c" "$old"; then echo "$c"; exit 0; fi
  done
  echo "seed: main moved on every try; nothing was seeded" >&2; exit 1 ;;
head) G --git-dir="$1" rev-parse refs/heads/main ;;
export)
  repo=$1; out=$2
  if [ -n "${3:-}" ]; then [[ $3 =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]] || { echo "export: $3 is not a commit id" >&2; exit 1; }; c=$(G --git-dir="$repo" rev-parse -q --verify "$3^{commit}") || { echo "export: the repository does not hold the commit $3" >&2; exit 1; }
  else c=$(G --git-dir="$repo" rev-parse refs/heads/main); fi
  d="$out/$c"
  if [ ! -f "$d/.complete" ]; then rm -rf "$d.part"; mkdir -p "$d.part"; G --git-dir="$repo" archive "$c" | tar -x -C "$d.part"; lift "$d.part" || { rm -rf "$d.part"; exit 1; }; touch "$d.part/.complete"; chmod -R a+rX "$d.part"; rm -rf "$d"; mv "$d.part" "$d"; fi
  echo "$d" ;;
clone)
  repo=$1; dir=$2; branch=$3; needimage "${4:?clone needs the take-back image}"
  # an existing clone is left exactly as it is: it may already hold what the agent wrote, and the host runs no git in such a tree
  [ -d "$dir/.git" ] || { G clone -q --no-hardlinks -- "$repo" "$dir"; G -C "$dir" checkout -q -B "$branch"; } ;;
takeback)
  repo=$1; dir=$2; image=$3; needimage "$image"; out=$(mktemp -d); chmod 777 "$out"; trap 'rm -rf "$out"' EXIT
  podman run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --userns keep-id -v "$dir":/in:ro -v "$out":/out:rw -e GIT_CONFIG_NOSYSTEM=1 -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0=/in "$image" \
    sh -c 'cd /in && b=$(git symbolic-ref --short HEAD) && git bundle create /out/x.bundle "$b" >/dev/null 2>&1 && echo "$b" > /out/branch'
  b=$(cat "$out/branch"); case $b in skill/*) ;; *) echo "takeback: branch $b is not a skill/* branch" >&2; exit 1;; esac
  G --git-dir="$repo" fetch -q "$out/x.bundle" "$b:refs/heads/$b"; echo "$b" ;;
save)
  repo=$1; name=$2; file=$3; who=$4; skill_name "$name"
  old=$(G --git-dir="$repo" rev-parse -q --verify refs/heads/main) || { echo "save: the skills repository has no main yet" >&2; exit 1; }
  ! clash "$repo" "$old" "$name" || { echo "save: a skill in a folder of the repository is named $name, or $name is a folder of skills: change that one in the repository, or use another name" >&2; exit 1; }
  idx=$(mktemp -u); export GIT_INDEX_FILE=$idx; trap 'rm -f "$idx"' EXIT
  blob=$(G --git-dir="$repo" hash-object -w -- "$file")
  G --git-dir="$repo" read-tree "$old"
  G --git-dir="$repo" update-index --add --cacheinfo "100644,$blob,$name/SKILL.md"
  tree=$(G --git-dir="$repo" write-tree)
  [ "$(G --git-dir="$repo" rev-parse "$old^{tree}")" != "$tree" ] || { echo "save: nothing changed in $name/SKILL.md" >&2; exit 1; }
  c=$(G --git-dir="$repo" -c user.name="$who" -c user.email="paranoia@localhost" commit-tree "$tree" -p "$old" -m "$name: saved on the Skills page")
  G --git-dir="$repo" update-ref refs/heads/main "$c" "$old"; echo "$c" ;;
log)
  repo=$1; name=$2; skill_name "$name"
  G --git-dir="$repo" log --format='%H%x09%an%x09%at%x09%s' refs/heads/main -- "$name/SKILL.md" ;;
restore)
  repo=$1; url=$2; c=$3
  [[ $c =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]] || { echo "restore: $c is not a commit id" >&2; exit 1; }
  if [ -e "$repo" ]; then
    h=$(G --git-dir="$repo" rev-parse -q --verify refs/heads/main 2>/dev/null || true)
    [ "$h" = "$c" ] && { echo "$c"; exit 0; }
    echo "restore: $repo already holds skills (main ${h:-none}), not $c: a restore goes only into a box without them; nothing was changed" >&2; exit 1
  fi
  t=$repo.restore; rm -rf "$t"; trap 'rm -rf "$t"' EXIT
  G clone -q --bare --no-hardlinks -- "$url" "$t" || { echo "restore: $url could not be cloned" >&2; exit 1; }
  G --git-dir="$t" cat-file -e "$c^{commit}" 2>/dev/null || { echo "restore: $url does not hold the commit $c (push the skills repository there first)" >&2; exit 1; }
  G --git-dir="$t" update-ref refs/heads/main "$c"; G --git-dir="$t" symbolic-ref HEAD refs/heads/main
  mv "$t" "$repo"; echo "$c" ;;
mirror)
  repo=$1; url=$2; ref=$3
  [[ $url =~ ^https://[^@/[:space:]]+/[^[:space:]]*$ || $url =~ ^http://(127\.[0-9.]+|localhost|\[::1\])(:[0-9]+)?/[^[:space:]]*$ ]] || { echo "mirror: $url is not an https address (or http to this box's loopback) without a user in it" >&2; exit 1; }
  G check-ref-format "refs/heads/$ref" >/dev/null 2>&1 && [[ $ref != -* ]] || { echo "mirror: $ref is not a branch name" >&2; exit 1; }
  # only http(s); no credential helper and no prompt (askPass answers nothing): the token, when there is one, is this call's header
  M=(git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c protocol.allow=never -c protocol.https.allow=always -c protocol.http.allow=always -c credential.helper= -c core.askPass=true -c http.followRedirects=false -c transfer.fsckObjects=true -c fetch.fsckObjects=true)
  # no redirects: git re-sends the extra header to a redirect target, so a redirect could carry the token off the box; fsck: a hostile remote cannot plant
  # trees with duplicate or '..' names that the export's tar would then extract. A mirror larger than SKILLS_MIRROR_MAX_MB (default 200) is refused.
  max=$(( ${SKILLS_MIRROR_MAX_MB:-200} * 1024 ))
  if [ -n "${SKILLS_GIT_TOKEN:-}" ]; then
    export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: Basic $(printf 'x-access-token:%s' "$SKILLS_GIT_TOKEN" | base64 -w0)"
  fi
  unset SKILLS_GIT_TOKEN
  if [ -d "$repo" ]; then
    [ "$("${M[@]}" --git-dir="$repo" config --get remote.origin.url)" = "$url" ] || { echo "mirror: $repo mirrors another address; nothing was fetched" >&2; exit 1; }
    if ! "${M[@]}" --git-dir="$repo" fetch -q --prune origin 2>&1 >/dev/null | sed 's/^/mirror: /' >&2; then echo "mirror: $url could not be fetched" >&2; exit 1; fi
    [ "$(du -sk "$repo" | cut -f1)" -le "$max" ] || { echo "mirror: $url is larger than ${SKILLS_MIRROR_MAX_MB:-200} MB; remove the source or raise the limit" >&2; exit 1; }
  else
    t=$repo.part; rm -rf "$t"; trap 'rm -rf "$t"' EXIT; mkdir -p "$(dirname "$repo")"
    if ! "${M[@]}" clone -q --mirror --no-hardlinks -- "$url" "$t" 2>&1 >/dev/null | sed 's/^/mirror: /' >&2; then echo "mirror: $url could not be cloned" >&2; exit 1; fi
    [ "$(du -sk "$t" | cut -f1)" -le "$max" ] || { echo "mirror: $url is larger than ${SKILLS_MIRROR_MAX_MB:-200} MB; nothing was kept" >&2; exit 1; }
    mv "$t" "$repo"
  fi
  "${M[@]}" --git-dir="$repo" rev-parse -q --verify "refs/heads/$ref^{commit}" || { echo "mirror: $url has no branch $ref" >&2; exit 1; } ;;
probe)
  url=$1; ref=$2
  [[ $url =~ ^https://[^@/[:space:]]+/[^[:space:]]*$ || $url =~ ^http://(127\.[0-9.]+|localhost|\[::1\])(:[0-9]+)?/[^[:space:]]*$ ]] || { echo "probe: $url is not an https address (or http to this box's loopback) without a user in it" >&2; exit 1; }
  G check-ref-format "refs/heads/$ref" >/dev/null 2>&1 && [[ $ref != -* ]] || { echo "probe: $ref is not a branch name" >&2; exit 1; }
  M=(git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c protocol.allow=never -c protocol.https.allow=always -c protocol.http.allow=always -c credential.helper= -c core.askPass=true -c http.followRedirects=false)
  if [ -n "${SKILLS_GIT_TOKEN:-}" ]; then
    export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: Basic $(printf 'x-access-token:%s' "$SKILLS_GIT_TOKEN" | base64 -w0)"
  fi
  unset SKILLS_GIT_TOKEN
  err=$(mktemp); trap 'rm -f "$err"' EXIT
  if ! out=$("${M[@]}" ls-remote --heads -- "$url" "refs/heads/$ref" 2>"$err"); then sed 's/^/probe: /' "$err" >&2; if grep -qiE 'could not (connect|resolve)|failed to connect|timed out|connection (refused|reset)|ssl|tls|empty reply' "$err"; then echo "probe: $url could not be reached" >&2; fi; exit 1; fi
  c=$(printf '%s\n' "$out" | awk -v r="refs/heads/$ref" '$2==r {print $1; exit}')
  [ -n "$c" ] || { echo "probe: $url has no branch $ref" >&2; exit 1; }
  echo "$c" ;;
*) echo "unknown command $cmd" >&2; exit 2 ;;
esac
