# sourced: main_release_or_refuse <tree> <who> : every root script that changes the live instance takes only a release of main: ops/deploy.sh, ops/install.sh, ops/memory/install.sh,
# ops/openbao/layout.sh, and the root halves M0.2, M0.3, M1.3 (deploy), M2.5 (the egress proxy), M5.6 (a login and a card), clear-ci-cards (deletes rows), scrub-secrets scrub (edits runs' files).
# A release of main: a directory /usr/local/lib/paranoia/<commit> that is root's and not writable by group or others, with KIND=main (ops/release.sh writes that only for a commit of
# main's first-parent line from a clean tree).
# Anything else is refused in words; the caller exits before anything is read or changed.
main_release_or_refuse() {
  local t k; t=$(readlink -f "$1"); k=$(sed -n 's/^KIND=//p' "$t/KIND" 2>/dev/null)
  case $t in /usr/local/lib/paranoia/*) ;; *) k="not a release";; esac
  [ "$k" = main ] && [ -f "$t/RELEASE" ] && [ -n "$(find "$t" -maxdepth 0 -user root ! -perm /022)" ] && return 0
  echo "$2: REFUSED: $t is not a release of main (KIND: ${k:-none}). Production takes only a release of a commit on main's first-parent line, made from a clean tree (ops/release.sh). Nothing was changed."
  return 1
}
