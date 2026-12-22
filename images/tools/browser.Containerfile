# The browser layer of the tool images (backlog M5.5, S8): Node, the browser's MCP (Playwright MCP, exact version) and headless Chromium (the shell build), on the same pinned Debian as the other tool
# images. The build and review images are made FROM this one, so the `playwright` slot of Implement, Check result and QA is filled by the same tools. Pinned like the others: the base by digest,
# the packages by the Debian snapshot, Playwright MCP by exact version (it pins its playwright exactly); the browser build is fetched at BUILD time, never at wake.
FROM docker.io/library/debian@sha256:13e0a2e78aa0554ad5ff66e4e260c6dbcdff807eb1f39d43b9fb0288aae88b04
ARG DEB_SNAPSHOT=20261027T000000Z
COPY --from=docker.io/library/node@sha256:54f84b4cf8432b21aaffd5d3ce8d41e12cea0d10d33c09d2f3c9879d49d6b446 /usr/local /usr/local
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/pw-browsers npm_config_update_notifier=false
RUN sed -i "s#http://deb.debian.org/debian-security#http://snapshot.debian.org/archive/debian-security/${DEB_SNAPSHOT}#; s#http://deb.debian.org/debian#http://snapshot.debian.org/archive/debian/${DEB_SNAPSHOT}#" /etc/apt/sources.list.d/debian.sources \
 && echo 'Acquire::Check-Valid-Until "false";' > /etc/apt/apt.conf.d/99snapshot
RUN set -e; apt-get update -qq && apt-get install -y -qq --no-install-recommends ca-certificates jq procps curl >/dev/null \
 && npm install -g --no-audit --no-fund @playwright/mcp@0.0.83 2>&1 | tail -2 \
 && node /usr/local/lib/node_modules/@playwright/mcp/node_modules/playwright-core/cli.js install --with-deps --only-shell chromium 2>&1 | tail -2 \
 && rm -rf /var/lib/apt/lists/* /root/.npm /var/cache/apt \
 && (id agent 2>/dev/null || useradd -u 2001 -m -d /home/agent -o agent) \
 && chmod -R a+rX /opt/pw-browsers
LABEL ao.tools="playwright" ao.browser="true"
USER 2001
WORKDIR /work
