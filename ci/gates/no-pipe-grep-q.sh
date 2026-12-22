#!/usr/bin/env bash
# Gate: no `producer | grep -q` in a script that runs under `set -o pipefail` (PR #48, 2026-11-20: box-images-built.sh failed 10 runs in 40). grep -q exits at its first match, the producer
# is still writing, gets SIGPIPE (141), and pipefail turns that into a failure, at random. Capture the output in a variable and match that (`grep -q x <<<"$out"`), or `grep x >/dev/null`.
# The one allowed producer is a lone `echo`/`printf` (a builtin that writes its text in one write before grep reads, so it cannot be cut off).
# Shown able to fail: the gate is run on a bad and a good file and must flag only the bad one.
set -euo pipefail; cd "$(dirname "$0")/../.."
scan() { # <file>...: prints file:line of each piped grep -q whose producer is not a lone echo or printf, in files that set pipefail
  local f
  for f in "$@"; do
    grep -qE 'set -[a-z]*o pipefail' "$f" || continue
    perl -ne '
      next if /^\s*#/;
      my $s = $_; $s =~ s/\x27[^\x27]*\x27//g; $s =~ s/"(?:[^"\\]|\\.)*"/""/g;      # words in quotes are not pipes
      while ($s =~ /(?:^|&&|\|\||;|\(|\{|\bthen\b|\bdo\b|!)\s*((?:\d*>&\d+|[^|;&(){}])*?)\|\s*grep\s+(?:-[A-Za-z]*q|--quiet|-[A-Za-z]+\s+-q)/g) {
        my $p = $1; next if $p =~ /^\s*(echo|printf)\b/;
        print "$ARGV:$.: $_"; last;
      }' "$f"
  done
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
inT() { ( cd "$T" && "$@" ); }   # samples are read by name inside $T: the random temp path is no input of any rule (live-bypass, #124)
printf "#!/usr/bin/env bash\nset -euo pipefail\nfoo | grep -q x && echo y\nx=\$(bar); echo \"\$x\" | grep -q y\n" > "$T/bad.sh"
printf "#!/usr/bin/env bash\nset -euo pipefail\nout=\$(foo); grep -q x <<<\"\$out\"\necho \"\$out\" | grep -q y\nfoo | grep x >/dev/null\n" > "$T/good.sh"
printf "#!/usr/bin/env bash\nfoo | grep -q x\n" > "$T/nopipefail.sh"
[ "$(inT scan bad.sh | wc -l)" = 1 ] && [ -z "$(inT scan good.sh nopipefail.sh)" ] || { echo "no-pipe-grep-q: the gate is broken (it must flag the piped grep -q of bad.sh and nothing in good.sh)"; exit 1; }
out=$(scan $(find ci ops -name '*.sh' -not -path '*/node_modules/*' | sort))
[ -z "$out" ] || { echo "no-pipe-grep-q: 'producer | grep -q' under pipefail fails at random (SIGPIPE): capture the output first, then grep -q <<<\"\$out\":"; echo "$out" | cut -c1-200 | sed 's/^/  /'; exit 1; }
echo "no-pipe-grep-q ok"
