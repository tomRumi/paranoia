# Mount agent_orchestrator: read values (the broker). No write, no delete.
path "agent_orchestrator/data/*"     { capabilities = ["read"] }
path "agent_orchestrator/metadata"   { capabilities = ["list"] }
path "agent_orchestrator/metadata/*" { capabilities = ["list", "read"] }
# the backup password alone rebuilds the install, vault and seal key included: root's backup role only (backup.hcl), never the broker.
path "agent_orchestrator/data/services/backup" { capabilities = ["deny"] }
