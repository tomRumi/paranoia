#!/usr/bin/env bash
# ci/features/run.sh SUITE [--full] [--no-go] [script...] : one feature suite of ci/features.yaml (<feature>-backend or <feature>-ui), from the repository it sits in.
#   its Go packages with `go test` and the cache (fast ran them: seconds in a chain), then each of its scripts; a script is green when its output says ITEM RESULT: ALL PASS.
#   --full adds the nightly scripts (CI_FORM=full); without it CI_FORM=short and one browser (BROWSERS=chromium) unless the caller set them. Named scripts: only those (the selector's +feature case). --no-go leaves out the Go packages (a card's own scripts, ci/merge-gates.sh scripts).
# Last line: SUITE <name> GREEN; SUITE <name> NOT RUN in part (<script>: N part(s), NOT RUN: ci/box/<half>.sh | the owner's config is not here); or SUITE <name> RED: <scripts>. Exit 0, 0, 1. The chain (ci/chain.sh) runs it with the stack up and bin/ built.
set -uo pipefail; cd "$(dirname "$0")/../.."
name=${1:?usage: ci/features/run.sh SUITE [--full] [--no-go] [script...]}; shift
full=; [ "${1:-}" = --full ] && { full=--full; shift; }
go=1; [ "${1:-}" = --no-go ] && { go=; shift; }
if [ -n "$full" ]; then export CI_FORM=full; else export CI_FORM=${CI_FORM:-short} BROWSERS=${BROWSERS:-chromium}; fi
data=${AO_CI_DATA:-/srv/ao_ci/data}   # the box's; ci/gates/notrun-named.sh points it at a stand-in
list=$(python3 -I ci/features/features.py suite "$name" $full) || exit 2
halves_exist() { local h; for h; do [ -f "ci/box/$h.sh" ] || return 1; done; }   # each named root half is a script of ci/box
red=; notrun=; pk=$(printf '%s\n' "$list" | sed -n 's/^go //p')
if [ -n "$go" ] && [ -n "$pk" ]; then echo "== go test $pk"; go test -timeout 40m $pk || red="$red go"; fi
for s in $(printf '%s\n' "$list" | sed -n 's/^script //p'); do
  if [ $# -gt 0 ]; then case " $* " in *" $s "*) ;; *) continue;; esac; fi
  # to a file, then shown: a daemon a script starts may hold an inherited pipe open long after the script ends, a file does not wait for it
  f=$data/suite-$name-$(basename "$s" .sh).log; echo "== $s $(date -u +%FT%TZ)"; AO_ITEM_PID=${AO_ITEM_PID:-$$} "$s" > "$f" 2>&1; cat "$f"; [ -z "$(tail -c 1 "$f")" ] || echo   # the lines below start a line of their own
  # green: ALL PASS. A SKIPPED script whose every NOT RUN part names its reason is neither green nor red: it is said as NOT RUN on the suite line and the suite passes. The two reasons: the
  # root half that would run it (ci/lib.sh skip_covered, a ci/box/<half>.sh that exists; that the file exists says nothing about a run of it), or a part that needs the owner's config, which a box without AO_CONFIG_DIR does not have
  # (skip_owner: the owner's project is not part of Paranoia, br-seed-split). A NOT RUN part with no reason is red.
  parts=$(sed -n 's/^ITEM RESULT: SKIPPED (\([0-9]*\) part.*/\1/p' "$f"); cov=$(sed -n 's/^SKIP COVERED BY: //p' "$f" | sort -u | tr '\n' ' '); own=$(grep -c '^SKIP OWNER CONFIG$' "$f")
  why=; for h in $cov; do why="${why:+$why, }NOT RUN: ci/box/$h.sh"; done; [ "$own" = 0 ] || why="${why:+$why; }NOT RUN: the owner's config is not here"
  if grep -qx 'ITEM RESULT: ALL PASS' "$f"; then echo "PART $s GREEN"
  elif [ -n "$parts" ] && [ $(( $(grep -c '^SKIP COVERED BY: ' "$f") + own )) = "$parts" ] && halves_exist $cov; then
    echo "PART $s NOT RUN in part: $why"; notrun="$notrun, $(basename "$s" .sh): $parts part(s), $why"
  else echo "PART $s RED"; red="$red $(basename "$s" .sh)"; fi
done
[ -n "$red" ] && { echo "SUITE $name RED:$red${notrun:+ (also${notrun#,})}"; exit 1; }
[ -z "$notrun" ] && echo "SUITE $name GREEN" || echo "SUITE $name NOT RUN in part (${notrun#, })"; exit 0
