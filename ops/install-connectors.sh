#!/usr/bin/env bash
# Root, repeatable. Installs each connector (design 4.6) to /srv/ao_broker/connectors/<connector name>/connector, root-owned and not writable by anyone else (pkg/connector refuses to
# run it otherwise). A connector is a folder <name>/ holding the executable `connector` plus any files it needs next to it; the folder's NAME is the connector's name, and any project
# (a row of ao.projects) may name it. Two sources, both installed: Paranoia's own connectors/ of this script's tree (the code hosts: forgejo, github), always; and CONNECTORS_DIR, the owner's
# (a checkout of the config repository's connectors/, R3), when given ("" = none). A name in both is refused: one name, one connector. The GUI only picks among the installed names; it never
# installs. A name installed before and in neither source is left as it is. Paranoia's connectors/ holds the code hosts (forgejo, github) and the model provider modules (claude,
# openrouter: profile provider, design v3 M3 §4.2).
# --with-test-modules: also the product's test modules, seed/connectors/ of this tree (fake: a site connector; fake-provider: a model provider), each with "test": true in its
# manifest. Only a test install passes it (install.sh --test-modules, recorded as AO_TEST_MODULES; the CI acceptance VM); production never does.
# --check: pass 1 only (the sources and the names), nothing written; ops/deploy.sh runs it before it changes anything.
set -euo pipefail
CHECK=; TESTMODS=
while [ $# -gt 0 ]; do case $1 in --check) CHECK=1; shift;; --with-test-modules) TESTMODS=1; shift;; *) break;; esac; done
[ $# -ge 1 ] || { echo "usage: install-connectors.sh [--check] [--with-test-modules] CONNECTORS_DIR|\"\" [DEST] [GROUP]" >&2; exit 2; }
FROM=$1; DEST=${2:-/srv/ao_broker/connectors}; G=${3:-ao_broker}   # G: the broker's group (an instance's broker has its own, ops/instance.sh)
OWN=$(cd "$(dirname "$0")/.." && pwd)/connectors
TEST=; [ -z "$TESTMODS" ] || TEST=$(cd "$(dirname "$0")/.." && pwd)/seed/connectors
[ -z "$FROM" ] || [ -d "$FROM" ] || { echo "install-connectors: $FROM is not a directory; nothing installed" >&2; exit 1; }
# One rule for both sources (W7: no unreviewed code reaches the broker): root copies code that the broker runs with the vault's secrets, so a source tree must be root's and
# writable by no one else, every file and folder in it. A tree another user can write (a checkout of the CI user's, a group-writable folder) is refused in words, before anything
# is written. The owner's owner-config checkout for a deploy is therefore a root-owned one (AO_CONFIG_DIR, ops/deploy.sh).
for src in "$OWN" ${TEST:+"$TEST"} ${FROM:+"$FROM"}; do
  [ -d "$src" ] || continue
  bad=$(find "$src" \( ! -uid 0 -o \( -perm /022 ! -type l \) \) -printf '%p (owner %u, mode %m)\n' -quit 2>&1) || bad="$src (cannot be read: $bad)"
  [ -z "$bad" ] || { echo "install-connectors: $src is not a safe source: $bad is not root's or is writable by group or other. Connector code runs in the broker with the vault's secrets, so only root may be able to change it: chown -R root and chmod -R go-w the tree. Nothing installed." >&2; exit 1; }
done
# Pass 1, nothing written: every connector folder's name is a connector name (the runner's own rule for a name, pkg/connector slugRe), and no name comes from both sources.
LIST=$(mktemp); trap 'rm -f "$LIST"' EXIT # one line per connector: name, tab, the folder it is installed from
for d in "$OWN"/*/ ${TEST:+"$TEST"/*/} ${FROM:+"$FROM"/*/}; do
  d=${d%/}; [ -x "$d/connector" ] || continue
  slug=$(basename "$d")
  [[ "$slug" =~ ^[a-z0-9][a-z0-9-]{0,40}$ ]] || { echo "install-connectors: the folder $d is not a connector name (^[a-z0-9][a-z0-9-]{0,40}\$)" >&2; exit 1; }
  ! grep -qx -- "$slug" < <(cut -f1 "$LIST") || { echo "install-connectors: the connector name $slug comes from two sources (Paranoia's $OWN${TEST:+, the test modules $TEST}, the owner's $FROM); rename the owner's. Nothing installed." >&2; exit 1; }
  printf '%s\t%s\n' "$slug" "$d" >>"$LIST"
done
[ -z "$CHECK" ] || { echo "install-connectors: the sources are safe: $(cut -f1 "$LIST" | tr '\n' ' ')"; exit 0; }
# Pass 2: install.
install -d -o root -g "$G" -m 0750 "${DEST:?}"
while IFS=$'\t' read -r slug d; do
  new="${DEST:?}/${slug:?}.new"
  rm -rf "$new"
  install -d -o root -g "$G" -m 0750 "$new"
  cp -a "$d/." "$new/"
  chown -R "root:$G" "$new"; chmod -R go-w,g+rX,o-rwx "$new"
  rm -rf "${DEST:?}/${slug:?}"; mv "$new" "${DEST:?}/${slug:?}"
  echo "install-connectors: $slug"
done <"$LIST"
