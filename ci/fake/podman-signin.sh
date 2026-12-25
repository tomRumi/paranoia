#!/usr/bin/env bash
# Stand-in podman for ci/ui: networks are files, and a sign-in container plays the Claude program with what the real one printed (pkg/service/integrations/testdata/signin).
# A pasted code that starts with "wrong" is refused; any other gets a token. Nothing else exists: every other container call fails.
set -u
texts=$(cd "$(dirname "$0")/../../pkg/service/integrations/testdata/signin" && pwd)
state=${FAKE_PODMAN_DIR:-/tmp/fake-podman}
mkdir -p "$state"
token="sk-an""t-oat01-$(printf 'stand-in-%.0s' 1 2 3 4 5 6 7 8)"
say() { local t; t=$(<"$texts/$1.txt"); printf '%s\n' "${t//\{TOKEN\}/$token}"; }
last=${*: -1}
case "${1:-} ${2:-}" in
"image exists" | "network connect" | "network disconnect" | "network ls" | "ps -a") exit 0 ;;
"network create")
  prev=""; subnet=""
  for a in "$@"; do [ "$prev" != --subnet ] || subnet=$a; prev=$a; done
  echo "$subnet" >"$state/net-$last"; exit 0 ;;
"network inspect") [ -f "$state/net-$3" ] && cat "$state/net-$3"; exit ;;
"network rm") rm -f "$state/net-$last"; exit 0 ;;
esac
[ "${1:-}" != rm ] || exit 0
[ "${1:-}" = run ] && [[ " $* " == *" ao.signin="* ]] || exit 1
if [[ " $* " != *" setup-token "* ]]; then # the question that proves the token
  read -r _
  [ ! -f "$state/refuse-proof" ] || { say ask_refused; exit 1; } # a test makes Claude refuse the token
  say ask_ok; exit 0
fi
say link
refused=""
while IFS= read -r code; do
  if [ -n "$refused" ] && [ -z "$code" ]; then refused=""; say link2
  elif [[ $code == wrong* ]]; then refused=1; say invalid
  elif [ -n "$code" ]; then say token; exit 0
  fi
done
exit 1
