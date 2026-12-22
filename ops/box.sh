#!/usr/bin/env bash
# ops/box.sh : what every AO install on a box shares, once per box (LLD 3.1, R13, R45), as root from a release. Idempotent; RESULT box_<part>= lines. The packages, the Postgres
# server's archive settings, the OpenBao package, Ollama and its model (OLLAMA=yes), Forgejo (FORGEJO=yes), and with ACCESS=tailscale tailscale at the pin, joined with the auth key
# in the root-only file TS_KEY when the box is not on a tailnet. The dev-box layer (PROFILE=devbox, ops/instance.sh): root's Go at the pin (ops/build.sh --go) and the Forgejo
# runner, and gitleaks for the merge gates. A product box has none of them: its release brings prebuilt binaries (ops/release-build.sh). A part at another version is left as it is (an upgrade is a card of its own);
# a part that is there and not chosen is left as well (said, never removed).
# From the environment, as ops/install.sh runs it: ACCESS (default: the recorded choice, ops/instance.sh), TS_KEY, BOX_CHECK=1 (change nothing: say what is there, stop in words
# when a part an install needs is missing). PROFILE, OLLAMA and FORGEJO are the recorded ones (ops/install.sh records them first).
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
R=$(cd "$(dirname "$0")/.." && pwd); set -a; . "$R/ops/pins.txt"; set +a   # exported: Forgejo's and the runner's scripts read them
acc=${ACCESS:-}; unset AO_INST; . "$R/ops/instance.sh"; ACCESS=${acc:-$ACCESS} TS_KEY=${TS_KEY:-} CHECK=${BOX_CHECK:-}   # helpers and production's access; pgsu: the main cluster
case $ACCESS in local|tailscale) ;; *) echo "box: ACCESS is local or tailscale"; exit 2;; esac
[ -z "$TS_KEY" ] || { [ "$ACCESS" = tailscale ] && [ -s "$TS_KEY" ] && [ -z "$CHECK" ]; } || { echo "box: TS_KEY takes a non-empty file, with ACCESS=tailscale, without BOX_CHECK"; exit 1; }
fix() { [ -z "$CHECK" ]; }   # true when a missing part may be installed
box() { echo "RESULT box_$1=$2"; }

need=""; for p in postgresql jq acl rsync curl git podman restic; do dpkg -s "$p" >/dev/null 2>&1 || need="$need $p"; done
# a fresh cloud image has no package lists yet (M2 on a fresh VM: "podman has no installation candidate"), so the lists are read first whenever a package is missing
if [ -n "$need" ]; then fix || { echo "box: packages missing:$need. install.sh --box installs them."; exit 1; }; apt-get update -qq </dev/null >/dev/null; apt-get install -y $need </dev/null >/dev/null; fi
box packages ok
[ -d /usr/lib/postgresql/$POSTGRES_MAJOR ] && box postgres "$POSTGRES_MAJOR" || { echo "box: Postgres $POSTGRES_MAJOR is not installed (ops/pins.txt POSTGRES_MAJOR)"; exit 1; }
restarted=no
if fix; then
  # No WAL archive: the nightly backup (ops/nightly-backup.sh) dumps the databases, so a restore goes back to last night, not to any moment. archive_mode on with a
  # command of /bin/true (until 2026-12-12) archived nothing and only looked like an archive. Point-in-time recovery, when it is wanted, is its own item (WAL off the box).
  pgsu "ALTER SYSTEM SET archive_mode=off"; pgsu "ALTER SYSTEM RESET archive_command"; pgsu "SELECT pg_reload_conf()" >/dev/null
  sleep 1
  if [ "$(pgsu 'SELECT bool_or(pending_restart) FROM pg_settings')" = t ]; then systemctl restart postgresql; restarted=yes; fi
fi
echo "RESULT postgres_restarted=$restarted"
if [ "$PROFILE" = devbox ]; then   # root's Go: the CI user runs it (ops/install.sh). A source release installs it too (ops/build.sh); a dev-box layer on a product box gets it here.
  [ -x /usr/local/lib/paranoia/go/bin/go ] || ! fix || bash "$R/ops/build.sh" --go
  [ -x /usr/local/lib/paranoia/go/bin/go ] && box go "$(/usr/local/lib/paranoia/go/bin/go version | cut -d' ' -f3)" || box go "missing (ops/build.sh --go installs it)"
  # gitleaks for the merge gates' secret scan (ci/gates/secrets.sh), at the pin, read by root's and the CI user's gates
  gl=/usr/local/lib/paranoia/gitleaks; have=$("$gl" version 2>/dev/null || true)
  if [ -z "$have" ] && fix; then f=$(fetch "$GITLEAKS_URL" "$GITLEAKS_SHA256"); tar -xzf "$f" -C "$(dirname "$f")" gitleaks; install -m 0755 "$(dirname "$f")/gitleaks" "$gl"; rm -rf "$(dirname "$f")"; have=$("$gl" version); fi
  [ "$have" = "$GITLEAKS_VERSION" ] && box gitleaks "$have" || box gitleaks "${have:-missing} (pin $GITLEAKS_VERSION: left as it is)"
else box go "not used (profile product: prebuilt binaries)"; fi
have=$(dpkg-query -W -f '${Version}' openbao 2>/dev/null || true)
if [ -z "$have" ] && fix; then f=$(fetch "$OPENBAO_URL" "$OPENBAO_SHA256"); apt-get install -y "$f" </dev/null >/dev/null; rm -rf "$(dirname "$f")"; have=$(dpkg-query -W -f '${Version}' openbao); fi
case $have in "$OPENBAO_VERSION"*) box openbao "$have";; "") echo "box: OpenBao is not installed (ops/box.sh installs it)"; exit 1;; *) box openbao "$have (pin $OPENBAO_VERSION: left as it is; an upgrade is a card of its own)";; esac
# Ollama (memory embeddings): only when chosen (OLLAMA, ops/install.sh --ollama); without it hms answers by keyword
have=$(ollama --version 2>/dev/null | grep -o '[0-9][0-9.]*' | head -n 1 || true)
if [ "$OLLAMA" = no ]; then box ollama "${have:+$have, }not chosen (--ollama no${have:+: left as it is}; hms answers by keyword)"
else
if [ -z "$have" ] && fix; then
  dpkg -s zstd >/dev/null 2>&1 || apt-get install -y zstd </dev/null >/dev/null
  f=$(fetch "$OLLAMA_URL" "$OLLAMA_SHA256"); tar --use-compress-program=unzstd -xf "$f" -C /usr/local; rm -rf "$(dirname "$f")"
  id ollama >/dev/null 2>&1 || useradd -r -s /bin/false -U -m -d /usr/share/ollama ollama
  install -m 0644 "$R/ops/units/ollama.service" /etc/systemd/system/ollama.service; systemctl daemon-reload; systemctl enable --now ollama.service >/dev/null 2>&1
  for _ in $(seq 1 30); do curl -fs -m 2 http://127.0.0.1:11434/api/version >/dev/null && break; sleep 1; done; have=$OLLAMA_VERSION
fi
[ "$have" = "$OLLAMA_VERSION" ] && box ollama "$have" || box ollama "${have:-missing} (pin $OLLAMA_VERSION: left as it is)"
dig=$(curl -fs -m 5 http://127.0.0.1:11434/api/tags | jq -r --arg m "$OLLAMA_EMBED_MODEL" '.models[] | select(.name==$m) | .digest' 2>/dev/null || true)
if [ -z "$dig" ] && fix; then sudo -u ollama env HOME=/usr/share/ollama ollama pull "$OLLAMA_EMBED_MODEL" >/dev/null; dig=$(curl -fs -m 5 http://127.0.0.1:11434/api/tags | jq -r --arg m "$OLLAMA_EMBED_MODEL" '.models[] | select(.name==$m) | .digest'); fi
[ "$dig" = "$OLLAMA_EMBED_DIGEST" ] && box embed_model "$OLLAMA_EMBED_MODEL ok" || box embed_model "${dig:-missing} (pin $OLLAMA_EMBED_DIGEST; hms answers by keyword until it is there)"
fi
# tailscale (--access tailscale): the box's way in (Forgejo and AO answer on the tailnet; no public port). With --access local none of it is needed, installed or joined.
if [ "$ACCESS" = tailscale ]; then
  have=$(dpkg-query -W -f '${Version}' tailscale 2>/dev/null || true)
  if [ -z "$have" ] && fix; then
    . /etc/os-release; [ "$VERSION_CODENAME" = "$TAILSCALE_CODENAME" ] || { echo "box: this is Ubuntu $VERSION_CODENAME; ops/pins.txt pins tailscale's repository for $TAILSCALE_CODENAME"; exit 1; }
    f=$(fetch "$TAILSCALE_KEY_URL" "$TAILSCALE_KEY_SHA256"); install -m 0644 "$f" /usr/share/keyrings/tailscale-archive-keyring.gpg; rm -rf "$(dirname "$f")"
    printf 'deb [signed-by=/usr/share/keyrings/tailscale-archive-keyring.gpg] %s %s main\n' "$TAILSCALE_REPO" "$TAILSCALE_CODENAME" > /etc/apt/sources.list.d/tailscale.list
    apt-get update -qq </dev/null >/dev/null; apt-get install -y "tailscale=$TAILSCALE_VERSION" </dev/null >/dev/null; have=$(dpkg-query -W -f '${Version}' tailscale)
  fi
  case $have in "$TAILSCALE_VERSION") box tailscale "$have";; "") box tailscale "missing (ops/box.sh installs it)";; *) box tailscale "$have (pin $TAILSCALE_VERSION: left as it is)";; esac
  ts_on() { [ "$(tailscale status --json 2>/dev/null | jq -r .BackendState 2>/dev/null)" = Running ]; }
  if ! ts_on && fix; then
    [ -n "$TS_KEY" ] || { echo "box: this box is not on a tailnet: give TS_KEY=<file> (install.sh --tailscale-authkey: an auth key of the tailnet, in a root-only file)"; exit 1; }
    tailscale up --auth-key "file:$TS_KEY" >/dev/null || { echo "box: tailscale up did not join the tailnet with the key in $TS_KEY"; exit 1; }
  fi
  ts_on || { echo "box: the box is not on the tailnet (--access tailscale): install.sh --box --tailscale-authkey <file> joins it"; exit 1; }
  box tailnet "$(tailscale status --json | jq -r '.Self.DNSName' | sed 's/\.$//')"
else box tailscale "not used (--access local)"; fi
# Forgejo (D-6: bundled, optional; FORGEJO), and its runner only on a dev box (it runs Paranoia's own CI)
if [ "$FORGEJO" = no ]; then box forgejo "$([ -x /usr/local/bin/forgejo ] && echo "$(systemctl is-active forgejo.service 2>&1), not chosen: left as it is" || echo "not chosen (--forgejo no)")"
elif fix; then ACCESS=$ACCESS bash "$R/ops/forgejo/install.sh"
else box forgejo "$(systemctl is-active forgejo.service 2>&1) (checked only)"; fi
if [ "$PROFILE" != devbox ]; then box forgejo_runner "not used (profile product)"
elif fix; then
  # the runner builds the proxy's helper from its sources: this release's own (the files `git archive` would give)
  SRC_TGZ=$(tar -C "$R" --owner=0 --group=0 -cz ops/squid cmd/aclhelper go.mod | base64 -w0) bash "$R/ops/forgejo/runner.sh"
  bash "$R/ops/forgejo/gates-runner.sh"   # the merge gates' runner: host jobs as ao_ci (skips in words when ao_ci does not exist)
else box forgejo_runner "$(systemctl is-active forgejo-runner.service 2>&1)"; fi
