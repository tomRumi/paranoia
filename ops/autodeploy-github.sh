# sourced by ops/autodeploy.sh: the update of an install from GitHub, on the owner's request only. $src is the deployed release's own UPDATE_FROM (https://github.com/<owner>/<repo>),
# $dep its commit; the helpers, the locks and deploy_built are autodeploy.sh's. The trust root is that repository: whoever can publish a release there gets full rights on this
# server with the next press. The request ("<time> <who> release vX.Y.Z <commit>") only narrows: what installs is what GitHub calls its newest release AND what was asked, on main,
# newer than what runs; else nothing is installed. No account and no token are used. The release is built here (ops/release-build.sh without --prove: the published source carries
# its harness proofs, harness/PROOFS.json), so no harness is run.
# Test overrides, root's environment only: AO_GITHUB_API, AO_GITHUB_WEB.
API=${AO_GITHUB_API:-https://api.github.com}; WEB=${AO_GITHUB_WEB:-https://github.com}
slug=${src#https://github.com/}; GM=$MIRRORS/github-${slug%/*}-${slug#*/}.git
dep=$(head -c 40 /var/lib/paranoia/deployed.ao_app 2>/dev/null || true)
# refused <text>: nothing was installed, and the owner is told why (not a failure: a new press asks anew)
refused() { rm -f $ST/github.tries; status nothing "Nothing was installed: $1" "$dep"; exit 0; }
line=$(head -n 1 /srv/ao_app/run/deploy/request 2>/dev/null || true)
read -r _ _ kind want wcommit rest <<<"$line" || true
[[ ${kind:-} = release && ${want:-} =~ ^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$ && ${wcommit:-} =~ ^[0-9a-f]{40}$ && -z ${rest:-} ]] || refused "the request names no release. Open Settings, Update Paranoia and press again."
tip=$wcommit WHAT="release $want"
[ "$wcommit" != "$dep" ] || refused "release $want runs already."
[ "$wcommit" != "$(cat $ST/failed 2>/dev/null || true)" ] || [ -z "$(find $ST/failed -mmin -10)" ] || refused "release $want failed less than 10 minutes ago; try again later."
rm -f $ST/hold $ST/hold.told   # the owner's request passes a hold
# the box first, GitHub after: a queued request asks GitHub nothing while it waits
live=$(sudo -u ao_app psql -d agent_orchestrator -tAc "$LIVE_SQL")
[ "$live" = 0 ] || later "$live run(s) live: release $want waits" "$live agent run(s) or confirmed call(s) are live (the deputy-owner's own run counts)." "$dep"
# GitHub named a time before which it answers no more: the request waits for it, asking nothing
now=$(date +%s); until=$(cat $ST/github.until 2>/dev/null || echo 0); [[ $until =~ ^[0-9]{1,12}$ ]] || until=0
[ "$now" -ge "$until" ] || later "GitHub's request limit: release $want waits" "GitHub takes no more requests from this server until $(date -u -d "@$until" '+%H:%M UTC')." "$dep"
rm -f $ST/github.until
# silent <what>: GitHub did not answer. The request stays and is tried again each minute, five times in all.
silent() {
  local n=0 was=
  [ ! -s $ST/github.tries ] || IFS=' ' read -r n was < $ST/github.tries || true
  [ "$was" = "$(sha256sum <<<"$line" | cut -c1-64)" ] || n=0
  n=$((n + 1)); echo "autodeploy: $1"
  if [ $n -ge 5 ]; then
    rm -f $ST/github.tries; status failed "GitHub did not answer ($1), five times. Nothing was changed; press the button again." "$dep"
    notify "Paranoia: update did not start" "GitHub did not answer; release $want was not installed. Nothing was changed." 3; exit 1
  fi
  printf '%s %s\n' "$n" "$(sha256sum <<<"$line" | cut -c1-64)" > $ST/github.tries
  later "no answer from GitHub (try $n of 5)" "GitHub did not answer ($1), try $n of 5." "$dep"
}
t=$(mktemp -d /var/tmp/paranoia-release.XXXXXX)
code=$(curl -sS -m 30 --max-filesize 1048576 -D "$t/head" -o "$t/latest" -w '%{http_code}' -H 'Accept: application/vnd.github+json' "$API/repos/$slug/releases/latest") || code=000
hdr() { sed -n "s/^$1: *\([0-9]\{1,12\}\).*/\1/Ip" "$t/head" 2>/dev/null | head -n 1; }
if [ "$code" = 403 ] || [ "$code" = 429 ]; then
  retry=$(hdr retry-after); reset=; [ "$(hdr x-ratelimit-remaining)" != 0 ] || reset=$(hdr x-ratelimit-reset)
  if [ -n "$retry$reset" ] || [ "$code" = 429 ]; then
    until=${reset:-$((now + ${retry:-60}))}
    [ "$until" -le $((now + 3600)) ] || until=$((now + 3600)); [ "$until" -gt "$now" ] || until=$((now + 60))
    echo "$until" > $ST/github.until
    later "GitHub's request limit: release $want waits" "GitHub takes no more requests from this server until $(date -u -d "@$until" '+%H:%M UTC')." "$dep"
  fi
fi
[ "$code" != 404 ] || refused "$src lists no release."
[ "$code" = 200 ] || silent "its release list: status $code"
newest=$(jq -r '.tag_name // empty' "$t/latest" 2>/dev/null || true)
[[ $newest =~ ^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$ ]] || refused "the newest release of $src has no tag of the form vX.Y.Z."
# root's own mirror of that repository (a moved tag moves here too, a deleted one goes)
[ -d "$GM" ] || git init -q --bare "$GM"
GIT_TERMINAL_PROMPT=0 timeout -k 1m 10m git -C $GM fetch -q --prune --no-tags "$WEB/$slug.git" '+refs/heads/main:refs/heads/main' '+refs/tags/*:refs/tags/*' || silent "its source could not be fetched"
rm -f $ST/github.tries
c=$(git -C $GM rev-parse -q --verify "refs/tags/$newest^{commit}" || true)
[ "$newest" = "$want" ] && [ "$c" = "$wcommit" ] || refused "you asked for $want (commit ${wcommit:0:7}), but the newest release of $src is now $newest (commit ${c:0:7}). Open Settings, Update Paranoia and look again."
git -C $GM rev-list --first-parent refs/heads/main | grep -x "$c" >/dev/null || refused "release $want is not on the main branch of $src."
# higher <a.b.c> <d.e.f> : the first is the higher version, compared as numbers
higher() { local -a a b; local i; IFS=. read -ra a <<<"$1"; IFS=. read -ra b <<<"$2"; for i in 0 1 2; do [[ ${a[i]:-0} =~ ^[0-9]+$ && ${b[i]:-0} =~ ^[0-9]+$ ]] || return 1; ((10#${a[i]:-0} == 10#${b[i]:-0})) || { ((10#${a[i]:-0} > 10#${b[i]:-0})); return; }; done; return 1; }
runs=$(head -n 1 "$B/$dep/RELEASE_VERSION" 2>/dev/null || true)
higher "${want#v}" "$runs" || refused "release $want is not newer than the version that runs (${runs:-unknown})."
ver=${want#v}
free=$(df -Pk /var/tmp | awk 'NR==2 {print $4}')
[ "${free:-0}" -ge $((3 * 1024 * 1024)) ] || { status failed "Release $want was not installed: building it needs 3 GB free on this server's disk, and $((${free:-0} / 1024)) MB are free. Nothing was changed." "$dep"; exit 1; }
# the memory service's source at the release's pin, by its commit id: from harness-memory of the same owner, or AO_HMS_SRC_URL of instance.env
hpin=$(git -C $GM show "$c:ops/pins.txt" | sed -n 's/^HMS_COMMIT=//p'); hmsrepo=
if [[ $hpin =~ ^[0-9a-f]{40}$ ]]; then
  read -r memory hurl <<<"$(. "$(dirname "$0")/pins.txt"; . "$(dirname "$0")/instance.sh"; echo "$MEMORY $(rec_of AO_HMS_SRC_URL)")" || true
  hurl=${hurl:-$WEB/${slug%/*}/harness-memory.git}
  [ -d "$MHMS" ] || git init -q --bare "$MHMS"
  git -C $MHMS cat-file -e "$hpin^{commit}" 2>/dev/null || GIT_TERMINAL_PROMPT=0 timeout -k 1m 10m git -C $MHMS fetch -q --no-tags "$hurl" "+$hpin:refs/pins/$hpin" || true
  if git -C $MHMS cat-file -e "$hpin^{commit}" 2>/dev/null; then hmsrepo=$MHMS
  elif [ "$memory" = yes ]; then
    status failed "Release $want was not installed: the memory service is connected, and its source at ${hpin:0:7} could not be fetched from $hurl. Nothing was changed. (Another address: AO_HMS_SRC_URL in instance.env.)" "$dep"; exit 1
  else NOTE="Built without the memory service: its source could not be fetched from $hurl (it is not connected on this install)."; fi
fi
started=1
status running "Building release $want from $src, then deploying it. This takes a while." "$c" "$ver"
echo "autodeploy: release $want ($c) of $src differs from the deployed ${dep:-none}: build (at most ${RELEASE_MAX:-45m}), then deploy"
# root's mirror has no origin: the address is handed to the build, so the new release can update itself again
out=$(GIT_DIR=$GM MAIN_REF=refs/heads/main HMS_REPO=$hmsrepo AO_UPDATE_FROM=$src BUILD_HOME=$B timeout -k 1m "${RELEASE_MAX:-45m}" bash "$(dirname "$0")/release-build.sh" "$t" "$c" 2>&1 \
  && { cat "$t/paranoia-$c.meta" "$t/release-recv.sh" "$t/paranoia-$c.tar"; } | bash -s 2>&1) || {   # root-ok: the release the owner asked for, from root's own mirror; release-recv checks the sha and every file
  echo "$out"; echo "$c" > $ST/failed
  why=$(grep -E '^(version|release-build|release): ' <<<"$out" | tail -n 1 | cut -c1-300 || true)
  status failed "Release $want did not build; nothing was installed, the version that ran runs on.${why:+ $why}" "$c" "$ver"; notify "Paranoia: release $want did not build" "Nothing was installed. journalctl -u paranoia-deploy-now" 4; exit 1; }
echo "$out"; rm -f $ST/stuck; rm -rf -- "$t"; t=
export PARANOIA_DEPLOY_WHAT="release $want"
deploy_built
