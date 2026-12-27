# Mount agent_orchestrator: add and replace values, see names and versions, never read a value back (the app's secrets screen, via the broker's separate writer).
# delete on a project's memory entry: a project's delete removes its namespace's tokens (pkg/broker purge.go).
# delete on the credentials', code hosts' and providers' entries: the Credentials page's Remove destroys the entry of a credential nothing uses (owner only, recorded; design M3 Q3,
# pkg/broker admin.go destroySecret). Agents' entries and the services' own are never deleted here.
path "agent_orchestrator/data/*"     { capabilities = ["create", "update"] }
path "agent_orchestrator/metadata"   { capabilities = ["list"] }
path "agent_orchestrator/metadata/*" { capabilities = ["list", "read"] }
path "agent_orchestrator/metadata/memory/ao-p-*" { capabilities = ["list", "read", "delete"] }
path "agent_orchestrator/metadata/credentials/*" { capabilities = ["list", "read", "delete"] }
path "agent_orchestrator/metadata/codehosts/*"   { capabilities = ["list", "read", "delete"] }
path "agent_orchestrator/metadata/providers/*"   { capabilities = ["list", "read", "delete"] }
# the backup password alone rebuilds the install, vault and seal key included: root's backup role only (backup.hcl), never the broker.
path "agent_orchestrator/data/services/backup" { capabilities = ["deny"] }
