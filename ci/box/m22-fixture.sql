-- M2.2 root half: the rows of one run for the broker, in the scratch database ao_m22 (psql variables: runkey, sockdir, vaultpath, vaultfield, provurl)
\set ON_ERROR_STOP on
-- first run of the database: the secret, provider and agent rows (skipped when they exist); every run gets its own card (:cardno)
INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('prov-key', :'vaultpath', :'vaultfield') ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING;
INSERT INTO ao.providers(name, wire, base_url, auth, secret_ref_id) SELECT 'fakeprov','openai',:'provurl','bearer', id FROM ao.secret_refs WHERE name='prov-key' ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING;
INSERT INTO ao.provider_models(provider_id, model) SELECT id,'fake-model' FROM ao.providers WHERE name='fakeprov' ON CONFLICT DO NOTHING;
INSERT INTO ao.cards(project_id,no,title,stage_key,state,engine_node,created_by) SELECT p.id, :cardno, 'm22 card ' || :cardno, 'build', 'running', 'n3', (SELECT id FROM ao.actors WHERE name='system') FROM ao.projects p WHERE slug='demo';   -- the card runs the run, as the engine has it while a container lives (ask_owner is written only then)
INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
SELECT :'runkey','step',c.project_id,c.id,a.id,'n3','build',1,'work','starting','rw',a.current_version_id,(SELECT id FROM ao.workflow_versions LIMIT 1),(SELECT id FROM ao.env_versions LIMIT 1),'sha256:x',(SELECT id FROM ao.harness_versions LIMIT 1),(SELECT id FROM ao.providers WHERE name='fakeprov'),'fake-model','low',:'runkey'
FROM ao.agents a, ao.cards c WHERE a.name='engineer' AND c.title='m22 card ' || :cardno;
UPDATE ao.agent_versions SET permissions='{"fields":{"description":"rw"},"actions":{"attach_evidence":true,"ask_owner":true,"file_decision":true,"create_card":true}}';
-- the grant, as BuildGrant would write it (the Go tests prove BuildGrant; this item proves what the REAL users can do with one)
UPDATE ao.runs r SET socket_dir=:'sockdir', grant_json=jsonb_build_object('run_key', r.run_key, 'run_id', r.id, 'mode', 'rw', 'project', 'demo', 'project_id', r.project_id, 'card_id', r.card_id,
  'agent', 'engineer', 'agent_id', r.agent_id,
  'servers', '[]'::jsonb, 'factory_tools', '["submit_result","attach_evidence","ask_owner","write_scope","create_card","file_decision"]'::jsonb,
  'provider', jsonb_build_object('name','fakeprov','base_url',:'provurl','wire','openai','auth','bearer','model','fake-model','env_name','PROVIDER_API_KEY',
     'key', jsonb_build_object('name','prov-key','mount',split_part(:'vaultpath','/',1),'path',substring(:'vaultpath' from position('/' in :'vaultpath')+1),'field',:'vaultfield')),
  'caps', '{"ask":5,"create_card":3,"decision":3}'::jsonb) WHERE r.run_key=:'runkey';
