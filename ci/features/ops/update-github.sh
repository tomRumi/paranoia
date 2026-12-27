#!/usr/bin/env bash
# ops-backend, PAR-219: an install from GitHub is updated by one press. The real ops/autodeploy.sh (with ops/autodeploy-github.sh), ops/release-build.sh, ops/release-recv.sh,
# ops/version.sh and ops/deploy.sh on a real Postgres, on the stand-in box of lib/update-rig.sh. Stood in: GitHub (a local repository per owner/name, and curl answers its release
# list), the Go build (a few lines in place of ops/build.sh), the box's paths (rewritten in the published copy of the scripts).
# Run: testdb bash ci/features/ops/update-github.sh
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/features/ops/lib/update-rig.sh
umask 022
ok() { if eval "$2"; then pass "$1"; else fail "$1"; show "${3:-20}"; fi; }
export GIT_CONFIG_GLOBAL=$T/gitconfig GIT_CONFIG_SYSTEM=/dev/null
git config --global user.name t; git config --global user.email t@example.invalid; git config --global init.defaultBranch main
export AO_GITHUB_API=http://github.invalid AO_GITHUB_WEB=$T/web GH=$T/gh
SRC=$T/src URL=https://github.com/o/paranoia
mkdir -p $T/web/o $GH
# fresh : the public copy starts again, without releases
fresh() { rm -rf $SRC $T/web/o/paranoia.git; git init -q $SRC; git init -q --bare $T/web/o/paranoia.git; }
fresh
git init -q $T/hms; : > $T/hms/go.mod; git -C $T/hms add -A; git -C $T/hms commit -qm hms; git clone -q --bare $T/hms $T/web/o/harness-memory.git
HMS=$(git -C $T/hms rev-parse HEAD)

# publish <X.Y.Z> [healthy|unhealthy|broken] [migration] [hms pin] : one commit of the public copy, tagged and listed as GitHub's newest release
publish() {
  local v=$1 health=${2:-healthy} mig=${3:-none} pin=${4:-$HMS} R
  mkrel pub 0 $([ $health = unhealthy ] && echo unhealthy || echo healthy) nohms $mig; R=$T/rel-pub
  find $SRC -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
  cp -a $R/ops $R/migrations $R/seed $SRC/; mkdir -p $SRC/harness/fake; echo '[]' > $SRC/harness/PROOFS.json; echo fake > $SRC/harness/fake/adapter
  echo "${v%.*}" > $SRC/VERSION; sed -i "s/^HMS_COMMIT=.*/HMS_COMMIT=$pin/" $SRC/ops/pins.txt
  # the program the stand-in build makes: mkrel's, its revision filled in there, its migrations beside it
  sed "s/^# rev=.*/# rev=@REV@/; s#$R/migrations#\$(dirname \"\$(realpath \"\$0\")\")/../migrations#" $R/bin/ao > $SRC/ops/ao.in
  cat > $SRC/ops/build.sh <<'EOF'
set -e; cd "$1"
[ ! -f ops/BROKEN ] || { echo "release-build: the compiler failed"; exit 1; }
mkdir -p bin; sed "s/@REV@/$(cat REVISION)/" ops/ao.in > bin/ao
printf '#!/bin/sh\n' > bin/ao-broker; printf '#!/bin/sh\n' > bin/sockfwd; [ ! -d hms-src ] || printf '#!/bin/sh\n# hms %s\n' "$(cat REVISION)" > bin/hms; chmod +x bin/*
EOF
  [ $health != broken ] || : > $SRC/ops/BROKEN
  # the box's own places
  sed -i 's#/var/lib/paranoia#$RIG/state#g; s#/srv/ao_app#$RIG/app#g; s#/run/paranoia#$RIG/run#g; s#/etc/credstore.encrypted#$RIG/cred#g; s#/var/tmp/#$RIG/tmp/#g; s#/usr/local/lib/paranoia\([^-/]\|$\)#$RIG/releases\1#g; s#-d agent_orchestrator#-d "$RIG_DB"#' \
    $SRC/ops/autodeploy.sh $SRC/ops/autodeploy-github.sh $SRC/ops/deploy.sh $SRC/ops/release-recv.sh
  sed -i 's#! -user root#! -user "$(id -un)"#' $SRC/ops/release-recv.sh
  git -C $SRC add -A -f; git -C $SRC commit -qm "release $v $health $mig"; git -C $SRC tag "v$v"
  git -C $SRC push -q --force $T/web/o/paranoia.git main "v$v"
  listed "v$v"
}
listed() { echo 200 > $GH/status; : > $GH/headers; jq -n --arg t "$1" '{tag_name:$t, body:"notes"}' > $GH/latest; }
commit_of() { git -C $SRC rev-parse "v$1^{commit}"; }

# box <name> <X.Y.Z> : a new box on which that release is installed, built from a clone of the public copy as docs/install.md says
box() {
  rig_new "$1"; mkdir -p $RIG/cred $RIG/tmp $RIG/releases/go   # a box has its Go there; without one ops/release-build.sh links the real one of a CI box in
  mv $RIG/path/curl $RIG/path/curl.health
  cat > $RIG/path/curl <<'EOF'
#!/usr/bin/env bash
[[ " $* " == *" $AO_GITHUB_API/"* ]] || exec "$(dirname "$0")/curl.health" "$@"
echo "$*" >> $GH/calls
while [ $# -gt 0 ]; do case $1 in -D) cp $GH/headers "$2"; shift;; -o) cp $GH/latest "$2"; shift;; esac; shift; done
s=$(cat $GH/status); printf '%s' "$s"; [ "$s" != 000 ]
EOF
  chmod +x $RIG/path/curl
  mkstub $RIG/path/df '[ -z "${RIG_DF:-}" ] || { printf "h\nx 1 1 %s 1%% /\n" "$RIG_DF"; exit 0; }; exec /usr/bin/df "$@"'
  echo AO_PROFILE=product > $RIG/etc/instance.env; echo the-key > $RIG/etc/key
  local out=$T/first-${RIG##*/} clone=$T/clone-${RIG##*/} c; c=$(commit_of $2)
  git clone -q $T/web/o/paranoia.git $clone; git -C $clone remote set-url origin $URL.git
  OUT=$(cd $clone && git checkout -q v$2 && HMS_REPO=$([ -n "${RIG_MEMORY:-}" ] && echo $T/hms) MAIN_REF=refs/remotes/origin/main BUILD_HOME=$T/bh ops/release-build.sh $out $c 2>&1 \
    && { cat $out/paranoia-$c.meta $out/release-recv.sh $out/paranoia-$c.tar; } | bash -s 2>&1 \
    && AO_DEPLOY_TEST_LOCKDIR=$RIG/lock bash $RIG/releases/$c/ops/deploy.sh 2>&1) || { fail "$1: the first install of $2"; show 40; finish; }
  sleep_real
}
sleep_real() { /bin/sleep 1.1; }   # two backups in one second would refuse the second
dep() { cat $RIG/state/deployed.ao_app; }
# ask <X.Y.Z> [commit] : the request the page writes; run [now] : the script of the release that runs, as its unit starts it
ask() { echo "2026-01-01T00:00:00Z boss release v$1 ${2:-$(commit_of $1)}" > $RIG/app/run/deploy/request; }
run() { sleep_real; RC=0; OUT=$(PARANOIA_DEPLOY_NOW=${1-1} bash $RIG/releases/$(dep)/ops/autodeploy.sh 2>&1) || RC=$?; }
press() { ask "$@"; run; }
text() { status_field text; }
state() { status_field state; }
kept() { echo "$(rig_data)"; cat $RIG/etc/key $RIG/etc/instance.env; }
runs() { [ "$(curl -s x | jq -r .revision)" = "$(commit_of $1)" ] && [ "$(curl -s x | jq -r .ok)" = true ] && [ "$(dep)" = "$(commit_of $1)" ]; }
calls() { cat $GH/calls 2>/dev/null | wc -l; }
received() { ls $RIG/releases | wc -l; }
# same <name> <words> : nothing was installed and the page says why
same() { ok "$1: nothing installed, and the page says: $(text | cut -c1-150)" 'runs $was && [ "$(kept)" = "$before" ] && [ "$(received)" = "$n" ] && grep -qF -- "'"$2"'" <<<"$(text)"'; }
mark() { before=$(kept); n=$(received); }

for memory in no yes; do
  echo "== A3. release to release, twice (memory: $memory)"
  export RIG_MEMORY=; [ $memory = no ] || RIG_MEMORY=yes
  fresh; publish 9.1.0; box "a3-$memory" 9.1.0
  ok "the install says where it updates from" '[ "$(cat $RIG/app/run/deploy/updates)" = $URL ]'
  [ $memory = no ] || echo AO_MEMORY=yes >> $RIG/etc/instance.env
  for v in 9.2.0 9.3.0; do
    publish $v healthy $([ $v = 9.3.0 ] && echo additive || echo none); before=$(cat $RIG/etc/key; psql -d $RIG_DB -tAc 'select * from ao.cards order by 1; select * from ao.settings')
    press $v
    ok "$v: one press, deployed and healthy: $(text | cut -c1-120)" '[ $RC = 0 ] && runs $v && [ "$(state)" = deployed ] && grep -q "^release v$v runs on production, healthy" <<<"$(text)"' 40
    ok "$v: cards, settings and keys remain, and the next press has its source" '[ "$(cat $RIG/etc/key; psql -d $RIG_DB -tAc "select * from ao.cards order by 1; select * from ao.settings")" = "$before" ] && [ "$(cat $RIG/app/run/deploy/updates)" = $URL ] && [ "$(cat $RIG/releases/$(dep)/UPDATE_FROM)" = $URL ]'
    [ $memory = no ] || ok "$v: the memory service is the new release's" 'grep -q "hms $(dep)" $RIG/rootbin/hms'
  done
done

echo "== A2. root installs only the newest release, and only when it is what was asked"
export RIG_MEMORY=; fresh; publish 9.1.0; box a2 9.1.0; was=9.1.0
publish 9.2.0; mark
c0=$(calls); run ""
ok "a tick without the owner's request asks GitHub nothing and fetches nothing" '[ $RC = 0 ] && [ "$(calls)" = "$c0" ] && [ ! -d $RIG/state/src/github-o-paranoia.git ] && runs 9.1.0 && grep -q "only when the owner asks" <<<"$OUT"'
run; same "no request" "the request names no release"
ask 9.2.0 $(printf '%040d' 7); run; same "another commit" "you asked for v9.2.0"
press 9.0.0 $(commit_of 9.2.0); same "another tag" "you asked for v9.0.0"
press 9.1.0; same "the release that runs" "runs already"
publish 9.3.0; press 9.2.0; same "a newer release is there by now" "the newest release of $URL is now v9.3.0"
publish 9.0.5; press 9.0.5; same "an older release as the newest" "is not newer than the version that runs"
git -C $SRC checkout -q -b side; publish_side() { echo x > $SRC/side; git -C $SRC add -A; git -C $SRC commit -qm side; git -C $SRC tag v9.9.0; git -C $SRC push -q --force $T/web/o/paranoia.git v9.9.0; listed v9.9.0; }
publish_side; press 9.9.0; same "a release beside main" "is not on the main branch"
git -C $SRC checkout -q main

echo "== A4. cannot ask, cannot fetch, cannot build, no room: the version that ran runs on"
publish 9.4.0; mark
psql -d $RIG_DB -qAtc "INSERT INTO ao.runs VALUES (2,'running')"; c0=$(calls); ask 9.4.0; run; run; run
ok "a live run: the request waits, and three starts asked GitHub nothing" '[ $RC = 75 ] && [ "$(state)" = waiting ] && [ "$(calls)" = "$c0" ] && runs 9.1.0'
psql -d $RIG_DB -qAtc "DELETE FROM ao.runs WHERE id = 2"
echo 403 > $GH/status; printf 'x-ratelimit-remaining: 0\r\nx-ratelimit-reset: %s\r\n' $(($(date +%s) + 86400)) > $GH/headers
c0=$(calls); run; run
ok "GitHub's request limit: it waits, asks once, and no longer than an hour: $(text | cut -c1-100)" '[ $RC = 75 ] && [ "$(state)" = waiting ] && [ "$(calls)" = $((c0 + 1)) ] && [ "$(cat $RIG/state/autodeploy/github.until)" -le $(($(date +%s) + 3600)) ] && runs 9.1.0'
rm $RIG/state/autodeploy/github.until
echo 500 > $GH/status; : > $GH/headers
for i in 1 2 3 4; do run; done
ok "no answer: tried again each time (4 of 5)" '[ $RC = 75 ] && [ "$(state)" = waiting ] && grep -q "try 4 of 5" <<<"$(text)"'
run; same "no answer five times" "press the button again"
ok "and it is a failure" '[ $RC = 1 ] && [ "$(state)" = failed ]'
listed v9.4.0; export AO_GITHUB_WEB=$T/nowhere; press 9.4.0; export AO_GITHUB_WEB=$T/web; same "the source cannot be fetched" "its source could not be fetched"
rm -f $RIG/state/autodeploy/github.tries
export RIG_DF=1000000; press 9.4.0; unset RIG_DF; same "too little disk" "needs 3 GB free"
publish 9.5.0 broken; mark; press 9.5.0; same "the build fails" "did not build; nothing was installed"
ok "and the reason is there" 'grep -q "the compiler failed" <<<"$(text)"'
press 9.5.0; same "pressed again at once" "failed less than 10 minutes ago"
publish 9.6.0 unhealthy breaking; data=$(rig_data); press 9.6.0
ok "an unhealthy release: the previous version and its data are back: $(text | cut -c1-200)" '[ $RC = 1 ] && runs 9.1.0 && [ "$(rig_data)" = "$data" ] && [ "$(state)" = failed ] && grep -q "release v9.6.0 failed its deploy" <<<"$(text)" && grep -q "answers, healthy" <<<"$(text)"' 40
publish 9.7.0; press 9.7.0
ok "after all that, one press updates" '[ $RC = 0 ] && runs 9.7.0' 40

echo "== the memory service's source cannot be fetched at the release's pin"
gone=$(printf '%040d' 5)
fresh; publish 9.1.0; export RIG_MEMORY=yes; box mem 9.1.0; echo AO_MEMORY=yes >> $RIG/etc/instance.env; export RIG_MEMORY=
publish 9.2.0 healthy none $gone; mark; press 9.2.0; same "memory connected" "the memory service is connected, and its source"
fresh; publish 9.1.0; box nomem 9.1.0; publish 9.2.0 healthy none $gone; press 9.2.0
ok "memory not connected: updated without it, and the page says so: $(text | cut -c1-200)" '[ $RC = 0 ] && runs 9.2.0 && grep -q "Built without the memory service" <<<"$(text)"' 40

echo "== A6/A7. the version is the release's tag; an install from Forgejo counts as before"
fresh; publish 9.3.0; publish 9.4.0; v=$T/v; git clone -q $SRC $v; cp ops/version.sh $v/ops/version.sh
ok "a tagged commit is its tag" '[ "$(bash $v/ops/version.sh $(commit_of 9.4.0))" = 9.4.0 ]'
git -C $v commit -q --allow-empty -m untagged; git -C $v tag v8.0.0; OUT=$(bash $v/ops/version.sh 2>&1); RC=$?
ok "a tag that disagrees with VERSION stops the build: $OUT" '[ $RC != 0 ] && grep -q "must agree" <<<"$OUT"'
fresh; publish 9.1.0; box forgejo 9.1.0
# the same box with a read credential: its own main, from Forgejo
echo x > $RIG/cred/paranoia-forgejo-read.cred; mkstub $RIG/path/systemd-creds 'echo token'
git -C $SRC tag -f v7.0.0 >/dev/null; mkdir -p $T/fj/paranoia; git clone -q --bare $SRC $T/fj/paranoia/paranoia.git; git clone -q --bare $T/hms $T/fj/paranoia/harness-memory-service.git
mkdir -p $RIG/state/src; git clone -q --bare $SRC $RIG/state/src/agent-orchestrator.git
publish 9.2.0; git -C $SRC push -q --force $T/fj/paranoia/paranoia.git main; git -C $SRC push -q --force $T/fj/paranoia/paranoia.git "v9.2.0:refs/tags/v7.0.0"
c0=$(calls); AO_FORGEJO_URL=$T/fj run
ok "Forgejo: main is read, no tag has a say in the version (also one the mirror held), GitHub is not asked" 'grep -q "no CI user" <<<"$OUT" && [ -z "$(git -C $RIG/state/src/agent-orchestrator.git tag)" ] && [ "$(calls)" = "$c0" ]'
finish
