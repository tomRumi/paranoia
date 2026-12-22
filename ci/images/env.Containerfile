# Agent env image for the proofs: the tools an env needs (bash, jq, curl, git, procps; git because a run's work step commits in /work, as the runtime stack has it, images/stacks/runtime/Containerfile) and nothing of any harness (harnesses are mounted at /opt/harness).
FROM docker.io/library/debian@sha256:13e0a2e78aa0554ad5ff66e4e260c6dbcdff807eb1f39d43b9fb0288aae88b04
# apt reads the Debian snapshot of the base image's own build date, so the same packages come out of every build (the date is in the base image's sources comment).
ARG DEB_SNAPSHOT=20261027T000000Z
RUN sed -i "s#http://deb.debian.org/debian-security#http://snapshot.debian.org/archive/debian-security/${DEB_SNAPSHOT}#; s#http://deb.debian.org/debian#http://snapshot.debian.org/archive/debian/${DEB_SNAPSHOT}#" /etc/apt/sources.list.d/debian.sources \
 && echo 'Acquire::Check-Valid-Until "false";' > /etc/apt/apt.conf.d/99snapshot
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends bash jq curl git ca-certificates procps coreutils grep sed >/dev/null \
 && rm -rf /var/lib/apt/lists/* && (id agent 2>/dev/null || useradd -u 2001 -m -d /home/agent -o agent)
USER 2001
# What is pinned: base image by digest; apt packages by the Debian snapshot date above. ci/images/env.packages lists the resulting versions; ci/items/M0.5.sh fails on a difference.
