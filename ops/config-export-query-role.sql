-- ops/config-export-query-role.sql : the database role ao_query and the function ao.deputy_query behind the deputy-owner's query_db tool (pkg/deputy/tools query.go). The name is the
-- fence's pattern (ops/config-export-*.*): root runs this file, as ops/config-export-role.sh runs ao_export's. Run in one transaction as postgres after every migrate; a second run
-- changes nothing.
--
-- Why a function and not SET ROLE: a role the app SETs into is left again by a query (select set_config('role', 'none', true) puts the app's own rights back, and query_to_xml then
-- reads anything). Inside a SECURITY DEFINER function the server refuses that ("cannot set parameter role within security-definer function"), so the function is owned by ao_query,
-- which has SELECT on what a reader of the database may see and nothing else, and every statement the caller sends runs as ao_query.
--
-- ao_query reads by an allow-list: a table or column a migration adds is closed until it is named here (pkg/deputy/tools TestQueryRoleGrants fails on a table nobody can read).
-- Closed on purpose, for secret material or a token:
--   ao.users           password_hash (argon2id), ntfy_topic (the owner's phone-push topic: whoever knows it can read and write it)
--   ao.auth_sessions   the whole table (session token hashes)
--   ao.first_run_tokens the whole table (first-run token hashes)
--   ao.file_trash      the whole table (the queue of deleted sessions' files: nothing a reader asks about)
--   ao.secret_refs     bao_path, bao_field (where a secret is in the vault)
--   ao.mcp_servers     cred_path, cred_field (the vault location of a credential), url and command (free text an owner may paste a token into), ssh_commands (the owner's free text as well)
--   ao.alerts          push_config (the push server and topic an alert went out with)
--   ao.runs            grant_json (the run's vault references and file names)
--   ao.memory_record, ao.memory_baseline, ao.memory_submit   the whole tables (memory_record holds notes' texts, which are agents' words about their projects)
DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_query') THEN CREATE ROLE ao_query NOLOGIN; END IF; END $$;
ALTER ROLE ao_query NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
REVOKE ALL ON ALL TABLES IN SCHEMA ao FROM ao_query;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA ao FROM ao_query;
GRANT USAGE ON SCHEMA ao TO ao_query;
GRANT SELECT ON ao.actors, ao.agent_sessions, ao.agent_versions, ao.agents, ao.alert_look_items, ao.alert_looks, ao.artifacts, ao.build_bases, ao.build_cache, ao.card_criteria, ao.card_proposals, ao.card_scratch, ao.card_tags, ao.card_waits, ao.cards, ao.chats, ao.code_hosts, ao.commands, ao.decisions, ao.deputy_wakes,
  ao.deputy_check_latest, ao.deputy_checks, ao.effects, ao.egress_cursor, ao.egress_gaps, ao.egress_hosts, ao.egress_refusals, ao.env_slots_0701, ao.env_versions, ao.envs,
  ao.evidence, ao.evidence_files, ao.goals_versions, ao.harness_versions, ao.history, ao.image_checks, ao.inbox_items, ao.instruction_versions, ao.log_lines, ao.mcp_tools,
  ao.message_attachments, ao.messages, ao.project_image_builds, ao.project_image_versions, ao.project_provision, ao.project_runs, ao.project_targets, ao.projects, ao.proposals, ao.provider_models, ao.providers, ao.research_scratch, ao.run_memory,
  ao.run_networks, ao.schedules, ao.schema_version, ao.settings, ao.skill_sources, ao.tags, ao.tool_calls, ao.workflow_bound_0704, ao.workflow_copy_0704, ao.workflow_versions, ao.workflows TO ao_query;
GRANT SELECT (id, login, display_name, role, notify, disabled_at) ON ao.users TO ao_query;
GRANT SELECT (id, name, last_used_at, last_used_by, connector_only, kind, label, created_by, removed_at, session_chat) ON ao.secret_refs TO ao_query;
-- not pin: it holds the server's address, which mcp_servers.url keeps closed
GRANT SELECT (id, chat_id, server_id, ssh_user, ssh_host, reason, state, run_id, requested_at, decided_by, decided_at, closed_at, scheme, cred_ref_id, user_ref_id, known_hosts, fingerprint,
  confirmed_research) ON ao.session_access TO ao_query;
GRANT SELECT (id, key, episode, cause, text, opened_at, resolved_at, resolved_by, resolve_note, acked_by, acked_at, pushed_at, attempts, next_try_at, push_error, project_id) ON ao.alerts TO ao_query;
GRANT SELECT (id, name, transport, rw_secret_ref_id, ro_secret_ref_id, ro_strategy, require_tools, last_check_at, last_check_ok, last_check_text, auth_scheme, user_secret_ref_id, probe,
  tools, all_runs, keeps, note, written_by, agent_id, project_id, last_check_class, last_check_detail, removed_at) ON ao.mcp_servers TO ao_query;
GRANT SELECT (id, run_key, kind, project_id, card_id, chat_id, session_id, agent_id, node_id, stage_key, attempt, phase, status, fail_tag, reason, mode, agent_version_id,
  common_version_id, project_instr_ver_id, workflow_version_id, env_version_id, image_digest, harness_version_id, skills_commit, provider_id, model, effort, container_name,
  network_name, subnet_octet, slot_pool, socket_dir, exit_code, stop_reason, cancel_requested_at, log_offset, model_calls, input_tokens, output_tokens, cache_tokens, turns, result,
  created_at, started_at, ended_at, role_hashes, goals_version_id, work_back_at, recall_status, recall_md, resolved_models, skill_commits, plan, received, research_marked, open_egress, writes_held, research_suspect, log_deleted_at, cache_base_id) ON ao.runs TO ao_query;
-- a card's research: which question of which run, and how it went; never its text, which comes from the open web (PAR-170)
GRANT SELECT (id, card_id, run_id, research_run_id, state, screen_outcome, screen_score, created_at, closed_at, given_run_id) ON ao.card_research TO ao_query;

-- a run_check command: how it ended; never the command or its output, which may hold what the run read
GRANT SELECT (id, run_id, card_id, state, exit_code, why, created_at, closed_at) ON ao.run_checks TO ao_query;

-- Research text is not readable by ao_query (slice 10C): research() and the late-answer note, which both research-mark the deputy-owner's turn, are the only ways it reaches the
-- deputy-owner. Rows, not columns, carry it, so it is closed by row-level security: a permissive policy keeps every row for every other role (the app, the broker, the export), and a
-- restrictive one, for ao_query only, leaves out
--   ao.messages   a research line (question or answer, with research_answer), and every line of a run that had open egress (the researcher's answers in a chat with it);
--   ao.log_lines  and ao.tool_calls: the rows of such a run;
-- and, so that a memory note set aside is read only by the run that decides it (PAR-178): ao.proposals' notes, the thread lines about them, and every row of a chat that decides them;
-- and every row of a chat that curates memory (PAR-232), whose messages are the notes.
-- The key is the run's own open_egress (set when the walls let the run out) or writes_held (a turn of a session about a project, held like one), not its agent version's switches: an edit of the agent's reach after the run must not make what it read on
-- the open web readable. An attended chat turn let out on the open web counts too: its text may carry web text. The runs themselves (their metadata) stay readable. The table owner
-- (ao_owner, the migrations) is not subject to the policies; pg_dump runs as postgres, which bypasses them.
CREATE OR REPLACE FUNCTION ao.web_text_run(run bigint) RETURNS boolean LANGUAGE sql STABLE SET search_path = ao, pg_catalog AS $f$
  SELECT EXISTS (SELECT 1 FROM ao.runs r LEFT JOIN ao.chats c ON c.id = r.chat_id WHERE r.id = run AND (r.open_egress OR r.writes_held OR c.decides_notes OR c.curates_step<>''))
$f$;
REVOKE ALL ON FUNCTION ao.web_text_run(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ao.web_text_run(bigint) TO ao_query;
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['messages', 'log_lines', 'tool_calls', 'proposals'] LOOP
    EXECUTE format('ALTER TABLE ao.%I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('DROP POLICY IF EXISTS every_row ON ao.%I', t);
    EXECUTE format('CREATE POLICY every_row ON ao.%I AS PERMISSIVE FOR ALL TO PUBLIC USING (true) WITH CHECK (true)', t);
    EXECUTE format('DROP POLICY IF EXISTS no_research_text ON ao.%I', t);
  END LOOP;
END $$;
CREATE POLICY no_research_text ON ao.messages AS RESTRICTIVE FOR SELECT TO ao_query
  USING (research IS NULL AND research_answer IS NULL AND NOT memory_note AND (run_id IS NULL OR NOT ao.web_text_run(run_id))
    AND NOT EXISTS (SELECT 1 FROM ao.chats c WHERE c.id = chat_id AND (c.decides_notes OR c.curates_step<>'')));
-- a memory note of a held run (PAR-178) is its text until the deputy-owner's own run has decided it, and the verdict's reason
CREATE POLICY no_research_text ON ao.proposals AS RESTRICTIVE FOR SELECT TO ao_query USING (kind <> 'note');
CREATE POLICY no_research_text ON ao.log_lines AS RESTRICTIVE FOR SELECT TO ao_query USING (NOT ao.web_text_run(run_id));
CREATE POLICY no_research_text ON ao.tool_calls AS RESTRICTIVE FOR SELECT TO ao_query USING (run_id IS NULL OR NOT ao.web_text_run(run_id));

-- The one entry point: the caller's text is a subquery of a statement the function builds, so it can only be a query (a second statement is a syntax error, and a data-modifying WITH is
-- refused by STABLE and by ao_query's lack of any write grant). At most max_rows rows (the answer says when more were there), and an answer of at most max_bytes.
CREATE OR REPLACE FUNCTION ao.deputy_query(q text, max_rows int, max_bytes int) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = ao, pg_catalog AS $f$
DECLARE r jsonb; n int; sz int;
BEGIN
  IF max_rows IS NULL OR max_rows < 1 OR max_rows > 1000 OR max_bytes IS NULL OR max_bytes < 1 THEN
    RAISE EXCEPTION 'deputy_query: max_rows is 1 to 1000 and max_bytes at least 1' USING ERRCODE = '22023';
  END IF;
  EXECUTE format('SELECT coalesce(jsonb_agg(to_jsonb(s)), ''[]''::jsonb), count(*) FROM (SELECT * FROM (%s) t LIMIT %s) s', q, max_rows + 1) INTO r, n;
  IF n > max_rows THEN r := r - max_rows; END IF;
  sz := octet_length(r::text);
  IF sz > max_bytes THEN
    RAISE EXCEPTION 'the answer is too large: % bytes, over the % allowed; select fewer columns or rows', sz, max_bytes USING ERRCODE = '54000';
  END IF;
  RETURN jsonb_build_object('rows', r, 'row_cap', max_rows, 'truncated', n > max_rows);
END $f$;
ALTER FUNCTION ao.deputy_query(text, int, int) OWNER TO ao_query;
REVOKE ALL ON FUNCTION ao.deputy_query(text, int, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ao.deputy_query(text, int, int) TO ao_app;
