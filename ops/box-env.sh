# ops/box-env.sh : the box's names for the scripts that run on the Mac (release, install-remote, sync, revision-check), sourced by them. The values live in ONE file outside the
# repository, ${PARANOIA_BOX_ENV:-~/.config/paranoia/box.env}, shell lines:
#   BOX_ADMIN=<ssh host of the admin login, which has sudo>   BOX_CI=<ssh host of the CI user, no sudo>
#   BOX_SUDO_VAR=<name of the environment variable that holds the admin's sudo password>   AO_HOST=<host:port of the production AO, for /healthz>
# The password itself is never in that file: only the name of the variable that holds it.
f=${PARANOIA_BOX_ENV:-$HOME/.config/paranoia/box.env}
[ -f "$f" ] && . "$f"
for v in BOX_ADMIN BOX_CI BOX_SUDO_VAR AO_HOST; do [ -n "${!v:-}" ] || { echo "box-env: $v is not set: put it in $f (see ops/box-env.sh)" >&2; exit 1; }; done
SUDO_PASS=${!BOX_SUDO_VAR:-}
