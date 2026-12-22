#!/usr/bin/env bash
# Every container removal takes the container's anonymous volumes with it: `podman rm -f -v`, in a script or in the Go code (Step.Remove, ready.go, the chaos injector). Without -v an image that
# declares VOLUME (Postgres, squid) leaves one volume per container for ever, and podman runs out of lock slots (num_locks 2048: the CI box, 2026-11-11, 1992 volumes, M1.3 red).
# A volume removal (`podman volume rm -f`, "volume", "rm", "-f") removes no container and is not one of these. The check is per call, not per line: the calls that are right (a volume
# removal, a removal with -v) are taken out of the line first, and what is left must hold no container removal, so one right call does not hide another call on the same line.
# This is the cheap, static form; ci/harness-proof/P0e-no-leak.sh counts what is left on the box. A container made with `run --rm` needs no rm.
set -euo pipefail; cd "$(dirname "$0")/../.."
bad=$(grep -rnE 'podman rm( |$)|"rm", *"-f"' ci ops pkg cmd --include='*.sh' --include='*.go' --include='*.in' 2>/dev/null \
  | grep -vE '^[^:]+:[0-9]+:[[:space:]]*(#|//)' | grep -v '^ci/gates/podman-rm-volumes.sh:' \
  | sed -E 's/"volume", *"rm"(, *"[^"]*")*//g; s/"rm", *"-f", *"-v"//g; s/podman rm( -[a-z0-9]+)* (-v|--volumes)( |$)/ /g; s/podman rm( -[a-z0-9]+)* -f -v//g; s/podman rm -[a-z]*v[a-z]* //g' \
  | grep -E 'podman rm( |$)|"rm", *"-f"' || true)
[ -z "$bad" ] || { echo "podman-rm-volumes: a container is removed without -v (its anonymous volumes stay and use up podman's locks):"; echo "$bad"; exit 1; }
echo "podman-rm-volumes ok"
