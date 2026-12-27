-- compat: additive
-- An SSH server can be held to a list of allowed commands (PAR-222). A server with a list also has an address of its own, builtin://ssh-listed, which a release before this one
-- cannot connect to: it would otherwise read the row as an SSH server without a list and run any command. The check ties the two together.
-- Going back to an older release leaves a listed server unusable there. To use it there with any command, the undo drops the list.
-- down: ALTER TABLE ao.mcp_servers DROP CONSTRAINT mcp_servers_ssh_list_check;
-- down: UPDATE ao.mcp_servers SET url='builtin://ssh' WHERE url='builtin://ssh-listed';
-- down: ALTER TABLE ao.mcp_servers DROP COLUMN ssh_commands;
-- down: DELETE FROM ao.schema_version WHERE version=771;
SET search_path = ao;

ALTER TABLE mcp_servers ADD COLUMN ssh_commands text[];
ALTER TABLE mcp_servers ADD CONSTRAINT mcp_servers_ssh_list_check CHECK (
    (ssh_commands IS NULL AND url IS DISTINCT FROM 'builtin://ssh-listed')
    OR (ssh_commands IS NOT NULL AND cardinality(ssh_commands) > 0 AND url IS NOT DISTINCT FROM 'builtin://ssh-listed'));
