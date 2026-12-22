// M1.3: the walking skeleton in a real browser, at 1440 and 375, mouse and touch. Needs BASE, LOGIN, PASSWORD, and the restart handshake files in /o (see ci/features/cards/board.sh).
const L=require('./lib.js');const fs=require('fs');const B=L.B;
const cols=async p=>p.$$eval('#board .bcol:not(.rail)',cs=>Object.fromEntries(cs.map(c=>[c.dataset.col,[...c.querySelectorAll('.cd')].map(x=>x.dataset.card)])));
const where=async(p,key)=>{const c=await cols(p);return Object.keys(c).find(k=>c[k].includes(key))||null};
// A drag: the real gesture where the browser can be driven to make one. Playwright's WebKit cannot start a native HTML5 drag from synthetic mouse input, so there the
// page's own drop handler is called with what a drop sends (the server's answer and the redraw are what is under test; the gesture is covered in Chromium and Firefox).
const drag=async(p,key,col,list)=>{if(L.NAME!=='webkit')return p.dragAndDrop(`.cd[data-card="${key}"]`,`.bcol[data-col="${col}"] .zone${list?`[data-list="${list}"]`:''}`);
  await p.evaluate(([k,c,l])=>{const a=document.getElementById('board-area');htmx.ajax('POST','/board/'+a.dataset.project+'/move',{values:{card:k,to:c,list:l||'',scope:'all',cmd:crypto.randomUUID()},target:'#board-area',swap:'outerHTML'})},[key,col,list||'']);await L.sleep(400)};
const waitWhere=async(p,key,col,ms=40000)=>{const t=Date.now();while(Date.now()-t<ms){if(await where(p,key)===col)return true;await L.sleep(400)}return false};
(async()=>{const b=await L.launch();const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
const errs=[];p.on('console',m=>{if(m.type()==='error')errs.push(m.text()+' @ '+m.location().url)});p.on('pageerror',e=>errs.push(e.message));
await L.login(p);await L.left(p);
// the product's rule (boardIndex): an owner whose setup is not done (the seeded CI database has no tested provider and no code host) lands on /board, which lists the setup steps; only a done setup, or the aolast cookie, redirects to a project's board
L.ok('login lands on the Set up Paranoia list while setup is incomplete',new URL(p.url()).pathname==='/board'&&/Set up Paranoia/.test(await p.title()+await p.textContent('body')),p.url());await p.goto(B+'/board/demo'); // this test is about demo
const names=await p.$$eval('#board .bcol:not(.rail) .nm',e=>e.map(x=>x.textContent));
L.ok('columns come from the workflow: Backlog, Build, QA, Done, Blocked (the mockup\'s order)',names.join(',')==='Backlog,Build,QA,Done,Blocked',names.join(','));
// 1 new card
await p.click('#nav-new');await p.waitForSelector('#dlgf');
await p.fill('#f-title','   ');await p.fill('#f-criteria','The card reaches Done');await p.click('#dlg-ok'); // a criterion is required in a working list (the browser stops the submit otherwise), so the title is what the dialog refuses
await p.waitForSelector('#dlg-err');
L.ok('new card without a title: the dialog says so and nothing is created',/title/i.test(await p.textContent('#dlg-err')));
const title='Walking skeleton '+Date.now();
await p.fill('#f-title',title);await p.fill('#f-body','Created by the browser test. Drag me to Build.');await p.fill('#f-criteria','The card reaches Done');await p.click('#dlg-ok');await p.waitForSelector('#okbar');
const okmsg=await p.textContent('#okbar');const key=(okmsg.match(/DEMO-\d+/)||[])[0];
L.ok('new card lands in Backlog with a message',!!key&&/added to Backlog/.test(okmsg)&&await where(p,key)==='backlog',okmsg.trim());
L.ok('the card shows its title in the Qualified list',(await p.textContent(`.cd[data-card="${key}"] .ti`)).includes('Walking skeleton'));
// 2 refused moves by mouse: Backlog to Blocked and Backlog to QA are not in the workflow's moves
await drag(p,key,'blocked');await L.sleep(1500);
L.ok('mouse: a move the workflow does not allow is refused with words, and the card is back in Backlog',await where(p,key)==='backlog'&&/Refused\./.test(await p.textContent('#refusal').catch(()=>'')),(await p.textContent('#refusal').catch(()=>'none')).trim().slice(0,150));
await drag(p,key,'qa');await L.sleep(1500);
L.ok('mouse: Backlog to QA (skipping Build) is refused too',await where(p,key)==='backlog'&&/QA/.test(await p.textContent('#refusal').catch(()=>'')));
// raw POST: the server decides, not the page
const ck=(await ctx.cookies())[0];const H={Cookie:ck.name+'='+ck.value,Origin:B};
let r=await p.request.post(B+'/board/demo/move',{form:{card:key,to:'done'},headers:H});L.ok('raw POST that skips a stage: 409',r.status()===409,'status '+r.status());
r=await p.request.post(B+`/cards/${key}/move`,{form:{to:'qa'},headers:H,maxRedirects:0});L.ok('raw POST of the card page select skipping a stage: 409 with the words',r.status()===409&&/not allow/.test(await r.text()),'status '+r.status());
r=await (await b.newContext()).request.post(B+'/board/demo/move',{form:{card:key,to:'build'},headers:{Origin:B},maxRedirects:0});L.ok('no session: a move is refused (303 or 401)',r.status()===303||r.status()===401,'status '+r.status());
r=await p.request.post(B+'/board/demo/move',{form:{card:key,to:'build'},headers:{Cookie:H.Cookie,Origin:'http://evil.example'}});L.ok('foreign Origin: 403',r.status()===403,'status '+r.status());
// 3 the real move: drag to Build starts it
await drag(p,key,'build');
L.ok('mouse: drag to Build is accepted, the card is in Build',await waitWhere(p,key,'build',8000));
const live=await p.waitForSelector(`.cd[data-card="${key}"] .live`,{timeout:15000}).then(()=>true).catch(()=>false);
L.ok('the card shows Running (a real step container is started)',live||(await p.textContent(`.cd[data-card="${key}"]`)).includes('Waiting for you'));
// 4 gate in the Inbox, with the chip on the card
let gate=false;for(let i=0;i<60&&!gate;i++){await p.reload();gate=(await p.locator(`.cd[data-card="${key}"] .ds`).count())>0&&/Waiting for you/.test(await p.textContent(`.cd[data-card="${key}"]`));if(!gate)await L.sleep(1000)}
L.ok('the chip shows state_detail: "Waiting for you: Approve the work"',gate,(await p.textContent(`.cd[data-card="${key}"] .ds`).catch(()=>'')).trim());
// fn-cardview: a waiting card shows a Decide link to its Inbox item, and no part of its tile overlaps another (1440 and 375)
const noOverlap=async pg=>pg.$eval(`.cd[data-card="${key}"]`,t=>{const r=[...t.children].map(e=>e.getBoundingClientRect()).filter(b=>b.height>0);for(let i=0;i<r.length;i++)for(let j=i+1;j<r.length;j++){const a=r[i],b=r[j];if(a.left<b.right&&b.left<a.right&&a.top<b.bottom&&b.top<a.bottom)return `parts ${i} and ${j} overlap`}return ''});
L.ok('the waiting tile links straight to its Inbox item (Decide) - the dashboard rule',(await p.locator(`.cd[data-card="${key}"] a.decide`).getAttribute('href').catch(()=>''))?.startsWith('/inbox/'),await p.locator(`.cd[data-card="${key}"] a.decide`).textContent().catch(()=>'none'));
L.ok('1440: the title, the step line, the Decide link and the footer of a waiting tile do not overlap',(await noOverlap(p))==='',await noOverlap(p));
{const ph2=await L.phone(b);const q=await ph2.newPage();await L.login(q);await q.goto(B+'/board/demo');await q.waitForSelector(`.cd[data-card="${key}"]`);
L.ok('375: the same tile does not overlap either',(await noOverlap(q))==='',await noOverlap(q));
// the card page's waiting box: the lead, the full text, the button and the folded activity rows must not overlap, and the page must not grow sideways (1440 and 375)
const waitBox=async pg=>pg.evaluate(()=>{const w=document.querySelector('#owner-waits .wait-item');if(!w)return 'no wait-item';const kids=[w,...w.querySelectorAll('.grow>b,.long-text,a.decide')].map(e=>e.getBoundingClientRect()).filter(b=>b.height>0);
  const parts=kids.slice(1);for(let i=0;i<parts.length;i++){const a=parts[i];if(a.right>kids[0].right+1||a.left<kids[0].left-1)return 'part '+i+' leaves the box';for(let j=i+1;j<parts.length;j++){const b=parts[j];if(a.left<b.right&&b.left<a.right&&a.top<b.bottom&&b.top<a.bottom)return 'parts '+i+' and '+j+' overlap'}}
  return document.documentElement.scrollWidth>window.innerWidth?'the page scrolls sideways':''});
await p.goto(B+'/card/'+key);await p.waitForSelector('#owner-waits');
L.ok('1440: the waiting box of the card page does not overlap and does not overflow',(await waitBox(p))==='',await waitBox(p));
await q.goto(B+'/card/'+key);await q.waitForSelector('#owner-waits');
L.ok('375: the waiting box of the card page does not overlap and does not overflow',(await waitBox(q))==='',await waitBox(q));await ph2.close()}
await p.goto(B+'/board/demo');
await p.screenshot({path:L.OUT+'/app-board-1440.png'});
await p.goto(B+'/inbox');await p.waitForSelector('.ili');
L.ok('the gate is in the Inbox and the sidebar count says so',(await p.textContent('#inbox-list')).includes(key)&&/[1-9]/.test(await p.textContent('.ni[data-nav="inbox"] .ct')),(await p.textContent('.ni[data-nav="inbox"] .ct')));
// 5 approve at phone width
const ph=await L.phone(b);const pp=await ph.newPage();await L.login(pp);await L.left(pp);
await pp.goto(B+'/inbox');await pp.click(`.ili:has-text("${key}")`);await pp.waitForSelector('#approve');
L.ok('375 px: the inbox detail shows Approve and no horizontal overflow',await pp.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
await pp.screenshot({path:L.OUT+'/app-inbox-375.png'});
await pp.click('#approve');await pp.waitForLoadState('load');
let done=false;for(let i=0;i<60&&!done;i++){await p.goto(B+'/board/demo?done=1');done=await where(p,key)==='done';if(!done)await L.sleep(1000)}
L.ok('Approve at phone width: the card reaches Done (the QA step ran, the condition routed pass)',done);
await p.goto(B+`/card/${key}`);
const acts=await p.$$eval('#activity .ev',e=>e.map(x=>x.textContent.replace(/\s+/g,' ').trim()));
L.ok('history on the card tells the story: created, placed, approved, done',['created','placed in Build','approved','reached Done'].every(w=>acts.join(' | ').includes(w)),acts.length+' rows; '+acts.slice(-3).join(' | ').slice(0,200));
await p.screenshot({path:L.OUT+'/app-card-1440.png'});
// 6 comment, edit, priority, attachment, project switcher
await p.fill('#comp-text','A comment from the test');await p.click('#comment-send');await p.waitForURL('**/card/**');
L.ok('comment appears in the activity',(await p.textContent('#activity')).includes('A comment from the test'));
await p.click('#edit-link');await p.fill('input[name=title]',title+' (edited)');await p.fill('textarea[name=body]','Edited notes');await p.click('#edit-save');await p.waitForSelector('#card-body');
L.ok('edit changes the title and the notes',(await p.textContent('h1')).includes('(edited)')&&(await p.textContent('#card-body')).includes('Edited notes'));
await p.selectOption('#card-prio','high');await p.waitForURL('**/card/**');await L.sleep(300);
L.ok('priority select saves',(await p.$eval('#card-prio',e=>e.value))==='high');
fs.writeFileSync(L.OUT+'/attach.png',Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==','base64'));
await p.setInputFiles('#attach-file',L.OUT+'/attach.png');await p.waitForSelector('.shots img');
L.ok('an attachment is stored and shown on the card',(await p.$$eval('.shots img',i=>i.length))===1&&(await p.textContent('#activity')).includes('attached attach.png'));
const imgR=await p.request.get(B+await p.$eval('.shots img',i=>i.getAttribute('src')),{headers:{Cookie:H.Cookie}});L.ok('the image is served inline with nosniff',imgR.status()===200&&/image\/png/.test(imgR.headers()['content-type'])&&imgR.headers()['x-content-type-options']==='nosniff');
await p.goto(B+'/board/demo');await p.click('#proj-pick');await p.waitForSelector('#menu');
{const ps=(await p.$$eval('#menu .mi',e=>e.map(x=>x.textContent.trim()))).sort();L.ok('project switcher lists the seeded projects (at least demo and second; project names of the real seed stay under seed/projects)',ps.includes('demo')&&ps.includes('second')&&ps.length>=2,ps.join(','))}
await p.click('#menu a:has-text("second")');await p.waitForURL('**/board/second');L.ok('switching shows the other project\'s board',(await p.textContent('#proj-pick')).includes('second'));
// 7 touch drag at phone width: refused and allowed
await p.request.post(B+'/cards',{multipart:{project:'second',title:'Touch test '+Date.now(),criteria:'The card reaches Done'},headers:H,maxRedirects:0});
await pp.goto(B+'/board/second');await pp.waitForSelector('.bcol[data-col="backlog"] .cd');
const cdp=L.NAME==='chromium'?await ph.newCDPSession(pp):null;
const box=async s=>{const x=await pp.locator(s).first().boundingBox();return{x:x.x+x.width/2,y:x.y+x.height/2}};
// at 375 px the columns are stacked (R3-4): the drop target is the next column's list, below the card; the board is scrolled so both are on screen
const tdrag=async(sel,col)=>{await pp.locator(sel).scrollIntoViewIfNeeded();let a=await box(sel),z=await box(`.bcol[data-col="${col}"] .zone`);
 if(z.y>740){await pp.evaluate(d=>{document.getElementById('board').scrollTop+=d},a.y-120);a=await box(sel);z=await box(`.bcol[data-col="${col}"] .zone`)}
 await cdp.send('Input.dispatchTouchEvent',{type:'touchStart',touchPoints:[a]});await L.sleep(350);
 for(let i=1;i<=14;i++){await cdp.send('Input.dispatchTouchEvent',{type:'touchMove',touchPoints:[{x:a.x,y:a.y+(z.y-a.y)*i/14}]});await L.sleep(30)}
 await cdp.send('Input.dispatchTouchEvent',{type:'touchEnd',touchPoints:[]});await pp.waitForTimeout(1800)};
if(cdp){
const sk=(await pp.$$eval('.bcol[data-col="backlog"] .cd',c=>c.map(x=>x.dataset.card)))[0];
const pc=async()=>pp.$$eval('#board .bcol',cs=>Object.fromEntries(cs.map(c=>[c.dataset.col+(c.classList.contains('rail')?'-rail':''),[...c.querySelectorAll('.cd')].map(x=>x.dataset.card)])));
await tdrag(`.cd[data-card="${sk}"]`,'build');
L.ok('TOUCH: Backlog to Build (the column below) is accepted',(await pc()).build.includes(sk),JSON.stringify(await pc()));
await tdrag(`.cd[data-card="${sk}"]`,'qa');
L.ok('TOUCH: Build to QA is refused with words, the card is back in Build',(await pc()).build.includes(sk)&&/Refused\./.test(await pp.textContent('#refusal').catch(()=>'')),(await pp.textContent('#refusal').catch(()=>'none')).trim().slice(0,120)+' '+JSON.stringify(await pc()));
}else console.log('NOTE touch drag by CDP is Chromium-only; '+L.NAME+' covers the mouse drag and the 375 px layout');
L.ok('375 px: the board has no horizontal page overflow',await pp.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
await pp.screenshot({path:L.OUT+'/app-board-375.png'});
// 8 live updates by SSE survive a server restart with no lost line and no duplicate
await p.goto(B+`/card/${key}`);await p.waitForSelector('#activity .ev');
const n0=await p.$$eval('#activity .ev',e=>e.length);
fs.writeFileSync(L.OUT+'/restart.req',String(n0));
const t0=Date.now();while(!fs.existsSync(L.OUT+'/restart.done')&&Date.now()-t0<60000)await L.sleep(300);
// the product may write its own lines on the card meanwhile (a restart starts the deputy-owner's check of a Done card): the test judges its own three, and every line's order and uniqueness
const read=()=>p.$$eval('#activity .ev',e=>e.map(x=>({id:x.dataset.hid,t:x.textContent})));
let evs=[],mine=[];for(let i=0;i<60;i++){evs=await read();mine=evs.slice(n0).filter(x=>x.t.includes('written while down'));if(mine.length>=3)break;await L.sleep(500)}
const ids=evs.map(x=>x.id);const uniq=new Set(ids);const sorted=ids.every((v,i)=>i===0||+ids[i-1]<+v);
L.ok('SSE after a server restart: the 3 lines written while it was down arrive, once each, in order, none lost',mine.length===3&&uniq.size===ids.length&&sorted,`before ${n0}, after ${ids.length}, own ${mine.length}, unique ${uniq.size}, ordered ${sorted}`);
L.ok('the three lines are the ones written during the downtime',mine.length===3&&mine.every((x,i)=>x.t.includes('written while down '+(i+1))),mine.map(x=>x.t).join(' | ').slice(0,200));

// 9 gates, Inbox and card in step in the GUI (review items 2, 4, R3, R4, R6)
const mk=async t=>{const r=await p.request.post(B+'/cards',{multipart:{project:'demo',title:t,criteria:'The card reaches Done'},headers:H,maxRedirects:0});return ((r.headers()['location']||'').match(/added=(DEMO-\d+)/)||[])[1]};
const dragTo=async(k,col)=>{const w=p.waitForResponse(r=>/\/board\/\w+\/move/.test(r.url()),{timeout:5000}).catch(()=>{});await drag(p,k,col,col==='backlog'?'qualified':'');await w;await L.sleep(300)}; // the answer must be in before the page is reloaded (a reload aborts a request in flight)
const inboxItems=async k=>{await p.goto(B+'/inbox');return p.$$eval('#inbox-list .ili',(e,k)=>e.filter(x=>x.textContent.includes(k)).map(x=>x.dataset.item),k)};
const fk=await mk('Gate family '+Date.now());await p.goto(B+'/board/demo');
await dragTo(fk,'build');let atGate=false;for(let i=0;i<60&&!atGate;i++){await p.reload();atGate=/Waiting for you/.test(await p.textContent(`.cd[data-card="${fk}"]`).catch(()=>''));if(!atGate)await L.sleep(800)}
L.ok('9a: the card reached the gate',atGate);
let items=await inboxItems(fk);L.ok('9a: the Inbox lists the gate once',items.length===1,items.join(','));const first=items[0];
await p.goto(B+'/board/demo');await dragTo(fk,'backlog');await L.sleep(1500);
L.ok('9b: dragged back to Backlog the card is in Backlog',await where(p,fk)==='backlog');
items=await inboxItems(fk);L.ok('9b: the Inbox no longer lists the request (item 2)',items.length===0,items.join(','));
await p.goto(B+'/inbox/'+first);L.ok('9b: the old request page says it is closed and offers no Approve',(await p.locator('#approve').count())===0&&/archived|Done/.test(await p.textContent('.detail')));
r=await p.request.post(B+`/inbox/${first}/gate`,{form:{action:'approve',cmd:'stale-'+Date.now()},headers:H,maxRedirects:0});
L.ok('9b: approving the closed request is refused with words (409) and does nothing',r.status()===409&&/closed|not waiting at that gate/.test(await r.text()),'status '+r.status());
await p.goto(B+'/board/demo');L.ok('9b: and the card is still in Backlog',await where(p,fk)==='backlog');
await dragTo(fk,'build');atGate=false;for(let i=0;i<60&&!atGate;i++){await p.reload();atGate=/Waiting for you/.test(await p.textContent(`.cd[data-card="${fk}"]`).catch(()=>''));if(!atGate)await L.sleep(800)}
items=await inboxItems(fk);L.ok('9c: back at the gate the Inbox asks again, once, with a new request (R6)',atGate&&items.length===1&&items[0]!==first,`first ${first}, now ${items.join(',')}`);
r=await p.request.post(B+`/inbox/${first}/gate`,{form:{action:'approve',cmd:'stale2-'+Date.now()},headers:H,maxRedirects:0});
L.ok('9c: the first request still cannot approve the second visit',r.status()===409);
// Blocked asks why, and Blocked is not a way round the gate
await p.goto(B+'/board/demo');await dragTo(fk,'blocked');await p.waitForSelector('#dlgf #f-reason',{timeout:5000}).catch(()=>{});
L.ok('9d: dropping a card on Blocked asks why (R4), the card is not blocked yet',(await p.locator('#dlgf #f-reason').count())===1&&await where(p,fk)==='build');
await p.screenshot({path:L.OUT+`/app-blockdlg-${L.NAME}.png`});
await p.fill('#f-reason','Waiting for the owner to decide',{timeout:3000}).catch(()=>{});await p.click('#dlg-ok',{timeout:3000}).catch(()=>{});await p.waitForSelector('#okbar',{timeout:8000}).catch(()=>{});
L.ok('9d: with a reason the card is in Blocked, the dialog is gone',await where(p,fk)==='blocked'&&(await p.locator('#dlgf').count())===0,(await p.textContent('#okbar').catch(()=>'')).trim());
await dragTo(fk,'qa');await L.sleep(1500);
L.ok('9e: Blocked to QA is refused with words (R3): no way round the Build gate',await where(p,fk)==='blocked'&&/Blocked in Build/.test(await p.textContent('#refusal').catch(()=>'')),(await p.textContent('#refusal').catch(()=>'none')).trim().slice(0,160));
await p.goto(B+'/card/'+fk);await p.selectOption('#card-stage','done').catch(()=>{});await L.sleep(800);
L.ok('9e: the card page cannot send it to Done either',/DEMO/.test(await p.textContent('h1'))&&(await p.$eval('#card-stage',e=>e.value))!=='done'||/Refused/.test(await p.textContent('body')));
await p.goto(B+'/board/demo');await dragTo(fk,'build');await L.sleep(1500);
L.ok('9f: Blocked back to Build (the stage it came from) is accepted',await where(p,fk)==='build');
// card page: choosing Blocked asks why in place
const k2=await mk('Block on the card page '+Date.now());await p.goto(B+'/card/'+k2);
await p.goto(B+'/board/demo');await dragTo(k2,'build');await L.sleep(1200);
await p.goto(B+'/card/'+k2);await p.selectOption('#card-stage','blocked');await p.waitForSelector('#block-box',{timeout:5000}).catch(()=>{});
L.ok('9g: on the card page, Blocked asks why in place (R4)',(await p.locator('#block-box #bl-reason').count())===1);
await p.fill('#bl-reason','Parked on purpose',{timeout:3000}).catch(()=>{});await p.click('#bl-send',{timeout:3000}).catch(()=>{});await p.waitForURL('**/card/**').catch(()=>{});await L.sleep(500);
L.ok('9g: with a reason the card is blocked and says why',/Parked on purpose/.test(await p.textContent('#blocked-text').catch(()=>'')));
// fn-tile D6: the Blocked tile alone says where to click and has Re-run; a real mouse click on it re-runs the card
await p.goto(B+'/board/demo');await p.waitForSelector(`.cd[data-card="${k2}"] .rerun`,{timeout:8000}).catch(()=>{});
L.ok('9h: the Blocked tile has a link to where the reason is fixed',(await p.locator(`.cd[data-card="${k2}"] a.fix`).getAttribute('href').catch(()=>''))===`/card/${k2}`);
await p.click(`.cd[data-card="${k2}"] .rerun`,{timeout:5000}).catch(()=>{});await p.waitForURL('**/card/'+k2,{timeout:8000}).catch(()=>{});await L.sleep(800);
L.ok('9h: a real click on the tile\'s Re-run re-runs the card (it is not Blocked any more)',(await p.locator('#blocked-text').count())===0&&/\/card\//.test(p.url()),p.url());

// 10 Done never vanishes; the live chip is not a dead control; column order is the mockup's
await p.goto(B+'/board/demo');await p.evaluate(()=>{try{localStorage.removeItem('ao.done')}catch(e){}});await p.reload();
const vis=async sel=>p.$eval(sel,e=>getComputedStyle(e).display!=='none'&&e.getBoundingClientRect().width>0).catch(()=>false);
L.ok('10a: Done starts as a rail',await vis('.bcol.rail')&&!(await vis('.bcol.donefull')));
await p.click('.bcol.rail .rail-b');
L.ok('10b: clicking the rail opens the Done column, and it stays',await vis('.bcol.donefull')&&!(await vis('.bcol.rail')));
await p.reload();L.ok('10c: it is still open after a reload',await vis('.bcol.donefull'));
const dk=await mk('Done column drag '+Date.now());await p.reload();await dragTo(dk,'build');await L.sleep(2000);
L.ok('10d: it stays open after a card is moved (the answer redraws the board)',await vis('.bcol.donefull'));
L.ok('10e: the open Done column shows its cards',(await p.$$eval('.bcol.donefull .cd',e=>e.length))>=1);
await p.click('.bcol.donefull [aria-label="Collapse Done"]');L.ok('10f: the X collapses it to the rail again',await vis('.bcol.rail')&&!(await vis('.bcol.donefull')));
const lc=await p.$eval('#live-chip',e=>({tag:e.tagName,href:e.getAttribute('href')}));L.ok('10g: the "agents working" chip is plain text, not a dead link',lc.tag!=='A'&&!lc.href,JSON.stringify(lc));
const cur=await p.evaluate(()=>({chip:getComputedStyle(document.getElementById('live-chip')).cursor,pill:getComputedStyle(document.querySelector('#pills a')).cursor}));
L.ok('10h: the plain-text chip does not show a pointer; the filter pills, which are links, still do',cur.chip!=='pointer'&&cur.pill==='pointer',JSON.stringify(cur));

// 11 attachments: the label, no paste button, Cmd+V, drop, and the server's limits
const PNG='iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';
const pctx=await b.newContext(L.NAME==='chromium'?{viewport:{width:1440,height:900},permissions:['clipboard-read','clipboard-write'],storageState:await ctx.storageState()}:{viewport:{width:1440,height:900},storageState:await ctx.storageState()});const pg=await pctx.newPage();
await pg.goto(B+'/board/demo');await pg.click('#nav-new');await pg.waitForSelector('#dlgf');
const dlgText=await pg.textContent('#dlgf');
L.ok('11a: the field is called Attachments, not Screenshots',/Attachments/.test(dlgText)&&!/Screenshots/.test(dlgText));
L.ok('11b: there is no paste button',(await pg.locator('#dlgf button:has-text("aste")').count())===0&&/Cmd\+V/.test(dlgText));
const pasteImage=async(target)=>{
  if(L.NAME==='chromium'){await pg.evaluate(async b64=>{const by=Uint8Array.from(atob(b64),c=>c.charCodeAt(0));await navigator.clipboard.write([new ClipboardItem({'image/png':new Blob([by],{type:'image/png'})})])},PNG);await pg.focus(target);await pg.keyboard.press('Control+V');return 'keyboard'}
  const ok=await pg.evaluate(([b64,t])=>{const by=Uint8Array.from(atob(b64),c=>c.charCodeAt(0));const dt=new DataTransfer();dt.items.add(new File([by],'image.png',{type:'image/png'}));const ev=new ClipboardEvent('paste',{clipboardData:dt,bubbles:true,cancelable:true});(document.querySelector(t)||document.body).dispatchEvent(ev);return !!(ev.clipboardData&&ev.clipboardData.files&&ev.clipboardData.files.length)},[PNG,target]);
  return ok?'synthetic event':null};
const how=await pasteImage('#f-title');
if(how){await pg.waitForSelector('#picked .pk',{timeout:3000}).catch(()=>{});L.ok(`11c: Cmd+V of a screenshot (${how}) lists it in the new card form`,(await pg.$$eval('#picked .pk',e=>e.map(x=>x.textContent))).some(t=>/^screenshot-.*\.png/.test(t)),(await pg.textContent('#picked')).trim())}
else console.log(`NOTE ${L.NAME} does not build a ClipboardEvent with files; paste is verified with the real keyboard in Chromium only`);
const dropped=await pg.evaluate(b64=>{const by=Uint8Array.from(atob(b64),c=>c.charCodeAt(0));const dt=new DataTransfer();dt.items.add(new File([by],'dropped.png',{type:'image/png'}));document.dispatchEvent(new DragEvent('drop',{dataTransfer:dt,bubbles:true,cancelable:true}));return document.querySelector('#f-file').files.length},PNG).catch(()=>-1);
if(dropped>0)L.ok('11d: dropping a file on the page adds it to the form',(await pg.$$eval('#picked .pk',e=>e.map(x=>x.textContent))).some(t=>/dropped\.png/.test(t)),`${dropped} files in the form`);else console.log(`NOTE ${L.NAME} cannot dispatch a drop with files; drag and drop is verified where it can`);
const atitle='Attachments '+Date.now();await pg.fill('#f-title',atitle);await pg.fill('#f-criteria','The attachment is kept');await pg.click('#dlg-ok');await pg.waitForSelector('#okbar');const ak=((await pg.textContent('#okbar')).match(/DEMO-\d+/)||[])[0];
await pg.goto(B+'/card/'+ak);const nimg=await pg.$$eval('.shots img',e=>e.length);
L.ok('11e: the card was created with what was pasted and dropped',how||dropped>0?nimg>=1:true,`${nimg} image(s)`);
if(nimg){const src=await pg.$eval('.shots img',i=>i.getAttribute('src'));const ir=await pg.request.get(B+src);L.ok('11f: an attachment is served as an inert image (type from the bytes, nosniff, sandbox)',ir.status()===200&&ir.headers()['content-type']==='image/png'&&ir.headers()['x-content-type-options']==='nosniff'&&/sandbox/.test(ir.headers()['content-security-policy']||''))}
// card page: a pasted screenshot attaches at once
const before=await pg.$$eval('.shots img',e=>e.length);
const how2=await pasteImage('#comp-text');
if(how2){await pg.waitForURL('**/card/**').catch(()=>{});await pg.waitForFunction(n=>document.querySelectorAll('.shots img').length>n,before,{timeout:8000}).catch(()=>{});
 L.ok(`11g: on the card page Cmd+V (${how2}) attaches the screenshot at once`,(await pg.$$eval('.shots img',e=>e.length))===before+1&&/attached screenshot-/.test(await pg.textContent('#activity')))}
// the server's limits, with raw requests (the page is not trusted)
const post=(name,mime,buf,title)=>p.request.post(B+'/cards',{multipart:{project:'demo',title,criteria:'The card reaches Done',file:{name,mimeType:mime,buffer:buf}},headers:H,maxRedirects:0});
const t1='Evil '+Date.now();r=await post('evil.png','image/png',Buffer.from('<html><script>alert(1)</script></html>'),t1);
L.ok('11h: HTML that calls itself image/png is refused by type (422, words)',r.status()===422&&/type is not allowed/.test(await r.text()),'status '+r.status());
r=await p.request.get(B+'/board/demo');L.ok('11h: and no card was left behind by the refused upload',!(await r.text()).includes(t1));
const t2='Big '+Date.now();r=await post('big.png','image/png',Buffer.concat([Buffer.from(PNG,'base64'),Buffer.alloc(11<<20)]),t2);
L.ok('11i: 11 MB is over the limit (422, "larger than 10 MB")',r.status()===422&&/larger than 10 MB/.test(await r.text()),'status '+r.status());
r=await p.request.post(B+`/cards/${ak}/comment`,{multipart:{text:'',file:{name:'notes.txt',mimeType:'application/zip',buffer:Buffer.from('plain notes <b>not html</b>\n')}},headers:H,maxRedirects:0});
await p.goto(B+'/card/'+ak);const tlink=await p.$$eval('.shots a.shot',(a)=>a.filter(x=>x.textContent.includes('notes.txt')).map(x=>x.getAttribute('href'))[0]);
if(tlink){const tr=await p.request.get(B+tlink);L.ok('11j: a text file is shown as text/plain, never as HTML',/^text\/plain/.test(tr.headers()['content-type'])&&tr.headers()['x-content-type-options']==='nosniff')}else L.ok('11j: a text file attaches',false,'status '+r.status());
await pctx.close();

const unexpected=errs.filter(e=>!/status of (401|409|422) /.test(e)&&!/ERR_INCOMPLETE_CHUNKED|ERR_CONNECTION|Failed to load resource: net::ERR|htmx:sse:error|NetworkError when attempting to fetch|Error in input stream|Load failed|Connection terminated unexpectedly|Could not connect to/.test(e));
L.ok('no console errors or CSP violations (refused moves and the restart excepted)',unexpected.length===0,unexpected.join(' | ').slice(0,500));
await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message,e.stack&&e.stack.split('\n')[1]);process.exit(1)});
