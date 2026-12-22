# Mount owner, folder session/ only: the owner's interactive Claude Code session on the box (AppRole owner-session, the owner's decision 2026-11-18, Mac exit).
# It writes the owner's working credentials there once and reads them on demand (ops/openbao/owner-session.sh). Nothing else of owner/, no sys/, no auth/.
path "owner/data/session/*"     { capabilities = ["create", "read", "update", "delete", "list"] }
path "owner/metadata/session/*" { capabilities = ["create", "read", "update", "delete", "list"] }
