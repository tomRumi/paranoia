#!/usr/bin/env bash
# The install's log (/var/log/paranoia-install*.log, 0600, written by the tee in ops/install.sh) must never hold the vault keys' block: the block goes to the terminal only (fd 3, the
# stdout the install was started with). This takes the three real lines of ops/install.sh that decide it (the exec 3>&1, the tee exec, the call of ops/install-keys.sh) and runs them
# on a stand-in: a stand-in log, a stand-in console filter and a stand-in keys script that prints fake keys. It fails when the log holds a key or the block's banner, or when the
# terminal does not get the block. AO_INSTALL_SH names the script to read (default ops/install.sh). It never skips.
set -euo pipefail; cd "$(dirname "$0")/../.."
S=${AO_INSTALL_SH:-ops/install.sh}; d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
l1=$(grep -m1 '^exec 3>&1' "$S" || true); l2=$(grep -m1 '^exec > >(tee -a "\$LOG"' "$S" || true); l3=$(grep -m1 'install-keys.sh.*>&3' "$S" || true)
[ -n "$l1" ] || { echo "install-log-keys: $S does not keep the terminal (a line 'exec 3>&1' before the tee)"; exit 1; }
[ -n "$l2" ] || { echo "install-log-keys: $S has no 'exec > >(tee -a \"\$LOG\" ...' line"; exit 1; }
[ -n "$l3" ] || { echo "install-log-keys: $S does not send the keys' block to the terminal (a line 'bash \"\$R/ops/install-keys.sh\" >&3')"; exit 1; }
mkdir -p "$d/R/ops"; printf '#!/bin/sh\nexec cat\n' > "$d/R/ops/install-console.sh"
printf '#!/bin/sh\necho "==== PARANOIA VAULT KEYS: SHOWN ONCE ===="\necho "recovery key: $rk"\necho "seal key: $sk"\n' > "$d/R/ops/install-keys.sh"
{ echo "R=$d/R; LOG=$d/install.log; BAO_ROOT=/x; CRED=/y; rk=RECOVERYKEY-AAAA; sk=SEALKEY-BBBB"; echo "$l1"; echo "$l2"; echo 'echo "RESULT before the keys"'; echo "$l3"; echo 'echo "RESULT after the keys"'; } > "$d/stand.sh"
rc=0; bash "$d/stand.sh" > "$d/console" 2>&1 || rc=$?; sleep 1
[ "$rc" = 0 ] || { echo "install-log-keys: the stand-in install failed (rc $rc)"; exit 1; }
grep -q 'RESULT after the keys' "$d/install.log" || { echo "install-log-keys: the stand-in's log lost the lines around the keys: the proof does not reach the tee"; exit 1; }
grep -q 'RECOVERYKEY-AAAA' "$d/console" || { echo "install-log-keys: the terminal did not get the keys' block"; exit 1; }
if grep -qE 'VAULT KEYS|RECOVERYKEY-AAAA|SEALKEY-BBBB' "$d/install.log"; then echo "install-log-keys: the install's log holds the vault keys' block (it must go to the terminal only)"; exit 1; fi
echo "install-log-keys ok (the keys' block reaches the terminal, not the log)"
