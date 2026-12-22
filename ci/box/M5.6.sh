#!/usr/bin/env bash
# M5.6 on the DEPLOYED instance, as root on the box (backlog M5.6): `ci/box/run.sh M5.6` takes one no-op card in the throwaway `check` project through Refinement, Build and QA with the owner's agents exactly as they are (their models are the owner's, set in the GUI: this script sets none; ci/liveguard.sh would refuse), the two owner gates answered by a stand-in. NOT in `run.sh all`: a person starts it after the slice end.
# A throwaway owner login (password on stdin, random) is made and removed at the end. See ci/real/M56prod.sh.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; cd $REL
. $REL/ops/main-only.sh; main_release_or_refuse $REL "the M5.6 root half (it writes a login and a card on the live instance)" || exit 1
pw=$(openssl rand -base64 24); login=m56-$(openssl rand -hex 3); dsn=$(grep ^AO_DSN= /etc/ao_app/app.env | cut -d= -f2-)
printf '%s\n' "$pw" | as ao_app env AO_DSN="$dsn" /srv/ao_app/bin/ao admin set-password $login --role owner >/dev/null 2>&1 && pass "throwaway owner login $login created (password on stdin, random)" || fail "set-password"
BASE=$(grep ^AO_LISTEN= /etc/ao_app/app.env | cut -d= -f2- | cut -d, -f1); BASE=http://${BASE:-127.0.0.1:8310}
EV=$(mktemp -d /tmp/m56-ev.XXXXXX); chmod 755 $EV   # root's own evidence directory; the CI user gets a copy at the end (root writes nothing in that user's tree)
M34_PSQL=1 BASE=$BASE LOGIN=$login PASSWORD=$pw EVIDENCE_DIR=$EV/m56-evidence bash ci/real/M56prod.sh 2>&1 | tee $EV/out-m56-prod.log | sed 's/^/   /'
RC0=${PIPESTATUS[0]}
[ "$RC0" = 0 ] && pass "M5.6 on the deployed instance: a no-op card with real models reached the end of QA through both owner gates" || fail "M5.6 on the deployed instance"
pgsu -d agent_orchestrator -c "update ao.users set disabled_at=now() where login='$login'" >/dev/null; pgsu -d agent_orchestrator -c "update ao.auth_sessions set revoked_at=now() where user_id=(select id from ao.users where login='$login')" >/dev/null
grep -q . < <(secret_in "$pw" -rl $EV /srv/ao_app/runs 2>/dev/null) && fail "the login's password is in an output or a run directory" || pass "the password is in no output, no evidence file and no run directory"
ci_copy $EV /srv/ao_ci/data && pass "the evidence is in the CI user's data directory (out-m56-prod.log, m56-evidence/), copied by that user" || fail "copy of the evidence"; rm -rf $EV
finish
