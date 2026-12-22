// M3.2 / M3.3 in a real browser (run by ci/features/runs/agent-given.sh against the CI instance): the run page of a live run gets new log lines by SSE without a reload, Cancel works from it, the Setup pages save
// in the browser, and none of the new pages scrolls sideways on a phone. Env: BASE, LOGIN, PASSWORD (owner role), RUN_ID (a live run on a card that can be cancelled).
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
const errs=[];p.on('console',m=>{if(m.type()==='error')errs.push(m.text())});p.on('pageerror',e=>errs.push(e.message));
await L.login(p);const run=process.env.RUN_ID;
await p.goto(B+'/runs/'+run);
L.ok('the run page shows what ran (provenance) and the log',await p.isVisible('#provenance')&&await p.isVisible('#run-log'));
const count=()=>p.$$eval('#run-log .lrow2',e=>e.length);
const n0=await count();let n1=n0;for(let i=0;i<40&&n1<=n0;i++){await L.sleep(1000);n1=await count()}
L.ok('a new log line appears in the open page by SSE, without a reload',n1>n0,n0+' -> '+n1);
await p.click('#run-menu');await p.click('#run-cancel-open');await p.click('#run-cancel');await p.waitForLoadState('load');
L.ok('Cancel from the run page lands on the card, which is Blocked',/Blocked/i.test(await p.textContent('body')),p.url());
await p.goto(B+'/setup');
L.ok('Setup lists the agents with their provider and model',(await p.$$('[data-agent]')).length>=4&&/fake-model/.test(await p.textContent('#setup-agents')));
await p.goto(B+'/agents/engineer/instructions');await p.fill('#instructions','BROWSER-SAVED. Call mcp__factory__submit_result once when done.');
await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#save')]);
L.ok('a save in the browser says Saved and shows the new version',await p.isVisible('#okbar')&&/BROWSER-SAVED/.test(await p.inputValue('#instructions')));
await p.goto(B+'/agents/engineer/config');await p.selectOption('#effort','medium');
await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#save')]);
L.ok('Config saved in the browser',await p.isVisible('#okbar'));
// the project's evidence kind (what a tester's pass must show) is on the project settings screen, owner-editable; the seed declares `files` for the check project
await p.goto(B+'/projects/check/settings');
L.ok('the settings of a project show its declared evidence kind',await p.inputValue('#evidence_kind')==='files');
await p.selectOption('#evidence_kind','web');await p.fill('#evidence_url','');const e0=errs.length;
await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#save')]);
L.ok('web without a site address is refused in words',await p.isVisible('#refusal')&&/address of the site/.test(await p.textContent('#refusal')));
for(let i=errs.length-1;i>=e0;i--){if(/status of 422/.test(errs[i]))errs.splice(i,1)} // the browser logs the refusal's 422 itself: it is the answer under test, not a page fault

await p.selectOption('#evidence_kind','web');await p.fill('#evidence_url','https://shop.example.test/');
await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#save')]);
L.ok('web with an address is saved and shown again',await p.isVisible('#okbar')&&await p.inputValue('#evidence_kind')==='web'&&await p.inputValue('#evidence_url')==='https://shop.example.test/');
await p.selectOption('#evidence_kind','');
await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#save')]);
L.ok('undeclared is shown as not declared',await p.inputValue('#evidence_kind')===''&&/not declared/.test(await p.textContent('#evidence_kind')));
await p.selectOption('#evidence_kind','files');
await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#save')]);
L.ok('the kind files is back as the seed has it',await p.inputValue('#evidence_kind')==='files');
await p.goto(B+'/settings/limits');await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#pause-toggle')]);
L.ok('Pause from the browser shows the banner on every page',await p.isVisible('#paused-banner'));
await Promise.all([p.waitForNavigation({waitUntil:'load'}),p.click('#resume')]);
L.ok('Resume from the banner takes it away',!(await p.isVisible('#paused-banner').catch(()=>false)));
const ph=await L.phone(b);const pp=await ph.newPage();await L.login(pp);
for(const path of ['/setup','/runs','/runs/'+run,'/agents/engineer/config','/agents/engineer/instructions','/settings/limits','/projects/check/settings']){
  await pp.goto(B+path);const w=await pp.evaluate(()=>[document.documentElement.scrollWidth,window.innerWidth]);L.ok('phone width, no sideways scroll: '+path,w[0]<=w[1]+1,w.join('/'))}
L.ok('no console error',errs.length===0,errs.slice(0,2).join(' | '));
await L.done(b)})().catch(e=>{console.log('FAIL  '+e.message);process.exit(1)});
