#!/usr/bin/env bash
# ops-backend, v3 M3 §4.6 (PR 2): the harness trees a release carries and their proof, without root, a box, a VM or the network. On a copy of the tree whose ops/pins.txt names two small
# local stand-in downloads (file://, their hashes computed here) in place of Pi's and the Claude CLI's:
#   1. ops/harness-stage.sh --release stages fake, pi and claude with every mode 0755 or 0644, whatever the umask (022 and 077): the same pins give the same tree hashes, staged twice
#   2. ci/gates/harness-proof-matches.sh: a proof of exactly the tree passes; one mode bit changed fails; a proof that did not pass, a proof of a tree the release does not carry,
#      and a harness that must be proven but has no proof all fail; "none" lets unproven trees ship
#   3. prebuilt_ok (ops/release-recv.sh) holds harness-trees/ to harness-trees/SHA256SUMS: a changed file, a file not listed and a link are refused; a release without trees is as before
#   4. ops/deploy.sh: a release with harness-trees/ installs each tree with `ao harness install --proof ... --current`; one without (a source release, ops/release.sh) keeps the seed's
#      harness/fake and CONTRACT_OK. The box's own deploy (ops/autodeploy.sh) is the product's release: ops/release-build.sh --prove on root's mirrors, bounded by timeout, no source
#      release; ops/release-build.sh reads the memory service without the commit's GIT_DIR
#   5. ops/release-build.sh refuses a build that no agent could run unless told otherwise
#   6. ops/release-build.sh and ops/public-copy.sh from a plain clone of the published repository (one commit, origin/main only, a stub build that copies bin/ao, the stand-in downloads above):
#      main is found (forgejo, else origin), none is a refusal naming MAIN_REF; with none of --prove, --unproven and --source the commit's harness/PROOFS.json is used and every tree is held to it
#      (a changed byte or a missing proof fails, no file refuses naming the three ways); public-copy refuses another commit, a release that is not KIND=main or unproven, and a directory that is not empty
# The real install of a proven release is proven on a fresh VM (the acceptance journeys, ci/acceptance/README.md); recording with a proof is pkg/seed TestInstallHarnessWithAReleaseProof.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
T=$(mktemp -d); trap 'chmod -R u+w "$T" 2>/dev/null; rm -rf "$T"' EXIT
AO=$PWD/bin/ao; [ -x "$AO" ] || { fail "bin/ao is not built"; finish; }
fn() { awk -v f="$1() {" 'index($0, f) == 1 { print; if (/}$/) exit; on = 1; next } on { print } on && /^}/ { exit }' "$2"; }
eval "$(fn prebuilt_ok ops/release-recv.sh)"

echo "== 1. ops/harness-stage.sh --release: normalised modes, the same hashes twice"
C=$T/copy; mkdir -p $C/bin $T/dl $T/src/pi $T/src/package
cp -R ops harness seed $C/; printf '#!/bin/sh\n' > $C/bin/sockfwd; chmod 0700 $C/bin/sockfwd
printf '#!/bin/sh\necho pi\n' > $T/src/pi/pi; chmod 0700 $T/src/pi/pi; printf 'theme\n' > $T/src/pi/theme.json; chmod 0600 $T/src/pi/theme.json
printf '#!/bin/sh\necho claude\n' > $T/src/package/claude; printf 'licence\n' > $T/src/package/LICENSE.md; printf '{}\n' > $T/src/package/package.json
tar -czf $T/pi.tgz -C $T/src pi; tar -czf $T/cc.tgz -C $T/src package
sed -i -e "s#^PI_URL=.*#PI_URL=file://$T/pi.tgz#" -e "s#^PI_SHA256=.*#PI_SHA256=$(sha256sum $T/pi.tgz | cut -d' ' -f1)#" \
  -e "s#^CC_URL=.*#CC_URL=file://$T/cc.tgz#" -e "s#^CC_SHA512_B64=.*#CC_SHA512_B64=$(openssl dgst -sha512 -binary $T/cc.tgz | base64 -w0)#" $C/ops/pins.txt
. $C/ops/pins.txt
(umask 022; bash $C/ops/harness-stage.sh $T/s1 --release >/dev/null 2>&1) && (umask 077; bash $C/ops/harness-stage.sh $T/s2 --release >/dev/null 2>&1) && pass "staged twice (umask 022, then 077)" || fail "harness-stage failed: $(bash $C/ops/harness-stage.sh $T/s3 --release 2>&1 | tail -n 3)"
trees="fake/1 pi/$PI_VERSION claude/$CC_VERSION"
for d in $trees; do [ -f $T/s1/$d/manifest.json ] && [ -x $T/s1/$d/run ] || fail "$d has no manifest.json or run"; done; pass "fake, pi and claude each have run and manifest.json"
jq -e '.name=="fake" and .version=="1" and .auth==["none"]' $T/s1/fake/1/manifest.json >/dev/null && pass "the fake's manifest names the none sign-in kind only (32f81475: the placeholder provider's)" || fail "fake manifest: $(cat $T/s1/fake/1/manifest.json)"
modes=$(find $T/s1 $T/s2 -type f -printf '%m\n' | sort -u | tr '\n' ' '); [ "$modes" = "644 755 " ] && pass "every file is 0644 or 0755 under both umasks" || fail "modes: $modes"
[ "$(stat -c %a $T/s2/pi/$PI_VERSION/pi/pi)" = 755 ] && [ "$(stat -c %a $T/s2/pi/$PI_VERSION/pi/theme.json)" = 644 ] && pass "a 0700 binary and a 0600 file of the download come out 0755 and 0644" || fail "download modes not normalised"
[ ! -e $T/s1/dl ] && pass "no download directory is left in the trees" || fail "dl left in the trees"
same=1; for d in $trees; do [ "$("$AO" harness hash $T/s1/$d)" = "$("$AO" harness hash $T/s2/$d)" ] || { same=0; fail "$d: another hash when staged again"; }; done
[ $same = 1 ] && pass "the same pins give the same tree hashes, staged twice under two umasks"

echo "== 2. ci/gates/harness-proof-matches.sh"
G=ci/gates/harness-proof-matches.sh; D=$T/s1
proofs() { for d in $trees; do jq -nc --arg n "${d%/*}" --arg v "${d#*/}" --arg t "$("$AO" harness hash $D/$d)" '{name:$n, version:$v, tree_sha256:$t, suite:"x", result:"ALL PASS"}'; done | jq -s . > $D/PROOFS.json; }
proofs; out=$(bash $G $D "$AO" 2>&1) && pass "every tree proven: ok ($out)" || fail "proven trees refused: $out"
chmod 0775 $D/fake/1/run; out=$(bash $G $D "$AO" 2>&1); [ $? != 0 ] && grep -q 'fake 1: the proof is of tree' <<<"$out" && pass "one mode bit changed: FAILED, naming both hashes" || fail "a changed mode bit passed: $out"
chmod 0755 $D/fake/1/run; jq '.[0].result="1 FAILED"' $D/PROOFS.json > $T/p && mv $T/p $D/PROOFS.json
out=$(bash $G $D "$AO" fake 2>&1); [ $? != 0 ] && grep -q "says '1 FAILED'" <<<"$out" && pass "a proof that did not pass: FAILED" || fail "a failed proof passed: $out"
proofs; jq '. + [{name:"ghost", version:"9", tree_sha256:"x", result:"ALL PASS"}]' $D/PROOFS.json > $T/p && mv $T/p $D/PROOFS.json
out=$(bash $G $D "$AO" 2>&1); [ $? != 0 ] && grep -q 'ghost 9, which this release does not carry' <<<"$out" && pass "a proof of a tree the release does not carry: FAILED" || fail "a stray proof passed: $out"
jq '[.[] | select(.name=="fake")]' $D/PROOFS.json > $T/p && mv $T/p $D/PROOFS.json
out=$(bash $G $D "$AO" all 2>&1); [ $? != 0 ] && grep -q 'claude/' <<<"$out" && pass "all must be proven and claude has no proof: FAILED" || fail "unproven claude passed 'all': $out"
out=$(bash $G $D "$AO" fake 2>&1) && pass "only fake must be proven, pi and claude ship unproven: ok" || fail "fake-only refused: $out"
echo '[]' > $D/PROOFS.json; out=$(bash $G $D "$AO" none 2>&1) && pass "a release without --prove (none, PROOFS.json []): ok" || fail "none refused: $out"
out=$(bash $G $D "$AO" fake 2>&1); [ $? != 0 ] && pass "... and fake required with no proof: FAILED" || fail "no proof passed: $out"
out=$(bash $G 2>&1) && pass "the gate's own self-proof (ci/checks.sh): $out" || fail "self-proof: $out"

echo "== 3. prebuilt_ok holds harness-trees/ to its SHA256SUMS"
P=$T/rel; mkdir -p $P/bin; echo abc > $P/REVISION; printf 'one\n' > $P/bin/ao; (cd $P/bin && sha256sum ao > SHA256SUMS)
out=$(prebuilt_ok $P abc) && pass "a prebuilt release without harness trees: as before ($out)" || fail "no trees refused: $out"
cp -a $T/s2 $P/harness-trees; echo '[]' > $P/harness-trees/PROOFS.json
hsums() { (cd $P/harness-trees && find . -type f ! -name SHA256SUMS -printf '%P\n' | LC_ALL=C sort | xargs -d '\n' sha256sum > SHA256SUMS); }
hsums; out=$(prebuilt_ok $P abc) && grep -q 'harness-trees/,.*files match' <<<"$out" && pass "matching harness-trees/ passes" || fail "matching trees refused: $out"
echo evil >> $P/harness-trees/fake/1/run; out=$(prebuilt_ok $P abc); [ $? != 0 ] && grep -q 'harness-trees/ is not what' <<<"$out" && pass "a changed file is refused" || fail "changed tree file passed: $out"
hsums; echo x > $P/harness-trees/fake/1/extra; out=$(prebuilt_ok $P abc); [ $? != 0 ] && grep -q 'fake/1/extra is not in SHA256SUMS' <<<"$out" && pass "a file the list does not name is refused" || fail "extra tree file passed: $out"
rm $P/harness-trees/fake/1/extra; ln -s /etc/passwd $P/harness-trees/fake/1/link; out=$(prebuilt_ok $P abc); [ $? != 0 ] && grep -q 'link is not a file' <<<"$out" && pass "a link is refused" || fail "link passed: $out"
rm $P/harness-trees/fake/1/link; rm $P/harness-trees/SHA256SUMS; out=$(prebuilt_ok $P abc); [ $? != 0 ] && grep -q 'SHA256SUMS is missing' <<<"$out" && pass "trees without their SHA256SUMS are refused" || fail "no SHA256SUMS passed: $out"

echo "== 4. ops/deploy.sh: trees with --proof, else the seed's fake as before"
sw=$(sed -n '/^# ---------- the swap/,/^# the scripts the app runs/p' ops/deploy.sh)
grep -q 'if \[ -f "$R/harness-trees/PROOFS.json" \]' <<<"$sw" && grep -q 'aorun harness install $APP_HOME/harness/$n/$v --proof "$R/harness-trees/PROOFS.json" --current' <<<"$sw" && pass "a release with harness-trees/ installs every tree with its proof, made current" || fail "deploy does not install the trees with --proof"
grep -q 'rsync -a --delete "$d/" $APP_HOME/harness/$n/$v/' <<<"$sw" && pass "each tree is copied with its modes kept (rsync -a)" || fail "the tree copy does not keep modes"
grep -q 'rm -f $APP_HOME/harness/fake/run $APP_HOME/harness/fake/manifest.json' <<<"$sw" && pass "the seed's old harness/fake files go when the trees come" || fail "the stale harness/fake files stay"
[ "$(grep -c -- '--contract-ok' <<<"$sw")" = 1 ] && grep -q 'aorun seed --seed-dir $R/seed --harness-dir $APP_HOME/harness/fake --never-hosts-file $NEVER ${CONTRACT_OK:+--contract-ok}' <<<"$sw" && pass "CONTRACT_OK is used once, for the release without trees (the seed's harness/fake, as before)" || fail "CONTRACT_OK use changed"
ad=$(grep -v '^ *#' ops/autodeploy.sh)
grep -q 'GIT_DIR=$MAO MAIN_REF=refs/heads/main HMS_REPO=$MHMS BUILD_HOME=$B HARNESS_PROVER=$prover timeout -k 1m "${RELEASE_MAX:-45m}" bash "$(dirname "$0")/release-build.sh" --prove "$t" "$tip"' <<<"$ad" \
  && ! grep -q 'archive --format' <<<"$ad" && ! grep -q 'CONTRACT_OK' <<<"$ad" && pass "the box's deploy (ops/autodeploy.sh): the product's release with every tree proven, bounded, no source release" || fail "autodeploy does not release with ops/release-build.sh --prove"
grep -q 'cat "$t/paranoia-$tip.meta" "$t/release-recv.sh" "$t/paranoia-$tip.tar"; } | bash -s' <<<"$ad" && pass "... received by the tip's ops/release-recv.sh, as a product target does" || fail "autodeploy does not receive the release-build output"
grep -q 'prover="sudo -n -u ao_ci -H flock -o -w 300 /srv/ao_ci/ci.lock env PROVE_STACK_UP=1"' <<<"$ad" && grep -q 'if \[ "${PROVE_STACK_UP:-}" = 1 \]' ci/harness-proof/prove-release.sh \
  && pass "... proven by the CI user under its own lock, which brings the stack up on the release's inputs (prove-release.sh PROVE_STACK_UP)" || fail "the box's proof does not hold the CI lock or bring the stack up"
[ "$(grep -c 'env -u GIT_DIR git -C "$repo"' ops/release-build.sh)" = 2 ] && pass "ops/release-build.sh reads the memory service's repository without GIT_DIR (root's mirrors)" || fail "release-build reads hms through GIT_DIR"
echo "== 5. ops/release-build.sh will not make a release that no agent can run, unless it is told to"
out=$(MAIN_REF=HEAD bash ops/release-build.sh "$T/rb" 2>&1); rc=$?
[ $rc = 2 ] && grep -q -- '--prove' <<<"$out" && grep -q -- '--unproven' <<<"$out" && grep -q -- '--source' <<<"$out" && [ ! -e "$T/rb" ] && pass "a prebuilt release with neither flag and no shipped proofs: refused (exit 2), naming the three ways, nothing made" || fail "release-build without --prove or --unproven: rc=$rc: $out"
out=$(bash ops/release-build.sh --unproven "$T/rb" no-such-commit 2>&1); rc=$?
[ $rc != 0 ] && ! grep -q -- 'would carry no proof' <<<"$out" && pass "--unproven is accepted (it goes on, and stops only at the commit that does not exist)" || fail "--unproven refused: rc=$rc: $out"
out=$(bash ops/release-build.sh --unproven --prove "$T/rb" 2>&1); rc=$?
[ $rc = 2 ] && grep -q 'not both' <<<"$out" && pass "--unproven with --prove: refused (exit 2)" || fail "--unproven with --prove: rc=$rc: $out"
out=$(bash ops/release-build.sh --source "$T/rb" no-such-commit 2>&1); rc=$?
! grep -q -- '--unproven' <<<"$out" && pass "a --source release (it carries no trees) needs neither flag" || fail "--source asked for a proof flag: $out"

echo "== 6. ops/release-build.sh and ops/public-copy.sh from a plain clone (one commit, origin/main only)"
P=$T/pub; mkdir -p $P/ci/gates $P/bin; cp -R $C/ops $C/harness $C/seed $P/; cp VERSION $P/; cp ci/gates/harness-proof-matches.sh ci/gates/private-values.sh ci/gates/secrets.sh ci/gates/secrets.toml $P/ci/gates/
sed -i -e '/^HMS_COMMIT=/d' -e 's/^GO_VERSION=.*/GO_VERSION=0.0/' $P/ops/pins.txt
printf '#!/usr/bin/env bash\nT=$(cd "$1" && pwd); mkdir -p "$T/bin"; cp "$AO_STUB" "$T/bin/ao"; printf "#!/bin/sh\\n" > "$T/bin/sockfwd"; chmod 0755 "$T/bin/ao" "$T/bin/sockfwd"\n' "$AO" > $P/ops/build.sh   # the stub build
GC=(git -c user.name=t -c user.email=t@example.org -c commit.gpgsign=false)
"${GC[@]}" init -q -b main $P && git -C $P add -A && "${GC[@]}" -C $P commit -qm one && git clone -q $P $T/K && R1=$(git -C $T/K rev-parse HEAD) || fail "could not make the one-commit clone"
unset MAIN_REF
rb() { local k=$1; shift; (cd $k && env -u GIT_DIR -u HMS_REPO AO_STUB=$AO BUILD_HOME=$T/bh bash ops/release-build.sh "$@" 2>&1); }
pc() { local k=$1; shift; (cd $k && env -u GIT_DIR bash ops/public-copy.sh "$@" 2>&1); }
out=$(rb $T/K --unproven $T/o1); rc=$?
[ $rc = 0 ] && grep -q "^RESULT release_kind=main " <<<"$out" && pass "a one-commit clone with origin/main (no forgejo ref): KIND=main" || fail "plain clone: rc=$rc: $(tail -n 4 <<<"$out")"
out=$(rb $T/K --unproven $T/o1x $R1); grep -q "^RESULT release_kind=main " <<<"$out" && pass "... also when the commit is given" || fail "plain clone with a commit: $(tail -n 3 <<<"$out")"
out=$(rb $T/K $T/o2); rc=$?
[ $rc = 2 ] && grep -q -- '--prove' <<<"$out" && grep -q -- '--unproven' <<<"$out" && grep -q -- '--source' <<<"$out" && grep -q 'harness/PROOFS.json' <<<"$out" && [ ! -e $T/o2 ] && pass "no flag and no harness/PROOFS.json: refused (exit 2), naming the three ways and the file" || fail "no flag, no file: rc=$rc: $out"
# the proofs our CI would have made, as ops/public-copy.sh finds them: of exactly the trees the first build made
mkdir $T/x1; tar -xzf $T/o1/paranoia-$R1.tar -C $T/x1 ./harness-trees; D=$T/x1/harness-trees
for d in $trees; do jq -nc --arg n "${d%/*}" --arg v "${d#*/}" --arg t "$("$AO" harness hash $D/$d)" '{name:$n, version:$v, tree_sha256:$t, suite:"x", suite_sha256:"x", result:"ALL PASS", commit:"0123456789ab", release:"2.1.99", ran_at:"2026-12-01T10:00:00Z"}'; done | jq -s . > $T/PROOFS.json
git clone -q $T/K $T/K2; mkdir $T/K2/harness 2>/dev/null; cp $T/PROOFS.json $T/K2/harness/PROOFS.json; git -C $T/K2 add -A; "${GC[@]}" -C $T/K2 commit -qm proofs; R2=$(git -C $T/K2 rev-parse HEAD); git -C $T/K2 update-ref refs/remotes/origin/main $R2
out=$(rb $T/K2 $T/o3); rc=$?
[ $rc = 0 ] && grep -q "^RESULT release_kind=main " <<<"$out" && grep -q '^RESULT harness_trees=.* proven=fake,pi,claude$' <<<"$out" && pass "shipped proofs that match: built with no flag, every tree proven" || fail "shipped proofs: rc=$rc: $(tail -n 5 <<<"$out")"
mkdir $T/w; out=$(cd $T/w && env -u GIT_DIR -u HMS_REPO AO_STUB=$AO BUILD_HOME=$T/bh bash ../K2/ops/release-build.sh ../o3r 2>&1); rc=$?
[ $rc = 0 ] && [ -f $T/o3r/paranoia-$R2.tar ] && [ -z "$(ls -A $T/w)" ] && [ -z "$(git -C $T/K2 status --short)" ] && pass "a relative <out dir> is the caller's: the release is there and nothing is left elsewhere" || fail "relative out dir: rc=$rc: $(tail -n 3 <<<"$out")"
(cd $T/w && env -u GIT_DIR GITLEAKS=/nonexistent bash ../K2/ops/public-copy.sh ../o3r/paranoia-$R2.tar pcr >/dev/null 2>&1) && [ -f $T/w/pcr/harness/PROOFS.json ] && pass "... and public-copy takes relative paths too" || fail "public-copy with relative paths"
[ "$(tar -xzOf $T/o3/paranoia-$R2.tar ./harness-trees/PROOFS.json | jq -c .)" = "$(jq -c . $T/PROOFS.json)" ] && pass "... and the release carries exactly those proofs as harness-trees/PROOFS.json" || fail "the release's PROOFS.json is not the shipped one"
git clone -q $T/K2 $T/K3; echo '# one byte more' >> $T/K3/harness/pi/run; git -C $T/K3 add -A; "${GC[@]}" -C $T/K3 commit -qm changed; git -C $T/K3 update-ref refs/remotes/origin/main HEAD
out=$(rb $T/K3 $T/o4); rc=$?
[ $rc != 0 ] && grep -q 'pi .*the proof is of tree' <<<"$out" && grep -q 'no release was made' <<<"$out" && [ ! -e $T/o4/paranoia-$(git -C $T/K3 rev-parse HEAD).tar ] && pass "one changed byte of a tree: the build FAILS in words (the proof is of another tree), no release" || fail "a changed byte passed: rc=$rc: $(tail -n 5 <<<"$out")"
git clone -q $T/K2 $T/K4; jq '[.[] | select(.name != "claude")]' $T/PROOFS.json > $T/K4/harness/PROOFS.json; git -C $T/K4 add -A; "${GC[@]}" -C $T/K4 commit -qm fewer; git -C $T/K4 update-ref refs/remotes/origin/main HEAD
out=$(rb $T/K4 $T/o5); rc=$?
[ $rc != 0 ] && grep -q 'claude/.*has no proof of exactly its bytes' <<<"$out" && pass "a missing proof (claude): the build FAILS naming the tree" || fail "a missing proof passed: rc=$rc: $(tail -n 5 <<<"$out")"
git -C $T/K update-ref -d refs/remotes/origin/main
out=$(rb $T/K --unproven $T/o6); rc=$?
[ $rc != 0 ] && grep -q 'MAIN_REF' <<<"$out" && ! grep -qi 'fatal' <<<"$out" && [ ! -e $T/o6 ] && pass "no main ref at all: refused in plain words naming MAIN_REF (no raw git error), nothing made" || fail "no main ref: rc=$rc: $out"
out=$(MAIN_REF=refs/heads/main rb $T/K --unproven $T/o6); grep -q "^RESULT release_kind=main " <<<"$out" && pass "MAIN_REF=refs/heads/main names it: KIND=main" || fail "MAIN_REF given: $(tail -n 3 <<<"$out")"
git -C $T/K update-ref refs/remotes/origin/main $R1
echo "-- ops/public-copy.sh"
rc=0; out=$(GITLEAKS=/nonexistent pc $T/K2 $T/o3/paranoia-$R2.tar $T/pcd); rc=$?
[ $rc = 0 ] && [ "$(git -C $T/K2 archive --format=tar $R2 | tar -t | grep -v '/$' | sort | md5sum)" = "$(cd $T/pcd && find . -type f -printf '%P\n' | sort | md5sum)" ] && cmp -s $T/pcd/harness/PROOFS.json $T/PROOFS.json && grep -q 'private-values ok' <<<"$out" && [ ! -e $T/pcd/.git ] && pass "public-copy: the commit's tree plus harness/PROOFS.json of the release, private-values run on the copy, no .git made" || fail "public-copy: rc=$rc: $out"
grep -q 'secrets NOT RUN' <<<"$out" && pass "... and says secrets.sh was NOT RUN where gitleaks is not there" || fail "public-copy hid that secrets did not run: $out"
GL=/usr/local/lib/paranoia/gitleaks; rm -rf $T/pcd; mkdir $T/pcd
if [ -x $GL ]; then
  out=$(GITLEAKS=$GL pc $T/K2 $T/o3/paranoia-$R2.tar $T/pcd); grep -q 'secrets ok' <<<"$out" && pass "public-copy: secrets.sh runs on the copy (no .git: a scratch git directory) and is ok" || fail "public-copy secrets: $out"
  git clone -q $T/K2 $T/K6; printf 'GITHUB_TOKEN=%s\n' "ghp_$(head -c 64 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 36)" > $T/K6/leak.env; git -C $T/K6 add -A; "${GC[@]}" -C $T/K6 commit -qm leak; git -C $T/K6 update-ref refs/remotes/origin/main HEAD; R6=$(git -C $T/K6 rev-parse HEAD)
  rb $T/K6 $T/o8 >/dev/null; rm -rf $T/pci; out=$(GITLEAKS=$GL pc $T/K6 $T/o8/paranoia-$R6.tar $T/pci); rc=$?
  [ $rc != 0 ] && grep -q 'leak.env' <<<"$out" && [ -z "$(ls -A $T/pci)" ] && pass "public-copy: a token in the tree is found, shown by file, and the directory is emptied again" || fail "planted token: rc=$rc: $out"
else skip "public-copy with gitleaks: $GL is not on this machine"; fi
out=$(pc $T/K2 $T/o3/paranoia-$R2.tar $T/pce $R1); rc=$?
[ $rc != 0 ] && grep -q 'REFUSED' <<<"$out" && grep -q "not of $R1" <<<"$out" && [ -z "$(ls -A $T/pce 2>/dev/null)" ] && pass "public-copy: a release of another commit is refused, nothing written" || fail "other commit: rc=$rc: $out"
out=$(pc $T/K $T/o1/paranoia-$R1.tar $T/pcf); rc=$?
[ $rc != 0 ] && grep -q 'REFUSED' <<<"$out" && grep -q 'no passing proof\|no proof' <<<"$out" && [ -z "$(ls -A $T/pcf 2>/dev/null)" ] && pass "public-copy: an unproven release (--unproven, PROOFS.json []) is refused, nothing written" || fail "unproven release: rc=$rc: $out"
mkdir $T/pcl; ln -s $T/pcl $T/pcln; out=$(pc $T/K2 $T/o3/paranoia-$R2.tar $T/pcln); rc=$?
[ $rc != 0 ] && grep -q "is a link" <<<"$out" && [ -z "$(ls -A $T/pcl)" ] && pass "public-copy: a link to a directory is refused (its clean-up would not reach through it)" || fail "a link: rc=$rc: $out"
mkdir $T/pcg; echo mine > $T/pcg/file; out=$(pc $T/K2 $T/o3/paranoia-$R2.tar $T/pcg); rc=$?
[ $rc != 0 ] && grep -q 'not an empty directory' <<<"$out" && [ "$(ls $T/pcg)" = file ] && pass "public-copy: a directory that is not empty is refused, untouched" || fail "non-empty dir: rc=$rc: $out"
git -C $T/K2 checkout -q -b side && "${GC[@]}" -C $T/K2 commit -q --allow-empty -m side; R3=$(git -C $T/K2 rev-parse HEAD); rb $T/K2 $T/o7 $R3 >/dev/null
out=$(pc $T/K2 $T/o7/paranoia-$R3.tar $T/pch $R3); rc=$?
[ $rc != 0 ] && grep -q 'KIND=branch, not main' <<<"$out" && pass "public-copy: a release that is not KIND=main is refused" || fail "KIND=branch release: rc=$rc: $out"
finish
