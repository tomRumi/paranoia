#!/usr/bin/env bash
# ci/box/scrub-secrets.sh find|scrub : as root on the box, find (and then take out, in place) the CURRENT provider keys and tokens wherever a run stored them. Finding 2 of the slice-3 review:
# an agent that prints its environment put the OpenRouter key and the Max token in its transcript; the fix stops it, this cleans what was stored before.
# The values are read from the real vault, read only, through the broker's AppRole (the same way every root half does), held in shell variables and given to `grep -F -f` and to
# `ao admin scrub` only through pipes: never on an argv, never printed, never written to a file. Output is file paths and counts. Nothing is deleted.
#   find  : read only. Lists the files that hold a value.
#   scrub : `ao admin scrub` on exactly those files (and, on the deployed instance, the log lines of the `check` project), then find again: it must list nothing.
# Scope: the CI instance (every directory a CI run writes to: the CI user's data minus the harness trees, its frozen trees, /tmp) and the owner's instance ONLY for the runs of the project
# `check` (their run directories and their agents' workspaces). Other projects' runs on the owner's instance are only counted, never touched.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh; cd $REL
what=${PROOFS%% *}; case "$what" in find|scrub) ;; *) echo "usage: ci/box/run.sh scrub-secrets find|scrub"; exit 2;; esac
[ "$what" = find ] || { . $REL/ops/main-only.sh; main_release_or_refuse $REL "scrub-secrets scrub (it edits files of the live instance)" || exit 1; }
AO=$REL/bin/ao; [ -x $AO ] || { echo "no $AO: the release has no build (ops/release.sh)"; exit 1; }
RUNS=/srv/ao_app/runs; PROJECT=check
bt=$(role_token broker); [ -n "$bt" ] || { fail "no AppRole token"; finish; exit; }
VALS=(); 
while IFS='|' read -r path field; do
  [ -n "$path" ] || continue; m=${path%%/*}; p=${path#*/}; v=$(bao_read "$bt" "$m" "$p" "$field")
  if [ -n "$v" ]; then VALS+=("$v"); pass "read $path $field (${#v} chars, not shown)"; else fail "could not read $path $field"; fi
done < <(pgsu -d agent_orchestrator -c "select distinct s.bao_path||'|'||s.bao_field from ao.providers p join ao.secret_refs s on s.id=p.secret_ref_id")
[ ${#VALS[@]} -gt 0 ] || { fail "no provider value to look for"; finish; exit; }
vals() { printf '%s\n' "${VALS[@]}"; }                    # builtin: the values go into a pipe
# holders DIR... : the regular files under the directories that hold any value (paths only)
holders() { local d; for d in "$@"; do [ -d "$d" ] && grep -rlFaI --no-messages -f <(vals) "$d" 2>/dev/null; done; }

# --- control: the finder finds a planted value, and the scrub takes it out (a finder that finds nothing proves nothing)
CT=$(mktemp -d /tmp/scrub-control.XXXXXX); chmod 755 $CT
for i in "${!VALS[@]}"; do printf 'planted %s here\n{"k":"%s"}\n' "${VALS[$i]}" "${VALS[$i]}" > $CT/f$i.txt; done
[ "$(holders $CT | wc -l)" = "${#VALS[@]}" ] && pass "control: the finder lists each of the ${#VALS[@]} planted files" || fail "control: the finder missed a planted value"
vals | "$AO" admin scrub $CT/f*.txt >/dev/null; [ -z "$(holders $CT)" ] && ! grep -q planted $CT/f0.txt 2>/dev/null; [ -z "$(holders $CT)" ] && pass "control: the scrub removed every planted value" || fail "control: a planted value is still there"
grep -q '\[redacted\]' $CT/f0.txt && pass "control: the text around it is kept, the value is [redacted]" || fail "control: no mark"
rm -rf $CT

# --- the CI instance
# The CI user's tree is read and rewritten by that user, in its user namespace (podman unshare: the files of its containers' users too); root never touches it (LLD 3.2). /tmp is root's to scan.
CI_FIND='ds=(); for e in /srv/ao_ci/data/* /srv/ao_ci/frozen; do case $e in */data/harness|*/data/pg*|*/data/squid) continue;; esac; [ -e "$e" ] && ds+=("$e"); done; [ ${#ds[@]} = 0 ] || exec grep -rlFaI --no-messages -f - "${ds[@]}"'
ci_holders() { { vals | as ao_ci podman unshare bash -c "$CI_FIND"; holders /tmp; } 2>/dev/null | sort -u; }
# --- the owner's instance: the runs of PROJECT, and the workspaces of their cards' agents
prod_dirs() {
  local n
  pgsu -d agent_orchestrator -c "select r.container_name from ao.runs r join ao.projects p on p.id=r.project_id where p.slug='$PROJECT'" | while read -r n; do [ -d "$RUNS/$n" ] && echo "$RUNS/$n"; done
  pgsu -d agent_orchestrator -c "select distinct 'ws-'||regexp_replace(c.uid::text,'[^A-Za-z0-9_.-]','_','g')||'-'||regexp_replace(a.name,'[^A-Za-z0-9_.-]','_','g') from ao.runs r join ao.projects p on p.id=r.project_id join ao.cards c on c.id=r.card_id join ao.agents a on a.id=r.agent_id where p.slug='$PROJECT'" | while read -r n; do [ -d "$RUNS/$n" ] && echo "$RUNS/$n"; done
}
prod_holders() { local d; while read -r d; do holders "$d"; done < <(prod_dirs) | sort -u; }
prod_other_count() { # files under other projects' run directories that hold a value (counted, never touched)
  local keep; keep=$(prod_dirs | sort -u); local d n=0
  for d in "$RUNS"/*; do [ -d "$d" ] || continue; [[ $'\n'$keep$'\n' == *$'\n'"$d"$'\n'* ]] && continue; [ -n "$(holders "$d" | head -n 1)" ] && n=$((n+1)); done; echo $n
}

echo "== before"
CI_B=$(ci_holders); PR_B=$(prod_holders); OTHER=$(prod_other_count)
echo "CI instance: $(grep -c . <<<"$CI_B") file(s) hold a value"; sed 's/^/   /' <<<"$CI_B" | grep -v '^   $'
echo "owner's instance, project $PROJECT: $(grep -c . <<<"$PR_B") file(s) hold a value"; sed 's/^/   /' <<<"$PR_B" | grep -v '^   $'
echo "owner's instance, other projects' run directories holding a value (left alone): $OTHER"
if [ "$what" = scrub ]; then
  echo "== scrub"
  dsn=$(grep ^AO_DSN= /etc/ao_app/app.env | cut -d= -f2-)
  mapfile -t F < <(grep -v '^/tmp/' <<<"$CI_B" | grep .); [ ${#F[@]} = 0 ] || vals | as ao_ci podman unshare "$AO" admin scrub "${F[@]}" | grep -v '^scrub: .* files changed 0, '   # the CI user's files, by that user
  mapfile -t F < <(grep '^/tmp/' <<<"$CI_B"); [ ${#F[@]} = 0 ] || vals | "$AO" admin scrub "${F[@]}" | grep -v '^scrub: .* files changed 0, '
  mapfile -t F < <(printf '%s\n' "$PR_B" | grep .)
  if [ ${#F[@]} -gt 0 ]; then vals | "$AO" admin scrub "${F[@]}" | grep -v '^scrub: .* files changed 0, '; fi   # files: root can read and rewrite any owner's file and keeps its owner and mode
  # the log lines: the database is the app's, so the app's own user (peer authentication) and the deployed binary do it, for the runs of the project only
  vals | as ao_app env AO_DSN="$dsn" /srv/ao_app/bin/ao admin scrub --db --project "$PROJECT" | grep -v '^scrub: .* files changed 0, '
  echo "== after"
  CI_A=$(ci_holders); PR_A=$(prod_holders)
  [ -z "$CI_A" ] && pass "the CI instance: no file holds a current key or token" || { fail "CI instance: still held by: $CI_A"; }
  [ -z "$PR_A" ] && pass "the owner's instance, project $PROJECT: no file holds a current key or token" || { fail "owner's instance: still held by: $PR_A"; }
fi
finish
