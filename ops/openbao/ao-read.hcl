# Mount agent_orchestrator: read values (the broker). No write, no delete.
path "agent_orchestrator/data/*"     { capabilities = ["read"] }
path "agent_orchestrator/metadata"   { capabilities = ["list"] }
path "agent_orchestrator/metadata/*" { capabilities = ["list", "read"] }
