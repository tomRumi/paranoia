# S8 tools image: headless Chromium (headless-shell build) + Playwright MCP, both pinned. No harness, no python, no secrets inside.
# @playwright/mcp 0.0.83 (npm, 2026-09-28, Apache-2.0) pins playwright 1.64.0-alpha-1790635538000 exactly; the browser build
# (chromium-headless-shell v1247 = Chrome 155.0.8059.12) is fetched at BUILD time, never at wake.
FROM docker.io/library/node@sha256:54f84b4cf8432b21aaffd5d3ce8d41e12cea0d10d33c09d2f3c9879d49d6b446
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/pw-browsers npm_config_update_notifier=false
# apt reads the Debian snapshot of the base image's own build date, so the same packages come out of every build (the date is in the base image's sources comment).
ARG DEB_SNAPSHOT=20261027T000000Z
RUN sed -i "s#http://deb.debian.org/debian-security#http://snapshot.debian.org/archive/debian-security/${DEB_SNAPSHOT}#; s#http://deb.debian.org/debian#http://snapshot.debian.org/archive/debian/${DEB_SNAPSHOT}#" /etc/apt/sources.list.d/debian.sources \
 && echo 'Acquire::Check-Valid-Until "false";' > /etc/apt/apt.conf.d/99snapshot
RUN set -e; apt-get update -qq && apt-get install -y -qq --no-install-recommends ca-certificates jq procps curl >/dev/null \
 && npm install -g --no-audit --no-fund @playwright/mcp@0.0.83 2>&1 | tail -2 \
 && node /usr/local/lib/node_modules/@playwright/mcp/node_modules/playwright-core/cli.js install --with-deps --only-shell chromium 2>&1 | tail -2 \
 && rm -rf /var/lib/apt/lists/* /root/.npm /var/cache/apt \
 && (id agent 2>/dev/null || useradd -u 2001 -m -d /home/agent -o agent) \
 && chmod -R a+rX /opt/pw-browsers
USER 2001
ENTRYPOINT []
# What is pinned: base image by digest; apt packages by the Debian snapshot date above (ci/images/*.packages lists the resulting versions and
# ci/items/M0.5.sh fails when a rebuild differs); @playwright/mcp by exact version (it pins its playwright exactly); the browser build by that playwright.
# Not pinned by us: npm transitive ranges below @playwright/mcp; the packages file records what they resolved to.
