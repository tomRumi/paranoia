#!/usr/bin/env bash
# Run ops/install.sh as root on the box, from a release of HEAD (ops/release.sh; the box's names and the sudo password's variable: ops/box-env.sh; the password is never printed).
# The CI user's own public key is the argument of install.sh: AO_CI_PUBKEY names the file (default ~/.ssh/ao_ci_ed25519.pub, the key the CI user's ssh login uses).
# Extra arguments go to install.sh as they are, e.g. --instance <name> (then no key is passed). ops/install.sh lists them.
set -euo pipefail; cd "$(dirname "$0")/.."; . ops/box-env.sh
[ -n "$SUDO_PASS" ] || { echo "$BOX_SUDO_VAR is not set"; exit 1; }
key=""; case " $* " in *" --instance "*|*" --uninstall-instance "*) ;; *) key=$(cat "${AO_CI_PUBKEY:-$HOME/.ssh/ao_ci_ed25519.pub}");; esac
case $key in *"'"*|*$'\n'*) echo "install-remote: the CI user's public key must be one line without a single quote"; exit 1;; esac
for a in "$@"; do case $a in *"'"*) echo "install-remote: an argument holds a single quote"; exit 1;; esac; done
rel=$(ops/release.sh); args=""; [ $# = 0 ] || args=$(printf "'%s' " "$@")
printf '%s\n' "$SUDO_PASS" | ssh "$BOX_ADMIN" "sudo -S -p '' bash $rel/ops/install.sh ${key:+'$key'} $args"
