#!/usr/bin/env bash
# M0.5 acceptance: ci/stack up|down|check under ao_ci (this item is the test of the stack's owner; it runs alone, see ci/run-all); images by digest; Postgres on a Unix socket bind mount; Playwright under podman; tmpfs; nightly timer.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
[ "$(id -un)" = ao_ci ] && pass "running as ao_ci" || fail "not ao_ci"
expect_ok "services down" ci/stack down
expect_ok "services up (pg, playwright, net, images, squid, fake, mcp)" ci/stack up
out=$(ci/stack check); echo "$out" | sed 's/^/      /'
[ "$(echo "$out" | grep -c 'FAIL')" = 0 ] && [ "$(echo "$out" | grep -c '^OK')" -ge 2 ] && pass "health: every service OK ($(echo "$out" | grep -c '^OK'))" || fail "health"
case "$IMG_PG$PW_IMAGE_REF" in *@sha256:*@sha256:*) pass "images are referenced by digest in ops/pins.txt";; *) fail "image refs not by digest";; esac
got=$(podman inspect aoci-pg --format '{{.ImageName}}'); echo "      container image: $got"
case "$got" in *@sha256:3a4264520e121176619f54ff867d12774bc81e95e7b84db58d63bccdb6144b81) pass "aoci-pg runs the pinned digest";; *) fail "aoci-pg image is $got";; esac
sock=/srv/ao_ci/data/pgsock
[ -S $sock/.s.PGSQL.5432 ] && pass "Postgres Unix socket is on the bind mount $sock" || fail "no socket"
r=$(psql -h $sock -U ao_ci -d postgres -qAt -c "create table m05(x int); insert into m05 values (41); select x+1 from m05; drop table m05" 2>&1 | tail -1); [ "$r" = 42 ] && pass "SQL round trip over the socket from the host" || fail "round trip: $r"
podman kill aoci-pg >/dev/null; sleep 1; if psql -h $sock -U ao_ci -d postgres -qAt -c 'select 1' >/dev/null 2>&1; then fail "pg still answering after kill"; else pass "pg killable (kill -> socket refuses)"; fi
expect_ok "pg back after kill (up: the same container is started again)" ci/stack up pg
m=$(findmnt -no SIZE,FSTYPE /srv/ao_ci/tmpfs | xargs); echo "      tmpfs mount: $m"; [ "$m" = "256M tmpfs" ] && pass "256 MB tmpfs mount present" || fail "tmpfs"
df /srv/ao_ci/pgdata | tail -n 1 | grep -q tmpfs && fail "the shared Postgres data dir is on a tmpfs: a test run can fill it and stop the server for every worker" || pass "Postgres data dir is on disk, not on the tmpfs the disk-full tests fill on purpose"
PWJS=$(mktemp /srv/ao_ci/data/pw-m05.XXXXXX.js); trap 'rm -f "$PWJS"' EXIT
cat > "$PWJS" <<'JS'
const {chromium}=require('/w/node_modules/playwright-core');
(async()=>{const b=await chromium.launch({channel:'chromium',args:['--no-sandbox']});
const p=await b.newPage({viewport:{width:375,height:600}});await p.setContent('<title>m05</title><h1>hello</h1>');
await p.screenshot({path:'/o/shot.png'});console.log('title='+await p.title()+' h1='+await p.textContent('h1'));await b.close()})().catch(e=>{console.log('ERR '+e.message);process.exit(1)})
JS
mkdir -p /srv/ao_ci/data/pwout; rm -f /srv/ao_ci/data/pwout/shot.png
r=$(podman run --rm --network none --userns keep-id -v /srv/ao_ci/tools/pw:/w:ro -v "$PWJS":/t.js:ro -v /srv/ao_ci/data/pwout:/o:rw -e HOME=/tmp "$PW_IMAGE_REF" node /t.js 2>&1 | tail -n 1)
echo "      $r"; [ "$r" = "title=m05 h1=hello" ] && [ -s /srv/ao_ci/data/pwout/shot.png ] && pass "Playwright (podman, pinned image + pinned playwright-core) renders and screenshots, no network" || fail "playwright"
# images are rebuilt from pinned inputs: base digest + Debian snapshot date; the package lists are committed and compared
for im in env browser; do
  grep -q 'ARG DEB_SNAPSHOT=20261027T000000Z' ci/images/$im.Containerfile && grep -q 'snapshot.debian.org/archive/debian/${DEB_SNAPSHOT}' ci/images/$im.Containerfile && pass "$im image: apt reads the Debian snapshot 20261027T000000Z" || fail "$im image: apt not pinned to a snapshot"
  grep -q '^FROM .*@sha256:' ci/images/$im.Containerfile && pass "$im image: base image by digest" || fail "$im image: base by tag"
  ci/images/manifest.sh localhost/aoci-$im:1 > "$PWJS.$im" 2>/dev/null
  if diff -u ci/images/$im.packages "$PWJS.$im" > "$PWJS.diff"; then pass "$im image: $(wc -l < ci/images/$im.packages) packages, identical to the committed list"; else fail "$im image differs from ci/images/$im.packages"; head -n 12 "$PWJS.diff" | sed 's/^/      /'; fi
  rm -f "$PWJS.$im" "$PWJS.diff"
done
command -v docker >/dev/null && echo "      note: docker exists on the box; this stack uses podman only"
grep -q 'ExecStart=/srv/ao_ci/src/ci/run-all' < <(systemctl --user cat ao-ci.service 2>/dev/null) && pass "ao-ci.service runs ci/run-all" || fail "service unit"
[ -x ci/run-all ] && pass "ci/run-all exists and is executable" || fail "run-all"
# the proofs of the CI rig itself (lock, chain, false green, leaks, the stack's owner and health), merged here from the harness item: they test CI, not the product (nightly)
ci/harness-proof/stage.sh >/dev/null 2>&1; ci/stack need 2>&1 | tail -n 3
for p in P0-shared P0b-wallllm P0c-ci-lock P0c2-lock-guards P0c3-chain P0d-false-green P0e-no-leak P0f-stack-owner P0g-stack-health; do
  echo "== $p"; if ci/harness-proof/$p.sh 2>&1 | tee /srv/ao_ci/data/out-rig-$p.log | grep -E '^(PASS|FAIL|ITEM)|^   \[' | sed 's/^/   /' | tail -n 40; [ "${PIPESTATUS[0]}" = 0 ]; then pass "$p"; else fail "$p"; fi
done
finish
