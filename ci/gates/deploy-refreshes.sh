#!/usr/bin/env bash
# Every part that ops/install.sh puts on the box from the release is refreshed by ops/deploy.sh, or is named below as install-only, with why. The update path of a deployed box
# (Settings, Update Paranoia: ops/autodeploy.sh) runs deploy.sh alone, never install.sh, so a part only install.sh refreshes stays at the release the box was installed with.
# Found 2026-12-16: install.sh ran ops/squid/install.sh and deploy.sh never did; production's proxy kept a helper of 2026-11-14 that refused open egress ("*") for every host,
# and fresh-VM journeys could not see it (a fresh install has the current helper).
# A part: a release path ($R/<path>) that ops/install.sh names on a line it runs (paths, below); a loop variable of the same line (for u in a b; do ... $R/ops/units/$u) is expanded,
# so is ${X//:/ } of an X=a:b:c line before it and ${u%%:*}. deploy.sh refreshes it when it names the same release path.
# Limit: what install.sh writes from its own text (an instance's pg_hba and pg_ident, the CI tmpfs mount unit, never-hosts, the bootstrap settings, the CI user's key) is no release
# path, and each is install-time state: made once, then the owner's or the box's. Shown able to fail on a sample.
set -euo pipefail; cd "$(dirname "$0")/../.."
# install-only: <release path> <why>. Each entry must still be named by install.sh and not by deploy.sh.
ONLY='
ops/box.sh                            the box layer (packages, tailscale, Forgejo and its runner): install.sh --box changes the box, a deploy never does. The one release part in it, the proxy of the CI runner (ops/forgejo/runner.sh: squid.conf and the helper), deploy.sh refreshes with ops/squid/refresh.sh for the user ci
ops/deploy.sh                         the deploy itself
ops/install-console.sh                what the install prints (one URL), not a part of the box
ops/install-keys.sh                   shows the vault keys once, at the install that made them
ops/openbao/bootstrap.sh              makes a vault and never changes one (its header); the policies follow each release through the vault layout step, which deploy.sh runs
ops/forgejo/bot.sh                    makes the code-host bot account and its token once; nothing in it changes with a release
ops/forgejo/acceptance-fixture.sh     a test install only: the acceptance fixture repositories, made once on a fresh VM
ci/acceptance/fixtures/skill-source   a test install only: the source of the acceptance skill repository (above)
ci/fake/testmcp.py                    a test install only: production, the one box ops/autodeploy.sh deploys, never has test modules; a test install upgrades by install.sh
ops/units/ao-testmcp.service          a test install only (above)
'
# paths <script>: the release paths the script names on a line it runs, one per line. Not run, so not counted: a comment (a whole line, or after a # that starts a word outside
# quotes), what stands behind `false &&` or `true ||` on its line, and the lines of an `if false` up to its fi.
paths() { awk '
  function strip(l,   i, c, q, o) { q = ""; o = ""
    for (i = 1; i <= length(l); i++) { c = substr(l, i, 1)
      if (q == "" && c == "#" && (i == 1 || substr(l, i - 1, 1) ~ /[[:space:];]/)) break
      if (q == "" && (c == "\"" || c == "\x27")) q = c; else if (c == q) q = ""
      o = o c }
    return o }
  function depth(l,   n, i, w, d) { n = split(l, w, /[;[:space:]()]+/); d = 0; for (i = 1; i <= n; i++) { if (w[i] == "if") d++; if (w[i] == "fi") d-- } return d }
  { line = strip($0) }
  skip > 0 { skip += depth(line); next }
  line ~ /^[[:space:]]*if[[:space:]]+false([[:space:];]|$)/ { skip = depth(line); next }
  { for (i = 1; i <= NF; i++) if (match($i, /^[A-Za-z_][A-Za-z0-9_]*=/)) asg[substr($i, 1, RLENGTH - 1)] = substr($i, RLENGTH + 1) }
  { v = ""; w = ""
    if (match(line, /for [A-Za-z_][A-Za-z0-9_]* in [^;]*;/)) { s = substr(line, RSTART + 4, RLENGTH - 5); v = s; sub(/ .*/, "", v); w = s; sub(/^[^ ]* in /, "", w)
      if (match(w, /^\$\{[A-Za-z_][A-Za-z0-9_]*\/\/:\/ \}$/)) { x = substr(w, 3, RLENGTH - 8); w = asg[x]; gsub(/:/, " ", w) } }
    gsub(/"/, "", w); n = split(w, ws, " ")
    s = line; pre = ""
    while (match(s, /\$R\/[A-Za-z0-9_.\/${}%:*-]*/)) {
      t = substr(s, RSTART + 3, RLENGTH - 3); pre = pre substr(s, 1, RSTART - 1); s = substr(s, RSTART + RLENGTH); sub(/\/$/, "", t)
      if (pre ~ /(^|[;&|({[:space:]])(false[[:space:]]*&&|true[[:space:]]*\|\|)/) continue
      if (v != "" && (index(t, "${" v "%%:*}") || index(t, "$" v))) {
        for (k = 1; k <= n; k++) { e = ws[k]; c = e; sub(/:.*/, "", c); u = t; gsub("\\$\\{" v "%%:\\*\\}", c, u); gsub("\\$\\{" v "\\}", e, u); gsub("\\$" v, e, u); print u }
      } else print t
    } }' "$1" | sort -u; }
# gaps <install script> <deploy script> <install-only list>: each part install.sh names that deploy.sh does not and the list does not; each list entry that is stale
gaps() {
  local inst dep only p
  inst=$(paths "$1"); dep=$(paths "$2"); only=$(awk 'NF {print $1}' <<<"$3" | sort -u)
  for p in $(comm -23 <(echo "$inst") <(echo "$dep") | comm -23 - <(echo "$only")); do echo "not refreshed: $p (ops/install.sh puts it on the box; ops/deploy.sh never does)"; done
  for p in $(comm -13 <(echo "$inst") <(echo "$only")); do echo "stale install-only entry: $p (ops/install.sh no longer names it)"; done
  for p in $(comm -12 <(echo "$dep") <(echo "$only")); do echo "install-only entry that ops/deploy.sh refreshes: $p (take it off the list)"; done
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
cat > "$T/install.sh" <<'S'
bash "$R/ops/a.sh" x
# bash "$R/ops/comment.sh"
for u in x.service y.service; do cp $R/ops/units/$u /etc/systemd/system/; done
bash "$R/ops/old.sh"
for p in b c d e; do bash "$R/ops/$p.sh"; done
S
cat > "$T/deploy.sh" <<'S'
bash "$R/ops/a.sh" | sed 's/^/deploy: /'
DN=x.service:z.timer
for u in ${DN//:/ }; do put_unit "$R/ops/units/$u" $u; done
for t in "p.service:$U_P"; do put_unit "$R/ops/units/${t%%:*}" ${t#*:}.service; done
echo hi   # bash "$R/ops/b.sh": a comment, not a step
false && bash "$R/ops/c.sh"
if false; then
  bash "$R/ops/d.sh"
fi
echo "x #y"; bash "$R/ops/e.sh"
S
got=$(gaps "$T/install.sh" "$T/deploy.sh" "ops/old.sh why
ops/gone.sh why")
want="not refreshed: ops/b.sh (ops/install.sh puts it on the box; ops/deploy.sh never does)
not refreshed: ops/c.sh (ops/install.sh puts it on the box; ops/deploy.sh never does)
not refreshed: ops/d.sh (ops/install.sh puts it on the box; ops/deploy.sh never does)
not refreshed: ops/units/y.service (ops/install.sh puts it on the box; ops/deploy.sh never does)
stale install-only entry: ops/gone.sh (ops/install.sh no longer names it)"
[ "$got" = "$want" ] && [ "$(paths "$T/deploy.sh" | tr '\n' ' ')" = "ops/a.sh ops/e.sh ops/units/p.service ops/units/x.service ops/units/z.timer " ] \
  || { echo "deploy-refreshes: the gate is broken on its sample. Got:"; echo "$got"; paths "$T/deploy.sh"; exit 1; }
# Each step deploy.sh runs from the release (bash "$R/<path>"), and each step such a step runs, loads what it uses itself: deploy.sh exports nothing to them, so a name of
# ops/pins.txt or a helper of ops/instance.sh a step uses without loading it is empty in the real deploy (2026-12-16: the first deploy of 2.1.29 stopped on "IMG_SQUID: pins
# missing" in ops/squid/install.sh, which every test had called with IMG_SQUID set). A step loads one with `. "$<release>/ops/pins.txt"` (or instance.sh) on a line it runs.
PINS=$(sed -n 's/^\([A-Z_][A-Z0-9_]*\)=.*/\1/p' ops/pins.txt); HELPERS=$(sed -n 's/^\([a-z_][a-z0-9_]*\)() .*/\1/p' ops/instance.sh)
# runs <script>: the release scripts it runs with bash (loop variables expanded as in paths)
runs() { grep -E 'bash "?\$R/' "$1" > "$T/runs.sh" || true; paths "$T/runs.sh" | grep '\.sh$' || true; }
# unloaded <script>: each pin or instance.sh helper it uses and does not load
unloaded() { local code v
  code=$(grep -v '^[[:space:]]*#' "$1")
  grep -qE '\.[[:space:]]+"?\$[A-Za-z_]+/ops/pins\.txt' <<<"$code" || for v in $PINS; do grep -qE "\\\$\\{?$v([^A-Za-z0-9_]|\$)" <<<"$code" && echo "$1 uses $v and does not load ops/pins.txt"; done
  grep -qE '\.[[:space:]]+"?\$[A-Za-z_]+/ops/instance\.sh' <<<"$code" || for v in $HELPERS; do
    grep -qE "^[[:space:]]*$v\\(\\) " <<<"$code" && continue
    grep -qE "(^|[;&|({[:space:]]|\\\$\\()$v([[:space:];)]|\$)" <<<"$code" && echo "$1 uses $v (ops/instance.sh) and does not load it"
  done; return 0; }
# steps <script>: every script it runs, and every script those run
steps() { local todo seen="" s; todo=$(runs "$1")
  while [ -n "$todo" ]; do s=${todo%%$'\n'*}; [ "$s" = "$todo" ] && todo="" || todo=${todo#*$'\n'}
    case " $seen " in *" $s "*) continue;; esac; seen="$seen $s"; [ -f "$s" ] && todo=$(printf '%s\n%s' "$todo" "$(runs "$s")" | sed '/^$/d'); done
  printf '%s\n' $seen; }
printf 'bash "$R/ops/x1.sh"\n' > "$T/d2.sh"; mkdir -p "$T/ops"
printf 'R=$(pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"\necho $IMG_SQUID; asu u true\n' > "$T/ops/ok.sh"
printf '# IMG_SQUID in a comment\n: "${IMG_SQUID:?pins missing}"\nfoo() { :; }; put_new a b\n' > "$T/ops/bad.sh"
[ -z "$(unloaded "$T/ops/ok.sh")" ] && [ "$(unloaded "$T/ops/bad.sh" | sed "s#^$T/ops/##")" = "bad.sh uses IMG_SQUID and does not load ops/pins.txt
bad.sh uses put_new (ops/instance.sh) and does not load it" ] || { echo "deploy-refreshes: the loads check is broken on its sample:"; unloaded "$T/ops/ok.sh"; unloaded "$T/ops/bad.sh"; exit 1; }
out=$(for s in $(steps ops/deploy.sh); do [ -f "$s" ] && unloaded "$s"; done)
[ -z "$out" ] || { echo "$out"; echo "deploy-refreshes: a step deploy.sh runs uses what it does not load; load it from the step's own release (. \"\$R/ops/pins.txt\", . \"\$R/ops/instance.sh\")"; exit 1; }
echo "deploy-refreshes ok ($(paths ops/install.sh | wc -l) release paths named by ops/install.sh; $(awk 'NF' <<<"$ONLY" | wc -l) install-only)"
