#!/usr/bin/env bash
# A suite script's check must not sit behind a `#`: a comment runs to the end of the line, so `cmd   # why; assert` never runs the assert (slice-5 review F2: ci/features/tools/target-gateway.sh, now ci/features/tools/target-gateway.sh).
# The rule: in ci/features and ci/box, a trailing comment that goes on with `;`, `&&` or `||` and then a word the shell could run as a command is a finding. "Could run" is decided by the shell and
# the repository, not by a list of words that someone has to keep long enough: a builtin or keyword, a program on PATH, an assignment, a function that any script of ci/ or ops/ defines, or a path
# to an executable file. (The slice-5 recheck N3 showed the earlier keyword list missing `squid_wait` and gate-script calls.) Prose after a `;` ("tail; fine") is not a command and passes.
# Shown able to fail: the scan is first applied to samples that break the rule and one that does not.
set -euo pipefail; cd "$(dirname "$0")/../.."
fns=$(grep -rhoE '^[[:space:]]*(function[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*[[:space:]]*\(\)' --include='*.sh' ci ops | sed -E 's/^[[:space:]]*(function[[:space:]]+)?//; s/[[:space:]]*\(\)$//' | sort -u)
runnable() { # <word>: could a shell run it as a command?
  local w=${1#\!}; w=${w#\(}; w=${w#\{}; [ -n "$w" ] || return 1
  case $w in [A-Za-z_]*=*) return 0;; esac
  grep -qxF -- "$w" < <(compgen -b -k) && return 0
  grep -qxF -- "$w" <<<"$fns" && return 0
  case $w in */*) [ -x "$w" ] && return 0;; *) command -v -- "$w" >/dev/null 2>&1 && return 0;; esac
  return 1
}
scan() { # prints FILE:LINE: text for each trailing comment that carries a runnable command after ; && ||
  local f n w line
  awk '
  { s=$0; q=""; n=length(s); hit=0
    for (i=1;i<=n;i++) { c=substr(s,i,1)
      if (q!="") { if (c=="\\" && q=="\"") i++; else if (c==q) q=""; continue }
      if (c=="\\") { i++; continue }
      if (c=="\"" || c=="'"'"'") { q=c; continue }
      if (c=="#" && (i==1 || substr(s,i-1,1) ~ /[ \t]/)) { hit=i; break }
    }
    if (hit && hit>1 && substr(s,1,hit-1) ~ /[^ \t]/) { rest=substr(s,hit)
      while (match(rest, /(;|&&|\|\|)[ \t]*[^ \t;&|]+/)) { seg=substr(rest,RSTART,RLENGTH); rest=substr(rest,RSTART+RLENGTH); sub(/^(;|&&|\|\|)[ \t]*/,"",seg); print FILENAME "\t" FNR "\t" seg "\t" substr(s,1,70) }
    }
  }' "$@" | while IFS=$'\t' read -r f n w line; do runnable "$w" && echo "$f:$n: $line"; done || true
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
printf 'x=$(go test ./a)   # why; echo "$x" | grep -q ok && pass a || fail a\n' > "$T/bad.sh"
printf 'squid_wait 5   # why; squid_wait 9\n' > "$T/bad2.sh"
printf 'x=1   # why; ci/gates/item-comments.sh\n' > "$T/bad3.sh"
printf 'x=1   # why && [[ -n $x ]]\n' > "$T/bad4.sh"
printf 'x=$(go test ./a)   # why, no more\necho "${#x} chars # not a comment; echo ${#x}" | grep -q ok && pass a || fail a   # tail; fine\n' > "$T/good.sh"
for b in bad bad2 bad3 bad4; do [ -n "$(scan "$T/$b.sh")" ] || { echo "item-comments: the gate is broken (misses $b)"; exit 1; }; done
[ -z "$(scan "$T/good.sh")" ] || { echo "item-comments: the gate is broken (flags prose)"; exit 1; }
out=$(scan ci/features/*/*.sh ci/box/*.sh | sort -u)
if [ -n "$out" ]; then echo "$out"; echo "item-comments: a check sits behind a # (move the comment to its own line or the end of the line)"; exit 1; fi
echo "item-comments ok"
