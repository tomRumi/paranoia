# The owner's named OpenBao identity (userpass user "owner"): the three new mounts (agent_orchestrator, projects, owner), plus what the UI needs to list mounts.
# Only this identity can read or write owner/ (the owner's own logins and shared keys): no machine AppRole has a policy on it.
path "agent_orchestrator/*" { capabilities = ["create", "read", "update", "delete", "list", "patch"] }
path "projects/*"           { capabilities = ["create", "read", "update", "delete", "list", "patch"] }
path "owner/*"              { capabilities = ["create", "read", "update", "delete", "list", "patch"] }
path "sys/internal/ui/mounts"   { capabilities = ["read"] }
path "sys/internal/ui/mounts/*" { capabilities = ["read"] }
path "sys/mounts"               { capabilities = ["read"] }
