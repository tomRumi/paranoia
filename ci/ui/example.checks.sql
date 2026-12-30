-- More example data for the Checks step (PAR-293), on top of example.sql. It is loaded for t_checks.js, and by hand with `UI_EXAMPLES=checks testdb ci/ui/run.sh up`.
-- It is apart because its long project name shows layout faults on pages other browser tests walk over.
-- A Checks step (PAR-293): a project of its own with a long name, whose workflow is the engine gate's (ci/engine/gate/checks_step.json) with a third check. LSHOP-1 stands on the step:
-- one check passed, one found a fault and grades A1 otherwise, one asks the owner.
\set checksgraph `cat ci/engine/gate/checks_step.json`
begin;
insert into ao.projects(slug,prefix,kind,workflow_id) select 'a-webshop-with-a-rather-long-project-name','LSHOP',p.kind,p.workflow_id from ao.projects p where p.slug='demo';
insert into ao.workflows(slug,name,project_id,kind) select 'a-webshop-with-a-rather-long-project-name','Build, then several checks at the same time',id,'project' from ao.projects where prefix='LSHOP';
with g as (select jsonb_set(jsonb_set(x.g,'{nodes}',(x.g->'nodes')||'[{"id":"k3","type":"agent","x":402,"y":720,"cfg":{"name":"Use the page as a visitor on a small phone","agent":"tester","mode":"ro","retries":1}}]'::jsonb),
    '{edges}',(x.g->'edges')||'[{"from":"ks","to":"k3","kind":"policy"}]'::jsonb) g from (select :'checksgraph'::jsonb g) x),
v as (insert into ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by)
  select w.id,1,g.g,md5(g.g::text),'example: a Checks step',(select id from ao.actors where name='uitest') from g, ao.workflows w where w.slug='a-webshop-with-a-rather-long-project-name' returning id,workflow_id),
e as (insert into ao.envs(name,project_id,kind) select p.slug,p.id,'project' from ao.projects p where p.prefix='LSHOP' returning id),
p as (update ao.projects p set workflow_id=v.workflow_id from v where p.prefix='LSHOP')
update ao.workflows w set current_version_id=v.id from v where w.id=v.workflow_id;
insert into ao.env_versions(env_id,version,image_ref,image_digest,created_by)
select n.id,1,d.image_ref,d.image_digest,d.created_by from ao.envs n join ao.projects p on p.id=n.project_id and p.prefix='LSHOP', ao.projects dp join ao.envs de on de.project_id=dp.id join ao.env_versions d on d.id=de.current_version_id where dp.slug='demo' limit 1;
update ao.envs e set current_version_id=v.id from ao.env_versions v, ao.projects p where v.env_id=e.id and p.id=e.project_id and p.prefix='LSHOP';
commit;
insert into ao.cards(project_id,no,title,body_md,priority,stage_key,backlog_list,workflow_version_id,state,state_detail,engine_node,created_by,placement_seq)
select p.id,1,'A visitor sees the price with tax on every product page','Prices show without tax today.','normal','build','qualified',w.current_version_id,'waiting_owner','Waiting for you: Should the price without tax stay as a second line?','ks',(select id from ao.actors where name='uitest'),1
from ao.projects p join ao.workflows w on w.id=p.workflow_id where p.prefix='LSHOP';
insert into ao.card_criteria(card,id,ordinal,text) select c.id,x.id,x.n,x.text from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP',
  (values ('A1',1,'Every product page shows the price with tax'),('A2',2,'The basket adds up the same prices')) as x(id,n,text);
update ao.card_criteria x set passed=(x.id='A2'), set_by=case x.id when 'A1' then 'architect' else 'reviewer' end, set_at=now(), graded_text=x.text from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP' where x.card=c.id;
update ao.projects set evidence='{"kind":"files"}' where prefix='LSHOP';
-- the engine of ci/ui leaves the card as seeded
update ao.cards c set due_at=now()+interval '300 days' from ao.projects p where p.id=c.project_id and p.prefix='LSHOP';
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,workflow_version_id,head_sha,reason,started_at,ended_at,result)
select format('card:%s:p1:%s:g0:v0:a1',c.uid,x.node),'step',a.id,x.status,x.mode,a.current_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,'ui-checks-'||x.node,c.project_id,c.id,x.node,'build',c.workflow_version_id,
  '3f2a9c1d0b7e4a5c8d6f1e2b3a4c5d6e7f8a9b0c',case when x.status='parked' then 'asked the owner' end,now()-x.age,case when x.status='ok' then now()-x.age+interval '4 minutes' end,x.result::jsonb
from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP', ao.runs r,
  (values (1,'n8','engineer','ok','rw',interval '30 minutes','{"verdict":"done","summary":"The price with tax is on the product pages."}'),
   (2,'k1','reviewer','ok','ro',interval '20 minutes','{"verdict":"approve","summary":"The change reads well.","criteria":[{"id":"A1","grade":"pass","evidence":"read the template"},{"id":"A2","grade":"pass"}]}'),
   (3,'k2','architect','ok','ro',interval '20 minutes','{"verdict":"send_back","summary":"The sale page still shows the price without tax.","criteria":[{"id":"A1","grade":"fail","evidence":"the sale page shows 10.00, not 11.90"}]}'),
   (4,'k3','tester','parked','ro',interval '20 minutes',null)) as x(n,node,agent,status,mode,age,result) join ao.agents a on a.name=x.agent
where r.run_key='ui-run-901' order by x.n;
insert into ao.inbox_items(idempotency_key,kind,card_id,run_id,from_actor,title,body,status,options)
select 'ui-checks-question','question',r.card_id,r.id,a.id,'Should the price without tax stay as a second line?','The shop sells to firms too.','open','["Keep it as a second line","Show only the price with tax"]'
from ao.runs r, ao.actors a where r.container_name='ui-checks-k3' and a.name='tester';

-- LSHOP-2 went back from the step: one check passed, one found a fault and grades A1 otherwise, and the engineer has worked since. The checks have not looked again.
insert into ao.cards(project_id,no,title,body_md,priority,stage_key,backlog_list,workflow_version_id,state,state_detail,engine_node,created_by,placement_seq,rounds)
select p.id,2,'The basket shows the price with tax','Prices show without tax today.','normal','build','qualified',w.current_version_id,'waiting_slot','Waiting for a slot','n8',(select id from ao.actors where name='uitest'),1,'{"@past":1}'
from ao.projects p join ao.workflows w on w.id=p.workflow_id where p.prefix='LSHOP';
insert into ao.card_criteria(card,id,ordinal,text) select c.id,'A1',1,'The basket shows the price with tax' from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP' where c.no=2;
update ao.card_criteria x set passed=false, set_by='architect', set_at=now(), graded_text=x.text from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP' where x.card=c.id and c.no=2;
update ao.cards c set due_at=now()+interval '300 days' from ao.projects p where p.id=c.project_id and p.prefix='LSHOP' and c.no=2;
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,workflow_version_id,head_sha,started_at,ended_at,result)
select format('card:%s:p1:%s:g%s:v0:a1',c.uid,x.node,x.round),'step',a.id,'ok',x.mode,a.current_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,'ui-back-'||x.n,c.project_id,c.id,x.node,'build',c.workflow_version_id,
  '8b1e4d2a9c0f3b6e5a7d1c2f4e6a8b0c2d4f6a8e',now()-x.age,now()-x.age+interval '4 minutes',x.result::jsonb
from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP' and c.no=2, ao.runs r,
  (values (1,'n8',0,'engineer','rw',interval '50 minutes','{"verdict":"done","summary":"The basket shows the price with tax."}'),
   (2,'k1',0,'reviewer','ro',interval '40 minutes','{"verdict":"approve","summary":"The change reads well.","criteria":[{"id":"A1","grade":"pass","evidence":"read the template"}]}'),
   (3,'k2',0,'architect','ro',interval '40 minutes','{"verdict":"send_back","summary":"The basket total is without tax.","criteria":[{"id":"A1","grade":"fail","evidence":"the total shows 10.00, not 11.90"}]}'),
   (4,'k3',0,'tester','ro',interval '40 minutes','{"verdict":"approve","summary":"It reads well on a phone."}'),
   (5,'n8',1,'engineer','rw',interval '10 minutes','{"verdict":"done","summary":"Reworked the total."}')) as x(n,node,round,agent,mode,age,result) join ao.agents a on a.name=x.agent
where r.run_key='ui-run-901' order by x.n;

-- LSHOP-3 is at the step: one check passed, one is to run, and one could not start.
insert into ao.cards(project_id,no,title,body_md,priority,stage_key,backlog_list,workflow_version_id,state,state_detail,engine_node,created_by,placement_seq)
select p.id,3,'The checkout remembers the address','The address is asked for again.','normal','build','qualified',w.current_version_id,'waiting_slot','Waiting for a slot','ks',(select id from ao.actors where name='uitest'),1
from ao.projects p join ao.workflows w on w.id=p.workflow_id where p.prefix='LSHOP';
update ao.cards c set due_at=now()+interval '300 days' from ao.projects p where p.id=c.project_id and p.prefix='LSHOP' and c.no=3;
insert into ao.history(actor_id,kind,action,project_id,card_id,summary,after)
select c.created_by,'run','check.open',c.project_id,c.id,'Small phone could not start: its agent is archived','{"tag":"INFRA","at":"p1:k3:g0:r0"}'
from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP' and c.no=3;

-- LSHOP-4: two checks escalated, so the owner is asked once. The request is what the engine writes: no recommendation, each check's reason in "why".
insert into ao.cards(project_id,no,title,body_md,priority,stage_key,backlog_list,workflow_version_id,state,state_detail,engine_node,created_by,placement_seq)
select p.id,4,'The shop names its delivery times','No delivery time shows today.','normal','build','qualified',w.current_version_id,'waiting_gate','Waiting for you: Checks','ks',(select id from ao.actors where name='uitest'),1
from ao.projects p join ao.workflows w on w.id=p.workflow_id where p.prefix='LSHOP';
update ao.cards c set due_at=null from ao.projects p where p.id=c.project_id and p.prefix='LSHOP' and c.no=4;
insert into ao.inbox_items(idempotency_key,kind,card_id,gate_node_id,from_actor,title,body,status,options)
select 'ui-checks-escalated','approval',c.id,'ks',c.created_by,'LSHOP-4: Checks',c.title,'open',
  jsonb_build_object('what','Checks: may “'||c.title||'” pass?','why',E'Code check (reviewer) escalated: the delivery promise is a business call.\n\nSecurity check (architect) escalated: the carrier''s terms are unclear.',
    'options','[{"label":"Approve","consequence":"The card goes on to QA.","leads_to":"go_on"},{"label":"Send back","consequence":"Back to Build.","leads_to":"send_back"}]'::jsonb)
from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP' where c.no=4;
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,workflow_version_id,head_sha,started_at,ended_at,result)
select format('card:%s:p1:%s:g0:v0:a1',c.uid,x.node),'step',a.id,'ok','ro',a.current_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,'ui-asked-'||x.node,c.project_id,c.id,x.node,'build',c.workflow_version_id,
  '5d7c9b1a3e2f4c6d8a0b1c3e5f7a9d2b4c6e8f0a',now()-interval '20 minutes',now()-interval '16 minutes',x.result::jsonb
from ao.cards c join ao.projects p on p.id=c.project_id and p.prefix='LSHOP' and c.no=4, ao.runs r,
  (values (1,'k1','reviewer','{"verdict":"escalate","summary":"The delivery promise is a business call."}'),
   (2,'k2','architect','{"verdict":"escalate","summary":"The carrier''s terms are unclear."}'),
   (3,'k3','tester','{"verdict":"approve","summary":"It reads well on a phone."}')) as x(n,node,agent,result) join ao.agents a on a.name=x.agent
where r.run_key='ui-run-901' order by x.n;
