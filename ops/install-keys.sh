#!/usr/bin/env bash
# ops/install-keys.sh: the vault keys' block, shown ONCE (ops/install.sh runs it with its stdout on the terminal the install was started on, fd 3, never through the install's log).
# Takes rk (recovery key), sk (static seal key), BAO_ROOT and CRED from the environment; prints the block.
set -euo pipefail
printf '\n%s\n' "==================== PARANOIA VAULT KEYS: SHOWN ONCE ===================="
echo "Store both OFF this machine now (a password manager). No later run prints them."
echo "  OpenBao recovery key (base64):  $rk"
echo "      for: bao operator generate-root, if root's own login to the vault is ever lost"
echo "  OpenBao static seal key (base64 of 32 bytes):  $sk"
echo "      for: a restore on a new machine: echo '<key>' | base64 -d > seal.key; ops/install.sh --restore <config> <snapshot> seal.key ..."
echo "On this machine the recovery key stays in $BAO_ROOT/init.json (root only), the seal key in $CRED (decrypts on this host only)."
printf '%s\n\n' "========================================================================="
