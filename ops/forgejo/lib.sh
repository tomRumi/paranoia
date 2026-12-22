# shellcheck shell=bash
# ops/forgejo/lib.sh: sourced by the Forgejo scripts that run from the release tree (bot.sh, acceptance-fixture.sh). The ones a caller may pipe into `bash -s` (install.sh,
# accounts.sh) cannot source a sibling file and keep their own copy of the probe below.
#   fj ARGS...        the Forgejo CLI as its user git, stdin closed
#   fj_ready [BASE]   wait up to FJ_READY_S seconds (default 60) until the Forgejo at BASE (default http://127.0.0.1:$FJ_PORT) answers its health check; 1 if it never does.
# The probe is /api/healthz: Forgejo serves it ahead of its sign-in check, so it answers 200 with REQUIRE_SIGNIN_VIEW = true (ops/forgejo/install.sh's app.ini) and no
# credential; every /api/v1 route, /api/v1/version included, then answers 403 to a caller without one. ci/gates/forgejo-ready.sh runs fj_ready against such a Forgejo.
FJ_PORT=${FJ_PORT:-3030}
fj() { runuser -u git -- /usr/local/bin/forgejo --config /etc/forgejo/app.ini --work-path /srv/forgejo "$@" </dev/null; }
fj_ready() {
  local base=${1:-http://127.0.0.1:$FJ_PORT} _
  for _ in $(seq 1 "${FJ_READY_S:-60}"); do
    curl -fsS -m 2 -o /dev/null "$base/api/healthz" 2>/dev/null && return 0
    sleep 1
  done
  return 1
}
