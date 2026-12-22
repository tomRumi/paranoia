# The `build` tool image of the agent environments (backlog M3.1, design 6): what an agent that builds needs, and nothing of any harness (harnesses are mounted at /opt/harness). Pinned: the base by
# digest, the packages by the Debian snapshot of the base's own build date; `ao box-images build` builds it (images.txt).
# BASE is Debian by digest for the plain image (:1), or the browser layer (ao-tools-browser:1) for the image of the environments (:2, backlog M5.5: Implement, Check result and QA carry the same browser tools).
ARG BASE=docker.io/library/debian@sha256:13e0a2e78aa0554ad5ff66e4e260c6dbcdff807eb1f39d43b9fb0288aae88b04
FROM ${BASE}
USER root
ARG DEB_SNAPSHOT=20261027T000000Z
RUN sed -i "s#http://deb.debian.org/debian-security#http://snapshot.debian.org/archive/debian-security/${DEB_SNAPSHOT}#; s#http://deb.debian.org/debian#http://snapshot.debian.org/archive/debian/${DEB_SNAPSHOT}#" /etc/apt/sources.list.d/debian.sources \
 && echo 'Acquire::Check-Valid-Until "false";' > /etc/apt/apt.conf.d/99snapshot
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends bash jq curl ca-certificates procps coreutils grep sed findutils diffutils patch git make python3 file less >/dev/null \
 && rm -rf /var/lib/apt/lists/* && (id agent 2>/dev/null || useradd -u 2001 -m -d /home/agent -o agent)
USER 2001
WORKDIR /work
