#!/usr/bin/env bash
# ops/autodeploy.sh : root releases and deploys Forgejo's protected main by itself (owner ruling 2026-11-14: a merged, approved build
# deploys without the owner, the Mac or a password). The trust root is Forgejo's protected main (push whitelist nobody, fence paths only by the owner's merge), which replaces
# "the Mac is the trusted source" of ops/release.sh: root reads main through a read-only credential (ops/autodeploy-cred.sh: a systemd encrypted credential of this host,
# the pattern of the OpenBao seal key), into root's own bare mirrors under $MIRRORS, and never runs anything from the CI user's tree.
# One tick: fetch main; nothing to do when its tip is the deployed revision, or is the tip that failed last time (state $ST/failed: tried once per tip, the next merge is tried
# again); wait (next tick) while a run is live. Otherwise the product's release of the tip (ops/release-build.sh --prove, beside this script, on root's mirrors through GIT_DIR: its
# binaries and its harness trees, each proven by the box's CI user with the tip's ci/harness-proof, as every product release is), the tip's own ops/release-recv.sh as root, KIND=main,
# and the release's ops/deploy.sh, which installs the proven trees (`ao harness install --proof`), backs up first and restores by itself when the health check fails.
# The release is bounded (RELEASE_MAX, default 45m, `timeout`); a failed or timed-out proof makes no release, so nothing is deployed and the box keeps its current trees.
# Each outcome is pushed once to the owner through the broker's admin socket (POST /notify, as ops/watchdog/ao-watchdog) and written to the journal.
# Started by the owner (owner ruling 2026-11-14: the timer is off, the owner deploys by hand): Paranoia's Settings → Update Paranoia writes a request file the app owns
# (/srv/ao_app/run/deploy/request); root's path unit paranoia-deploy-now.path starts paranoia-deploy-now.service, which runs this script with PARANOIA_DEPLOY_NOW=1. The request
# only says "now": what deploys is still protected main as root reads it, so a forged request deploys nothing else. A request retries a tip that failed and passes a hold.
# Each outcome is also written to $PUB/status.json (root's, readable by the app), which the page shows.
# An install without the read credential whose release came from GitHub updates from there instead (ops/autodeploy-github.sh).
# AO_SRC_REPO and HMS_SRC_REPO (owner/name, the unit's Environment=, from the box's instance.env: ops/instance.sh) name the two repositories. The memory service's source comes from HMS_SRC_REPO when that repository exists, else from the mirror $MIRRORS/harness-memory-service.git as seeded
# (git clone --mirror of the local checkout); a pin missing from it stops the tick in words.
set -euo pipefail; umask 022
FJ=${AO_FORGEJO_URL:-http://127.0.0.1:3030}; REPO=${AO_SRC_REPO:-paranoia/paranoia}; HREPO=${HMS_SRC_REPO:-paranoia/harness-memory-service}; MIRRORS=/var/lib/paranoia/src; ST=/var/lib/paranoia/autodeploy; PUB=/var/lib/paranoia/deploy; NOW=${PARANOIA_DEPLOY_NOW:-}; B=/usr/local/lib/paranoia
MAO=$MIRRORS/agent-orchestrator.git; MHMS=$MIRRORS/harness-memory-service.git
install -d -m 0700 $ST $MIRRORS /run/paranoia; install -d -m 0755 $PUB
_status() { # state text [rev version] : the outcome the Update Paranoia page shows; written whole, then renamed (the directory is root's)
  local f; f=$(mktemp $PUB/.status.XXXXXX)
  jq -n --arg s "$1" --arg x "$2" --arg r "${3:-}" --arg v "${4:-}" --arg at "$(date -u +%FT%TZ)" '{state:$s, text:$x, at:$at, rev:$r, version:$v}' > "$f"; chmod 0644 "$f"; mv -f "$f" $PUB/status.json
}
# what an update must not cut: live runs, and calls the owner confirmed with Do it that are still being done (they are no run); a row a dead app left behind stops counting after a day
LIVE_SQL="select (select count(*) from ao.runs where status in ('starting','running')) + (select count(*) from ao.proposals where status='running' and decided_at > now() - interval '1 day')"
fin= t=   # fin: a final status was written; t: the release's scratch directory
status() { _status "$@"; case $1 in running) ;; *) fin=1;; esac; }
# said <fallback>: the words ops/deploy.sh left about how it ended (it looked: ops/outcome.sh), else the fallback
said() { if [ -s $ST/outcome ]; then cat $ST/outcome; else echo "$1"; fi; }
notify() { # title text priority
  local s=/srv/ao_app/run/admin/broker.sock
  [ -S $s ] || { echo "autodeploy: no broker socket: not pushed"; return 0; }
  jq -n --arg t "$1" --arg x "$2" --argjson p "$3" '{title:$t, text:$x, priority:$p}' | curl -sS -m 30 --unix-socket $s -X POST -H 'Content-Type: application/json' --data-binary @- -o /dev/null http://broker/notify || true
}
trap 'rc=$?; [ -z "$t" ] || rm -rf -- "$t"; [ -n "$fin" ] || [ -z "$NOW$started" ] || _status failed "$(said "The deploy stopped unexpectedly (exit $rc) at ${tip:0:7}; what runs now was not checked: see the Health page and journalctl -u paranoia-deploy-now.")" "${tip:-}" "${ver:-}"' EXIT
trap 'exit 143' TERM
started= tip= ver= WHAT= NOTE=
# deploy_built: the release of $tip is in $B/$tip; deploy it and say how it ended (both sources: Forgejo below, GitHub in ops/autodeploy-github.sh)
deploy_built() {
trap 'echo "$tip" > $ST/failed; exit 143' TERM   # stopped mid-deploy (the unit's timeout): this tip is not tried again by itself
# the deploy's notes (ops/deploy.sh note: a part it could not refresh, the step that stopped it) go into the status text the page shows, not only into the journal
# deploy_text <deploy.sh exit>: that text. 0 healthy; 3 stopped before any change; 4 the new revision runs, a part did not follow; else failed and rolled back
deploy_text() {
  local n w=${WHAT:-main ${tip:0:7} ($ver)}; n=$(paste -sd ' ' $ST/notes 2>/dev/null || true)
  case $1 in
    0) echo "$w runs on production, healthy.${n:+ $n}";;
    3) echo "$w: ${n:-nothing was deployed; a step before any change failed}. ${dep:0:7} runs on, unchanged.";;
    4) echo "$w runs on production, but: ${n:-a part of it did not follow (journalctl -u paranoia-autodeploy)}";;
    *) echo "$w failed its deploy (exit $1). What runs now was not checked: see the Health page and journalctl -u paranoia-autodeploy.${n:+ $n}";;
  esac
}
: > $ST/notes; rc=0; PARANOIA_DEPLOY_NOTES=$ST/notes PARANOIA_DEPLOY_OUTCOME=$ST/outcome bash $B/$tip/ops/deploy.sh || rc=$?   # set -e: the exit is read, not fatal
if [ $rc = 0 ]; then
  x=$(said "$(deploy_text 0)")${NOTE:+ $NOTE}; rm -f $ST/failed; status deployed "$x" "$tip" "$ver"; notify "Paranoia $ver deployed" "$x" 2
else
  x=$(said "$(deploy_text $rc)"); echo "$tip" > $ST/failed; status failed "$x" "$tip" "$ver"
  notify "Paranoia $ver: deploy failed" "$x journalctl -u paranoia-autodeploy" 4
  exit 1
fi
}
later() { # log-text status-text [rev] : the box cannot deploy now. The timer's tick ends 0 (the next tick tries again). The owner's request stays pending: status "waiting", queued, and exit 75, on which
  # paranoia-deploy-now.service starts again (RestartForceExitStatus), until nothing holds it back; nothing else watches the request file again.
  echo "autodeploy: $1; next tick"; [ -n "$NOW" ] || exit 0
  status waiting "$2 Nothing has changed yet: the request is queued and starts by itself when this ends." "${3:-}"; exit 75
}
rm -f $ST/outcome   # an earlier deploy's words say nothing about this run
# where this install updates from: with a Forgejo read credential, Forgejo (below). Without one, the GitHub repository the deployed release was built from (its UPDATE_FROM, in
# root's own tree, never the app's copy), and only when the owner asks: no tick of its own touches the network.
C=/etc/credstore.encrypted/paranoia-forgejo-read.cred
src=; [ -s $C ] || src=$(head -n 1 "$B/$(head -c 40 /var/lib/paranoia/deployed.ao_app 2>/dev/null || true)/UPDATE_FROM" 2>/dev/null || true)
[[ $src =~ ^https://github\.com/[A-Za-z0-9-]+/[A-Za-z0-9._-]+$ ]] || src=
[ -z "$src" ] || [ -n "$NOW" ] || { echo "autodeploy: this install updates from $src, and only when the owner asks: nothing fetched"; exit 0; }
checking="Forgejo's main"; [ -z "$src" ] || checking=GitHub
[ -z "$NOW" ] || status running "The box is checking $checking."
# one deploy at a time: the deploy lock (ops/deploy.sh takes it too, a deploy by hand waits there) and root's CI lock (a root half of CI deploys and restores instances);
# either taken: this tick does nothing. deploy.sh below inherits the hold (PARANOIA_DEPLOY_LOCKED).
exec 8>/run/paranoia/deploy.lock; flock -n 8 || later "a deploy is running" "Another deploy is running."
exec 7>>/run/paranoia/ci.lock; flock -n 7 || later "root's CI lock is held" "CI is using the box (root's CI lock)."
export PARANOIA_DEPLOY_LOCKED=1 PARANOIA_AUTODEPLOY=1
# the page's other request: attach the memory service (the Memory page's Connect, or the deputy-owner's memory_connect), the request line's third word. Root deploys the running
# release again with memory on (ops/memory/attach.sh): hms comes from that release's own binary, so no Forgejo and no read credential are needed. A forged request can only do this.
if [ -n "$NOW" ] && [ "$(awk '{print $3; exit}' /srv/ao_app/run/deploy/request 2>/dev/null)" = memory ]; then
  dep=$(head -c 40 /var/lib/paranoia/deployed.ao_app 2>/dev/null || true)
  [ -n "$dep" ] && [ -d "$B/$dep" ] || { status failed "No deployed release was found to connect the memory service from."; exit 1; }
  # as an update: never while a run is live, or a call the owner confirmed with Do it is being done (the broker must restart to get the address, and the seed needs it); queued, it starts by itself when they end
  live=$(sudo -u ao_app psql -d agent_orchestrator -tAc "$LIVE_SQL")
  [ "$live" = 0 ] || later "$live run(s) live: the memory service waits" "$live agent run(s) or confirmed call(s) are live (the deputy-owner's own run counts): the memory service is connected when they end." "$dep"
  status running "Connecting the memory service (harness-memory) from the running release ${dep:0:7}." "$dep"
  : > $ST/notes; rc=0; PARANOIA_DEPLOY_NOTES=$ST/notes PARANOIA_DEPLOY_OUTCOME=$ST/outcome bash "$B/$dep/ops/memory/attach.sh" || rc=$?
  n=$(paste -sd ' ' $ST/notes 2>/dev/null || true)
  case $rc in   # attach.sh: 10 no hms in this release; else ops/deploy.sh's own (0 healthy, 4 runs but a part did not follow, else failed)
    0) status deployed "The memory service is connected (release ${dep:0:7}).${n:+ $n}" "$dep";;
    4) status deployed "The memory service is connected (release ${dep:0:7}), but: ${n:-a part did not follow (journalctl -u paranoia-deploy-now)}" "$dep";;
    10) status failed "The running release ${dep:0:7} carries no memory service; nothing changed." "$dep"; exit 1;;
    *) status failed "The memory service could not be connected (exit $rc). $(said "${n:+$n }See journalctl -u paranoia-deploy-now.")" "$dep"; exit 1;;
  esac
  exit 0
fi
# main's read credential (ops/autodeploy-cred.sh), decrypted here and only for an update: the units load none, so a box without one still takes the memory request above
if [ -n "$src" ]; then . "$(dirname "$0")/autodeploy-github.sh"; exit 0; fi
tok=""; [ ! -s $C ] || tok=$(systemd-creds decrypt --name=forgejo-read $C - 2>/dev/null) || tok=""
# the token goes to git in its environment (GIT_CONFIG_*), never on an argv or in a file of the mirror
gitr() { GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: token $tok" GIT_TERMINAL_PROMPT=0 git "$@"; }
mirror() { # dir owner/name : root's bare copy of a Forgejo repository, refs as on Forgejo
  [ -d "$1" ] || git init -q --bare "$1"
  gitr -C "$1" fetch -q --prune ${3:-} "$FJ/$2.git" '+refs/heads/*:refs/heads/*'
}
stuck() { # message : said in the journal every tick, pushed to the owner once per distinct message (state $ST/stuck)
  echo "autodeploy: $1"; status stuck "$1"; [ "$(cat $ST/stuck 2>/dev/null || true)" = "$1" ] || { notify "Paranoia: deploys are stuck" "$1" 4; printf '%s' "$1" > $ST/stuck; }; exit 1
}
[ -n "$tok" ] || stuck "no read credential (forgejo-read): run ops/autodeploy-cred.sh once. Nothing done."
# the token goes only to Forgejo itself: whoever listens on its address must be Forgejo's own process
case $FJ in http://127.0.0.1:*) p=${FJ##*:}; grep -q '"forgejo"' < <(ss -Hltnp "sport = :$p") || stuck "127.0.0.1:$p is not Forgejo's listener (Forgejo down?): the token is not sent. Nothing done.";; esac
mirror $MAO "$REPO" --no-tags
# on Forgejo the version is counted from main (ops/version.sh): no tag of the repository has a say in it, one fetched by an earlier update neither
git -C $MAO for-each-ref --format='delete %(refname)' refs/tags | git -C $MAO update-ref --stdin
tip=$(git -C $MAO rev-parse refs/heads/main)
dep=$(head -c 40 /var/lib/paranoia/deployed.ao_app 2>/dev/null || true)   # root's own record (ops/deploy.sh), not the app's REVISION
[ "$tip" != "$dep" ] || { rm -f $ST/hold; echo "autodeploy: main $tip is deployed"; [ -z "$NOW" ] || status nothing "main ${tip:0:7} already runs; nothing to deploy." "$tip"; exit 0; }   # a hand deploy of main's own tip holds nothing
if [ "$tip" = "$(cat $ST/failed 2>/dev/null || true)" ]; then   # a failed tip: the timer waits for the next merge; the owner may retry it, once per 10 minutes
  [ -n "$NOW" ] || { echo "autodeploy: main $tip failed before; waiting for the next merge"; exit 0; }
  [ -z "$(find $ST/failed -mmin -10)" ] || { status waiting "main ${tip:0:7} failed less than 10 minutes ago; try again later." "$tip"; exit 0; }
fi
# a deploy by hand (ops/deploy.sh outside this timer writes $ST/hold = its revision; a rollback, say) stands until main moves: the first tick that sees it records main's tip
[ -z "$NOW" ] || rm -f $ST/hold $ST/hold.told   # the owner's request passes a hold
if [ -s $ST/hold ]; then read -r hrev htip < $ST/hold || true
  if [ "$hrev" = "$dep" ] && { [ -z "${htip:-}" ] || [ "$htip" = "$tip" ]; }; then
    [ -n "${htip:-}" ] || printf '%s %s\n' "$hrev" "$tip" > $ST/hold
    [ $ST/hold.told -nt $ST/hold ] || { notify "Paranoia: deploys held" "${dep:0:7} was deployed by hand; main ${tip:0:7} is not deployed until the next merge." 3; touch $ST/hold.told; }   # once per hold
    echo "autodeploy: ${dep:0:7} was deployed by hand; held until main moves past ${tip:0:7}"; exit 0
  fi
  rm -f $ST/hold $ST/hold.told
fi
live=$(sudo -u ao_app psql -d agent_orchestrator -tAc "$LIVE_SQL")
[ "$live" = 0 ] || later "$live run(s) live: main $tip waits" "$live agent run(s) or confirmed call(s) are live (the deputy-owner's own run counts)." "$tip"
# the memory service at the tip's pin
hpin=$(git -C $MAO show "$tip:ops/pins.txt" | sed -n 's/^HMS_COMMIT=//p')
if [ -n "$hpin" ]; then
  gitr ls-remote "$FJ/$HREPO.git" >/dev/null 2>&1 && mirror $MHMS "$HREPO"
  git -C $MHMS cat-file -e "$hpin^{commit}" 2>/dev/null || stuck "hms $hpin (the pin of main ${tip:0:7}) is not in $MHMS: seed it (git clone --mirror) or create $HREPO on Forgejo. Nothing done."
fi
ver=$(GIT_DIR=$MAO bash "$(dirname "$0")/version.sh" "$tip")   # root-ok: root's own mirror under /var/lib/paranoia, not the CI tree. The deployed release's own version.sh (beside this script): no code of the tip runs before its release is built
id ao_ci >/dev/null 2>&1 || stuck "no CI user (ao_ci): the release's harness trees are proven by the box's CI (ops/release-build.sh --prove). Nothing done."
t=$(mktemp -d /var/tmp/paranoia-release.XXXXXX); started=1   # on disk: the release (binaries, ~400 MB of trees, its tarball) does not fit a tmpfs /tmp well
status running "Releasing main ${tip:0:7} ($ver), its harness trees proven by the box's CI, then deploying." "$tip" "$ver"
echo "autodeploy: main $tip (version $ver) differs from the deployed ${dep:-none}: release (harness trees proven, at most ${RELEASE_MAX:-45m}), then deploy"
# the product's release of the tip: built from root's mirrors (GIT_DIR, refs/heads/main), with root's Go and caches (BUILD_HOME=$B, as ops/build.sh's own default), its trees proven
# by the CI user holding its own CI lock (flock -o: the containers the proof starts do not inherit it; it waits 5 min for a CI run, then the proof fails: nothing deployed). flock prints nothing: stdout is PROOFS.json, which brings the
# stack's parts up on the tip's inputs first (PROVE_STACK_UP, ci/harness-proof/prove-release.sh)
prover="sudo -n -u ao_ci -H flock -o -w 300 /srv/ao_ci/ci.lock env PROVE_STACK_UP=1"   # root-ok: the CI user's lock is opened by the CI user (flock runs as ao_ci)
out=$(GIT_DIR=$MAO MAIN_REF=refs/heads/main HMS_REPO=$MHMS BUILD_HOME=$B HARNESS_PROVER=$prover timeout -k 1m "${RELEASE_MAX:-45m}" bash "$(dirname "$0")/release-build.sh" --prove "$t" "$tip" 2>&1 \
  && { cat "$t/paranoia-$tip.meta" "$t/release-recv.sh" "$t/paranoia-$tip.tar"; } | bash -s 2>&1) || {   # root-ok: the tip from root's own mirror; release-recv checks the sha and every file of bin/ and harness-trees/
  echo "$out"; echo "$tip" > $ST/failed; status failed "The release of main ${tip:0:7} ($ver) did not build or its harness proof failed; nothing was deployed, the current harness trees stay." "$tip" "$ver"; notify "Paranoia: release of $ver failed" "The release of main ${tip:0:7} ($ver) did not build or its harness proof failed; nothing was deployed. journalctl -u paranoia-autodeploy" 4; exit 1; }
echo "$out"; rm -f $ST/stuck; rm -rf -- "$t"; t=
deploy_built
