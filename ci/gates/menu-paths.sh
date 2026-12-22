#!/usr/bin/env bash
# Gate: a menu path in owner-visible text is real. The sidebar is web/core/extend.go (navOrder): Group headers, item Labels, the footer. A path "A → B" is checked when A is a sidebar word:
#   A a Group (Work, Resources, Operate): B must start with an item Label of that group.   A an item or footer Label: B is free (it names a section or tab of that page).
#   A a retired menu name (the short list below, the only hard-coded words): refused, with the current name. Other arrows (Container → ..., Project → ..., prose) are not paths and pass.
# The groups and labels are read from extend.go, never listed here. Scanned: tracked web/ pkg/ cmd/ files, seed/**/*.md, docs/*.md, ops/**/*.md; test files assert text and are left out.
# Shown able to fail: sample lines are checked first (a stale path red, a real one and a non-path green).
set -euo pipefail; cd "$(dirname "$0")/../.."
RETIRED='Integrations=Resources|Model providers=Models|Skill sources=Skills'
check() { # <navfile> <textfile>...: prints file:line: message for each stale path
  RETIRED="$RETIRED" perl -e '
    my $nav = shift; my (%grp, %lab); my ($g, @order) = ("");
    open my $n, "<", $nav or die; local $/; my $src = <$n>; close $n;
    while ($src =~ /(Group:\s*(?:"([^"]+)"|groupBare))|Label:\s*"([^"]+)"|(Foot:\s*true)/g) {
      if (defined $1) { $g = defined $2 ? $2 : "-" } elsif (defined $3) { push @order, [$g, $3] } else { $order[-1][0] = "" }
    }
    for (@order) { $lab{$_->[1]} = 1; push @{$grp{$_->[0]}}, $_->[1] if $_->[0] ne "" && $_->[0] ne "-" }
    my %ret = map { split /=/ } split /\|/, $ENV{RETIRED};
    $/ = "\n";
    for my $f (@ARGV) {
      open my $h, "<", $f or next; my $ln = 0;
      while (<$h>) {
        $ln++; my $line = $_;
        while ($line =~ /(.{0,40}?)\s→\s+(.{0,60})/g) {
          my ($pre, $post) = ($1, $2); my $found;
          for my $r (keys %ret) { if ($pre =~ /(?:^|[^A-Za-z])\Q$r\E$/) { print "$f:$ln: \"$r → ...\": there is no menu $r; it is now $ret{$r}\n"; $found = 1 } }
          next if $found;
          for my $G (keys %grp) {
            next unless $pre =~ /(?:^|[^A-Za-z])\Q$G\E$/;
            next if grep { $post =~ /^\Q$_\E(?![A-Za-z])/ } @{$grp{$G}};
            print "$f:$ln: \"$G → ...\": not an item of $G (" . join(", ", @{$grp{$G}}) . ")\n";
          }
        }
      }
    }' "$@"
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
printf '%s\n' 'x Integrations → Credentials y' 'on Integrations → Model providers.' 'see Resources → Skill sources' 'Operate → Credentials' > "$T/bad.txt"
printf '%s\n' 'x Resources → Credentials y' 'Resources → Tool servers.' 'Settings → Limits' 'Container → Image → Check' 'Project → Settings' 'a → b' > "$T/good.txt"
[ "$(check web/core/extend.go "$T/bad.txt" | wc -l)" = 4 ] && [ -z "$(check web/core/extend.go "$T/good.txt")" ] || { echo "menu-paths: the gate is broken (it must flag the 4 stale paths of bad.txt and nothing in good.txt)"; exit 1; }
out=$(check web/core/extend.go $(git ls-files web pkg cmd ':(glob)seed/**/*.md' ':(glob)ops/**/*.md' ':(glob)docs/*.md' | grep -v -E '_test\.go$|^web/.*/(static|assets)/|\.(png|svg|woff2?|ico|jpg)$' | sort))
[ -z "$out" ] || { echo "menu-paths: owner-visible text names a menu that is not in the sidebar (web/core/extend.go); write the path the owner can click:"; echo "$out" | cut -c1-220 | sed 's/^/  /'; exit 1; }
echo "menu-paths ok"
