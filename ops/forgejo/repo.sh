#!/usr/bin/env bash
# The org, AO's repo, the bot's access and the protection of main and of the branch where cards collect, idempotent, through the Forgejo API as the site admin.
# Runs anywhere that reaches the instance (curl, jq). The admin password comes from the environment, never argv:
#   FJ_URL=https://<host>:<port> FJ_ADMIN_PASSWORD=... ops/forgejo/repo.sh
# The required checks: the smoke job and the merge gates (.forgejo/workflows/gates.yml: "<workflow> / <job id> (<event>)").
# The nightly workflow is off by default through its own `if: vars.NIGHTLY == 'on'` (.forgejo/workflows/nightly.yml); this script sets no variable and switches no workflow.
# Main's protection is set once main exists (push the repo first, then run this again).
# Protection (design: Forgejo integration): nobody pushes to main, admins included, so every change is a PR and the
# required checks always bind; the bot and the owner's admin account merge (FJ_MERGERS); the protected file patterns
# are the fence, its only definition: Forgejo refuses the bot a PR that touches them, and the owner's merge is the approval.
# The collecting branch (FJ_COLLECT, default next): a CI job's own token may push to any unprotected branch, so only the merge whitelist pushes or merges there
# (PAR-286). No required check and no protected file on purpose: with a required check Paranoia would wait for that one only, not for every workflow.
# apply_to_admins is off so that the owner's admin account gets Forgejo's merge button on a fence PR: an admin may override the protected files and the required
# checks on any PR (the owner's call per merge); the bot is no admin. Pushes stay refused for everyone: enable_push is off, which no admin overrides.
# Until the broker is its own binary (R38), every Go package is linked into it, so all Go (cmd, pkg, web, vendor, go.*) is fence.
# ci/gates/fence-covers-broker.sh checks these patterns cover the broker's import closure and what root runs (Forgejo's glob: a `*` stops at "/" and at ".").
# The fence = what root runs or installs (ops scripts, root halves, lock, gates that guard them, connectors run by the broker), the broker and walls, every workflow directory Forgejo reads (.forgejo, .gitea, .github), and the never-list screen.
set -euo pipefail
: "${FJ_URL:?FJ_URL missing}" "${FJ_ADMIN_PASSWORD:?FJ_ADMIN_PASSWORD missing}"
FJ_URL=${FJ_URL%/}
FJ_ADMIN=${FJ_ADMIN:-paranoia-admin} FJ_BOT=${FJ_BOT:-ao-bot} FJ_ORG=${FJ_ORG:-} FJ_REPO=${FJ_REPO:-}
# the org and repo: FJ_ORG/FJ_REPO, else the box's AO_SRC_REPO (ops/instance.sh), else paranoia/paranoia
src=$(sed -n 's/^AO_SRC_REPO=//p' /etc/ao_app/instance.env 2>/dev/null || true); [ -n "$src" ] || src=paranoia/paranoia
FJ_ORG=${FJ_ORG:-${src%%/*}} FJ_REPO=${FJ_REPO:-${src#*/}}
FJ_COLLECT=${FJ_COLLECT:-next}
FJ_MERGERS=${FJ_MERGERS:-$FJ_BOT;$FJ_ADMIN}   # merge whitelist, ';' separated
FJ_CHECKS=${FJ_CHECKS:-smoke / vet-build (push);gates / all (pull_request)}   # required status contexts, ';' separated
FJ_FENCE=${FJ_FENCE:-.forgejo/**;ci/features/**;ci/features.yaml;ci/chain.sh;ci/stack;ci/pw/**;ci/merge-gates.sh;ci/gates/merge-gates-selftest.sh;ops/autodeploy*.sh;ops/harness-stage.sh;ops/version.sh;ops/box.sh;cmd/**;pkg/**;web/**;vendor/**;go.mod;go.sum;ci/liveguard.sh;ci/live-writes.txt;ci/lib.sh;seed/projects/*/connector/**;ops/box-env.sh;ops/sync.sh;.gitea/**;.github/**;ops/release*.sh;ops/build.sh;ops/main-only.sh;ops/instance.sh;ops/versions.sh;ops/settle.sh;ops/config-export-*.*;ops/memory/**;connectors/**;ci/box/**;ci/lock.sh;ci/run.sh;ci/real/M56prod.sh;ci/gates/**;ops/deploy.sh;ops/install*.sh;ops/backup.sh;ops/nightly-backup.sh;ops/backup-parts.sh;ops/restore.sh;ops/box-check.sh;ops/install-boxcheck.sh;ops/pins.txt;ops/forgejo/**;ops/openbao/**;ops/squid/**;ops/units/**;pkg/broker/**;pkg/egress/**;pkg/secrets/**;pkg/seccomp/**;pkg/launcher/walls*.go;pkg/engine/commands.go;web/screens/setup/neverhosts.go}
changed=no

api() { # METHOD PATH [JSON]; sets $code and $body. The credential goes to curl on stdin.
  local cred="$FJ_ADMIN:$FJ_ADMIN_PASSWORD" out
  cred=${cred//\\/\\\\}; cred=${cred//\"/\\\"}
  out=$(printf 'user = "%s"\n' "$cred" | curl -sS -K - -X "$1" -H 'Content-Type: application/json' ${3:+--data-binary "$3"} \
          -w '\n%{http_code}' "$FJ_URL/api/v1$2")
  code=${out##*$'\n'} body=${out%$'\n'*}
}
must() { case $code in 2*) ;; *) echo "API $1: HTTP $code: $body"; exit 1;; esac; }

api GET /user; must "sign-in as $FJ_ADMIN"

api GET "/orgs/$FJ_ORG"
if [ "$code" = 404 ]; then
  api POST /orgs "$(jq -nc --arg o "$FJ_ORG" '{username: $o, visibility: "private"}')"; must "create org"; changed=yes
else must "read org"; fi

api GET "/repos/$FJ_ORG/$FJ_REPO"
if [ "$code" = 404 ]; then
  api POST "/orgs/$FJ_ORG/repos" "$(jq -nc --arg r "$FJ_REPO" '{name: $r, private: true, default_branch: "main"}')"; must "create repo"; changed=yes
else must "read repo"; fi

api GET "/repos/$FJ_ORG/$FJ_REPO/collaborators/$FJ_BOT/permission"
if [ "$(jq -r '.permission // empty' <<<"$body")" != write ]; then
  api PUT "/repos/$FJ_ORG/$FJ_REPO/collaborators/$FJ_BOT" '{"permission":"write"}'; must "add $FJ_BOT"; changed=yes
fi

want=$(jq -nc --arg mergers "$FJ_MERGERS" --arg checks "$FJ_CHECKS" --arg fence "$FJ_FENCE" '{
  rule_name: "main",
  enable_push: false, enable_push_whitelist: false, push_whitelist_usernames: [], push_whitelist_teams: [], push_whitelist_deploy_keys: false,
  enable_merge_whitelist: true, merge_whitelist_usernames: ($mergers | split(";")), merge_whitelist_teams: [],
  enable_status_check: true, status_check_contexts: ($checks | split(";")),
  apply_to_admins: false, protected_file_patterns: $fence, unprotected_file_patterns: "",
  required_approvals: 0, block_on_rejected_reviews: false, block_on_official_review_requests: false, block_on_outdated_branch: false,
  dismiss_stale_approvals: false, ignore_stale_approvals: false, require_signed_commits: false}')
# protect RULE_JSON NOT_YET: make the rule, or bring one that differs (set by hand) to it. NOT_YET=skip: a refusal to make it for a branch that does not exist is no failure.
protect() {
  local rule norm; rule=$(jq -r .rule_name <<<"$1")
  api GET "/repos/$FJ_ORG/$FJ_REPO/branch_protections/$rule"
  if [ "$code" = 404 ]; then
    api POST "/repos/$FJ_ORG/$FJ_REPO/branch_protections" "$1"
    case $code in 2*) changed=yes; return 0;; esac
    local why="HTTP $code: $body"
    if [ "${2:-}" = skip ]; then
      api GET "/repos/$FJ_ORG/$FJ_REPO/branches/$rule"
      [ "$code" != 404 ] || { echo "RESULT protection_$rule=skipped (no $rule yet: push it, then run again)"; return 0; }
    fi
    echo "API protect $rule: $why"; exit 1
  fi
  must "read protection of $rule"
  # Forgejo keeps whitelists in its own order: compare them as sets (an empty list may come back as null)
  norm='with_entries(.value |= if type == "array" then sort else . end)'
  if [ "$(jq -S --argjson w "$1" ". as \$h | \$w | with_entries(.value = (if \$h[.key] == null and (.value | type) == \"array\" then [] else \$h[.key] end)) | $norm" <<<"$body")" != "$(jq -S "$norm" <<<"$1")" ]; then
    api PATCH "/repos/$FJ_ORG/$FJ_REPO/branch_protections/$rule" "$(jq -c 'del(.rule_name)' <<<"$1")"; must "update protection of $rule"; changed=yes
  fi
}

api GET "/repos/$FJ_ORG/$FJ_REPO/branches/main"
if [ "$code" = 404 ]; then
  echo "RESULT protection=skipped (no main yet: push, then run again)"
else
  must "read main"
  # the first push into an empty repo makes the first pushed branch the default
  api GET "/repos/$FJ_ORG/$FJ_REPO"; must "read repo"
  if [ "$(jq -r .default_branch <<<"$body")" != main ]; then
    api PATCH "/repos/$FJ_ORG/$FJ_REPO" '{"default_branch":"main"}'; must "default branch"; changed=yes
  fi
  protect "$want"
  api GET "/repos/$FJ_ORG/$FJ_REPO/branch_protections/main"; must "read protection"
  echo "RESULT protection=$(jq -c '{rule_name, enable_push, enable_push_whitelist, push_whitelist_usernames, enable_merge_whitelist, merge_whitelist_usernames, enable_status_check, status_check_contexts, apply_to_admins, protected_file_patterns}' <<<"$body")"
  api GET "/repos/$FJ_ORG/$FJ_REPO/branches/main"; must "read main"
  echo "RESULT main_as_$FJ_ADMIN=$(jq -c '{protected, user_can_push, user_can_merge}' <<<"$body")"
fi
collect=$(jq -c --arg b "$FJ_COLLECT" '.rule_name = $b | .enable_push = true | .enable_push_whitelist = true | .push_whitelist_usernames = .merge_whitelist_usernames
  | .enable_status_check = false | .status_check_contexts = [] | .protected_file_patterns = ""' <<<"$want")
protect "$collect" skip
api GET "/repos/$FJ_ORG/$FJ_REPO/branch_protections/$FJ_COLLECT"
[ "$code" = 404 ] || { must "read protection of $FJ_COLLECT"; echo "RESULT protection_$FJ_COLLECT=$(jq -c '{rule_name, enable_push, enable_push_whitelist, push_whitelist_usernames, enable_merge_whitelist, merge_whitelist_usernames, enable_status_check, protected_file_patterns}' <<<"$body")"; }
echo "RESULT repo=$FJ_URL/$FJ_ORG/$FJ_REPO changed=$changed"
