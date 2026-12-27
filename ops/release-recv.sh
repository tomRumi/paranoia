# ops/release-recv.sh : the root half of ops/release.sh, read by `sudo bash -s` on the box. REV, SHA and KIND are set in front of it, and the release tarball follows it on the same stdin
# (bash reads a script from a pipe a byte at a time, so `cat` below gets exactly the bytes after the last line).
# Nothing of the tarball is unpacked before its sha256 is the one the Mac computed. Then, in a new directory: unpack (root's, umask 022), REVISION, root's build (the release's own
# ops/build.sh), the check that nothing under /usr/local/lib/paranoia belongs to another user or may be written by group or others, RELEASE (written last), and one rename into place.
# VER (ops/version.sh, made by ops/release.sh) and the day of this build in CET go to RELEASE_VERSION and RELEASED in the tree before the build, which puts them in the binary
# (the footer and /healthz). KIND (main or branch, ops/release.sh) goes to the file KIND; a release already there with the same sha256 only gets its KIND set.
# A prebuilt release (ops/release-build.sh, the product artifact) carries bin/ and bin/SHA256SUMS: every file of bin/ must be listed there and match, and its REVISION must be REV;
# then nothing is built (no Go, no module download on the target) and its own REVISION, RELEASE_VERSION and RELEASED stay (the binaries carry them).
# Keeps every release in use and, of the others, the KEEP newest (default 5). In use: the one just made, the deployed one (root's record /var/lib/paranoia/deployed.ao_app), the one each instance install was made from and runs
# (release= in /etc/ao_<name>/instance.env, /var/lib/paranoia/deployed.ao_app_<name>; the names come from the root-owned markers, never from a glob of /srv), and any a unit names (installed units,
# and the transient ones a running root half is, ci/lock.sh). A release is a directory with a RELEASE file, so nothing this script did not make is ever removed.
# prebuilt_ok <tree> <commit> : a prebuilt tree's REVISION is the commit, and bin/ is exactly what bin/SHA256SUMS lists (every file listed and matching, nothing else). A release that carries
# harness trees (ops/release-build.sh, v3 M3 §4.6) is held the same way: every file under harness-trees/ is listed in harness-trees/SHA256SUMS and matches, and nothing else is there
# (no link, no device: files and directories only). Says why not.
prebuilt_ok() {
  local bad
  [ "$(cat "$1/REVISION" 2>/dev/null)" = "$2" ] || { echo "release: REFUSED: the prebuilt release's REVISION is not $2. Nothing was installed."; return 1; }
  bad=$(cd "$1/bin" && { sha256sum --quiet --strict -c SHA256SUMS 2>&1 || echo "a listed file does not match"; }
    find . -mindepth 1 ! -name SHA256SUMS -printf '%f\n' | while read -r f; do cut -c67- SHA256SUMS | grep -xF -- "$f" >/dev/null || echo "$f is not in SHA256SUMS"; done)
  [ -z "$bad" ] || { echo "release: REFUSED: bin/ is not what bin/SHA256SUMS lists:"; echo "$bad"; echo "Nothing was installed."; return 1; }
  echo "release: prebuilt, $(wc -l < "$1/bin/SHA256SUMS") binaries match bin/SHA256SUMS; nothing built"
  [ -e "$1/harness-trees" ] || return 0
  bad=$(cd "$1/harness-trees" && { [ -f SHA256SUMS ] || echo "harness-trees/SHA256SUMS is missing"; sha256sum --quiet --strict -c SHA256SUMS 2>&1 || echo "a listed file does not match"; }
    find . -mindepth 1 ! -type f ! -type d -printf '%P is not a file\n'
    find . -type f ! -path ./SHA256SUMS -printf '%P\n' | while read -r f; do cut -c67- SHA256SUMS 2>/dev/null | grep -xF -- "$f" >/dev/null || echo "$f is not in SHA256SUMS"; done)
  [ -z "$bad" ] || { echo "release: REFUSED: harness-trees/ is not what harness-trees/SHA256SUMS lists:"; echo "$bad" | head -n 20; echo "Nothing was installed."; return 1; }
  echo "release: harness-trees/, $(wc -l < "$1/harness-trees/SHA256SUMS") files match harness-trees/SHA256SUMS"
}
main() {
  set -euo pipefail; umask 022
  local B=/usr/local/lib/paranoia KEEP=${KEEP:-5} in got bad f d m n use
  case ${REV:-} in *[!0-9a-f]*|"") echo "release: '${REV:-}' is not a commit"; exit 1;; esac
  case ${KIND:-} in main|branch) ;; *) echo "release: KIND must be main or branch, not '${KIND:-}'"; exit 1;; esac
  [[ ${VER:-} =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "release: VER must be major.minor.patch, not '${VER:-}'"; exit 1; }
  install -d -o root -g root -m 0755 $B
  in=$(mktemp -d $B/.in.XXXXXX); trap "rm -rf '$in'" EXIT
  cat > "$in/r.tar"
  got=$(sha256sum "$in/r.tar" | cut -d' ' -f1)
  [ "$got" = "${SHA:-}" ] || { echo "release: REFUSED: the tarball's sha256 is $got, the Mac's is ${SHA:-none}. Nothing was unpacked."; exit 1; }
  if [ -f $B/$REV/RELEASE ] && grep -qx "sha256=$SHA" $B/$REV/RELEASE; then printf 'KIND=%s\n' "$KIND" > $B/$REV/KIND; echo "release: $B/$REV is there, KIND=$KIND"; exit 0; fi
  mkdir "$in/t"; tar -x -i --no-same-owner --no-same-permissions -f "$in/r.tar" -C "$in/t"; rm -f "$in/r.tar"
  if [ -f "$in/t/bin/SHA256SUMS" ]; then
    prebuilt_ok "$in/t" "$REV" || exit 1
  else
    printf '%s\n' "$REV" > "$in/t/REVISION"; printf '%s\n' "$VER" > "$in/t/RELEASE_VERSION"; TZ=Europe/Paris date +%F > "$in/t/RELEASED"
    bash "$in/t/ops/build.sh" "$in/t"
  fi
  bad=$(find $B ! -user root -o -perm /022 | head -n 5)
  [ -z "$bad" ] || { echo "release: REFUSED: under $B these belong to another user or are writable by group or others:"; echo "$bad"; exit 1; }
  printf 'KIND=%s\n' "$KIND" > "$in/t/KIND"
  printf 'commit=%s\nsha256=%s\nmade=%s\nversion=%s\n' "$REV" "$SHA" "$(date -u +%FT%TZ)" "$VER" > "$in/t/RELEASE"
  [ ! -e $B/$REV ] || mv $B/$REV "$in/old"
  mv "$in/t" $B/$REV
  # a release in use is never removed: the deployed one, by root's record, is the way back. Without a record yet, the one the app's copy names is kept too
  use=" $REV $(cat /var/lib/paranoia/deployed.ao_app 2>/dev/null || head -c 40 /srv/ao_app/REVISION 2>/dev/null || true) "   # root-ok: without a record the copy only keeps a release, it decides nothing else
  for m in /etc/ao_*/instance.env; do [ -f "$m" ] || continue; n=$(sed -n 's/^AO_INSTANCE_OF=//p' "$m"); case $n in ""|*[!a-z0-9]*) continue;; esac
    use+="$(sed -n 's/.* release=\([0-9a-f]*\).*/\1/p' "$m") $(cat "/var/lib/paranoia/deployed.ao_app_$n" 2>/dev/null || head -c 40 "/srv/ao_$n/app/REVISION" 2>/dev/null || true) "; done   # root-ok: as above
  use+="$(grep -rhoE "$B/[0-9a-f]{40}" /etc/systemd/system /run/systemd/transient 2>/dev/null | sed "s#^$B/##" | tr '\n' ' ' || true)"
  # and the releases of the versions an install keeps (ops/versions.sh), the one whose settle step runs before the app too
  use+="$(cat /usr/local/lib/paranoia-live/*/versions/*/REVISION 2>/dev/null | tr '\n' ' ' || true) $(grep -rhoE "$B/[0-9a-f]{40}" /usr/local/lib/paranoia-live/*/settle.sh 2>/dev/null | sed "s#^$B/##" | tr '\n' ' ' || true) "
  ls -1t $B/*/RELEASE | while read -r f; do d=${f%/RELEASE}; [[ $use == *" ${d##*/} "* ]] || echo "$d"; done | tail -n +$((KEEP + 1)) | while read -r d; do rm -rf "$d"; echo "release: removed the older release $d"; done
  echo "release: $B/$REV, version $VER, bin/ao sha256 $(sha256sum $B/$REV/bin/ao | cut -d' ' -f1)"
}
main; exit
