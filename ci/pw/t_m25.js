// M2.5: a card of the `check` project goes through Refinement, Build and QA to Done, run by the fake harness in walled containers with the broker's socket, and stops at both owner gates until
// the (browser) owner approves in the Inbox. Env: BASE, LOGIN, PASSWORD (an owner-role login: only the owner role passes a gate), PROJECT (default check).
const L=require('./lib.js');const B=L.B;const PRJ=process.env.PROJECT||'check';
const cols=async p=>p.$$eval('#board .bcol:not(.rail)',cs=>Object.fromEntries(cs.map(c=>[c.dataset.col,[...c.querySelectorAll('.cd')].map(x=>x.dataset.card)])));
const where=async(p,key)=>{const c=await cols(p);return Object.keys(c).find(k=>c[k].includes(key))||null};
const waitWhere=async(p,key,col,ms=60000)=>{const t=Date.now();while(Date.now()-t<ms){await p.reload();if(await where(p,key)===col)return true;await L.sleep(1000)}return false};
const chip=async(p,key)=>(await p.textContent(`.cd[data-card="${key}"] .ds`).catch(()=>'')).trim();
const waitGate=async(p,key,ms=90000)=>{const t=Date.now();while(Date.now()-t<ms){await p.reload();if(/Waiting for you/.test(await chip(p,key)))return true;await L.sleep(1000)}return false};
const drag=async(p,key,col)=>p.dragAndDrop(`.cd[data-card="${key}"]`,`.bcol[data-col="${col}"] .zone`);
(async()=>{const b=await L.launch();const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
const errs=[];p.on('console',m=>{if(m.type()==='error')errs.push(m.text())});p.on('pageerror',e=>errs.push(e.message));
await L.login(p);await p.goto(B+'/board/'+PRJ);
const names=await p.$$eval('#board .bcol:not(.rail) .nm',e=>e.map(x=>x.textContent));
L.ok('the check project\'s columns come from its workflow: Backlog, Refinement, Build, QA, Done, Blocked',names.join(',')==='Backlog,Refinement,Build,QA,Done,Blocked',names.join(','));
const title='M2.5 check '+Date.now();
await p.click('#nav-new');await p.waitForSelector('#dlgf');await p.fill('#f-title',title);await p.fill('#f-criteria','The work is done');await p.click('#dlg-ok');await p.waitForSelector('#okbar');
const key=((await p.textContent('#okbar')).match(/[A-Z]+-\d+/)||[])[0];
L.ok('a new card lands in Backlog',!!key&&await where(p,key)==='backlog',key);
const ck=(await ctx.cookies())[0];const H={Cookie:ck.name+'='+ck.value,Origin:B};
// Refinement: the architect's run in a walled container, then the owner's gate
await drag(p,key,'refinement');L.ok('drag to Refinement is accepted',await waitWhere(p,key,'refinement',15000));
L.ok('the Refinement run finishes and the card waits at the scope gate for the owner',await waitGate(p,key),await chip(p,key));
L.ok('while the gate waits the card is still in Refinement',await where(p,key)==='refinement');
await p.goto(B+'/inbox');await p.waitForSelector('.ili');
L.ok('the gate is in the Inbox',(await p.textContent('#inbox-list')).includes(key));
await p.click(`.ili:has-text("${key}")`);await p.waitForSelector('#approve');await p.click('#approve');await p.waitForLoadState('load');
await p.goto(B+'/board/'+PRJ);
// Approving the scope gate moves the card on to Build, where the engineer runs and the Build gate waits
L.ok('after Approve the card is in Build',await waitWhere(p,key,'build',30000));
L.ok('the Build run finishes and the card waits at the Build gate',await waitGate(p,key),await chip(p,key));
await p.goto(B+'/inbox');await p.waitForSelector('.ili');await p.click(`.ili:has-text("${key}")`);await p.waitForSelector('#approve');await p.click('#approve');await p.waitForLoadState('load');
await p.goto(B+'/board/'+PRJ);
L.ok('after the Build gate the tester runs in QA and the card reaches Done (the QA condition routed pass)',await waitWhere(p,key,'done',90000),await where(p,key));
await p.goto(B+'/card/'+key);
const hist=(await p.textContent('body'));
L.ok('the card\'s history tells the story: runs started and finished for three agents, two approvals',(hist.match(/started R-\d+/g)||[]).length>=3&&(hist.match(/approved/gi)||[]).length>=2,(hist.match(/started R-\d+/g)||[]).length+' runs started');
// Tidy, through the app's own move (on each card's page the owner picks the Backlog in the stage select: the same command as a drag on the board; a drag of several cards in a row
// moved only the first on the deployed instance): the cards this check's earlier attempts left Blocked in the throwaway project, and any other. Cards of
// other projects are not on this board and are not touched; cards that are not Blocked stay where they are.
await p.goto(B+'/board/'+PRJ);
for(const k of (await cols(p)).blocked||[]){await p.goto(B+'/card/'+k);const nav=p.waitForNavigation({waitUntil:'load'});await p.selectOption('#card-stage','backlog');await nav;await p.goto(B+'/board/'+PRJ);await waitWhere(p,k,'backlog',15000)}
await p.goto(B+'/board/'+PRJ);
L.ok('no card of the check project is left Blocked',((await cols(p)).blocked||[]).length===0,JSON.stringify((await cols(p)).blocked||[]));
L.ok('no console error on the board or the card page',errs.length===0,errs.slice(0,2).join(' | '));
await L.done(b)})().catch(e=>{console.log('FAIL  '+e.message);process.exit(1)});
