-- compat: breaking
-- 0747: the baseline. The schema and the product's own default rows as the 74 migrations 0001-0747 left them on a fresh database, in one file
-- (owner, 2026-12-17: squash at release 1; reset-not-convert). Made with pg_dump -n ao --no-owner --inserts of a database migrated from those files,
-- and checked equal to it: a database at 0747 (any box that ran them) applies nothing here, a fresh one gets the same schema in one step.
-- The runner applies it as ao_owner (roles: CREATE ROLE ao_owner NOLOGIN; ao_app LOGIN; ao_broker LOGIN; GRANT ao_owner TO ao_app WITH INHERIT FALSE, SET TRUE;
-- GRANT CREATE ON DATABASE <db> TO ao_owner), so every object is ao_owner's. The SETs are LOCAL: the next migration runs with the session's own settings.
SET LOCAL statement_timeout = 0;
SET LOCAL lock_timeout = 0;
SET LOCAL idle_in_transaction_session_timeout = 0;
SET LOCAL transaction_timeout = 0;
SET LOCAL client_encoding = 'UTF8';
SET LOCAL standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', true);
SET LOCAL check_function_bodies = false;
SET LOCAL xmloption = content;
SET LOCAL client_min_messages = warning;
SET LOCAL row_security = off;

CREATE SCHEMA ao;

CREATE FUNCTION ao.card_inbox_in_step() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF OLD.state = 'waiting_gate' AND (NEW.state <> 'waiting_gate' OR NEW.engine_node IS DISTINCT FROM OLD.engine_node
      OR NEW.placement_seq <> OLD.placement_seq OR NEW.gate_seq <> OLD.gate_seq) THEN
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='approval' AND status='open' RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'gate','gate.withdrawn',NEW.project_id,NEW.id,'approval request closed: the card is no longer at that gate' FROM c;
  END IF;
  IF OLD.state = 'blocked' AND NEW.state <> 'blocked' THEN
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='failure' AND status='open' RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'card','inbox.closed',NEW.project_id,NEW.id,'failure notice closed: the card is no longer blocked' FROM c;
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='decision' AND status='open'
                 AND decision_id IN (SELECT id FROM ao.decisions WHERE kind='engine') RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'card','inbox.closed',NEW.project_id,NEW.id,'question closed: the card is no longer blocked' FROM c;
    UPDATE ao.decisions SET status='superseded' WHERE card_id=NEW.id AND kind='engine' AND status='waiting';
  END IF;
  IF OLD.state IN ('starting','running','waiting_owner') AND NOT (NEW.state IN ('starting','running','waiting_owner') AND NEW.engine_node IS NOT DISTINCT FROM OLD.engine_node
      AND NEW.placement_seq = OLD.placement_seq) THEN
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='question' AND status='open' RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'card','inbox.closed',NEW.project_id,NEW.id,'agent question closed: the card is no longer waiting for that answer' FROM c;
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION ao.card_not_in_system() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM ao.projects WHERE id = NEW.project_id AND kind='system') THEN
    RAISE EXCEPTION 'AO itself (the system project) takes no cards. File the card in a project.' USING ERRCODE = 'AO422';
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION ao.deputy_check_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'DELETE' AND coalesce(current_setting('ao.purge_project', true), '') <> '' THEN RETURN OLD; END IF;
  IF OLD.verdict IS NOT NULL THEN
    RAISE EXCEPTION 'deputy check % is recorded (%); a recorded verdict does not change', OLD.id, OLD.verdict;
  END IF;
  IF TG_OP = 'DELETE' THEN
    RETURN OLD;
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION ao.goals_versions_no_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF TG_OP = 'DELETE' AND OLD.project_id::text = current_setting('ao.purge_project', true) THEN RETURN OLD; END IF;
  RAISE EXCEPTION 'a version of the goals is never changed';
END $$;

CREATE FUNCTION ao.history_no_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN RAISE EXCEPTION 'history is append-only'; END $$;

CREATE FUNCTION ao.mcp_server_project(rw bigint, ro bigint, usr bigint) RETURNS bigint
    LANGUAGE sql STABLE
    AS $$
  SELECT p.id FROM ao.secret_refs r JOIN ao.projects p ON split_part(r.bao_path,'/',1)='projects' AND p.slug=split_part(r.bao_path,'/',2)
  WHERE r.id IN (rw, ro, usr) ORDER BY p.id LIMIT 1
$$;

CREATE FUNCTION ao.mcp_servers_scope() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.project_id IS NULL AND NOT NEW.all_runs AND NEW.agent_id IS NULL THEN
    NEW.project_id := ao.mcp_server_project(NEW.rw_secret_ref_id, NEW.ro_secret_ref_id, NEW.user_secret_ref_id);
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION ao.project_goals_versioned() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE last text; ver integer; actor bigint; body text;
BEGIN
  body := btrim(replace(NEW.goals, E'\r\n', E'\n'));
  IF body = '' THEN RETURN NEW; END IF;      -- empty goals are no text worth a version; readiness refuses a run without goals in words
  SELECT body_md, version INTO last, ver FROM ao.goals_versions WHERE project_id = NEW.id ORDER BY version DESC LIMIT 1;
  IF last IS NOT DISTINCT FROM body THEN RETURN NEW; END IF;
  actor := coalesce(nullif(current_setting('ao.actor', true), '')::bigint, (SELECT id FROM ao.actors WHERE name = 'system' LIMIT 1));
  IF actor IS NULL THEN RETURN NEW; END IF;  -- a database with no actors yet (a test fixture): the text is kept, a run falls back to it
  INSERT INTO ao.goals_versions(project_id, version, body_md, sha, note, created_by)
    VALUES (NEW.id, coalesce(ver, 0) + 1, body, encode(sha256(convert_to(body, 'UTF8')), 'hex'), CASE WHEN ver IS NULL THEN 'first version' ELSE 'setup page' END, actor);
  RETURN NEW;
END $$;

CREATE FUNCTION ao.project_has_env() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE p ao.projects;
BEGIN
  IF TG_TABLE_NAME = 'projects' THEN
    SELECT * INTO p FROM ao.projects WHERE id = NEW.id;
  ELSE
    SELECT * INTO p FROM ao.projects WHERE id = OLD.project_id;
  END IF;
  IF p.id IS NOT NULL AND p.archived_at IS NULL AND NOT EXISTS (SELECT 1 FROM ao.envs WHERE project_id = p.id) THEN
    RAISE EXCEPTION 'The project % has no environment of its own; a project is made with its environment, in one step.', p.slug USING ERRCODE = 'AO422';
  END IF;
  IF TG_TABLE_NAME = 'envs' AND OLD.kind='template' AND NOT EXISTS (SELECT 1 FROM ao.envs WHERE kind='template') THEN
    RAISE EXCEPTION 'The template environment cannot go: every new project copies it.' USING ERRCODE = 'AO422';
  END IF;
  RETURN NULL;
END $$;

CREATE FUNCTION ao.project_system_inactive() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.kind='system' AND NEW.active THEN
    RAISE EXCEPTION 'AO itself (the system project) is never active: it runs no cards, only chats and the deputy.' USING ERRCODE = 'AO422';
  END IF;
  IF NEW.kind='system' AND TG_OP='UPDATE' AND OLD.kind<>'system' AND EXISTS (SELECT 1 FROM ao.cards WHERE project_id = NEW.id) THEN
    RAISE EXCEPTION 'A project with cards cannot become the system project, which takes no cards.' USING ERRCODE = 'AO422';
  END IF;
  RETURN NEW;
END $$;

CREATE FUNCTION ao.repair_inbox_in_step() RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
  WITH c AS (UPDATE ao.inbox_items i SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
             WHERE i.kind='approval' AND i.status='open' AND i.card_id IS NOT NULL
               AND NOT EXISTS (SELECT 1 FROM ao.cards k WHERE k.id=i.card_id AND k.state='waiting_gate' AND k.engine_node IS NOT DISTINCT FROM i.gate_node_id)
             RETURNING i.card_id, i.from_actor)
  INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
    SELECT c.from_actor,'gate','gate.withdrawn',k.project_id,k.id,'approval request closed: the card was no longer at that gate' FROM c JOIN ao.cards k ON k.id=c.card_id;
  WITH c AS (UPDATE ao.inbox_items i SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
             WHERE i.kind='failure' AND i.status='open' AND i.card_id IS NOT NULL
               AND NOT EXISTS (SELECT 1 FROM ao.cards k WHERE k.id=i.card_id AND k.state='blocked')
             RETURNING i.card_id, i.from_actor)
  INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
    SELECT c.from_actor,'card','inbox.closed',k.project_id,k.id,'failure notice closed: the card was no longer blocked' FROM c JOIN ao.cards k ON k.id=c.card_id;
END $$;

CREATE FUNCTION ao.secret_refs_class() RETURNS trigger
    LANGUAGE plpgsql
    AS $_$
BEGIN
  IF NEW.kind = 'tool' THEN
    IF (NEW.bao_path NOT LIKE 'projects/%' AND NEW.bao_path ~ '^[^/]+/(memory|services)/') OR NEW.bao_path ~ '^projects/[^/]+/expected-keys$' THEN
      NEW.kind := 'managed';
    ELSIF NEW.bao_path NOT LIKE 'projects/%' AND NEW.bao_path ~ '^[^/]+/providers/' THEN
      NEW.kind := 'provider_key';
    END IF;
  END IF;
  RETURN NEW;
END $_$;

CREATE FUNCTION ao.workflow_version_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.graph IS DISTINCT FROM OLD.graph OR NEW.graph_sha256 IS DISTINCT FROM OLD.graph_sha256 OR NEW.workflow_id IS DISTINCT FROM OLD.workflow_id OR NEW.version IS DISTINCT FROM OLD.version
     OR NEW.template_version_id IS DISTINCT FROM OLD.template_version_id THEN
    RAISE EXCEPTION 'a workflow version is immutable; save a new version instead';
  END IF;
  RETURN NEW;
END $$;

SET LOCAL default_tablespace = '';

SET LOCAL default_table_access_method = heap;

CREATE TABLE ao.actors (
    id bigint NOT NULL,
    kind text NOT NULL,
    name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT actors_kind_check CHECK ((kind = ANY (ARRAY['user'::text, 'agent'::text, 'system'::text])))
);

ALTER TABLE ao.actors ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.actors_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.agent_sessions (
    id bigint NOT NULL,
    agent_id bigint NOT NULL,
    scope text NOT NULL,
    card_id bigint,
    chat_id bigint,
    harness_name text NOT NULL,
    dir text NOT NULL,
    state text DEFAULT 'open'::text NOT NULL,
    turns integer DEFAULT 0 NOT NULL,
    rolled_from_id bigint,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_active_at timestamp with time zone DEFAULT now() NOT NULL,
    closed_at timestamp with time zone,
    transcript_artifact_id bigint,
    CONSTRAINT agent_sessions_scope_check CHECK ((scope = ANY (ARRAY['card'::text, 'resident'::text, 'chat'::text]))),
    CONSTRAINT agent_sessions_state_check CHECK ((state = ANY (ARRAY['open'::text, 'closed'::text])))
);

ALTER TABLE ao.agent_sessions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.agent_sessions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.agent_versions (
    id bigint NOT NULL,
    agent_id bigint NOT NULL,
    version integer NOT NULL,
    instructions_md text NOT NULL,
    instructions_sha text NOT NULL,
    provider_id bigint NOT NULL,
    model text NOT NULL,
    effort text NOT NULL,
    harness_name text NOT NULL,
    default_env_id bigint,
    max_turns integer,
    skills text[] DEFAULT '{}'::text[] NOT NULL,
    skill_write boolean DEFAULT false NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    subagent_model text,
    permissions jsonb NOT NULL,
    open_web boolean DEFAULT false NOT NULL,
    accept_token_exposure boolean DEFAULT false NOT NULL,
    no_tool_servers boolean DEFAULT false NOT NULL,
    browser boolean DEFAULT false NOT NULL,
    CONSTRAINT agent_versions_effort_check CHECK ((effort = ANY (ARRAY['low'::text, 'medium'::text, 'high'::text, 'max'::text]))),
    CONSTRAINT agent_versions_instructions_md_check CHECK ((length(TRIM(BOTH FROM instructions_md)) > 0)),
    CONSTRAINT agent_versions_max_turns_check CHECK ((max_turns > 0))
);

ALTER TABLE ao.agent_versions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.agent_versions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.agents (
    id bigint NOT NULL,
    name text NOT NULL,
    role_summary text DEFAULT ''::text NOT NULL,
    move_role text NOT NULL,
    session_mode text DEFAULT 'normal'::text NOT NULL,
    archived_at timestamp with time zone,
    current_version_id bigint,
    CONSTRAINT agents_session_mode_check CHECK ((session_mode = ANY (ARRAY['normal'::text, 'listening'::text])))
);

CREATE TABLE ao.alerts (
    id bigint NOT NULL,
    key text NOT NULL,
    episode integer NOT NULL,
    cause text NOT NULL,
    text text NOT NULL,
    opened_at timestamp with time zone DEFAULT now() NOT NULL,
    resolved_at timestamp with time zone,
    resolved_by text,
    resolve_note text,
    acked_by text,
    acked_at timestamp with time zone,
    pushed_at timestamp with time zone,
    attempts integer DEFAULT 0 NOT NULL,
    next_try_at timestamp with time zone DEFAULT now() NOT NULL,
    push_error text,
    push_config text,
    CONSTRAINT alerts_key_check CHECK ((key <> ''::text))
);

ALTER TABLE ao.alerts ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.alerts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.artifacts (
    id bigint NOT NULL,
    sha256 text NOT NULL,
    file_name text NOT NULL,
    mime text NOT NULL,
    size_bytes bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ao.artifacts ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.artifacts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.auth_sessions (
    token_sha256 text NOT NULL,
    user_id bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    user_agent text
);

CREATE TABLE ao.card_criteria (
    card bigint NOT NULL,
    id text NOT NULL,
    ordinal integer NOT NULL,
    text text NOT NULL,
    passed boolean,
    set_by text,
    set_at timestamp with time zone,
    graded_text text,
    CONSTRAINT card_criteria_id_check CHECK ((id ~ '^A[0-9]+$'::text)),
    CONSTRAINT card_criteria_text_check CHECK ((btrim(text) <> ''::text))
);

CREATE TABLE ao.cards (
    id bigint NOT NULL,
    project_id bigint NOT NULL,
    uid uuid DEFAULT gen_random_uuid() NOT NULL,
    no integer NOT NULL,
    title text NOT NULL,
    body_md text DEFAULT ''::text NOT NULL,
    scope_md text,
    priority text DEFAULT 'normal'::text NOT NULL,
    stage_key text NOT NULL,
    backlog_list text DEFAULT 'qualified'::text NOT NULL,
    parent_card_id bigint,
    child_position integer,
    linked_from_card_id bigint,
    workflow_version_id bigint,
    placement_seq integer DEFAULT 0 NOT NULL,
    engine_node text,
    rounds jsonb DEFAULT '{}'::jsonb NOT NULL,
    state text DEFAULT 'idle'::text NOT NULL,
    state_detail text DEFAULT ''::text NOT NULL,
    due_at timestamp with time zone,
    attempts integer DEFAULT 0 NOT NULL,
    claimed_until timestamp with time zone,
    waiting_since timestamp with time zone,
    wip_held boolean DEFAULT false NOT NULL,
    blocked_tag text,
    blocked_from_stage text,
    assignee_agent_id bigint,
    origin_key text,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    done_at timestamp with time zone,
    last_error text,
    gate_seq integer DEFAULT 0 NOT NULL,
    restore_key text,
    criteria_seq integer DEFAULT 0 NOT NULL,
    blocked_fix jsonb,
    CONSTRAINT cards_backlog_list_check CHECK ((backlog_list = ANY (ARRAY['qualified'::text, 'later'::text]))),
    CONSTRAINT cards_blocked_fix_check CHECK (((blocked_fix IS NULL) OR ((jsonb_typeof(blocked_fix) = 'object'::text) AND (blocked_fix ? 'href'::text) AND (blocked_fix ? 'label'::text)))),
    CONSTRAINT cards_blocked_tag_check CHECK ((blocked_tag = ANY (ARRAY['AGENT'::text, 'INFRA'::text, 'OWNER'::text]))),
    CONSTRAINT cards_priority_check CHECK ((priority = ANY (ARRAY['low'::text, 'normal'::text, 'high'::text]))),
    CONSTRAINT cards_state_check CHECK ((state = ANY (ARRAY['idle'::text, 'ready'::text, 'starting'::text, 'running'::text, 'waiting_wip'::text, 'waiting_slot'::text, 'waiting_gate'::text, 'waiting_owner'::text, 'waiting_infra'::text, 'waiting_provider'::text, 'waiting_children'::text, 'blocked'::text, 'done'::text])))
);

COMMENT ON COLUMN ao.cards.blocked_fix IS 'the page that fixes the block, {"href": "/health#box-images", "label": "Open Box images"}, from the readiness finding (ready.Problem.Fix); NULL: the default for the tag';

ALTER TABLE ao.cards ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.cards_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.chats (
    id bigint NOT NULL,
    agent_id bigint NOT NULL,
    project_id bigint,
    title text DEFAULT ''::text NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    schedule_id bigint
);

ALTER TABLE ao.chats ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.chats_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.code_hosts (
    id bigint NOT NULL,
    name text NOT NULL,
    module text NOT NULL,
    web_url text NOT NULL,
    api_url text NOT NULL,
    bundled boolean DEFAULT false NOT NULL,
    host_config jsonb NOT NULL,
    token_ref_id bigint,
    webhook_ref_id bigint,
    bot_login text DEFAULT ''::text NOT NULL,
    scopes text[],
    last_check_at timestamp with time zone,
    last_check_ok boolean,
    last_check_text text DEFAULT ''::text NOT NULL,
    written_by bigint,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_check_class text DEFAULT ''::text NOT NULL,
    last_check_detail text DEFAULT ''::text NOT NULL,
    removed_at timestamp with time zone,
    CONSTRAINT code_hosts_api_url_check CHECK ((api_url ~ '^https?://[^?#@ ]+$'::text)),
    CONSTRAINT code_hosts_host_config_check CHECK (((jsonb_typeof(host_config) = 'object'::text) AND (host_config ? 'url_key'::text) AND (host_config ? 'repo_key'::text) AND (host_config ? 'token_env'::text))),
    CONSTRAINT code_hosts_module_check CHECK ((module ~ '^[a-z0-9][a-z0-9-]{0,40}$'::text)),
    CONSTRAINT code_hosts_name_check CHECK (((name ~ '^[a-z0-9]+(-[a-z0-9]+)*$'::text) AND (length(name) <= 40))),
    CONSTRAINT code_hosts_web_url_check CHECK ((web_url ~ '^https?://[^/?#@ ]+$'::text))
);

COMMENT ON TABLE ao.code_hosts IS 'registered code hosts (design v3 M3 §5.2): a code-profile connector, its address and its bot token; projects pick one and a repository';

COMMENT ON COLUMN ao.code_hosts.scopes IS 'the token''s scopes as host_check proved them; NULL = not readable (a fine-grained token: checked per repository)';

CREATE SEQUENCE ao.code_hosts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE ao.code_hosts_id_seq OWNED BY ao.code_hosts.id;

CREATE TABLE ao.commands (
    id text NOT NULL,
    card_id bigint NOT NULL,
    placement integer NOT NULL,
    kind text NOT NULL,
    node_id text,
    round integer,
    payload jsonb DEFAULT '{}'::jsonb NOT NULL,
    actor_id bigint NOT NULL,
    status text DEFAULT 'applied'::text NOT NULL,
    drop_reason text,
    at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT commands_kind_check CHECK ((kind = ANY (ARRAY['approve'::text, 'send_back'::text, 'answer'::text, 'move'::text, 'cancel'::text, 'rerun'::text, 'decide'::text, 'restore'::text]))),
    CONSTRAINT commands_status_check CHECK ((status = ANY (ARRAY['applied'::text, 'dropped'::text])))
);

CREATE TABLE ao.decisions (
    id bigint NOT NULL,
    idempotency_key text,
    project_id bigint,
    card_id bigint,
    kind text DEFAULT 'choice'::text NOT NULL,
    category text,
    title text NOT NULL,
    why text DEFAULT ''::text NOT NULL,
    options jsonb DEFAULT '[]'::jsonb NOT NULL,
    chosen text,
    status text NOT NULL,
    raised_by bigint NOT NULL,
    decided_by bigint,
    confidence numeric,
    precedent_id bigint,
    gate_node_id text,
    placement integer,
    round integer,
    run_id bigint,
    superseded_by bigint,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    decided_at timestamp with time zone,
    CONSTRAINT decisions_confidence_check CHECK (((confidence >= (0)::numeric) AND (confidence <= (1)::numeric))),
    CONSTRAINT decisions_kind_check CHECK ((kind = ANY (ARRAY['choice'::text, 'gate'::text, 'consult'::text, 'engine'::text]))),
    CONSTRAINT decisions_status_check CHECK ((status = ANY (ARRAY['waiting'::text, 'decided'::text, 'rejected'::text, 'superseded'::text])))
);

ALTER TABLE ao.decisions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.decisions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.deputy_checks (
    id bigint NOT NULL,
    card_id bigint NOT NULL,
    placement integer NOT NULL,
    attempt integer NOT NULL,
    run_id bigint,
    from_chat boolean DEFAULT false NOT NULL,
    verdict text,
    claim text,
    claimed_at timestamp with time zone,
    summary text DEFAULT ''::text NOT NULL,
    evidence text DEFAULT ''::text NOT NULL,
    started_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    recorded_at timestamp with time zone,
    CONSTRAINT deputy_checks_claim_check CHECK ((claim = 'pass'::text)),
    CONSTRAINT deputy_checks_verdict_check CHECK ((verdict = ANY (ARRAY['pass'::text, 'fail'::text, 'cannot_check'::text])))
);

CREATE VIEW ao.deputy_check_latest AS
 SELECT DISTINCT ON (card_id, placement) id,
    card_id,
    placement,
    attempt,
    run_id,
    from_chat,
    verdict,
    claim,
    claimed_at,
    summary,
    evidence,
    started_by,
    created_at,
    recorded_at
   FROM ao.deputy_checks
  ORDER BY card_id, placement, attempt DESC;

ALTER TABLE ao.deputy_checks ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.deputy_checks_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.effects (
    key text NOT NULL,
    kind text NOT NULL,
    policy text NOT NULL,
    status text NOT NULL,
    project_id bigint,
    card_id bigint,
    run_id bigint,
    output jsonb,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    ended_at timestamp with time zone,
    CONSTRAINT effects_policy_check CHECK ((policy = ANY (ARRAY['retry_safe'::text, 'verify_first'::text]))),
    CONSTRAINT effects_status_check CHECK ((status = ANY (ARRAY['started'::text, 'done'::text, 'failed'::text, 'unknown'::text])))
);

CREATE TABLE ao.egress_cursor (
    squid text NOT NULL,
    stamp_ns bigint DEFAULT 0 NOT NULL,
    lines bigint DEFAULT 0 NOT NULL,
    skipped bigint DEFAULT 0 NOT NULL,
    untaken integer DEFAULT 0 NOT NULL,
    last_skip text,
    read_at timestamp with time zone,
    container text,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    last_error text
);

CREATE TABLE ao.egress_gaps (
    id bigint NOT NULL,
    squid text NOT NULL,
    gap_from timestamp with time zone NOT NULL,
    gap_to timestamp with time zone NOT NULL,
    recorded_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE SEQUENCE ao.egress_gaps_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE ao.egress_gaps_id_seq OWNED BY ao.egress_gaps.id;

CREATE TABLE ao.egress_hosts (
    run_id bigint NOT NULL,
    day date NOT NULL,
    host text NOT NULL,
    requests integer DEFAULT 0 NOT NULL,
    refused integer DEFAULT 0 NOT NULL,
    bytes_out bigint,
    bytes_in bigint,
    first_seen timestamp with time zone NOT NULL,
    last_seen timestamp with time zone NOT NULL,
    build_id bigint DEFAULT 0 NOT NULL
);

CREATE TABLE ao.egress_refusals (
    id bigint NOT NULL,
    run_id bigint NOT NULL,
    at timestamp with time zone NOT NULL,
    method text NOT NULL,
    target text NOT NULL,
    result text NOT NULL,
    build_id bigint DEFAULT 0 NOT NULL
);

CREATE SEQUENCE ao.egress_refusals_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE ao.egress_refusals_id_seq OWNED BY ao.egress_refusals.id;

CREATE TABLE ao.env_slots_0701 (
    project_id bigint,
    env_slots jsonb NOT NULL
);

CREATE TABLE ao.env_versions (
    id bigint NOT NULL,
    env_id bigint NOT NULL,
    version integer NOT NULL,
    image_ref text NOT NULL,
    image_digest text,
    tools jsonb DEFAULT '[]'::jsonb NOT NULL,
    mcp_server_ids bigint[] DEFAULT '{}'::bigint[] NOT NULL,
    egress jsonb DEFAULT '[]'::jsonb NOT NULL,
    secrets jsonb DEFAULT '[]'::jsonb NOT NULL,
    memory text DEFAULT '1g'::text NOT NULL,
    cpus numeric DEFAULT 1.5 NOT NULL,
    pids integer DEFAULT 512 NOT NULL,
    shm text,
    state_max_mb integer DEFAULT 1024 NOT NULL,
    browser boolean DEFAULT false NOT NULL,
    allow_dangerous boolean DEFAULT false NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    skills text[] DEFAULT '{}'::text[] NOT NULL,
    slots jsonb DEFAULT '{}'::jsonb NOT NULL
);

ALTER TABLE ao.env_versions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.env_versions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.envs (
    id bigint NOT NULL,
    name text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    current_version_id bigint,
    project_id bigint,
    kind text NOT NULL,
    CONSTRAINT envs_kind_check CHECK ((kind = ANY (ARRAY['project'::text, 'template'::text, 'retired'::text]))),
    CONSTRAINT envs_project_owned CHECK (((kind = 'project'::text) = (project_id IS NOT NULL)))
);

ALTER TABLE ao.envs ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.envs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.evidence (
    id bigint NOT NULL,
    card_id bigint NOT NULL,
    run_id bigint,
    gate_node_id text,
    kind text NOT NULL,
    title text NOT NULL,
    body text,
    url text,
    artifact_id bigint,
    outbox_path text,
    tool_call_id bigint,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT evidence_kind_check CHECK ((kind = ANY (ARRAY['attachment'::text, 'scope'::text, 'screenshot'::text, 'diff'::text, 'report'::text, 'link'::text, 'live_fact'::text, 'reviewer_check'::text, 'consult'::text, 'restore_point'::text, 'checklist'::text, 'transcript'::text, 'branch_diff'::text, 'ci_run'::text])))
);

CREATE TABLE ao.evidence_files (
    evidence_id bigint NOT NULL,
    n integer NOT NULL,
    files text[] NOT NULL
);

ALTER TABLE ao.evidence ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.evidence_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.first_run_tokens (
    id bigint NOT NULL,
    token_sha256 text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    CONSTRAINT first_run_tokens_token_sha256_check CHECK ((token_sha256 ~ '^[0-9a-f]{64}$'::text))
);

COMMENT ON TABLE ao.first_run_tokens IS 'one-time tokens for the first-run page (create the owner account): sha256 only, single use, expiring; none works once an owner exists';

CREATE SEQUENCE ao.first_run_tokens_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE ao.first_run_tokens_id_seq OWNED BY ao.first_run_tokens.id;

CREATE TABLE ao.goals_versions (
    id bigint NOT NULL,
    project_id bigint NOT NULL,
    version integer NOT NULL,
    body_md text NOT NULL,
    sha text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ao.goals_versions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.goals_versions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.harness_versions (
    id bigint NOT NULL,
    name text NOT NULL,
    version text NOT NULL,
    path text NOT NULL,
    tree_sha256 text NOT NULL,
    manifest jsonb NOT NULL,
    is_current boolean DEFAULT false NOT NULL,
    contract_ok_at timestamp with time zone,
    installed_at timestamp with time zone DEFAULT now() NOT NULL,
    proof jsonb
);

ALTER TABLE ao.harness_versions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.harness_versions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.history (
    id bigint NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    actor_id bigint NOT NULL,
    kind text NOT NULL,
    action text NOT NULL,
    project_id bigint,
    card_id bigint,
    run_id bigint,
    summary text NOT NULL,
    link text,
    before jsonb,
    after jsonb,
    CONSTRAINT history_kind_check CHECK ((kind = ANY (ARRAY['card'::text, 'comment'::text, 'gate'::text, 'consult'::text, 'run'::text, 'config'::text, 'infra'::text, 'secret'::text, 'auth'::text, 'restore'::text, 'backup'::text])))
);

ALTER TABLE ao.history ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.history_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.image_checks (
    digest text NOT NULL,
    probed text[] NOT NULL,
    missing text[] NOT NULL,
    checked_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT image_checks_check CHECK ((missing <@ probed)),
    CONSTRAINT image_checks_digest_check CHECK ((digest ~ '^sha256:[0-9a-f]{64}$'::text))
);

COMMENT ON TABLE ao.image_checks IS 'what an image holds, by digest (design v3 M4 7): the commands asked (probed) and those not found (missing); no row: not checked';

CREATE TABLE ao.inbox_items (
    id bigint NOT NULL,
    idempotency_key text NOT NULL,
    kind text NOT NULL,
    user_id bigint,
    card_id bigint,
    run_id bigint,
    gate_node_id text,
    from_actor bigint NOT NULL,
    title text NOT NULL,
    sub text DEFAULT ''::text NOT NULL,
    body text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'open'::text NOT NULL,
    unread boolean DEFAULT true NOT NULL,
    options jsonb DEFAULT '[]'::jsonb NOT NULL,
    decision_id bigint,
    answer text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    resolved_at timestamp with time zone,
    CONSTRAINT inbox_items_kind_check CHECK ((kind = ANY (ARRAY['approval'::text, 'question'::text, 'decision'::text, 'failure'::text, 'notice'::text]))),
    CONSTRAINT inbox_items_status_check CHECK ((status = ANY (ARRAY['open'::text, 'resolved'::text, 'archived'::text])))
);

ALTER TABLE ao.inbox_items ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.inbox_items_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.instruction_versions (
    id bigint NOT NULL,
    project_id bigint,
    version integer NOT NULL,
    body_md text NOT NULL,
    sha text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ao.instruction_versions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.instruction_versions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.log_lines (
    run_id bigint NOT NULL,
    seq bigint NOT NULL,
    step text,
    at timestamp with time zone DEFAULT now() NOT NULL,
    kind text DEFAULT 't'::text NOT NULL,
    text text NOT NULL,
    CONSTRAINT log_lines_kind_check CHECK ((kind = ANY (ARRAY['t'::text, 'q'::text, 'a'::text, 'err'::text, 'sys'::text, 'delta'::text, 'step_start'::text, 'step_end'::text, 'tool'::text, 'wait'::text])))
);

CREATE TABLE ao.mcp_servers (
    id bigint NOT NULL,
    name text NOT NULL,
    transport text NOT NULL,
    url text,
    command text[],
    rw_secret_ref_id bigint,
    ro_secret_ref_id bigint,
    ro_strategy text NOT NULL,
    require_tools text[] DEFAULT '{}'::text[] NOT NULL,
    last_check_at timestamp with time zone,
    last_check_ok boolean,
    last_check_text text,
    auth_scheme text DEFAULT 'bearer'::text NOT NULL,
    user_secret_ref_id bigint,
    probe text[] DEFAULT '{}'::text[] NOT NULL,
    tools text[],
    cred_path text,
    cred_field text,
    all_runs boolean DEFAULT false NOT NULL,
    keeps boolean DEFAULT false NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    written_by bigint,
    agent_id bigint,
    project_id bigint,
    last_check_class text DEFAULT ''::text NOT NULL,
    last_check_detail text DEFAULT ''::text NOT NULL,
    removed_at timestamp with time zone,
    oauth_auth_url text DEFAULT ''::text NOT NULL,
    oauth_scopes text DEFAULT ''::text NOT NULL,
    CONSTRAINT mcp_basic_needs_a_user CHECK (((auth_scheme <> 'basic'::text) OR (user_secret_ref_id IS NOT NULL))),
    CONSTRAINT mcp_servers_auth_scheme_check CHECK ((auth_scheme = ANY (ARRAY['bearer'::text, 'basic'::text, 'oauth_refresh'::text, 'ssh_key'::text]))),
    CONSTRAINT mcp_servers_check CHECK (((transport <> 'http'::text) OR (url IS NOT NULL))),
    CONSTRAINT mcp_servers_check1 CHECK (((transport <> 'stdio'::text) OR (command IS NOT NULL))),
    CONSTRAINT mcp_servers_cred_one_way CHECK (((cred_path IS NULL) OR ((rw_secret_ref_id IS NULL) AND (ro_secret_ref_id IS NULL)))),
    CONSTRAINT mcp_servers_cred_template CHECK (((cred_path IS NULL) = (cred_field IS NULL))),
    CONSTRAINT mcp_servers_ro_strategy_check CHECK ((ro_strategy = ANY (ARRAY['source_credential'::text, 'gateway_allowlist'::text, 'no_writes'::text]))),
    CONSTRAINT mcp_servers_transport_check CHECK ((transport = ANY (ARRAY['http'::text, 'stdio'::text])))
);

COMMENT ON COLUMN ao.mcp_servers.project_id IS 'the project whose own server this is (only it is offered the server); NULL = every project may use it';

ALTER TABLE ao.mcp_servers ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.mcp_servers_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.mcp_tools (
    server_id bigint NOT NULL,
    name text NOT NULL,
    class text DEFAULT 'write'::text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    owner_class boolean DEFAULT false NOT NULL,
    CONSTRAINT mcp_tools_class_check CHECK ((class = ANY (ARRAY['read'::text, 'write'::text, 'dangerous'::text])))
);

CREATE TABLE ao.message_attachments (
    message_id bigint NOT NULL,
    n integer NOT NULL,
    artifact_id bigint NOT NULL,
    file_name text NOT NULL,
    CONSTRAINT message_attachments_n_check CHECK ((n > 0))
);

CREATE TABLE ao.messages (
    id bigint NOT NULL,
    chat_id bigint NOT NULL,
    role text NOT NULL,
    body text NOT NULL,
    client_key text,
    run_id bigint,
    reply_to bigint,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    research_answer text,
    research text,
    screen_outcome text,
    screen_score double precision,
    screen_reason text,
    CONSTRAINT messages_research_check CHECK ((research = ANY (ARRAY['question'::text, 'answer'::text]))),
    CONSTRAINT messages_role_check CHECK ((role = ANY (ARRAY['user'::text, 'agent'::text, 'system'::text]))),
    CONSTRAINT messages_screen_outcome_check CHECK ((screen_outcome = ANY (ARRAY['scored'::text, 'flagged'::text, 'unscreened'::text])))
);

ALTER TABLE ao.messages ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.messages_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.project_image_builds (
    id bigint NOT NULL,
    project_id bigint,
    version_id bigint,
    status text DEFAULT 'running'::text NOT NULL,
    reason text,
    image_ref text NOT NULL,
    image_digest text,
    browser boolean DEFAULT false NOT NULL,
    tools jsonb DEFAULT '[]'::jsonb NOT NULL,
    minutes integer NOT NULL,
    memory text NOT NULL,
    cpus numeric NOT NULL,
    pids integer NOT NULL,
    removed_at timestamp with time zone,
    created_by bigint NOT NULL,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    ended_at timestamp with time zone,
    unit text,
    disk_gib integer,
    stack text,
    stack_sha text,
    CONSTRAINT project_image_builds_check CHECK (((status <> 'ok'::text) OR (image_digest IS NOT NULL))),
    CONSTRAINT project_image_builds_check1 CHECK (((status = 'running'::text) = (ended_at IS NULL))),
    CONSTRAINT project_image_builds_owner CHECK ((((project_id IS NOT NULL) AND (version_id IS NOT NULL)) OR ((project_id IS NULL) AND (version_id IS NULL) AND (stack IS NOT NULL)))),
    CONSTRAINT project_image_builds_status_check CHECK ((status = ANY (ARRAY['running'::text, 'ok'::text, 'failed'::text])))
);

ALTER TABLE ao.project_image_builds ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.project_image_builds_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.project_image_versions (
    id bigint NOT NULL,
    project_id bigint NOT NULL,
    version integer NOT NULL,
    containerfile text NOT NULL,
    build_hosts text[] DEFAULT '{}'::text[] NOT NULL,
    bases text[] DEFAULT '{}'::text[] NOT NULL,
    sha text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    stack text,
    stack_sha text,
    CONSTRAINT project_image_versions_stack CHECK (((stack IS NULL) = (stack_sha IS NULL)))
);

ALTER TABLE ao.project_image_versions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.project_image_versions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.project_provision (
    project_id bigint NOT NULL,
    step text NOT NULL,
    status text NOT NULL,
    detail text DEFAULT ''::text NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_provision_status_check CHECK ((status = ANY (ARRAY['ok'::text, 'failed'::text]))),
    CONSTRAINT project_provision_step_check CHECK ((step = ANY (ARRAY['memory'::text, 'vault'::text, 'purge_repo'::text, 'purge_memory'::text, 'purge_vault'::text])))
);

CREATE TABLE ao.project_targets (
    id bigint NOT NULL,
    project_id bigint NOT NULL,
    name text NOT NULL,
    may_change boolean DEFAULT false NOT NULL,
    tool_server_id bigint NOT NULL,
    removed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_targets_name_check CHECK ((name ~ '^[a-z0-9][a-z0-9_-]{0,39}$'::text))
);

CREATE SEQUENCE ao.project_targets_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE ao.project_targets_id_seq OWNED BY ao.project_targets.id;

CREATE TABLE ao.projects (
    id bigint NOT NULL,
    slug text NOT NULL,
    prefix text NOT NULL,
    kind text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    goals text DEFAULT ''::text NOT NULL,
    workflow_id bigint NOT NULL,
    mcp_slots jsonb DEFAULT '{}'::jsonb NOT NULL,
    connector text,
    connector_config jsonb DEFAULT '{}'::jsonb NOT NULL,
    active boolean DEFAULT true NOT NULL,
    max_agents integer DEFAULT 2 NOT NULL,
    review_rounds integer DEFAULT 3,
    wip_limit integer DEFAULT 1 NOT NULL,
    skills text[] DEFAULT '{}'::text[] NOT NULL,
    next_card_no integer DEFAULT 1 NOT NULL,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    evidence jsonb DEFAULT '{}'::jsonb NOT NULL,
    code_host_id bigint,
    repo text,
    webhook_ok boolean,
    webhook_text text DEFAULT ''::text NOT NULL,
    CONSTRAINT projects_max_agents_check CHECK ((max_agents > 0)),
    CONSTRAINT projects_repo_check CHECK ((repo ~ '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'::text)),
    CONSTRAINT projects_repo_with_host CHECK (((code_host_id IS NULL) = (repo IS NULL))),
    CONSTRAINT projects_review_rounds_check CHECK ((review_rounds > 0)),
    CONSTRAINT projects_wip_limit_check CHECK ((wip_limit > 0))
);

COMMENT ON COLUMN ao.projects.code_host_id IS 'the code host the project''s connector is built from; NULL = configured by hand (connector_config)';

COMMENT ON COLUMN ao.projects.repo IS 'the repository on the code host (owner/name); read only with code_host_id';

COMMENT ON COLUMN ao.projects.webhook_ok IS 'whether the code host calls Paranoia''s webhook for the repository (the last try, on a pick); NULL = never tried: the project is poll-only';

ALTER TABLE ao.projects ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.projects_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.proposals (
    id bigint NOT NULL,
    chat_id bigint NOT NULL,
    run_id bigint NOT NULL,
    source text NOT NULL,
    name text NOT NULL,
    tool text DEFAULT ''::text NOT NULL,
    args jsonb DEFAULT '{}'::jsonb NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    result text DEFAULT ''::text NOT NULL,
    decided_by bigint,
    decided_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT proposals_source_check CHECK ((source = ANY (ARRAY['deputy'::text, 'toolserver'::text]))),
    CONSTRAINT proposals_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'running'::text, 'done'::text, 'failed'::text, 'dropped'::text])))
);

ALTER TABLE ao.proposals ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.proposals_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.provider_models (
    provider_id bigint NOT NULL,
    model text NOT NULL,
    context_tokens integer,
    vision boolean DEFAULT false NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    max_output_tokens integer,
    removed_at timestamp with time zone,
    CONSTRAINT provider_models_max_output_tokens_check CHECK ((max_output_tokens > 0))
);

CREATE TABLE ao.providers (
    id bigint NOT NULL,
    name text NOT NULL,
    wire text NOT NULL,
    base_url text NOT NULL,
    auth text NOT NULL,
    secret_ref_id bigint,
    note text DEFAULT ''::text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    last_test_at timestamp with time zone,
    last_test_ok boolean,
    last_test_text text,
    module text,
    module_config jsonb DEFAULT '{}'::jsonb NOT NULL,
    egress_hosts text[],
    last_test_class text DEFAULT ''::text NOT NULL,
    last_test_detail text DEFAULT ''::text NOT NULL,
    removed_at timestamp with time zone,
    CONSTRAINT providers_auth_check CHECK ((auth = ANY (ARRAY['anthropic_key'::text, 'anthropic_oauth'::text, 'bearer'::text, 'none'::text]))),
    CONSTRAINT providers_egress_hosts_check CHECK (((egress_hosts IS NULL) OR (cardinality(egress_hosts) <= 20))),
    CONSTRAINT providers_module_check CHECK ((module ~ '^[a-z0-9][a-z0-9-]{0,40}$'::text)),
    CONSTRAINT providers_module_config_check CHECK ((jsonb_typeof(module_config) = 'object'::text)),
    CONSTRAINT providers_wire_check CHECK ((wire = ANY (ARRAY['anthropic'::text, 'openai'::text])))
);

COMMENT ON COLUMN ao.providers.module IS 'the installed provider module (a connector with profile provider) the row was added with; NULL = added by hand, before modules';

COMMENT ON COLUMN ao.providers.module_config IS 'the module''s non-secret settings, handed to it as its config';

COMMENT ON COLUMN ao.providers.egress_hosts IS 'the hosts a run of this provider may reach besides its environment''s (the module''s egress_hosts and base URL host); NULL = the base URL''s https host';

ALTER TABLE ao.providers ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.providers_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.research_scratch (
    chat_id bigint NOT NULL,
    volume text NOT NULL,
    last_used timestamp with time zone DEFAULT now() NOT NULL,
    ended_at timestamp with time zone,
    ended_why text
);

CREATE TABLE ao.runs (
    id bigint NOT NULL,
    run_key text NOT NULL,
    kind text NOT NULL,
    project_id bigint,
    card_id bigint,
    chat_id bigint,
    session_id bigint,
    agent_id bigint NOT NULL,
    node_id text,
    stage_key text,
    attempt integer DEFAULT 1 NOT NULL,
    phase text DEFAULT 'ready'::text NOT NULL,
    status text NOT NULL,
    fail_tag text,
    reason text,
    mode text NOT NULL,
    agent_version_id bigint NOT NULL,
    common_version_id bigint,
    project_instr_ver_id bigint,
    workflow_version_id bigint,
    env_version_id bigint NOT NULL,
    image_digest text NOT NULL,
    harness_version_id bigint NOT NULL,
    skills_commit text,
    provider_id bigint NOT NULL,
    model text NOT NULL,
    effort text NOT NULL,
    container_name text NOT NULL,
    network_name text,
    subnet_octet smallint,
    slot_pool text,
    socket_dir text,
    grant_json jsonb,
    exit_code integer,
    stop_reason text,
    cancel_requested_at timestamp with time zone,
    log_offset bigint DEFAULT 0 NOT NULL,
    model_calls integer DEFAULT 0 NOT NULL,
    input_tokens bigint DEFAULT 0 NOT NULL,
    output_tokens bigint DEFAULT 0 NOT NULL,
    cache_tokens bigint DEFAULT 0 NOT NULL,
    turns integer DEFAULT 0 NOT NULL,
    result jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    started_at timestamp with time zone,
    ended_at timestamp with time zone,
    role_hashes jsonb,
    goals_version_id bigint,
    work_back_at timestamp with time zone,
    recall_status text,
    recall_md text,
    resolved_models jsonb,
    skill_commits jsonb,
    plan jsonb,
    received jsonb,
    attended boolean DEFAULT false NOT NULL,
    open_egress boolean DEFAULT false NOT NULL,
    research_marked boolean DEFAULT false NOT NULL,
    CONSTRAINT runs_check CHECK (((status = ANY (ARRAY['starting'::text, 'running'::text, 'ok'::text])) OR (reason IS NOT NULL))),
    CONSTRAINT runs_fail_tag_check CHECK ((fail_tag = ANY (ARRAY['AGENT'::text, 'INFRA'::text]))),
    CONSTRAINT runs_kind_check CHECK ((kind = ANY (ARRAY['step'::text, 'gate_review'::text, 'consult'::text, 'chat'::text, 'check'::text]))),
    CONSTRAINT runs_mode_check CHECK ((mode = ANY (ARRAY['ro'::text, 'rw'::text, 'brainstorm'::text]))),
    CONSTRAINT runs_phase_check CHECK ((phase = ANY (ARRAY['ready'::text, 'work'::text]))),
    CONSTRAINT runs_recall_status_check CHECK ((recall_status = ANY (ARRAY['ok'::text, 'empty'::text, 'unavailable'::text]))),
    CONSTRAINT runs_received_check CHECK (((received IS NULL) OR (jsonb_typeof(received) = 'object'::text))),
    CONSTRAINT runs_skill_commits_check CHECK (((skill_commits IS NULL) OR (jsonb_typeof(skill_commits) = 'object'::text))),
    CONSTRAINT runs_slot_pool_check CHECK ((slot_pool = ANY (ARRAY['agents'::text, 'consult'::text, 'chat'::text]))),
    CONSTRAINT runs_status_check CHECK ((status = ANY (ARRAY['starting'::text, 'running'::text, 'ok'::text, 'parked'::text, 'failed'::text, 'stopped'::text, 'cancelled'::text, 'timeout'::text, 'lost'::text]))),
    CONSTRAINT runs_subnet_octet_check CHECK (((subnet_octet >= 1) AND (subnet_octet <= 250)))
);

COMMENT ON COLUMN ao.runs.skill_commits IS 'the commit of each skill source the run was given skills of, {source: commit} (M4 writes it); skills_commit stays the local source''s';

COMMENT ON COLUMN ao.runs.received IS 'what the run received, {"launcher": {...}, "harness": {...}}: names only (design v3 M4 6.3); the run page compares it with runs.plan';

CREATE TABLE ao.tool_calls (
    id bigint NOT NULL,
    run_id bigint NOT NULL,
    server text NOT NULL,
    tool text NOT NULL,
    class text NOT NULL,
    allowed boolean NOT NULL,
    status text DEFAULT 'sent'::text NOT NULL,
    refusal text,
    args_redacted jsonb,
    result_sha text,
    is_error boolean,
    millis integer,
    at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT tool_calls_status_check CHECK ((status = ANY (ARRAY['refused'::text, 'sent'::text, 'ok'::text, 'error'::text, 'unknown'::text])))
);

CREATE VIEW ao.run_memory AS
 SELECT id AS run_id,
    recall_status,
    ( SELECT count(*) AS count
           FROM (ao.tool_calls t
             JOIN ao.mcp_servers m ON (((m.name = t.server) AND m.keeps)))
          WHERE ((t.run_id = r.id) AND (t.tool = 'learn'::text) AND t.allowed AND (t.status = 'ok'::text) AND (NOT COALESCE(t.is_error, false)))) AS notes_written
   FROM ao.runs r;

CREATE TABLE ao.run_networks (
    id bigint NOT NULL,
    run_id bigint,
    octet integer NOT NULL,
    network text NOT NULL,
    net_from timestamp with time zone DEFAULT now() NOT NULL,
    net_to timestamp with time zone,
    build_id bigint,
    CONSTRAINT run_networks_owner CHECK (((run_id IS NULL) <> (build_id IS NULL)))
);

CREATE SEQUENCE ao.run_networks_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE ao.run_networks_id_seq OWNED BY ao.run_networks.id;

ALTER TABLE ao.runs ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.runs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.schedules (
    id bigint NOT NULL,
    name text NOT NULL,
    prompt text NOT NULL,
    spec text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    next_run_at timestamp with time zone NOT NULL,
    last_run_at timestamp with time zone,
    last_status text,
    last_note text DEFAULT ''::text NOT NULL,
    last_run_id bigint,
    fail_streak integer DEFAULT 0 NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    removed_at timestamp with time zone,
    CONSTRAINT schedules_last_status_check CHECK ((last_status = ANY (ARRAY['running'::text, 'ok'::text, 'failed'::text, 'interrupted'::text]))),
    CONSTRAINT schedules_name_check CHECK (((btrim(name) <> ''::text) AND (char_length(name) <= 80))),
    CONSTRAINT schedules_prompt_check CHECK ((btrim(prompt) <> ''::text))
);

ALTER TABLE ao.schedules ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.schedules_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.schema_version (
    version integer NOT NULL,
    applied_at timestamp with time zone DEFAULT now() NOT NULL,
    compat text DEFAULT 'breaking'::text NOT NULL,
    CONSTRAINT schema_version_compat_check CHECK ((compat = ANY (ARRAY['additive'::text, 'breaking'::text])))
);

CREATE TABLE ao.secret_refs (
    id bigint NOT NULL,
    name text NOT NULL,
    bao_path text NOT NULL,
    bao_field text DEFAULT 'value'::text NOT NULL,
    last_used_at timestamp with time zone,
    last_used_by text,
    connector_only boolean DEFAULT false NOT NULL,
    kind text DEFAULT 'tool'::text NOT NULL,
    label text DEFAULT ''::text NOT NULL,
    created_by bigint,
    removed_at timestamp with time zone,
    CONSTRAINT secret_refs_kind_check CHECK ((kind = ANY (ARRAY['tool'::text, 'broker'::text, 'provider_key'::text, 'file'::text, 'managed'::text])))
);

COMMENT ON COLUMN ao.secret_refs.connector_only IS 'true: only the connector reads this secret; no run is ever given it (provider key, MCP credential or tool secret)';

COMMENT ON COLUMN ao.secret_refs.kind IS 'the credential''s one class: tool (the broker adds it to calls; agents never see it), provider_key (the run''s container environment), file (/run/secrets in runs), managed (Paranoia''s own; never picked)';

ALTER TABLE ao.secret_refs ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.secret_refs_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.settings (
    key text NOT NULL,
    value jsonb NOT NULL,
    updated_by bigint,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE ao.skill_sources (
    id bigint NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    url text DEFAULT ''::text NOT NULL,
    ref text DEFAULT 'main'::text NOT NULL,
    credential_id bigint,
    head text DEFAULT ''::text NOT NULL,
    last_fetch_at timestamp with time zone,
    last_fetch_ok boolean,
    last_fetch_text text DEFAULT ''::text NOT NULL,
    written_by bigint,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_fetch_class text DEFAULT ''::text NOT NULL,
    last_fetch_detail text DEFAULT ''::text NOT NULL,
    removed_at timestamp with time zone,
    CONSTRAINT skill_sources_check CHECK (((kind = 'git'::text) OR ((url = ''::text) AND (credential_id IS NULL) AND (name = 'local'::text)))),
    CONSTRAINT skill_sources_check1 CHECK (((kind = 'local'::text) OR (url <> ''::text))),
    CONSTRAINT skill_sources_head_check CHECK (((head = ''::text) OR (head ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'::text))),
    CONSTRAINT skill_sources_kind_check CHECK ((kind = ANY (ARRAY['local'::text, 'git'::text]))),
    CONSTRAINT skill_sources_name_check CHECK ((name ~ '^[a-z][a-z0-9-]{0,30}$'::text))
);

COMMENT ON TABLE ao.skill_sources IS 'the git repositories skills come from: local (skills.git on this box) and read-only mirrors of remote repositories (design v3 M3 §6)';

COMMENT ON COLUMN ao.skill_sources.credential_id IS 'a tool credential for a private repository: the broker reads it for one fetch (POST /skillsource/<name>/git); NULL = none';

CREATE SEQUENCE ao.skill_sources_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE ao.skill_sources_id_seq OWNED BY ao.skill_sources.id;

ALTER TABLE ao.tool_calls ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.tool_calls_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.users (
    id bigint NOT NULL,
    login text NOT NULL,
    display_name text NOT NULL,
    role text DEFAULT 'owner'::text NOT NULL,
    password_hash text NOT NULL,
    ntfy_topic text,
    notify jsonb DEFAULT '{}'::jsonb NOT NULL,
    disabled_at timestamp with time zone,
    CONSTRAINT users_role_check CHECK ((role = ANY (ARRAY['owner'::text, 'admin'::text, 'member'::text, 'viewer'::text])))
);

CREATE TABLE ao.workflow_bound_0704 (
    project_id bigint NOT NULL,
    workflow_id bigint NOT NULL,
    slug text NOT NULL
);

CREATE TABLE ao.workflow_copy_0704 (
    project_id bigint NOT NULL,
    template_version_id bigint NOT NULL,
    copy_version_id bigint NOT NULL
);

CREATE TABLE ao.workflow_versions (
    id bigint NOT NULL,
    workflow_id bigint NOT NULL,
    version integer NOT NULL,
    graph jsonb NOT NULL,
    graph_sha256 text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    created_by bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    template_version_id bigint
);

ALTER TABLE ao.workflow_versions ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.workflow_versions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE ao.workflows (
    id bigint NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    current_version_id bigint,
    project_id bigint,
    kind text NOT NULL,
    CONSTRAINT workflows_kind_check CHECK ((kind = ANY (ARRAY['template'::text, 'project'::text]))),
    CONSTRAINT workflows_project_owned CHECK (((kind = 'project'::text) = (project_id IS NOT NULL)))
);

ALTER TABLE ao.workflows ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME ao.workflows_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

ALTER TABLE ONLY ao.code_hosts ALTER COLUMN id SET DEFAULT nextval('ao.code_hosts_id_seq'::regclass);

ALTER TABLE ONLY ao.egress_gaps ALTER COLUMN id SET DEFAULT nextval('ao.egress_gaps_id_seq'::regclass);

ALTER TABLE ONLY ao.egress_refusals ALTER COLUMN id SET DEFAULT nextval('ao.egress_refusals_id_seq'::regclass);

ALTER TABLE ONLY ao.first_run_tokens ALTER COLUMN id SET DEFAULT nextval('ao.first_run_tokens_id_seq'::regclass);

ALTER TABLE ONLY ao.project_targets ALTER COLUMN id SET DEFAULT nextval('ao.project_targets_id_seq'::regclass);

ALTER TABLE ONLY ao.run_networks ALTER COLUMN id SET DEFAULT nextval('ao.run_networks_id_seq'::regclass);

ALTER TABLE ONLY ao.skill_sources ALTER COLUMN id SET DEFAULT nextval('ao.skill_sources_id_seq'::regclass);

INSERT INTO ao.settings VALUES ('deputy_checks_since', '"2026-12-17T11:27:12.090156+00:00"', NULL, '2026-12-17 11:27:12.090156+00');
INSERT INTO ao.settings VALUES ('image_build_minutes', '30', NULL, '2026-12-17 11:27:12.135488+00');
INSERT INTO ao.settings VALUES ('image_build_memory', '"4g"', NULL, '2026-12-17 11:27:12.135488+00');
INSERT INTO ao.settings VALUES ('image_build_cpus', '2', NULL, '2026-12-17 11:27:12.135488+00');
INSERT INTO ao.settings VALUES ('image_build_pids', '1024', NULL, '2026-12-17 11:27:12.135488+00');
INSERT INTO ao.settings VALUES ('image_build_disk_gib', '20', NULL, '2026-12-17 11:27:12.206279+00');
INSERT INTO ao.settings VALUES ('no_progress_minutes', '30', NULL, '2026-12-17 11:27:12.221475+00');
INSERT INTO ao.settings VALUES ('run_horizon_hours', '6', NULL, '2026-12-17 11:27:12.221475+00');
INSERT INTO ao.settings VALUES ('ssh_timeout_seconds', '60', NULL, '2026-12-17 11:27:12.456984+00');
INSERT INTO ao.settings VALUES ('ssh_output_kib', '64', NULL, '2026-12-17 11:27:12.456984+00');

INSERT INTO ao.skill_sources VALUES (1, 'local', 'local', '', 'main', NULL, '', NULL, NULL, '', NULL, '2026-12-17 11:27:12.350474+00', '', '', NULL);

SELECT pg_catalog.setval('ao.actors_id_seq', 1, false);

SELECT pg_catalog.setval('ao.agent_sessions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.agent_versions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.alerts_id_seq', 1, false);

SELECT pg_catalog.setval('ao.artifacts_id_seq', 1, false);

SELECT pg_catalog.setval('ao.cards_id_seq', 1, false);

SELECT pg_catalog.setval('ao.chats_id_seq', 1, false);

SELECT pg_catalog.setval('ao.code_hosts_id_seq', 1, false);

SELECT pg_catalog.setval('ao.decisions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.deputy_checks_id_seq', 1, false);

SELECT pg_catalog.setval('ao.egress_gaps_id_seq', 1, false);

SELECT pg_catalog.setval('ao.egress_refusals_id_seq', 1, false);

SELECT pg_catalog.setval('ao.env_versions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.envs_id_seq', 1, false);

SELECT pg_catalog.setval('ao.evidence_id_seq', 1, false);

SELECT pg_catalog.setval('ao.first_run_tokens_id_seq', 1, false);

SELECT pg_catalog.setval('ao.goals_versions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.harness_versions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.history_id_seq', 1, false);

SELECT pg_catalog.setval('ao.inbox_items_id_seq', 1, false);

SELECT pg_catalog.setval('ao.instruction_versions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.mcp_servers_id_seq', 1, false);

SELECT pg_catalog.setval('ao.messages_id_seq', 1, false);

SELECT pg_catalog.setval('ao.project_image_builds_id_seq', 1, false);

SELECT pg_catalog.setval('ao.project_image_versions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.project_targets_id_seq', 1, false);

SELECT pg_catalog.setval('ao.projects_id_seq', 1, false);

SELECT pg_catalog.setval('ao.proposals_id_seq', 1, false);

SELECT pg_catalog.setval('ao.providers_id_seq', 1, false);

SELECT pg_catalog.setval('ao.run_networks_id_seq', 1, false);

SELECT pg_catalog.setval('ao.runs_id_seq', 1, false);

SELECT pg_catalog.setval('ao.schedules_id_seq', 1, false);

SELECT pg_catalog.setval('ao.secret_refs_id_seq', 1, false);

SELECT pg_catalog.setval('ao.skill_sources_id_seq', 1, true);

SELECT pg_catalog.setval('ao.tool_calls_id_seq', 1, false);

SELECT pg_catalog.setval('ao.workflow_versions_id_seq', 1, false);

SELECT pg_catalog.setval('ao.workflows_id_seq', 1, false);

ALTER TABLE ONLY ao.actors
    ADD CONSTRAINT actors_name_key UNIQUE (name);

ALTER TABLE ONLY ao.actors
    ADD CONSTRAINT actors_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.agent_sessions
    ADD CONSTRAINT agent_sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.agent_versions
    ADD CONSTRAINT agent_versions_agent_id_version_key UNIQUE (agent_id, version);

ALTER TABLE ONLY ao.agent_versions
    ADD CONSTRAINT agent_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.agents
    ADD CONSTRAINT agents_name_key UNIQUE (name);

ALTER TABLE ONLY ao.agents
    ADD CONSTRAINT agents_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.alerts
    ADD CONSTRAINT alerts_key_episode_key UNIQUE (key, episode);

ALTER TABLE ONLY ao.alerts
    ADD CONSTRAINT alerts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.artifacts
    ADD CONSTRAINT artifacts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.artifacts
    ADD CONSTRAINT artifacts_sha256_key UNIQUE (sha256);

ALTER TABLE ONLY ao.auth_sessions
    ADD CONSTRAINT auth_sessions_pkey PRIMARY KEY (token_sha256);

ALTER TABLE ONLY ao.card_criteria
    ADD CONSTRAINT card_criteria_pkey PRIMARY KEY (card, id);

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_origin_key_key UNIQUE (origin_key);

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_project_id_no_key UNIQUE (project_id, no);

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_uid_key UNIQUE (uid);

ALTER TABLE ONLY ao.chats
    ADD CONSTRAINT chats_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.code_hosts
    ADD CONSTRAINT code_hosts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.commands
    ADD CONSTRAINT commands_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_idempotency_key_key UNIQUE (idempotency_key);

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.deputy_checks
    ADD CONSTRAINT deputy_checks_card_id_placement_attempt_key UNIQUE (card_id, placement, attempt);

ALTER TABLE ONLY ao.deputy_checks
    ADD CONSTRAINT deputy_checks_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.effects
    ADD CONSTRAINT effects_pkey PRIMARY KEY (key);

ALTER TABLE ONLY ao.egress_cursor
    ADD CONSTRAINT egress_cursor_pkey PRIMARY KEY (squid);

ALTER TABLE ONLY ao.egress_gaps
    ADD CONSTRAINT egress_gaps_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.egress_hosts
    ADD CONSTRAINT egress_hosts_pkey PRIMARY KEY (run_id, build_id, day, host);

ALTER TABLE ONLY ao.egress_refusals
    ADD CONSTRAINT egress_refusals_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.env_slots_0701
    ADD CONSTRAINT env_slots_0701_project_id_key UNIQUE (project_id);

ALTER TABLE ONLY ao.env_versions
    ADD CONSTRAINT env_versions_env_id_version_key UNIQUE (env_id, version);

ALTER TABLE ONLY ao.env_versions
    ADD CONSTRAINT env_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.envs
    ADD CONSTRAINT envs_name_key UNIQUE (name);

ALTER TABLE ONLY ao.envs
    ADD CONSTRAINT envs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.envs
    ADD CONSTRAINT envs_project_id_key UNIQUE (project_id);

ALTER TABLE ONLY ao.evidence_files
    ADD CONSTRAINT evidence_files_pkey PRIMARY KEY (evidence_id);

ALTER TABLE ONLY ao.evidence
    ADD CONSTRAINT evidence_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.first_run_tokens
    ADD CONSTRAINT first_run_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.first_run_tokens
    ADD CONSTRAINT first_run_tokens_token_sha256_key UNIQUE (token_sha256);

ALTER TABLE ONLY ao.goals_versions
    ADD CONSTRAINT goals_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.goals_versions
    ADD CONSTRAINT goals_versions_project_id_version_key UNIQUE (project_id, version);

ALTER TABLE ONLY ao.harness_versions
    ADD CONSTRAINT harness_versions_name_version_key UNIQUE (name, version);

ALTER TABLE ONLY ao.harness_versions
    ADD CONSTRAINT harness_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.history
    ADD CONSTRAINT history_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.image_checks
    ADD CONSTRAINT image_checks_pkey PRIMARY KEY (digest);

ALTER TABLE ONLY ao.inbox_items
    ADD CONSTRAINT inbox_items_idempotency_key_key UNIQUE (idempotency_key);

ALTER TABLE ONLY ao.inbox_items
    ADD CONSTRAINT inbox_items_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.instruction_versions
    ADD CONSTRAINT instruction_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.instruction_versions
    ADD CONSTRAINT instruction_versions_project_id_version_key UNIQUE NULLS NOT DISTINCT (project_id, version);

ALTER TABLE ONLY ao.log_lines
    ADD CONSTRAINT log_lines_pkey PRIMARY KEY (run_id, seq);

ALTER TABLE ONLY ao.mcp_servers
    ADD CONSTRAINT mcp_servers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.mcp_tools
    ADD CONSTRAINT mcp_tools_pkey PRIMARY KEY (server_id, name);

ALTER TABLE ONLY ao.message_attachments
    ADD CONSTRAINT message_attachments_pkey PRIMARY KEY (message_id, n);

ALTER TABLE ONLY ao.messages
    ADD CONSTRAINT messages_chat_id_client_key_key UNIQUE (chat_id, client_key);

ALTER TABLE ONLY ao.messages
    ADD CONSTRAINT messages_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.project_image_builds
    ADD CONSTRAINT project_image_builds_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.project_image_versions
    ADD CONSTRAINT project_image_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.project_image_versions
    ADD CONSTRAINT project_image_versions_project_id_version_key UNIQUE (project_id, version);

ALTER TABLE ONLY ao.project_provision
    ADD CONSTRAINT project_provision_pkey PRIMARY KEY (project_id, step);

ALTER TABLE ONLY ao.project_targets
    ADD CONSTRAINT project_targets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.projects
    ADD CONSTRAINT projects_prefix_key UNIQUE (prefix);

ALTER TABLE ONLY ao.projects
    ADD CONSTRAINT projects_slug_key UNIQUE (slug);

ALTER TABLE ONLY ao.proposals
    ADD CONSTRAINT proposals_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.provider_models
    ADD CONSTRAINT provider_models_pkey PRIMARY KEY (provider_id, model);

ALTER TABLE ONLY ao.providers
    ADD CONSTRAINT providers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.research_scratch
    ADD CONSTRAINT research_scratch_pkey PRIMARY KEY (chat_id);

ALTER TABLE ONLY ao.run_networks
    ADD CONSTRAINT run_networks_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_container_name_key UNIQUE (container_name);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_run_key_key UNIQUE (run_key);

ALTER TABLE ONLY ao.schedules
    ADD CONSTRAINT schedules_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.schema_version
    ADD CONSTRAINT schema_version_pkey PRIMARY KEY (version);

ALTER TABLE ONLY ao.secret_refs
    ADD CONSTRAINT secret_refs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.settings
    ADD CONSTRAINT settings_pkey PRIMARY KEY (key);

ALTER TABLE ONLY ao.skill_sources
    ADD CONSTRAINT skill_sources_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.tool_calls
    ADD CONSTRAINT tool_calls_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.users
    ADD CONSTRAINT users_login_key UNIQUE (login);

ALTER TABLE ONLY ao.users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.workflow_bound_0704
    ADD CONSTRAINT workflow_bound_0704_pkey PRIMARY KEY (project_id);

ALTER TABLE ONLY ao.workflow_copy_0704
    ADD CONSTRAINT workflow_copy_0704_copy_version_id_key UNIQUE (copy_version_id);

ALTER TABLE ONLY ao.workflow_copy_0704
    ADD CONSTRAINT workflow_copy_0704_project_id_template_version_id_key UNIQUE (project_id, template_version_id);

ALTER TABLE ONLY ao.workflow_versions
    ADD CONSTRAINT workflow_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.workflow_versions
    ADD CONSTRAINT workflow_versions_workflow_id_version_key UNIQUE (workflow_id, version);

ALTER TABLE ONLY ao.workflows
    ADD CONSTRAINT workflows_id_project UNIQUE (id, project_id);

ALTER TABLE ONLY ao.workflows
    ADD CONSTRAINT workflows_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ao.workflows
    ADD CONSTRAINT workflows_project_id_key UNIQUE (project_id);

ALTER TABLE ONLY ao.workflows
    ADD CONSTRAINT workflows_slug_key UNIQUE (slug);

CREATE INDEX alerts_due ON ao.alerts USING btree (next_try_at) WHERE ((resolved_at IS NULL) AND (pushed_at IS NULL) AND (acked_at IS NULL));

CREATE UNIQUE INDEX alerts_one_open ON ao.alerts USING btree (key) WHERE (resolved_at IS NULL);

CREATE INDEX alerts_recent ON ao.alerts USING btree (opened_at DESC);

CREATE INDEX card_criteria_order ON ao.card_criteria USING btree (card, ordinal);

CREATE INDEX cards_board ON ao.cards USING btree (project_id, stage_key);

CREATE INDEX cards_children ON ao.cards USING btree (parent_card_id, child_position);

CREATE INDEX cards_tick ON ao.cards USING btree (due_at, id) WHERE (state <> ALL (ARRAY['idle'::text, 'done'::text, 'blocked'::text]));

CREATE INDEX chats_agent ON ao.chats USING btree (agent_id, created_by, id DESC);

CREATE INDEX chats_schedule ON ao.chats USING btree (schedule_id, id DESC) WHERE (schedule_id IS NOT NULL);

CREATE UNIQUE INDEX code_hosts_name_live ON ao.code_hosts USING btree (name) WHERE (removed_at IS NULL);

CREATE INDEX decisions_waiting ON ao.decisions USING btree (status, created_at DESC);

CREATE UNIQUE INDEX deputy_checks_one_open ON ao.deputy_checks USING btree (card_id, placement) WHERE (verdict IS NULL);

CREATE INDEX effects_project_kind ON ao.effects USING btree (project_id, kind, ended_at DESC);

CREATE INDEX egress_hosts_day ON ao.egress_hosts USING btree (day);

CREATE INDEX egress_refusals_build ON ao.egress_refusals USING btree (build_id, at) WHERE (build_id <> 0);

CREATE INDEX egress_refusals_run ON ao.egress_refusals USING btree (run_id, at);

CREATE UNIQUE INDEX envs_one_template ON ao.envs USING btree ((true)) WHERE (kind = 'template'::text);

CREATE INDEX evidence_card ON ao.evidence USING btree (card_id, gate_node_id);

CREATE UNIQUE INDEX harness_one_current ON ao.harness_versions USING btree (name) WHERE is_current;

CREATE INDEX history_card ON ao.history USING btree (card_id, id);

CREATE INDEX history_time ON ao.history USING btree (at DESC);

CREATE INDEX inbox_card ON ao.inbox_items USING btree (card_id, status);

CREATE INDEX inbox_open ON ao.inbox_items USING btree (status, created_at DESC);

CREATE UNIQUE INDEX mcp_servers_name_live ON ao.mcp_servers USING btree (name) WHERE (removed_at IS NULL);

CREATE INDEX messages_chat ON ao.messages USING btree (chat_id, id);

CREATE UNIQUE INDEX one_open_session ON ao.agent_sessions USING btree (agent_id, scope, COALESCE(card_id, (0)::bigint), COALESCE(chat_id, (0)::bigint)) WHERE (state = 'open'::text);

CREATE UNIQUE INDEX project_image_builds_one_running ON ao.project_image_builds USING btree (project_id) WHERE (status = 'running'::text);

CREATE UNIQUE INDEX project_image_builds_one_running_stack ON ao.project_image_builds USING btree (stack) WHERE ((status = 'running'::text) AND (project_id IS NULL));

CREATE INDEX project_image_builds_project ON ao.project_image_builds USING btree (project_id, id DESC);

CREATE UNIQUE INDEX project_targets_name_live ON ao.project_targets USING btree (project_id, name) WHERE (removed_at IS NULL);

CREATE INDEX project_targets_server ON ao.project_targets USING btree (tool_server_id);

CREATE UNIQUE INDEX project_targets_server_live ON ao.project_targets USING btree (project_id, tool_server_id) WHERE (removed_at IS NULL);

CREATE UNIQUE INDEX projects_one_system ON ao.projects USING btree ((true)) WHERE (kind = 'system'::text);

CREATE INDEX proposals_chat ON ao.proposals USING btree (chat_id, id);

CREATE UNIQUE INDEX providers_name_live ON ao.providers USING btree (name) WHERE (removed_at IS NULL);

CREATE INDEX run_networks_octet ON ao.run_networks USING btree (octet, net_from);

CREATE UNIQUE INDEX run_networks_open ON ao.run_networks USING btree (run_id, octet, network) WHERE (net_to IS NULL);

CREATE UNIQUE INDEX run_networks_open_build ON ao.run_networks USING btree (build_id, octet, network) WHERE ((net_to IS NULL) AND (build_id IS NOT NULL));

CREATE INDEX runs_card ON ao.runs USING btree (card_id, id DESC);

CREATE INDEX runs_live ON ao.runs USING btree (status) WHERE (status = ANY (ARRAY['starting'::text, 'running'::text]));

CREATE UNIQUE INDEX runs_live_subnet ON ao.runs USING btree (subnet_octet) WHERE (status = ANY (ARRAY['starting'::text, 'running'::text]));

CREATE INDEX schedules_due ON ao.schedules USING btree (next_run_at) WHERE (enabled AND (removed_at IS NULL));

CREATE UNIQUE INDEX schedules_name_live ON ao.schedules USING btree (lower(name)) WHERE (removed_at IS NULL);

CREATE UNIQUE INDEX secret_refs_name_live ON ao.secret_refs USING btree (name) WHERE (removed_at IS NULL);

CREATE UNIQUE INDEX skill_sources_name_live ON ao.skill_sources USING btree (name) WHERE (removed_at IS NULL);

CREATE UNIQUE INDEX skill_sources_one_local ON ao.skill_sources USING btree ((true)) WHERE (kind = 'local'::text);

CREATE INDEX tool_calls_run ON ao.tool_calls USING btree (run_id);

CREATE TRIGGER cards_inbox_in_step AFTER UPDATE ON ao.cards FOR EACH ROW EXECUTE FUNCTION ao.card_inbox_in_step();

CREATE TRIGGER cards_not_in_system BEFORE INSERT OR UPDATE OF project_id ON ao.cards FOR EACH ROW EXECUTE FUNCTION ao.card_not_in_system();

CREATE TRIGGER deputy_check_immutable BEFORE DELETE OR UPDATE ON ao.deputy_checks FOR EACH ROW EXECUTE FUNCTION ao.deputy_check_immutable();

CREATE CONSTRAINT TRIGGER envs_keep_owner AFTER DELETE OR UPDATE OF project_id, kind ON ao.envs DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ao.project_has_env();

CREATE TRIGGER goals_versions_immutable BEFORE DELETE OR UPDATE ON ao.goals_versions FOR EACH ROW EXECUTE FUNCTION ao.goals_versions_no_change();

CREATE TRIGGER history_append_only BEFORE DELETE OR UPDATE ON ao.history FOR EACH ROW EXECUTE FUNCTION ao.history_no_change();

CREATE TRIGGER mcp_servers_scope BEFORE INSERT ON ao.mcp_servers FOR EACH ROW EXECUTE FUNCTION ao.mcp_servers_scope();

CREATE TRIGGER projects_goals_versioned AFTER INSERT OR UPDATE OF goals ON ao.projects FOR EACH ROW EXECUTE FUNCTION ao.project_goals_versioned();

CREATE CONSTRAINT TRIGGER projects_have_env AFTER INSERT OR UPDATE OF archived_at ON ao.projects DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ao.project_has_env();

CREATE TRIGGER projects_system_inactive BEFORE INSERT OR UPDATE OF active, kind ON ao.projects FOR EACH ROW EXECUTE FUNCTION ao.project_system_inactive();

CREATE TRIGGER secret_refs_class BEFORE INSERT ON ao.secret_refs FOR EACH ROW EXECUTE FUNCTION ao.secret_refs_class();

CREATE TRIGGER workflow_versions_immutable BEFORE UPDATE ON ao.workflow_versions FOR EACH ROW EXECUTE FUNCTION ao.workflow_version_immutable();

ALTER TABLE ONLY ao.agent_sessions
    ADD CONSTRAINT agent_sessions_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES ao.agents(id);

ALTER TABLE ONLY ao.agent_sessions
    ADD CONSTRAINT agent_sessions_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.agent_sessions
    ADD CONSTRAINT agent_sessions_rolled_from_id_fkey FOREIGN KEY (rolled_from_id) REFERENCES ao.agent_sessions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.agent_sessions
    ADD CONSTRAINT agent_sessions_transcript_artifact_id_fkey FOREIGN KEY (transcript_artifact_id) REFERENCES ao.artifacts(id);

ALTER TABLE ONLY ao.agent_versions
    ADD CONSTRAINT agent_versions_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES ao.agents(id);

ALTER TABLE ONLY ao.agent_versions
    ADD CONSTRAINT agent_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.agent_versions
    ADD CONSTRAINT agent_versions_default_env_id_fkey FOREIGN KEY (default_env_id) REFERENCES ao.envs(id);

ALTER TABLE ONLY ao.agent_versions
    ADD CONSTRAINT agent_versions_provider_id_model_fkey FOREIGN KEY (provider_id, model) REFERENCES ao.provider_models(provider_id, model);

ALTER TABLE ONLY ao.agent_versions
    ADD CONSTRAINT agent_versions_provider_id_subagent_model_fkey FOREIGN KEY (provider_id, subagent_model) REFERENCES ao.provider_models(provider_id, model);

ALTER TABLE ONLY ao.agents
    ADD CONSTRAINT agents_current_version_id_fkey FOREIGN KEY (current_version_id) REFERENCES ao.agent_versions(id);

ALTER TABLE ONLY ao.agents
    ADD CONSTRAINT agents_id_fkey FOREIGN KEY (id) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.auth_sessions
    ADD CONSTRAINT auth_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES ao.users(id);

ALTER TABLE ONLY ao.card_criteria
    ADD CONSTRAINT card_criteria_card_fkey FOREIGN KEY (card) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_assignee_agent_id_fkey FOREIGN KEY (assignee_agent_id) REFERENCES ao.agents(id);

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_linked_from_card_id_fkey FOREIGN KEY (linked_from_card_id) REFERENCES ao.cards(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_parent_card_id_fkey FOREIGN KEY (parent_card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_restore_key_fkey FOREIGN KEY (restore_key) REFERENCES ao.effects(key) ON DELETE SET NULL;

ALTER TABLE ONLY ao.cards
    ADD CONSTRAINT cards_workflow_version_id_fkey FOREIGN KEY (workflow_version_id) REFERENCES ao.workflow_versions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.chats
    ADD CONSTRAINT chats_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES ao.agents(id);

ALTER TABLE ONLY ao.chats
    ADD CONSTRAINT chats_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.chats
    ADD CONSTRAINT chats_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.chats
    ADD CONSTRAINT chats_schedule_id_fkey FOREIGN KEY (schedule_id) REFERENCES ao.schedules(id);

ALTER TABLE ONLY ao.code_hosts
    ADD CONSTRAINT code_hosts_token_ref_id_fkey FOREIGN KEY (token_ref_id) REFERENCES ao.secret_refs(id);

ALTER TABLE ONLY ao.code_hosts
    ADD CONSTRAINT code_hosts_webhook_ref_id_fkey FOREIGN KEY (webhook_ref_id) REFERENCES ao.secret_refs(id);

ALTER TABLE ONLY ao.code_hosts
    ADD CONSTRAINT code_hosts_written_by_fkey FOREIGN KEY (written_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.commands
    ADD CONSTRAINT commands_actor_id_fkey FOREIGN KEY (actor_id) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.commands
    ADD CONSTRAINT commands_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_decided_by_fkey FOREIGN KEY (decided_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_precedent_id_fkey FOREIGN KEY (precedent_id) REFERENCES ao.decisions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_raised_by_fkey FOREIGN KEY (raised_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.decisions
    ADD CONSTRAINT decisions_superseded_by_fkey FOREIGN KEY (superseded_by) REFERENCES ao.decisions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.deputy_checks
    ADD CONSTRAINT deputy_checks_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.deputy_checks
    ADD CONSTRAINT deputy_checks_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.deputy_checks
    ADD CONSTRAINT deputy_checks_started_by_fkey FOREIGN KEY (started_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.effects
    ADD CONSTRAINT effects_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.effects
    ADD CONSTRAINT effects_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.effects
    ADD CONSTRAINT effects_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.env_slots_0701
    ADD CONSTRAINT env_slots_0701_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.env_versions
    ADD CONSTRAINT env_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.env_versions
    ADD CONSTRAINT env_versions_env_id_fkey FOREIGN KEY (env_id) REFERENCES ao.envs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.envs
    ADD CONSTRAINT envs_current_version_id_fkey FOREIGN KEY (current_version_id) REFERENCES ao.env_versions(id);

ALTER TABLE ONLY ao.envs
    ADD CONSTRAINT envs_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.evidence
    ADD CONSTRAINT evidence_artifact_id_fkey FOREIGN KEY (artifact_id) REFERENCES ao.artifacts(id);

ALTER TABLE ONLY ao.evidence
    ADD CONSTRAINT evidence_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.evidence
    ADD CONSTRAINT evidence_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.evidence_files
    ADD CONSTRAINT evidence_files_evidence_id_fkey FOREIGN KEY (evidence_id) REFERENCES ao.evidence(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.evidence
    ADD CONSTRAINT evidence_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.evidence
    ADD CONSTRAINT evidence_tool_call_id_fkey FOREIGN KEY (tool_call_id) REFERENCES ao.tool_calls(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.goals_versions
    ADD CONSTRAINT goals_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.goals_versions
    ADD CONSTRAINT goals_versions_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.history
    ADD CONSTRAINT history_actor_id_fkey FOREIGN KEY (actor_id) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.inbox_items
    ADD CONSTRAINT inbox_items_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.inbox_items
    ADD CONSTRAINT inbox_items_decision_id_fkey FOREIGN KEY (decision_id) REFERENCES ao.decisions(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.inbox_items
    ADD CONSTRAINT inbox_items_from_actor_fkey FOREIGN KEY (from_actor) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.inbox_items
    ADD CONSTRAINT inbox_items_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.inbox_items
    ADD CONSTRAINT inbox_items_user_id_fkey FOREIGN KEY (user_id) REFERENCES ao.users(id);

ALTER TABLE ONLY ao.instruction_versions
    ADD CONSTRAINT instruction_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.instruction_versions
    ADD CONSTRAINT instruction_versions_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.log_lines
    ADD CONSTRAINT log_lines_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.mcp_servers
    ADD CONSTRAINT mcp_servers_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES ao.agents(id);

ALTER TABLE ONLY ao.mcp_servers
    ADD CONSTRAINT mcp_servers_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.mcp_servers
    ADD CONSTRAINT mcp_servers_ro_secret_ref_id_fkey FOREIGN KEY (ro_secret_ref_id) REFERENCES ao.secret_refs(id);

ALTER TABLE ONLY ao.mcp_servers
    ADD CONSTRAINT mcp_servers_rw_secret_ref_id_fkey FOREIGN KEY (rw_secret_ref_id) REFERENCES ao.secret_refs(id);

ALTER TABLE ONLY ao.mcp_servers
    ADD CONSTRAINT mcp_servers_user_secret_ref_id_fkey FOREIGN KEY (user_secret_ref_id) REFERENCES ao.secret_refs(id);

ALTER TABLE ONLY ao.mcp_servers
    ADD CONSTRAINT mcp_servers_written_by_fkey FOREIGN KEY (written_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.mcp_tools
    ADD CONSTRAINT mcp_tools_server_id_fkey FOREIGN KEY (server_id) REFERENCES ao.mcp_servers(id);

ALTER TABLE ONLY ao.message_attachments
    ADD CONSTRAINT message_attachments_artifact_id_fkey FOREIGN KEY (artifact_id) REFERENCES ao.artifacts(id);

ALTER TABLE ONLY ao.message_attachments
    ADD CONSTRAINT message_attachments_message_id_fkey FOREIGN KEY (message_id) REFERENCES ao.messages(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.messages
    ADD CONSTRAINT messages_chat_id_fkey FOREIGN KEY (chat_id) REFERENCES ao.chats(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.messages
    ADD CONSTRAINT messages_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.messages
    ADD CONSTRAINT messages_reply_to_fkey FOREIGN KEY (reply_to) REFERENCES ao.messages(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.messages
    ADD CONSTRAINT messages_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.project_image_builds
    ADD CONSTRAINT project_image_builds_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.project_image_builds
    ADD CONSTRAINT project_image_builds_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.project_image_builds
    ADD CONSTRAINT project_image_builds_version_id_fkey FOREIGN KEY (version_id) REFERENCES ao.project_image_versions(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.project_image_versions
    ADD CONSTRAINT project_image_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.project_image_versions
    ADD CONSTRAINT project_image_versions_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.project_provision
    ADD CONSTRAINT project_provision_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.project_targets
    ADD CONSTRAINT project_targets_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.project_targets
    ADD CONSTRAINT project_targets_tool_server_id_fkey FOREIGN KEY (tool_server_id) REFERENCES ao.mcp_servers(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.projects
    ADD CONSTRAINT projects_code_host_id_fkey FOREIGN KEY (code_host_id) REFERENCES ao.code_hosts(id);

ALTER TABLE ONLY ao.projects
    ADD CONSTRAINT projects_own_workflow FOREIGN KEY (workflow_id, id) REFERENCES ao.workflows(id, project_id) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE ONLY ao.projects
    ADD CONSTRAINT projects_workflow_id_fkey FOREIGN KEY (workflow_id) REFERENCES ao.workflows(id);

ALTER TABLE ONLY ao.proposals
    ADD CONSTRAINT proposals_chat_id_fkey FOREIGN KEY (chat_id) REFERENCES ao.chats(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.proposals
    ADD CONSTRAINT proposals_decided_by_fkey FOREIGN KEY (decided_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.proposals
    ADD CONSTRAINT proposals_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.provider_models
    ADD CONSTRAINT provider_models_provider_id_fkey FOREIGN KEY (provider_id) REFERENCES ao.providers(id);

ALTER TABLE ONLY ao.providers
    ADD CONSTRAINT providers_secret_ref_id_fkey FOREIGN KEY (secret_ref_id) REFERENCES ao.secret_refs(id);

ALTER TABLE ONLY ao.research_scratch
    ADD CONSTRAINT research_scratch_chat_id_fkey FOREIGN KEY (chat_id) REFERENCES ao.chats(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.run_networks
    ADD CONSTRAINT run_networks_build_id_fkey FOREIGN KEY (build_id) REFERENCES ao.project_image_builds(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.run_networks
    ADD CONSTRAINT run_networks_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES ao.agents(id);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_agent_version_id_fkey FOREIGN KEY (agent_version_id) REFERENCES ao.agent_versions(id);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_card_id_fkey FOREIGN KEY (card_id) REFERENCES ao.cards(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_chat_fk FOREIGN KEY (chat_id) REFERENCES ao.chats(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_common_version_id_fkey FOREIGN KEY (common_version_id) REFERENCES ao.instruction_versions(id);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_env_version_id_fkey FOREIGN KEY (env_version_id) REFERENCES ao.env_versions(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_goals_version_id_fkey FOREIGN KEY (goals_version_id) REFERENCES ao.goals_versions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_harness_version_id_fkey FOREIGN KEY (harness_version_id) REFERENCES ao.harness_versions(id);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_project_instr_ver_id_fkey FOREIGN KEY (project_instr_ver_id) REFERENCES ao.instruction_versions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_provider_id_fkey FOREIGN KEY (provider_id) REFERENCES ao.providers(id);

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_session_id_fkey FOREIGN KEY (session_id) REFERENCES ao.agent_sessions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.runs
    ADD CONSTRAINT runs_workflow_version_id_fkey FOREIGN KEY (workflow_version_id) REFERENCES ao.workflow_versions(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.schedules
    ADD CONSTRAINT schedules_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.schedules
    ADD CONSTRAINT schedules_last_run_id_fkey FOREIGN KEY (last_run_id) REFERENCES ao.runs(id) ON DELETE SET NULL;

ALTER TABLE ONLY ao.secret_refs
    ADD CONSTRAINT secret_refs_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.settings
    ADD CONSTRAINT settings_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.skill_sources
    ADD CONSTRAINT skill_sources_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES ao.secret_refs(id);

ALTER TABLE ONLY ao.skill_sources
    ADD CONSTRAINT skill_sources_written_by_fkey FOREIGN KEY (written_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.tool_calls
    ADD CONSTRAINT tool_calls_run_id_fkey FOREIGN KEY (run_id) REFERENCES ao.runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.users
    ADD CONSTRAINT users_id_fkey FOREIGN KEY (id) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.workflow_bound_0704
    ADD CONSTRAINT workflow_bound_0704_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.workflow_bound_0704
    ADD CONSTRAINT workflow_bound_0704_workflow_id_fkey FOREIGN KEY (workflow_id) REFERENCES ao.workflows(id);

ALTER TABLE ONLY ao.workflow_copy_0704
    ADD CONSTRAINT workflow_copy_0704_copy_version_id_fkey FOREIGN KEY (copy_version_id) REFERENCES ao.workflow_versions(id);

ALTER TABLE ONLY ao.workflow_copy_0704
    ADD CONSTRAINT workflow_copy_0704_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.workflow_copy_0704
    ADD CONSTRAINT workflow_copy_0704_template_version_id_fkey FOREIGN KEY (template_version_id) REFERENCES ao.workflow_versions(id);

ALTER TABLE ONLY ao.workflow_versions
    ADD CONSTRAINT workflow_versions_created_by_fkey FOREIGN KEY (created_by) REFERENCES ao.actors(id);

ALTER TABLE ONLY ao.workflow_versions
    ADD CONSTRAINT workflow_versions_template_version_id_fkey FOREIGN KEY (template_version_id) REFERENCES ao.workflow_versions(id);

ALTER TABLE ONLY ao.workflow_versions
    ADD CONSTRAINT workflow_versions_workflow_id_fkey FOREIGN KEY (workflow_id) REFERENCES ao.workflows(id) ON DELETE CASCADE;

ALTER TABLE ONLY ao.workflows
    ADD CONSTRAINT workflows_current_version_id_fkey FOREIGN KEY (current_version_id) REFERENCES ao.workflow_versions(id);

ALTER TABLE ONLY ao.workflows
    ADD CONSTRAINT workflows_project_id_fkey FOREIGN KEY (project_id) REFERENCES ao.projects(id) ON DELETE CASCADE;

GRANT USAGE ON SCHEMA ao TO ao_app;
GRANT USAGE ON SCHEMA ao TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.actors TO ao_app;
GRANT SELECT ON TABLE ao.actors TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.actors_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.actors_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.agent_sessions TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.agent_sessions_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.agent_sessions_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.agent_versions TO ao_app;
GRANT SELECT ON TABLE ao.agent_versions TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.agent_versions_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.agent_versions_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.agents TO ao_app;
GRANT SELECT ON TABLE ao.agents TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.alerts TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.alerts_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.artifacts TO ao_app;

GRANT SELECT(id) ON TABLE ao.artifacts TO ao_broker;

GRANT SELECT(mime) ON TABLE ao.artifacts TO ao_broker;

GRANT SELECT(size_bytes) ON TABLE ao.artifacts TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.artifacts_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.artifacts_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.auth_sessions TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.card_criteria TO ao_app;
GRANT SELECT,INSERT,DELETE ON TABLE ao.card_criteria TO ao_broker;

GRANT UPDATE(text) ON TABLE ao.card_criteria TO ao_broker;

GRANT UPDATE(passed) ON TABLE ao.card_criteria TO ao_broker;

GRANT UPDATE(set_by) ON TABLE ao.card_criteria TO ao_broker;

GRANT UPDATE(set_at) ON TABLE ao.card_criteria TO ao_broker;

GRANT UPDATE(graded_text) ON TABLE ao.card_criteria TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.cards TO ao_app;
GRANT SELECT,INSERT ON TABLE ao.cards TO ao_broker;

GRANT UPDATE(scope_md) ON TABLE ao.cards TO ao_broker;

GRANT UPDATE(due_at) ON TABLE ao.cards TO ao_broker;

GRANT UPDATE(updated_at) ON TABLE ao.cards TO ao_broker;

GRANT UPDATE(criteria_seq) ON TABLE ao.cards TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.cards_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.cards_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.chats TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.chats_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.code_hosts TO ao_app;
GRANT SELECT ON TABLE ao.code_hosts TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.code_hosts_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.commands TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.decisions TO ao_app;
GRANT SELECT,INSERT ON TABLE ao.decisions TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.decisions_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.decisions_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.deputy_checks TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.deputy_check_latest TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.deputy_checks_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.effects TO ao_app;

GRANT SELECT(kind) ON TABLE ao.effects TO ao_broker;

GRANT SELECT(status) ON TABLE ao.effects TO ao_broker;

GRANT SELECT(card_id) ON TABLE ao.effects TO ao_broker;

GRANT SELECT(output) ON TABLE ao.effects TO ao_broker;

GRANT SELECT(started_at) ON TABLE ao.effects TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.egress_cursor TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.egress_gaps TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.egress_gaps_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.egress_hosts TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.egress_refusals TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.egress_refusals_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.env_slots_0701 TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.env_versions TO ao_app;
GRANT SELECT ON TABLE ao.env_versions TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.env_versions_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.env_versions_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.envs TO ao_app;
GRANT SELECT ON TABLE ao.envs TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.envs_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.envs_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.evidence TO ao_app;
GRANT SELECT,INSERT ON TABLE ao.evidence TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.evidence_files TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.evidence_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.evidence_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.first_run_tokens TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.first_run_tokens_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.goals_versions TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.goals_versions_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.harness_versions TO ao_app;

GRANT SELECT(id) ON TABLE ao.harness_versions TO ao_broker;

GRANT SELECT(name) ON TABLE ao.harness_versions TO ao_broker;

GRANT SELECT(version) ON TABLE ao.harness_versions TO ao_broker;

GRANT SELECT(is_current) ON TABLE ao.harness_versions TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.harness_versions_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.harness_versions_id_seq TO ao_broker;

GRANT SELECT,INSERT ON TABLE ao.history TO ao_app;
GRANT INSERT ON TABLE ao.history TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.history_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.history_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.image_checks TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.inbox_items TO ao_app;
GRANT SELECT,INSERT ON TABLE ao.inbox_items TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.inbox_items_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.inbox_items_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.instruction_versions TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.instruction_versions_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.instruction_versions_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.log_lines TO ao_app;
GRANT INSERT ON TABLE ao.log_lines TO ao_broker;

GRANT SELECT(run_id) ON TABLE ao.log_lines TO ao_broker;

GRANT SELECT(seq) ON TABLE ao.log_lines TO ao_broker;

GRANT SELECT(kind) ON TABLE ao.log_lines TO ao_broker;

GRANT SELECT(text) ON TABLE ao.log_lines TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.mcp_servers TO ao_app;
GRANT SELECT ON TABLE ao.mcp_servers TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.mcp_servers_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.mcp_servers_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.mcp_tools TO ao_app;
GRANT SELECT,INSERT ON TABLE ao.mcp_tools TO ao_broker;

GRANT UPDATE(description) ON TABLE ao.mcp_tools TO ao_broker;

GRANT UPDATE(last_seen_at) ON TABLE ao.mcp_tools TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.message_attachments TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.messages TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.messages_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.project_image_builds TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.project_image_builds_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.project_image_versions TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.project_image_versions_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.project_provision TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.project_targets TO ao_app;
GRANT SELECT ON TABLE ao.project_targets TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.project_targets_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.projects TO ao_app;
GRANT SELECT ON TABLE ao.projects TO ao_broker;

GRANT UPDATE(next_card_no) ON TABLE ao.projects TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.projects_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.projects_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.proposals TO ao_app;
GRANT SELECT,INSERT ON TABLE ao.proposals TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.proposals_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.provider_models TO ao_app;
GRANT SELECT ON TABLE ao.provider_models TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.providers TO ao_app;
GRANT SELECT ON TABLE ao.providers TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.providers_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.providers_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.research_scratch TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.runs TO ao_app;
GRANT SELECT ON TABLE ao.runs TO ao_broker;

GRANT UPDATE(model_calls) ON TABLE ao.runs TO ao_broker;

GRANT UPDATE(input_tokens) ON TABLE ao.runs TO ao_broker;

GRANT UPDATE(output_tokens) ON TABLE ao.runs TO ao_broker;

GRANT UPDATE(cache_tokens) ON TABLE ao.runs TO ao_broker;

GRANT UPDATE(turns) ON TABLE ao.runs TO ao_broker;

GRANT UPDATE(result) ON TABLE ao.runs TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.tool_calls TO ao_app;
GRANT SELECT,INSERT,UPDATE ON TABLE ao.tool_calls TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.run_memory TO ao_app;
GRANT SELECT ON TABLE ao.run_memory TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.run_networks TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.run_networks_id_seq TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.runs_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.runs_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.schedules TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.schedules_id_seq TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.schema_version TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.secret_refs TO ao_app;
GRANT SELECT ON TABLE ao.secret_refs TO ao_broker;

GRANT UPDATE(last_used_at) ON TABLE ao.secret_refs TO ao_broker;

GRANT UPDATE(last_used_by) ON TABLE ao.secret_refs TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.secret_refs_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.secret_refs_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.settings TO ao_app;
GRANT SELECT ON TABLE ao.settings TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.skill_sources TO ao_app;
GRANT SELECT ON TABLE ao.skill_sources TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.skill_sources_id_seq TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.tool_calls_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.tool_calls_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.users TO ao_app;

GRANT SELECT(id) ON TABLE ao.users TO ao_broker;

GRANT SELECT(role) ON TABLE ao.users TO ao_broker;

GRANT SELECT(ntfy_topic) ON TABLE ao.users TO ao_broker;

GRANT SELECT(disabled_at) ON TABLE ao.users TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.workflow_bound_0704 TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.workflow_copy_0704 TO ao_app;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.workflow_versions TO ao_app;

GRANT SELECT(id) ON TABLE ao.workflow_versions TO ao_broker;

GRANT SELECT(graph) ON TABLE ao.workflow_versions TO ao_broker;

GRANT SELECT,USAGE ON SEQUENCE ao.workflow_versions_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.workflow_versions_id_seq TO ao_broker;

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE ao.workflows TO ao_app;

GRANT SELECT,USAGE ON SEQUENCE ao.workflows_id_seq TO ao_app;
GRANT SELECT,USAGE ON SEQUENCE ao.workflows_id_seq TO ao_broker;

ALTER DEFAULT PRIVILEGES FOR ROLE ao_owner IN SCHEMA ao GRANT SELECT,USAGE ON SEQUENCES TO ao_app;

ALTER DEFAULT PRIVILEGES FOR ROLE ao_owner IN SCHEMA ao GRANT SELECT,INSERT,DELETE,UPDATE ON TABLES TO ao_app;
