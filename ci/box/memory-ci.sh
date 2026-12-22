#!/usr/bin/env bash
# The CI box's memory (M7.0, D8), made by root. Run: ops/hms-sync.sh (Mac: puts the hms source at the pin on the box), then ci/box/run.sh memory-ci. Idempotent.
#  1. hms, the product's memory, BUILT by ao_ci from its source at the pin (HMS_COMMIT in ops/pins.txt, /srv/ao_ci/hms/src, put there by ops/hms-sync.sh) into /srv/ao_ci/hms/bin/hms: the binary CI
#     tests. The box installs root's own build of the same pin (ops/release.sh, ops/build.sh), never this one. Its own home (/srv/ao_ci/hms/home) and token directory (/srv/ao_ci/hms/tokens), owned by ao_ci. The
#     service itself, 127.0.0.1:18766 (ci/stack up hms), starts from these. CI never touches the box's real hms (8766).
set -euo pipefail; . $REL/ci/box/boxlib-body.sh
H=/srv/ao_ci/hms
[ "$(as ao_ci cat $H/src/COMMIT 2>/dev/null)" = "${HMS_COMMIT:?no HMS_COMMIT (ops/pins.txt)}" ] || { echo "memory-ci: the CI user's hms/src is not hms $HMS_COMMIT: run ops/hms-sync.sh on the Mac first"; exit 1; }
# Root reads its sources and hands them over; everything in the CI user's tree is written by that user (a link it planted there would aim root's write anywhere).
as ao_ci install -d -m 0755 $H $H/bin
# a build with the pinned go.sum; modules come from the proxy directly into ao_ci's module cache (the vendor/ of the product is not hms's)
sudo -u ao_ci -H env PATH=/usr/local/lib/paranoia/go/bin:/usr/bin:/bin GOPATH=/srv/ao_ci/gopath GOCACHE=/srv/ao_ci/gocache GOFLAGS= GOPROXY=direct GOSUMDB=sum.golang.org CGO_ENABLED=0 \
  bash -c "cd $H/src && go build -trimpath -o $H/bin/hms.new ./cmd/harness-memory && mv -f $H/bin/hms.new $H/bin/hms"
as ao_ci install -d -m 0700 $H/home; as ao_ci install -d -m 0750 $H/tokens
sudo -u ao_ci -H env HMS_HOME=$H/home HMS_REPO= HMS_DB= $H/bin/hms init </dev/null >/dev/null   # repeatable; no --yes: it never downloads a model
sudo -u ao_ci -H env HMS_HOME=$H/home HMS_REPO= HMS_DB= $H/bin/hms doctor | sed 's/^/   /' || true
echo "memory-ci: hms $HMS_COMMIT built in the CI user's hms/bin ($(as ao_ci bash -c "stat -c %s $H/bin/hms") bytes, sha256 $(as ao_ci sha256sum $H/bin/hms | cut -c1-16))"
echo "memory-ci: ok"
