#!/usr/bin/env bash
# The connector sources are root's only (Fable review 2026-11-14, finding 3; W7): ops/install-connectors.sh refuses a source tree that is not root-owned or that group or other
# can write, in words, before anything is written, and installs a clean one. Run as the CI user in its rootless podman user namespace (podman unshare: the box's AppArmor refuses
# a bare unshare -r), where the CI user's files are uid 0, so the real script runs unchanged. Without that namespace this gate fails; it never skips.
set -euo pipefail; cd "$(dirname "$0")/../.."
podman unshare true 2>/dev/null || { echo "connector-source: no user namespace here (podman unshare), so the rule was not tested"; exit 1; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir -p "$T/rel/ops" "$T/rel/connectors" "$T/rel/seed/connectors/fake-provider" "$T/cfg/site"; cp ops/install-connectors.sh "$T/rel/ops/"
printf '#!/bin/sh\n' > "$T/rel/seed/connectors/fake-provider/connector"; chmod 0755 "$T/rel/seed/connectors/fake-provider/connector"
printf '#!/bin/sh\n' > "$T/cfg/site/connector"; chmod 0755 "$T/cfg/site/connector"; chmod -R go-w "$T/rel" "$T/cfg"
run() { podman unshare bash "$T/rel/ops/install-connectors.sh" "$T/cfg" "$T/dest" root 2>&1; }
chmod g+w "$T/cfg/site"
out=$(run) && { echo "connector-source: a group-writable source was installed: $out"; exit 1; }
grep -q "is not a safe source: $T/cfg/site (owner root, mode 775)" <<<"$out" || { echo "connector-source: the refusal does not name the group-writable folder: $out"; exit 1; }
[ ! -e "$T/dest/site" ] || { echo "connector-source: a refused source was written"; exit 1; }
chmod g-w "$T/cfg/site"; chmod o+w "$T/cfg/site/connector"
out=$(run) && { echo "connector-source: an other-writable connector was installed: $out"; exit 1; }
chmod o-w "$T/cfg/site/connector"
out=$(run) || { echo "connector-source: a root-only source was refused: $out"; exit 1; }
[ -x "$T/dest/site/connector" ] || { echo "connector-source: the clean source was not installed: $out"; exit 1; }
# the test modules (seed/connectors) only with --with-test-modules (install.sh --test-modules); a test module named like the owner's is refused as any two sources are
[ ! -e "$T/dest/fake-provider" ] || { echo "connector-source: a test module was installed without --with-test-modules"; exit 1; }
out=$(podman unshare bash "$T/rel/ops/install-connectors.sh" --with-test-modules "$T/cfg" "$T/dest" root 2>&1) || { echo "connector-source: --with-test-modules failed: $out"; exit 1; }
[ -x "$T/dest/fake-provider/connector" ] || { echo "connector-source: --with-test-modules did not install the test module: $out"; exit 1; }
mkdir -p "$T/cfg/fake-provider"; cp "$T/rel/seed/connectors/fake-provider/connector" "$T/cfg/fake-provider/"
out=$(podman unshare bash "$T/rel/ops/install-connectors.sh" --check --with-test-modules "$T/cfg" 2>&1) && { echo "connector-source: a test module and an owner's connector of one name were both taken: $out"; exit 1; }
grep -q "comes from two sources" <<<"$out" || { echo "connector-source: the refusal of one name in two sources: $out"; exit 1; }
echo "connector-source ok (group- and other-writable sources refused in words, a root-only one installed, the test modules only with --with-test-modules)"
