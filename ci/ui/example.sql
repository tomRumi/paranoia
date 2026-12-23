-- ci/ui/example.sql : what a screen looks like in use, for ci/ui/run.sh: cards at every kind of stop, a gate and a question that wait for the owner, runs that went well and badly, long names.
-- It adds to the seeded example projects. Every value is made up.
insert into ao.secret_refs(name,bao_path,bao_field,connector_only,kind) select 'memory/ao-p-'||slug||'/admin','memory/ao-p-'||slug||'/admin','token',false,'managed' from ao.projects on conflict do nothing;
-- the test login (ci/ui/run.sh gives it its password afterwards), so that it has chat sessions of its own
insert into ao.actors(kind,name) values ('user','uitest');
insert into ao.users(id,login,display_name,role,password_hash) select id,'uitest','uitest','owner','set-by-run.sh' from ao.actors where name='uitest';
with d as (select p.id pid, p.workflow_id wid, w.current_version_id wfv from ao.projects p join ao.workflows w on w.id=p.workflow_id where p.slug='demo'),
     o as (select id from ao.actors where name='uitest' union all select id from ao.actors where kind='system' limit 1)
insert into ao.cards(project_id,no,title,body_md,scope_md,priority,stage_key,backlog_list,workflow_version_id,state,state_detail,engine_node,created_by,created_at,waiting_since,placement_seq)
select d.pid, 900+x.no, x.title, x.body, x.scope, x.prio, x.stage, 'qualified', d.wfv, x.state, x.detail, x.node, (select id from o limit 1), now()-interval '3 days', now()-interval '2 hours', 1
from d, (values
 (1,'A visitor can send the contact form and gets an answer page','The old form loses messages.

- **Seen:** three messages since Monday never arrived.
- **Where:** `/contact`, on phone and desktop.

See [the report](https://example.org/report) and card DEMO-1.','# For the owner

**What you decide now.** Whether the new form replaces the old one.

## Work
1. A form with name, address and message.
2. An answer page.

| Field | Required |
|---|---|
| Name | no |
| Message | yes |

```
curl -s https://example.org/contact | grep form
```','high','build','waiting_gate','Waiting for you: Approve the work','n4'),
 (2,'Which of the two calendars should the booking page use','The page can use either.','','normal','build','waiting_owner','Waiting for your answer','n3'),
 (3,'Take a copy of the uploads every night','','','low','build','blocked','the box image localhost/ao-tools-build:1 is not built on this box: a-long-unbroken-reason-/srv/ao_app/images/tools/build/with/a/path/that/never/breaks/at/all/and/goes/on','n3'),
 (4,'Shorten the names of the menu so that they fit on a phone','','','normal','done','done','Done','n8')
) as x(no,title,body,scope,prio,stage,state,detail,node);
update ao.cards set blocked_tag='INFRA', blocked_fix='{"href":"/health#box-images","label":"Open Box images on Health"}' where no=903;
update ao.cards set done_at=now()-interval '1 day' where no=904;
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,fail_tag,reason,started_at,ended_at,result)
select 'ui-run-'||c.no,'step',a.id,case when c.no=903 then 'failed' else 'ok' end,'rw',av.id,(select e.current_version_id from ao.envs e where e.project_id=c.project_id),
 'sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',(select min(id) from ao.harness_versions),(select min(id) from ao.providers),'a-model-name-that-is-rather-long/v2-preview','high',
 'ao-run-demo-ui-run-container-with-a-long-name-'||c.no,c.project_id,c.id,'n3','build',case when c.no=903 then 'AGENT' end,
 case when c.no=903 then 'the harness exited 1: /usr/local/bin/some-tool --with-a-very-long-flag=/a/long/path/that/never/breaks/because/it/has/no/spaces/at/all/and/keeps/going' end,
 now()-interval '25 minutes',now()-interval '5 minutes',jsonb_build_object('verdict','done','summary','The form is on the page and answers. **Checked:** both sizes, with and without a name.')
from ao.cards c join ao.projects p on p.id=c.project_id, ao.agents a join lateral (select id from ao.agent_versions where agent_id=a.id order by id desc limit 1) av on true
where p.slug='demo' and a.name='engineer' and c.no between 901 and 904;
insert into ao.inbox_items(idempotency_key,kind,card_id,run_id,gate_node_id,from_actor,title,body,status,options)
select 'ui-'||c.no, x.kind, c.id, r.id, x.gate, (select id from ao.actors where kind='system' limit 1), x.title, x.body, 'open', x.options::jsonb
from ao.cards c join ao.projects p on p.id=c.project_id join ao.runs r on r.card_id=c.id join (values
 (901,'approval','n4','DEMO-901: Approve the work','A visitor can send the contact form and gets an answer page',$d${"what":"Put the new contact form on the live site, in place of the old one.","why":"The new form is built and tested. The old form has lost **three messages** since Monday, and nobody noticed.","options":[{"label":"Publish the new form today","consequence":"Paranoia replaces the old form in a few minutes. The tester then sends one message through it.","pros":"No more lost messages. The team sees each one at once.","cons":"The page that thanks the visitor is in English only.","cost_risk":"No cost. Low risk: only the contact page changes.","undo":"Yes: the engineer puts the old form back in one step.","leads_to":"go_on"},{"label":"Translate the thank-you page first","consequence":"The engineer adds the Hungarian text, then the card comes back to this gate.","pros":"Every visitor reads the answer in the right language.","cons":"The old form stays for one more day and may lose messages.","cost_risk":"About one hour of work by the engineer.","undo":"Not needed: nothing is live yet.","leads_to":"send_back"}],"recommended":"Publish the new form today","reason":"Lost messages cost more than one page in English, and the translation can follow tomorrow."}$d$),
 (902,'question',null,'Which calendar should the booking page use?','Both work. The first is free, the second sends reminders and costs 5 a month.','["The free one","The one with reminders"]'),
 (903,'failure',null,'DEMO-903 is blocked: the box image is not built','the box image localhost/ao-tools-build:1 is not built on this box','[]')
) as x(no,kind,gate,title,body,options) on x.no=c.no where p.slug='demo';
-- Chat sessions with the engineer: two open ones, one of them named at length, one that ended, and one a schedule made. The run of the done card DEMO-904 is one whose session was deleted.
insert into ao.schedules(name,prompt,spec,next_run_at,created_by) select 'Weekly updates','Check for updates.','daily at 06:00', now()+interval '300 days', id from ao.actors where name='uitest';
insert into ao.chats(agent_id,title,created_by,schedule_id,created_at,ended_at,ended_why,ended_by)
select a.id, x.title, u.id, case when x.n=1 then (select max(id) from ao.schedules) end, now()-x.age, case when x.n=2 then now()-interval '2 days' end, case when x.n=2 then 'button' end, case when x.n=2 then u.id end
from ao.agents a, ao.actors u, (values (1,'Weekly updates',interval '6 days'),(2,'',interval '4 days'),(3,'A name that goes on for a long time so that the list has to cut it somewhere',interval '3 hours'),(4,'',interval '1 hour')) as x(n,title,age)
where a.name='engineer' and u.name='uitest' order by x.n;
with c as (select ch.id, row_number() over (order by ch.id) n, ch.created_by, ch.agent_id from ao.chats ch),
     m as (insert into ao.messages(chat_id,role,body,client_key,created_by,created_at)
       select c.id,'user',x.ask,'ui-'||c.n,c.created_by,now()-interval '50 minutes' from c join (values
        (1,'Check for updates.'),(2,'Why did the backup of Monday take twice as long as usual?'),(3,'Plan the move of the uploads to the new disk.'),(4,'Which pages of the site have no description?')) as x(n,ask) on x.n=c.n returning id, chat_id)
insert into ao.messages(chat_id,role,body,reply_to,created_by,created_at)
select m.chat_id,'agent','Three pages have none: **Contact**, **Prices** and the archive. I can write a draft for each of them.',m.id,c.agent_id,now()-interval '49 minutes' from m join c on c.id=m.chat_id;
update ao.runs set log_deleted_at=now()-interval '1 hour', result=null where run_key='ui-run-904';
-- agents' pages (t_agentsettings.js): the researcher on a subscription sign-in with open web access and the exposure accepted, holding an older model; the tester on a provider whose key the broker holds
insert into ao.providers(name,wire,base_url,auth) values ('claude-max','anthropic','https://api.anthropic.com','anthropic_oauth'),('keyed','openai','https://example.org/v1','bearer');
insert into ao.provider_models(provider_id,model) select p.id,m.model from ao.providers p join (values ('claude-max','claude-opus-5-10'),('claude-max','claude-opus-5-5'),('claude-max','claude-sonnet-5-5'),('keyed','some-model')) as m(provider,model) on m.provider=p.name;
with v as (
  insert into ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,default_env_id,note,created_by,permissions,open_web,accept_token_exposure,no_tool_servers)
  select a.id,av.version+1,av.instructions_md,av.instructions_sha,p.id,x.model,av.effort,av.harness_name,av.default_env_id,'example',av.created_by,av.permissions,x.web,x.web,x.web
  from (values ('researcher','claude-max','claude-opus-5-5',true),('tester','keyed','some-model',false)) as x(agent,provider,model,web)
  join ao.agents a on a.name=x.agent join ao.agent_versions av on av.id=a.current_version_id join ao.providers p on p.name=x.provider
  returning id,agent_id)
update ao.agents a set current_version_id=v.id from v where a.id=v.agent_id;
-- a session with the deputy-owner, for the Chat page and the pane beside a page (t_pane.js). ci/ui/run.sh then sets the password of this login uitest.
with c as (insert into ao.chats(agent_id,created_by) select a.id,u.id from ao.agents a, ao.actors u where a.name='deputy-owner' and u.name='uitest' returning id,created_by),
     q as (insert into ao.messages(chat_id,role,body,created_by,page) select id,'user','How do I add a Claude subscription?',created_by,'{"path":"/integrations/providers","title":"Models"}'::jsonb from c returning id,chat_id,created_by)
insert into ao.messages(chat_id,role,body,reply_to,created_by)
select chat_id,'agent','Add it on the Models page:

- choose **Claude subscription** as the sign-in
- paste the token into the key field
- press *Save*

Open [the Models page](/integrations/providers), or read [the provider''s own guide](https://example.org/guide). A long address wraps: https://example.org/a/very/long/path/that/has/no/spaces/at/all/and/keeps/going/and/going/further/than/the/pane/is/wide',id,created_by from q;
