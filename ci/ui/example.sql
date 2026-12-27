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
-- a closed card (PAR-41): off the board, listed behind the Backlog's "Closed 1"
with c as (insert into ao.cards(project_id,no,title,priority,stage_key,backlog_list,workflow_version_id,state,state_detail,created_by)
  select p.id, 905, 'Add a visitor counter to the footer','normal','backlog','closed',w.current_version_id,'idle','',(select id from ao.actors where name='uitest') from ao.projects p join ao.workflows w on w.id=p.workflow_id where p.slug='demo' returning id, project_id, created_by)
insert into ao.history(actor_id,kind,action,project_id,card_id,summary,after) select created_by,'card','card.closed',project_id,id,'closed the card: merged into DEMO-901','{"why":"merged","into":"DEMO-901","note":"The counter is part of the new form page."}' from c;
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,fail_tag,reason,started_at,ended_at,result)
select 'ui-run-'||c.no,'step',a.id,case when c.no=903 then 'failed' else 'ok' end,'rw',av.id,(select e.current_version_id from ao.envs e where e.project_id=c.project_id),
 'sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',(select min(id) from ao.harness_versions),(select min(id) from ao.providers),'a-model-name-that-is-rather-long/v2-preview','high',
 'ao-run-demo-ui-run-container-with-a-long-name-'||c.no,c.project_id,c.id,'n3','build',case when c.no=903 then 'AGENT' end,
 case when c.no=903 then 'the harness exited 1: /usr/local/bin/some-tool --with-a-very-long-flag=/a/long/path/that/never/breaks/because/it/has/no/spaces/at/all/and/keeps/going' end,
 now()-interval '25 minutes',now()-interval '5 minutes',jsonb_build_object('verdict','done','summary','The form is on the page and answers. **Checked:** both sizes, with and without a name.')
from ao.cards c join ao.projects p on p.id=c.project_id, ao.agents a join lateral (select id from ao.agent_versions where agent_id=a.id order by id desc limit 1) av on true
where p.slug='demo' and a.name='engineer' and c.no between 901 and 904;
-- the commands of run_check (PAR-23) on DEMO-901: one that passed, one that failed, one cut at the time limit
insert into ao.run_checks(run_id,card_id,command,state,exit_code,output,why,closed_at)
select r.id,r.card_id,x.command,x.state,x.code,x.output,x.why,now()-interval '6 minutes' from ao.runs r, (values
 (1,'testdb go test ./web/screens/form/...','done',1,E'--- FAIL: TestTheFormWantsAName\n    form_test.go:41: got 200, want 422',null),
 (2,'npx playwright test forms/contact.spec.ts --reporter=line --config=ci/pw/a/very/long/path/that/never/breaks/because/it/has/no/spaces.config.ts','unfinished',null,'Running 4 tests','the command was still running at the time limit of 10m0s and was ended'),
 (3,'git diff origin/main --stat && testdb go test ./web/screens/form/...','done',0,E' form/contact.html | 24 ++++++\nok   form 0.412s',null)
) as x(n,command,state,code,output,why) where r.run_key='ui-run-901' order by x.n;
insert into ao.inbox_items(idempotency_key,kind,card_id,run_id,gate_node_id,from_actor,title,body,status,options)
-- a gate's request has the key the engine looks it up by (card.gateKey), else its Approve is refused
select case when x.kind='approval' then format('gate:card:%s:p%s:%s:g0:v%s', c.uid, c.placement_seq, x.gate, c.gate_seq) else 'ui-'||c.no end, x.kind, c.id, r.id, x.gate, (select id from ao.actors where kind='system' limit 1), x.title, x.body, 'open', x.options::jsonb
from ao.cards c join ao.projects p on p.id=c.project_id join ao.runs r on r.card_id=c.id join (values
 (901,'approval','n4','DEMO-901: Approve the work','A visitor can send the contact form and gets an answer page',$d${"what":"Put the new contact form on the live site, in place of the old one.","why":"The new form is built and tested. The old form has lost **three messages** since Monday, and nobody noticed.","options":[{"label":"Publish the new form today","consequence":"Paranoia replaces the old form in a few minutes. The tester then sends one message through it.","pros":"No more lost messages. The team sees each one at once.","cons":"The page that thanks the visitor is in English only.","cost_risk":"No cost. Low risk: only the contact page changes.","undo":"Yes: the engineer puts the old form back in one step.","leads_to":"go_on"},{"label":"Translate the thank-you page first","consequence":"The engineer adds the German text, then the card comes back to this gate.","pros":"Every visitor reads the answer in the right language.","cons":"The old form stays for one more day and may lose messages.","cost_risk":"About one hour of work by the engineer.","undo":"Not needed: nothing is live yet.","leads_to":"send_back"}],"recommended":"Publish the new form today","reason":"Lost messages cost more than one page in English, and the translation can follow tomorrow."}$d$),
 (902,'question',null,'Which calendar should the booking page use?','Both work. The first is free, the second sends reminders and costs 5 a month.','["The free one","The one with reminders"]'),
 (903,'failure',null,'DEMO-903 is blocked: the box image is not built','the box image localhost/ao-tools-build:1 is not built on this box','[]')
) as x(no,kind,gate,title,body,options) on x.no=c.no where p.slug='demo';
-- research (PAR-170): DEMO-901's architect asked twice (a flagged answer, so its gate pane warns, and a failed one), DEMO-902's is left open (the app closes it at its start)
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,started_at,ended_at)
select 'ui-asker:p1:'||r.run_key,'step',a.id,'ok','ro',a.current_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,'ui-asker-'||r.run_key,r.project_id,r.card_id,'n3','refinement',now()-interval '50 minutes',now()-interval '40 minutes'
from ao.runs r, ao.agents a where a.name='architect' and r.run_key in ('ui-run-901','ui-run-902');
insert into ao.card_research(card_id,run_id,question,state,answer,screen_outcome,screen_score,why,closed_at)
select r.card_id,r.id,x.question,x.state,x.answer,x.outcome,x.score,x.why,case when x.state in ('answered','failed') then now()-interval '45 minutes' end
from ao.runs r join (values
 ('ui-asker:p1:ui-run-901',1,'Does the form plugin the site uses still get security fixes, and which version is the last one?','answered','Yes. The last version is **4.2**, released this month.

- Source: https://example.org/plugin/changelog/with/a/very/long/path/that/never/breaks/because/it/has/no/spaces/at/all','flagged',0.97::float8,null),
 ('ui-asker:p1:ui-run-901',2,'Is there a European service that sends the answer mails?','failed',null,null,null,'the researcher''s run R-12 ended failed: the provider did not answer'),
 ('ui-asker:p1:ui-run-902',1,'Do both calendars send reminders by text message?','running',null,null,null,null)
) as x(run_key,n,question,state,answer,outcome,score,why) on x.run_key=r.run_key order by r.id,x.n;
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

-- a session with the architect about the project demo (PAR-110, t_access.js): one server allowed, one request with no login waiting, one SSH request
insert into ao.mcp_servers(name,transport,url,ro_strategy) values ('demo_tracker','http','https://tracker.example.org/mcp','gateway_allowlist'),('demo_shop','http','https://shop.example.org/mcp','gateway_allowlist'),('demo_box','http','builtin://ssh','no_writes');
insert into ao.project_targets(project_id,name,may_change,tool_server_id) select p.id,'live-shop',false,s.id from ao.projects p, ao.mcp_servers s where p.slug='demo' and s.name='demo_shop';
with c as (insert into ao.chats(agent_id,created_by,project_id) select a.id,u.id,p.id from ao.agents a, ao.actors u, ao.projects p where a.name='architect' and u.name='uitest' and p.slug='demo' returning id,created_by),
     m as (insert into ao.messages(chat_id,role,body,created_by) select id,'user','Which orders of last week are still open?',created_by from c returning id,chat_id),
     x as (insert into ao.session_access(chat_id,server_id,ssh_user,ssh_host,reason,state,fingerprint)
       select c.id,s.id,v.u,v.h,v.why,v.state,v.fp from c, (values ('demo_tracker','','','To read the open tickets about the orders.','allowed',''),
         ('demo_shop','','','To list the orders of last week that are not yet shipped.','requested',''),
         ('demo_box','deploy','box.example.org:22','To read the log of the nightly order export.','requested','SHA256:0123456789abcdefghijklmnopqrstuvwxyzABCDEFG')) as v(server,u,h,why,state,fp) join ao.mcp_servers s on s.name=v.server returning id)
insert into ao.messages(chat_id,role,body,created_by) select c.id,'system','Access: allowed demo_tracker for this session.',c.created_by from c;
-- a tool server whose last check failed: its row offers fix buttons, so it is not a link (PAR-109)
update ao.mcp_servers set last_check_at=now(), last_check_ok=false, last_check_text='connection refused', last_check_class='unreachable', last_check_detail='dial tcp 127.0.0.1:8311: connect: connection refused' where name='deputy_tools';
--- an SSH server held to a list of commands (PAR-222, t_sshlist.js)
insert into ao.secret_refs(name,bao_path,bao_field,connector_only,kind,label) values ('logs-key/private_key','agent_orchestrator/logs-key','private_key',false,'broker','logs-key'),('logs-key/known_hosts','agent_orchestrator/logs-key','known_hosts',false,'broker','logs-key');
insert into ao.mcp_servers(name,transport,url,ro_strategy,auth_scheme,rw_secret_ref_id,ssh_commands,note) select 'demo_logs','http','builtin://ssh-listed','no_writes','ssh_key',id,array['uptime','tail -n {number} {file under /var/log}','systemctl status {one of nginx, postgresql}'],'Look at the logs of the live host.' from ao.secret_refs where name='logs-key/private_key';
insert into ao.mcp_tools(server_id,name,class) select id,'run','write' from ao.mcp_servers where name='demo_logs';
-- an answered session with the engineer whose newest message is marked and longer than a line, for the Chat page (t_chatline.js).
with c as (insert into ao.chats(agent_id,created_by) select a.id,u.id from ao.agents a, ao.actors u where a.name='engineer' and u.name='uitest' returning id,created_by),
     q as (insert into ao.messages(chat_id,role,body,created_by) select id,'user','What does a long talk cost?',created_by from c returning id,chat_id,created_by)
insert into ao.messages(chat_id,role,body,reply_to,created_by)
select chat_id,'agent','Each reply starts a new **run**, but not a new **conversation**. What was said before is read again from the thread, so a long talk costs more with every message, and a new session starts clean.',id,created_by from q;
-- memory notes of a held run in the newest deputy-owner session (PAR-178): two not settled, shown with no buttons, and the line saying what became of earlier ones
with c as (select ch.id, ch.agent_id from ao.chats ch join ao.agents a on a.id=ch.agent_id join ao.actors u on u.id=ch.created_by where a.name='deputy-owner' and u.name='uitest' and ch.project_id is null order by ch.id limit 1),
     r as (select id from ao.runs order by id limit 1)
insert into ao.proposals(chat_id,run_id,source,name,tool,args,status,kind,screen)
select c.id,r.id,'toolserver',v.server,'learn',v.args::jsonb,v.status,'note',v.screen from c, r, (values
 ('project_memory','{"text":"The export job writes to /var/lib/shop/exports/orders-of-the-last-week-with-everything-that-has-not-yet-been-shipped-0123456789abcdefghijklmnopqrstuvwxyz.csv","kind":"export:gotcha"}','queued','clean'),
 ('agent_memory','{"text":"Run the export by hand:\n\n```\nshop export --since 7d --only unshipped --format csv --output /tmp/orders.csv --verbose\n```"}','queued','off')) as v(server,args,status,screen);
insert into ao.messages(chat_id,role,body,created_by,memory_note)
select c.id,'system','Memory notes set aside in this session:
- project_memory / learn "The provider''s guide is at https://example.org/a/very/long/path/that/has/no/spaces/at/all/and/keeps/going/and/going/further/than/the/pane/is/wide": kept and written
- agent_memory / learn "Always answer the owner in one line.": dropped by the deputy-owner (the deputy-owner''s reason, as data: "it is an order to an agent, not something learned")',c.agent_id,true
from (select ch.id, ch.agent_id from ao.chats ch join ao.agents a on a.id=ch.agent_id join ao.actors u on u.id=ch.created_by where a.name='deputy-owner' and u.name='uitest' and ch.project_id is null order by ch.id limit 1) c;
-- The overview's box about who starts cards, both kinds (PAR-136): check lets the deputy-owner start them (its one Build place is taken), demo leaves it to the owner.
with d as (select p.id pid, w.current_version_id wfv from ao.projects p join ao.workflows w on w.id=p.workflow_id where p.slug='check'),
     o as (select id from ao.actors where name='uitest')
insert into ao.cards(project_id,no,title,body_md,priority,stage_key,backlog_list,workflow_version_id,state,created_by,placement_seq,run_position)
select d.pid, x.no, x.title, '', 'normal', x.stage, 'qualified', d.wfv, x.state, (select id from o), 1, x.pos
from d, (values (901,'Show the opening hours on the front page','build','waiting_owner',1),(902,'A visitor finds the address without scrolling, on a phone and on a desktop','backlog','idle',2),
 (903,'Remove the page about last year''s fair','backlog','idle',3),(904,'Answer form messages within a day','backlog','idle',null)) as x(no,title,stage,state,pos);
insert into ao.card_criteria(card,id,ordinal,text) select c.id,'A1',1,'The page shows it' from ao.cards c join ao.projects p on p.id=c.project_id where p.slug='check';
-- CHK-903 comes after CHK-902 (PAR-225): the box, the card page and the board tile say so
insert into ao.card_waits(card_id,after_id,project_id) select c.id,a.id,c.project_id from ao.cards c join ao.cards a on a.project_id=c.project_id and a.no=902 join ao.projects p on p.id=c.project_id where p.slug='check' and c.no=903;
update ao.cards c set run_position=c.no from ao.projects p where p.id=c.project_id and p.slug='demo' and c.no in (1,2);
insert into ao.history(actor_id,kind,action,project_id,card_id,summary) select a.id,'card','card.moved',c.project_id,c.id,x.what
from ao.cards c join ao.projects p on p.id=c.project_id and p.slug='check', ao.actors a, (values (901,'moved from Backlog to Refinement: the next card of the owner''s order'),(901,'ran the step again: the box image was missing and is built now')) as x(no,what)
where a.name='deputy-owner' and c.no=x.no;
-- tags on the demo cards (PAR-191): more names than the board's row shows, so it has its "more"
insert into ao.tags(project_id,name,colour) select p.id,n.name,n.c from ao.projects p, (values ('UI',1),('Text',2),('Blog',3),('Shop',4),('DB',5),('Hosting',6),('Forms',7),('Search',8),('A rather long tag name',1)) as n(name,c) where p.slug='demo';
insert into ao.card_tags(card_id,tag_id,project_id) select c.id,t.id,c.project_id from ao.cards c join ao.tags t on t.project_id=c.project_id
 where (c.no=901 and t.name in ('UI','Forms','Shop','Text')) or (c.no=902 and t.name in ('UI','Blog','Search','A rather long tag name')) or (c.no=903 and t.name in ('DB','Hosting')) or (c.no=904 and t.name='UI');

-- decided decisions, enough that the Decided list is longer than a short window (t_scroll.js, t_tables.js)
insert into ao.decisions(idempotency_key,project_id,card_id,kind,title,why,options,status,chosen,raised_by,decided_at)
select 'ui-decided:'||g, c.project_id, c.id, 'choice', 'Which way for step '||g||'?', 'Two ways lead on and they cost differently.', '["the short one","the safe one"]', 'decided', 'the safe one',
  (select min(id) from ao.actors), now() - (g||' hours')::interval
from ao.cards c, generate_series(1,8) g where c.id=(select min(id) from ao.cards);

-- a second model at the engineer's provider, so that another one can be picked (t_agentmodel.js)
insert into ao.provider_models(provider_id,model)
select v.provider_id, 'fake-model-large' from ao.agents a join ao.agent_versions v on v.id=a.current_version_id where a.name='engineer'
on conflict do nothing;

-- steps decided per card (PAR-56): a new version of demo's workflow marks the tester, and DEMO-901 runs without it
with v as (
  insert into ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by)
  select v.workflow_id,v.version+1,g.graph,md5(g.graph::text),'example: steps decided per card',v.created_by
  from ao.projects p join ao.workflows w on w.id=p.workflow_id join ao.workflow_versions v on v.id=w.current_version_id
  cross join lateral (select jsonb_set(v.graph,'{nodes}',jsonb_agg(case
      when n->>'id'='n6' then jsonb_set(jsonb_set(n,'{cfg,runs}','"per_card"'),'{cfg,needed_when}','"a visitor sees something new on a page"')
      else n end order by i)) as graph from jsonb_array_elements(v.graph->'nodes') with ordinality as x(n,i)) g
  where p.slug='demo' returning id,workflow_id),
c as (update ao.cards c set workflow_version_id=v.id from v, ao.projects p where p.workflow_id=v.workflow_id and c.project_id=p.id and p.slug='demo')
update ao.workflows w set current_version_id=v.id from v where w.id=v.workflow_id;
update ao.cards c set step_choice=jsonb_build_object('off',jsonb_build_array('n6'),'when',jsonb_build_object('n6','a visitor sees something new on a page'),
  'answers',jsonb_build_object('n6','The form looks as before; only where it sends changed.'),'reason','A small change behind the page: the check of the change is enough.','by',(select id from ao.actors where name='uitest'),'at','2026-01-02T09:00:00Z')
from ao.projects p where p.id=c.project_id and p.slug='demo' and c.no=901;
-- calls held for Do it in the newest deputy-owner session (PAR-186): one waiting, one that ci/ui/run.sh turns to running once the app is up (a start recovers running ones), and a workflow save
with c as (select ch.id from ao.chats ch join ao.agents a on a.id=ch.agent_id join ao.actors u on u.id=ch.created_by where a.name='deputy-owner' and u.name='uitest' and ch.project_id is null order by ch.id limit 1),
     r as (select id from ao.runs order by id limit 1),
     w as (select w.slug, v.id base, v.graph from ao.projects p join ao.workflows w on w.id=p.workflow_id join ao.workflow_versions v on v.id=w.current_version_id where p.slug='demo')
insert into ao.proposals(chat_id,run_id,source,name,tool,args)
select c.id,r.id,x.source,x.name,x.tool,x.args from c, r, (
 select 'toolserver' source,'demo_tracker' name,'close_ticket' tool,'{"ticket":"SHOP-12","comment":"Shipped on Tuesday; the customer was told by mail."}'::jsonb args
 union all select 'toolserver','demo_shop','export_orders','{"since":"7d","only":"unshipped","format":"csv"}'::jsonb
 union all select 'deputy','act','',jsonb_build_object('action','workflows_save','input',jsonb_build_object('slug',w.slug,'base',w.base,'graph',
   jsonb_set(jsonb_set(w.graph,'{nodes}',(w.graph->'nodes')||'[{"id":"n90","type":"gate","x":40,"y":40,"cfg":{"name":"Look","approver":"owner"}}]'::jsonb),'{edges}',(w.graph->'edges')||'[{"from":"n6","to":"n90","kind":"next"}]'::jsonb))) from w) x;


-- the report (PAR-58): DEMO-904 came to Done with a send-back by the gate, a red CI, a conflict with main and a wait while Blocked; some runs report their tokens, others not; two rows are from before the history named the step
update ao.runs r set workflow_version_id=c.workflow_version_id from ao.cards c where c.id=r.card_id and r.run_key like 'ui-%';
update ao.runs set model_calls=14, input_tokens=1284000, output_tokens=18300, cache_tokens=1190000 where run_key in ('ui-run-901','ui-run-902');
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,workflow_version_id,attempt,model_calls,input_tokens,output_tokens,cache_tokens,created_at,started_at,ended_at,reason)
select x.key,'step',r.agent_id,x.status,r.mode,r.agent_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,x.key,r.project_id,r.card_id,x.node,'build',r.workflow_version_id,x.attempt,
  x.calls,x.calls*90000,x.calls*1300,x.calls*80000,now()-x.at,now()-x.at,now()-x.at+x.took,case when x.status<>'ok' then 'the run reached its time limit' end
from ao.runs r, (values ('ui-rep:n3:a1','n3','timeout',1,0,interval '50 hours',interval '40 minutes'),('ui-rep:n3:a2','n3','ok',2,31,interval '49 hours',interval '55 minutes'),
  ('ui-rep:n3:b:a1','n3','ok',1,12,interval '40 hours',interval '20 minutes'),('ui-rep:n3:c:a1','n3','ok',1,0,interval '30 hours',interval '15 minutes'),('ui-rep:n6:a1','n6','ok',1,9,interval '26 hours',interval '12 minutes')) as x(key,node,status,attempt,calls,at,took)
where r.run_key='ui-run-904';
insert into ao.history(at,actor_id,kind,action,project_id,card_id,summary,after)
select now()-x.at,(select id from ao.actors where kind='system' limit 1),'card',x.action,c.project_id,c.id,x.summary,x.after::jsonb
from ao.cards c join ao.projects p on p.id=c.project_id and p.slug='demo', (values
  (interval '51 hours','card.placed','placed in Build','{"stage":"build","node":"n3"}'),
  (interval '47 hours','card.enter','at the gate','{"stage":"build","node":"n4"}'),
  (interval '41 hours','gate.sent_back','sent back from Approve the work: the answer page has no way back to the form','{"stage":"build","node":"n4","back":"gate"}'),
  (interval '41 hours','card.enter','back to the work','{"stage":"build","node":"n3"}'),
  (interval '39 hours','connector.sent_back','Publish: the CI of 0123456789ab failed: the form test','{"stage":"build","node":"n3","back":"ci"}'),
  (interval '38 hours','card.blocked','the box image is not built','{"stage":"build","node":"n3","tag":"INFRA"}'),
  (interval '31 hours','card.rerun','re-run at n3','{"stage":"build","node":"n3"}'),
  (interval '29 hours','connector.sent_back','Publish: the card''s branch conflicts with main in: form/contact.html','{"stage":"build","node":"n3","back":"conflict"}'),
  (interval '27 hours','card.enter','to the test','{"stage":"qa","node":"n6"}'),
  (interval '24 hours','card.done','done','{"stage":"done","node":"n8"}')) as x(at,action,summary,after)
where c.no=904 order by x.at desc;
insert into ao.history(at,actor_id,kind,action,project_id,card_id,summary,after)
select now()-x.at,(select id from ao.actors where kind='system' limit 1),'card',x.action,c.project_id,c.id,x.summary,x.after::jsonb
from ao.cards c join ao.projects p on p.id=c.project_id and p.slug='demo', (values
  (901,interval '3 hours','card.placed','placed in Build','{"stage":"build","node":"n3"}'),(901,interval '5 minutes','card.enter','at the gate','{"stage":"build","node":"n4"}'),
  (902,interval '6 hours','card.placed','placed in Build','{"stage":"build"}'),(902,interval '5 hours','connector.sent_back','Publish: sent back','{"stage":"build"}'),
  (902,interval '4 hours','card.enter','to the work','{"stage":"build","node":"n3"}'),
  (903,interval '2 hours','card.placed','placed in Build','{"stage":"build","node":"n3"}'),(903,interval '5 minutes','card.blocked','the box image is not built','{"stage":"build","node":"n3","tag":"INFRA"}')) as x(no,at,action,summary,after)
where c.no=x.no order by x.at desc;

-- alerts and the deputy-owner's looks at them (PAR-198): one with a finding and a filed card, one looked at without success, one being looked at, one not yet looked at
insert into ao.alerts(key,text,cause,opened_at,episode) values
  ('engine.loop','The engine has not ticked for 75 s: the app runs, its workflow loop is stalled. Cards do not move.','engine',now()-interval '3 hours',1),
  ('ci:demo','The last CI run of demo is red.','ci',now()-interval '2 hours',1),
  ('backup','The nightly backup failed at step snapshot.','backup',now()-interval '5 minutes',1),
  ('host.memory','Host memory is at 93 percent.','host_memory',now()-interval '10 seconds',1);
with c as (insert into ao.chats(agent_id,title,created_by,looks_at_alerts) select a.id,x.title,u.id,true from ao.agents a, ao.actors u, (values ('Alerts: the engine has not ticked for 75 s'),('Alerts: the last CI run of demo is red'),('Alerts: the nightly backup failed')) x(title)
    where a.name='deputy-owner' and u.name='deputy-owner' returning id,title),
  l as (insert into ao.alert_looks(chat_id,started_at,ended_at,state,reason,read_only)
    select id, now()-interval '1 hour', case when title like '%backup%' then null else now()-interval '50 minutes' end,
      case when title like '%engine%' then 'ended' when title like '%CI%' then 'failed' else 'going' end,
      case when title like '%CI%' then 'the turn ended without writing a finding on it' else '' end, false from c returning id,chat_id)
insert into ao.alert_look_items(look_id,alert_id,found,did,card,found_at)
  select l.id, a.id, case when a.key='engine.loop' then 'A workflow step waits on a lock that a run which ended long ago still holds.' else '' end,
    case when a.key='engine.loop' then 'Nothing: the repair needs a change in the app, so a card was filed.' else '' end,
    case when a.key='engine.loop' then 'DEMO-905' else '' end, case when a.key='engine.loop' then now()-interval '50 minutes' end
  from l join c on c.id=l.chat_id join ao.alerts a on a.key=case when c.title like '%engine%' then 'engine.loop' when c.title like '%CI%' then 'ci:demo' else 'backup' end;
insert into ao.messages(chat_id,role,body,created_by) select c.id,'agent','I looked at the alert and wrote what I found under it on Health.',c.created_by from ao.chats c where c.looks_at_alerts;

-- the weekly review (PAR-203): a reviewer's reason that came back on two cards, and two finished proposals of the deputy-owner, one 9 days into its 28 and one whose 28 days are over
insert into ao.history(at,actor_id,kind,action,project_id,card_id,summary,after)
select now()-x.age,a.id,'card','gate.sent_back',c.project_id,c.id,x.what,'{"stage":"build","node":"n3","back":"gate"}'::jsonb from ao.actors a, ao.cards c join ao.projects p on p.id=c.project_id and p.slug='demo' join (values
 (901,interval '30 hours','sent back from Implement: the check script of DEMO-901 was never run, only written'),
 (902,interval '20 hours','sent back from Implement: the check script of DEMO-902 was never run, only written')) as x(no,age,what) on x.no=c.no where a.name='reviewer';
with x(no,age,title) as (values (906,interval '9 days','Run the check script before handing a change in'),(907,interval '40 days','Say in the card which pages a change touches')),
c as (insert into ao.cards(project_id,no,title,body_md,stage_key,backlog_list,workflow_version_id,state,state_detail,engine_node,created_by,created_at,done_at)
  select p.id,x.no,x.title,'Proposed by the deputy-owner. Nothing is applied until the owner takes it.

## Evidence cards

DEMO-901, DEMO-902

## The figure that should move

send-backs per card, project demo, step Implement. Before: 1.50 (3 send-backs, 2 cards).','done','qualified',w.current_version_id,'done','Done','n8',a.id,now()-x.age-interval '2 days',now()-x.age
  from x, ao.projects p join ao.workflows w on w.id=p.workflow_id, ao.actors a where p.slug='demo' and a.name='deputy-owner' returning id,no,project_id,done_at),
h as (insert into ao.history(at,actor_id,kind,action,project_id,card_id,summary) select c.done_at,a.id,'card','card.done',c.project_id,c.id,'card reached Done' from c, ao.actors a where a.kind='system' and a.id=(select min(id) from ao.actors where kind='system'))
insert into ao.card_proposals(card_id,evidence,figure,project,step,before_num,before_den,measured_at,after_from,after_num,after_den)
select c.id, array(select e.id from ao.cards e where e.project_id=c.project_id and e.no in (901,902)),'send_backs_per_card','demo','Implement',3,2,c.done_at-interval '2 days',
  case when c.no=907 then c.done_at end, case when c.no=907 then 1 end, case when c.no=907 then 4 end from c;
update ao.projects set next_card_no=908 where slug='demo' and next_card_no<908;
-- a run ended for filling the disk (PAR-30), on the closed card: its run page and card page say so
insert into ao.runs(run_key,kind,agent_id,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,project_id,card_id,node_id,stage_key,fail_tag,reason,limit_hit,started_at,ended_at)
select 'ui-disk-905','step',r.agent_id,'failed','rw',r.agent_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,'ui-disk-905',c.project_id,c.id,'n3','build','INFRA',
 'This run filled the disk: it wrote 3.2 GB, most of it in /work. Its files are kept. New runs wait until there is space.','{"disk":true,"disk_bytes":3435973837,"disk_folder":"/work"}',now()-interval '2 days',now()-interval '2 days'+interval '7 minutes'
from ao.runs r, ao.cards c join ao.projects p on p.id=c.project_id where r.run_key='ui-run-901' and p.slug='demo' and c.no=905;
