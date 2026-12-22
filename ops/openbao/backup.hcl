# AppRole backup (ops/nightly-backup.sh, as root): the raft snapshot; the repositories' password, which its first run makes and never replaces (create, no update);
# and the off-box target the owner declares on Integrations → Credentials. Nothing else.
path "sys/storage/raft/snapshot" { capabilities = ["read"] }
path "agent_orchestrator/data/services/backup" { capabilities = ["create", "read"] }
path "agent_orchestrator/data/credentials/backup-offsite" { capabilities = ["read"] }
