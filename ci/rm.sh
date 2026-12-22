# sourced (ci/lib.sh, ci/cleanup.sh): ci_rm PATH... removes trees a container may have written. A rootless container writes as a sub-uid the caller cannot touch, so a plain rm leaves them
# behind (a harness contract run left 2.5 GB, PR #58): `podman unshare rm -rf` removes them from inside the caller's user namespace, then a plain rm takes what is left (and the whole
# tree where podman is not there). A missing path is no error. The one remover: no script spells the pair out itself.
ci_rm() { [ $# -gt 0 ] || return 0; command -v podman >/dev/null 2>&1 && podman unshare rm -rf -- "$@" 2>/dev/null; rm -rf -- "$@"; }
