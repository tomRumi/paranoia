-- compat: additive
-- One shared build cache per project (PAR-180): the environment names the folders and the fill command, Paranoia fills a base and every run of the project layers its own
-- writes over it.
--
-- down:
-- down: SET search_path = ao;
-- down: DROP TABLE build_cache, build_bases;
-- down: ALTER TABLE runs DROP COLUMN cache_base_id;
-- down: ALTER TABLE env_versions DROP COLUMN cache_folders, DROP COLUMN cache_command;
-- down: DELETE FROM ao.schema_version WHERE version=757;
SET search_path = ao;

ALTER TABLE env_versions
    ADD COLUMN cache_folders text[] NOT NULL DEFAULT '{}',
    ADD COLUMN cache_command text NOT NULL DEFAULT '';

ALTER TABLE runs ADD COLUMN cache_base_id bigint;

-- One row per fill. A base is published while it is 'ready' and not removed; its files are <run dir>/buildcache/<project id>/<id>/.
CREATE TABLE build_bases (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id  bigint NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    env_version integer NOT NULL,
    image       text NOT NULL,
    folders     text[] NOT NULL,
    command     text NOT NULL,
    commit_sha  text NOT NULL DEFAULT '',
    state       text NOT NULL CHECK (state IN ('filling', 'ready', 'failed')),
    reason      text NOT NULL DEFAULT '',
    bytes       bigint NOT NULL DEFAULT 0,
    started_at  timestamptz NOT NULL DEFAULT now(),
    ended_at    timestamptz,
    removed_at  timestamptz
);
CREATE INDEX build_bases_project ON build_bases (project_id, id DESC);

-- What the tab says beside the newest base: why no fill starts, and what the agents' layers take together.
CREATE TABLE build_cache (
    project_id   bigint PRIMARY KEY REFERENCES projects (id) ON DELETE CASCADE,
    note         text NOT NULL DEFAULT '',
    layers_bytes bigint NOT NULL DEFAULT 0,
    checked_at   timestamptz NOT NULL DEFAULT now()
);
