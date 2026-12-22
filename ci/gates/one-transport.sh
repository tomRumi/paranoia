#!/usr/bin/env bash
# Gate: non-test Go code builds an http.Transport only at package level (`var x = &http.Transport{...}`) or in the one helper, pkg/broker/unixclient.go. A Transport owns its pool of kept-alive
# connections: one built per call and dropped leaves its connection open at both ends for good (2026-12-12: 104,095 sockets held by `ao serve`, 104,089 by ao-broker, after 27 days). The helper
# builds one per socket or TLS configuration and shares it; pkg/broker/connleak_test.go counts the descriptors.
# Shown able to fail: the rule is first applied to a sample with a per-call construction and one without.
set -euo pipefail; cd "$(dirname "$0")/../.."
HELPER=pkg/broker/unixclient.go
scan() { # <file>...: file:line of each use of http.Transport outside a comment, a package-level var and the helper
  local f
  for f in "$@"; do
    [ "$f" = "$HELPER" ] && continue
    grep -HnE 'http\.Transport\b' "$f" | grep -vE '^[^:]*:[0-9]+:([[:space:]]*//|var )' || true
  done
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
inT() { ( cd "$T" && "$@" ); }   # samples are read by name inside $T: the random temp path is no input of any rule (live-bypass, #124)
printf 'package x\nfunc f() { hc := &http.Client{Transport: &http.Transport{}} }\nfunc g() { tr := http.DefaultTransport.(*http.Transport).Clone() }\n' > "$T/bad.go"
printf 'package x\n// an http.Transport is shared\nvar tr = &http.Transport{}\nfunc f() { hc := &http.Client{Transport: tr} }\n' > "$T/good.go"
[ "$(inT scan bad.go | wc -l)" = 2 ] && [ -z "$(inT scan good.go)" ] || { echo "one-transport: the gate is broken (it must flag both per-call constructions of bad.go and nothing in good.go)"; exit 1; }
files=$(git ls-files '*.go' | grep -vE '(^|/)vendor/|_test\.go$' || true)
out=$(scan $files)
if [ -n "$out" ]; then echo "$out" | cut -c1-200; echo "one-transport: build the transport once (pkg/broker/unixclient.go) or at package level, never per call: its kept-alive connections are never closed"; exit 1; fi
echo "one-transport ok"
