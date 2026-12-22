SET search_path = ao;
INSERT INTO actors(kind,name) VALUES ('user','owner'),('agent','engineer'),('system','system');
INSERT INTO users(id,login,display_name,password_hash) VALUES (1,'owner','Owner','x');
INSERT INTO secret_refs(name,bao_path) VALUES ('s1','ao/s1');
INSERT INTO providers(name,wire,base_url,auth) VALUES ('p','openai','http://x','none');
INSERT INTO provider_models(provider_id,model) VALUES (1,'m');
INSERT INTO harness_versions(name,version,path,tree_sha256,manifest) VALUES ('fake','1','/x','abc','{}');
INSERT INTO envs(name) VALUES ('e');
INSERT INTO env_versions(env_id,version,image_ref,created_by) VALUES (1,1,'img',3);
INSERT INTO agents(id,name,move_role) VALUES (2,'engineer','engineer');
INSERT INTO agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,permissions,created_by)
  VALUES (2,1,'do','sha',1,'m','low','fake','{"fields":{},"actions":{}}',3);
INSERT INTO workflows(slug,name,kind) VALUES ('w','w','template');
INSERT INTO workflow_versions(workflow_id,version,graph,graph_sha256,created_by) VALUES (1,1,'{}','x',3);
-- a project points only at its own workflow (0704 projects_own_workflow, checked at commit): the project, its workflow, then the pointer, in one transaction
BEGIN;
INSERT INTO projects(slug,prefix,kind,workflow_id) VALUES ('p1','P','t',1);
INSERT INTO workflows(slug,name,kind,project_id) SELECT 'project-p1','w','project',id FROM projects WHERE slug='p1';
UPDATE projects SET workflow_id=(SELECT id FROM workflows WHERE slug='project-p1') WHERE slug='p1';
COMMIT;
INSERT INTO cards(project_id,no,title,stage_key,created_by) VALUES (1,1,'c','backlog',1);
INSERT INTO runs(run_key,kind,project_id,card_id,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name)
  VALUES ('k1','step',1,1,2,'running','ro',1,1,'sha256:x',1,1,'m','low','c1');
INSERT INTO mcp_servers(name,transport,url,ro_strategy) VALUES ('m','http','http://x','no_writes');
INSERT INTO mcp_tools(server_id,name) VALUES (1,'t1');
INSERT INTO tool_calls(run_id,server,tool,class,allowed) VALUES (1,'m','t1','read',true);
INSERT INTO history(actor_id,kind,action,summary) VALUES (1,'card','card.created','fixture row');
INSERT INTO settings(key,value) VALUES ('paused','false');
