#!/usr/bin/env bash
# Gate: the list of tests that do not run off the box (ci/offbox/box-tests.txt, read by ci/offbox/test.sh) holds. Every entry names a test function that exists in that package
# and has a skip in its file or in a test helper it calls, or is one the other direction below asks for (an entry for a test that was renamed, or no longer skips, would hide nothing but would let the next one in); every entry has a class and a reason;
# no entry twice; and the list is no longer than MAX below. Off the box a skip that is not listed fails the run (ci/offbox/summary.py), so a new box-only test needs a line
# here, and once the list is at MAX it needs this ceiling raised too: a reviewed change to this file, never a line slipped into the list. Lower MAX when tests move off the box.
# The other direction, from the tests to the list: a function of a package's test files that calls Skip AND reads an environment variable is a box helper, and every Test that is one, or reaches one
# through functions of that package's test files, must be listed: a card's job would skip it quietly. A skip that reads no variable (root, tmpfs, /proc) is not asked for. It reads text, so it
# misses a helper outside the test files.
# Shown able to fail: it refuses samples of each rule before it looks at the tree.
set -euo pipefail; cd "$(dirname "$0")/../.."
MAX=63   # 63: PAR-214 writes down ten tests that already skipped unlisted (two of pkg/broker, one of pkg/diskguard, four of pkg/gitsync, three of pkg/launcher); 53: TestWallSignIn, the sixth, is PAR-196's; 52: PAR-172 lists the five tests that skipped unlisted (two of pkg/gitsync, three wall tests of pkg/launcher); 47: PAR-132 adds the two-card publish on a scratch Forgejo
helper_skips() { # pkg test : the test calls a function of the package's test files that skips
  awk -v t="$2" '/^func /{ cur=$2; sub(/[(\[].*/, "", cur) }
    /t\.Skip(f|Now)?\(/{ skips[cur]=1 }
    cur==t { body=body $0 "\n" }
    /^}/{ cur="" }
    END{ for (h in skips) if (h!="" && h!=t && body ~ ("(^|[^A-Za-z0-9_.])" h "\\(")) exit 0; exit 1 }' "$1"/*_test.go
}
needs() { # package dir : the Test functions of its test files that skip by an environment variable, themselves or through functions of those files
  awk '/^[[:space:]]*\/\//{ next }
    /^func /{ cur=$0; sub(/^func (\([^)]*\) )?/, "", cur); sub(/[(\[].*/, "", cur) }
    cur!=""{ body[cur]=body[cur] $0 "\n"; if (/^}/ || /^func .*}[[:space:]]*$/) cur="" }
    END{ for (f in body) if (body[f] ~ /\.Skip(f|Now)?\(/ && body[f] ~ /os\.(Getenv|LookupEnv)\(/) box[f]=1
      do { more=0; for (f in body) if (!(f in box)) for (h in box) if (body[f] ~ ("(^|[^A-Za-z0-9_.])" h "\\(")) { box[f]=1; more=1; break } } while (more)
      for (f in box) if (f ~ /^Test/ && f != "TestMain") print f }' "$1"/*_test.go | sort
}
unlisted() { # list package-dir... : the tests that need the box and are not in the list; returns 1 when there is one
  local list=$1 rc=0 pkg t; shift
  for pkg; do
    for t in $(needs "$pkg"); do
      awk -v p="$pkg" -v t="$t" '$1=="skip" && $2==p && $3==t{ f=1 } END{ exit !f }' "$list" || { echo "offbox-box-tests: $pkg $t skips by an environment variable and is not listed: add 'skip $pkg $t <class>: <reason>' to ci/offbox/box-tests.txt"; rc=1; }
    done
  done
  return $rc
}
check() { # list : prints each refusal; returns 1 when there is one
  local list=$1 rc=0 n=0 kw pkg t cls rest f
  while read -r kw pkg t cls rest; do
    case $kw in ''|'#'*) continue;; esac
    n=$((n+1))
    [ "$kw" = skip ] || { echo "offbox-box-tests: not a skip line: $kw $pkg $t"; rc=1; continue; }
    case $cls in box:|external:|everywhere:|tool:) ;; *) echo "offbox-box-tests: $pkg $t: the class is box:, external:, everywhere: or tool:, not '$cls'"; rc=1;; esac
    [ -n "$rest" ] || { echo "offbox-box-tests: $pkg $t: no reason"; rc=1; }
    f=$(grep -lE "^func $t\([A-Za-z_]+ \*testing\.T\)" "$pkg"/*_test.go 2>/dev/null | head -1 || true)
    [ -n "$f" ] || { echo "offbox-box-tests: $pkg $t: no such test"; rc=1; continue; }
    grep -qE 't\.Skip(f|Now)?\(' "$f" || helper_skips "$pkg" "$t" || grep -qx "$t" <<<"$(needs "$pkg")" || { echo "offbox-box-tests: $pkg $t: its file $f has no skip and it calls no helper that skips: it runs off the box, take it off the list"; rc=1; }
  done <"$list"
  local dup; dup=$(awk '$1=="skip"{print $2" "$3}' "$list" | sort | uniq -d)
  [ -z "$dup" ] || { echo "offbox-box-tests: listed twice: $dup"; rc=1; }
  [ "$n" -le "$MAX" ] || { echo "offbox-box-tests: $n entries, more than the ceiling of $MAX (ci/gates/offbox-box-tests.sh): a new box-only test is a reviewed change"; rc=1; }
  return $rc
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir -p "$T/p"
printf 'package p\nfunc TestRuns(t *testing.T) {}\n' >"$T/p/a_test.go"
printf 'package p\nfunc TestSkips(t *testing.T) { t.Skip("x") }\n' >"$T/p/b_test.go"
for bad in "skip $T/p TestGone box: a reason" "skip $T/p TestRuns box: a reason" "skip $T/p TestSkips odd: a reason" "skip $T/p TestSkips box:" \
           "skip $T/p TestSkips box: a reason\nskip $T/p TestSkips box: again" "$(for i in $(seq 0 $MAX); do echo "skip $T/p TestSkips box: n$i"; done)"; do
  printf '%b\n' "$bad" >"$T/list"
  if check "$T/list" >/dev/null; then echo "offbox-box-tests: the gate passed a bad list:"; cat "$T/list" | head -3; exit 1; fi
done
printf 'package p\nfunc needsBox(t *testing.T) {\n\tt.Skip("x")\n}\n' >"$T/p/c_test.go"
printf 'package p\nfunc TestViaHelper(t *testing.T) {\n\tneedsBox(t)\n}\n' >"$T/p/d_test.go"
printf 'skip %s TestRuns box: a reason\n' "$T/p" >"$T/list"
if check "$T/list" >/dev/null; then echo "offbox-box-tests: a skip in a helper the test does not call counted"; exit 1; fi
printf 'skip %s TestSkips box: a reason\nskip %s TestViaHelper box: a reason\n' "$T/p" "$T/p" >"$T/list"
check "$T/list" >/dev/null || { echo "offbox-box-tests: the gate refused a good list"; exit 1; }
# the second direction, on samples of its own (never the tree: a real unlisted test must reach the look at the tree and be named there): a helper that skips by a variable, a test that calls it,
# one that reaches it through a second function in a file with no skip, one with another parameter name, a root-only skip; then both directions on the list that names them
mkdir -p "$T/w"
printf 'package w\nfunc wall(t *testing.T) {\n\tif os.Getenv("AO_X") == "" {\n\t\tt.Skip("x")\n\t}\n}\n' >"$T/w/helper_test.go"
printf 'package w\nfunc TestDirect(t *testing.T) {\n\twall(t)\n}\nfunc TestRootOnly(t *testing.T) {\n\tif os.Getuid() == 0 {\n\t\tt.Skip("root")\n\t}\n}\n' >"$T/w/direct_test.go"
printf 'package w\nfunc second(t *testing.T) { wall(t) }\nfunc TestViaSecond(t *testing.T) {\n\tsecond(t)\n}\nfunc TestOtherName(tt *testing.T) {\n\tsecond(tt)\n}\n' >"$T/w/deep_test.go"
: >"$T/list"
got=$(unlisted "$T/list" "$T/w" || true)
[ "$(awk '{print $3}' <<<"$got" | tr '\n' ' ')" = "TestDirect TestOtherName TestViaSecond " ] || { echo "offbox-box-tests: the gate does not name the planted box tests (and only them):"; echo "$got"; exit 1; }
for t in TestDirect TestOtherName TestViaSecond; do echo "skip $T/w $t box: planted"; done >"$T/list"
unlisted "$T/list" "$T/w" >/dev/null && check "$T/list" >/dev/null || { echo "offbox-box-tests: listed planted tests are still refused:"; check "$T/list" || true; exit 1; }
check ci/offbox/box-tests.txt
mapfile -t pkgs < <(git ls-files '*_test.go' ':!vendor' | xargs -n1 dirname | sort -u)
unlisted ci/offbox/box-tests.txt "${pkgs[@]}"
echo "offbox-box-tests ok ($(grep -c '^skip ' ci/offbox/box-tests.txt) tests do not run off the box, ceiling $MAX)"
