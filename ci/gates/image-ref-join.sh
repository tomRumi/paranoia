#!/usr/bin/env bash
# An image reference and its digest are joined by contract.PinnedImage and nowhere else (M4 exit rerun, 2026-11-20: ref+"@"+digest on a ref that already named a digest gave
# alpine@sha256:X@sha256:X, podman refused it, the template was never checked). A hand-made join is, in non-test Go code outside pkg/contract (pkg, cmd, web and the CI drivers under ci/),
# a string concatenation with "@" (`+ "@" +`, `+"@"+`, `"@" +`, `+ "@"`) or a format string that joins two values with "@" ("%s@%s", "%v@%v", "%s@%d" ...). In shell code (ci/, ops/) it is a
# "$ref@$digest" or "${ref}@${digest}" join of two variables. A join in SQL ('@'||image_digest) is the same fault and is caught too. Splitting (${ref%@*}, ${ref#*@}) is not a join.
# A test may build a ref by hand. Not a join: a branch and a commit (Branch + "@" + b.SHA), a card and a node in a log line (%s@%s of a state and a node name: write those with a name
# that is not a ref/digest, or list them in the exclusions below with the reason; the exclusions are exact lines, the state@node Sprintf of golden.go and model.go, never a whole file).
set -euo pipefail; cd "$(dirname "$0")/../.."
comment='^[^:]+:[0-9]+:[[:space:]]*(//|#)'
go=$(grep -rnE '\+ *"@"|"@" *\+|'"'"'@'"'"' *\|\||%[-+# 0-9.]*[a-zA-Z]@%[-+# 0-9.]*[a-zA-Z]' pkg cmd web ci --include='*.go' 2>/dev/null \
  | grep -vE '_test\.go:|^pkg/contract/contract\.go:' | grep -vE "$comment" \
  | grep -v 'Branch + "@" + b.SHA' | grep -vF -e 'v.Key, v.State, v.Node, v.Stage, v.Placement' -e 'c.id, c.state, c.node, c.stage, c.tag' || true)
sh=$(grep -rnE '\$\{?[a-zA-Z_]*(ref|REF|image|IMAGE|img|IMG)[a-zA-Z_]*\}?@\$\{?[a-zA-Z_]*(dig|DIG|sha|SHA)[a-zA-Z_]*|%s@%s' ci ops --include='*.sh' 2>/dev/null | grep -vE "$comment|^ci/gates/image-ref-join.sh:" || true)
bad="$go${go:+${sh:+$'\n'}}$sh"
[ -z "$bad" ] || { echo "image-ref-join: a reference and a digest are joined by hand; use contract.PinnedImage:"; echo "$bad"; exit 1; }
echo "image-ref-join ok"
