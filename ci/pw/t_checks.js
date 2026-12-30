// PAR-293: the Checks step on screen. The editor offers it, ties several checks to one step and refuses a check that writes; the card shows each check's state and the grades of checks
// that disagree, also after the card went back, at 390, 768, 1024 and 1440 px, light and dark, with a long project name. Nothing is saved. Its data is ci/ui/example.checks.sql. Run: testdb ci/ui/run.sh test t_checks.js
const L=require('./lib.js');const B=L.B;const SLUG='a-webshop-with-a-rather-long-project-name';
(async()=>{const b=await L.launch();const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
const errs=[];p.on('console',m=>{if(m.type()==='error'&&!/status of 422/.test(m.text()))errs.push(m.text())});p.on('pageerror',e=>errs.push(e.message));
await L.login(p);await L.left(p);await p.goto(B+'/workflows/'+SLUG);await p.waitForSelector('[data-nid="ks"]');
const text=async s=>(await p.textContent(s)).replace(/\s+/g,' ');
L.ok('the palette offers Checks',await p.$('.pal .it[data-type="checks"]'));
L.ok('the box says how many checks look at once',/3 checks at once/.test(await text('[data-nid="ks"]')),await text('[data-nid="ks"]'));
await p.click('[data-nid="ks"]');
L.ok('the form lists the checks',/Code check · reviewer.*Security check · architect.*small phone · tester/.test(await text('#inspector')),await text('#inspector'));
const by=await p.$$eval('#inspector select[data-f="made_by"]',s=>s.map(x=>[...x.options].map(o=>o.value).join()));
L.ok('"made by" offers only the checks of this step',by.length===2&&by.every(o=>o===',k1,k2,k3'),JSON.stringify(by));
await p.click('[data-nid="k1"]');await p.selectOption('#inspector select[data-k="mode"]','rw');await p.click('[data-w="validate"]');await p.waitForSelector('#vres .vr2');
L.ok('a check that may change files is refused with the reason',/Code check may change the project's files\. A check only reads/.test(await text('#vres')),await text('#vres'));
await p.click('[data-w="closev"]');await p.click('[data-w="undo"]');
// a new Checks step takes one connection per check: the second does not replace the first
await p.click('.pal .it[data-type="checks"]');const made=await p.evaluate(()=>window.aoCanvas.state.sel);
const drag=async(from,to)=>{const a=await (await p.$(`[data-nid="${from}"] [data-kind="policy"]`)).boundingBox(),z=await (await p.$(`[data-nid="${to}"] .t1`)).boundingBox();
  await p.mouse.move(a.x+a.width/2,a.y+a.height/2);await p.mouse.down();await p.mouse.move(z.x+5,z.y+5,{steps:4});await p.mouse.up()};
await p.evaluate(id=>{const n=window.aoCanvas.graph().nodes.find(x=>x.id===id);n.x=600;n.y=720},made);await p.click('[data-w="fit"]');await p.click('[data-nid="k3"]');
await drag(made,'n3');await drag(made,'n13');
const tied=await p.evaluate(id=>window.aoCanvas.graph().edges.filter(e=>e.from===id&&e.kind==='policy').map(e=>e.to),made);
L.ok('a Checks step ties two agent steps',tied.join()==='n3,n13',tied.join());
await p.evaluate(()=>{window.onbeforeunload=null});p.on('dialog',d=>d.accept());
for(const [w,h] of [[1440,900],[1024,800],[768,1024],[390,844]])for(const scheme of ['light','dark']){
  const c=await b.newContext({viewport:{width:w,height:h},colorScheme:scheme,storageState:await ctx.storageState(),...(w<800?{isMobile:true,hasTouch:true}:{})}),q=await c.newPage();
  q.on('pageerror',e=>errs.push(e.message));
  await q.goto(B+'/card/LSHOP-1');await q.waitForSelector('[data-checks]',{state:'attached'});
  const rows=(await q.$$eval('[data-check]',r=>r.map(x=>x.textContent.replace(/\s+/g,' ')))).join(' | ');
  L.ok(`${w} ${scheme}: the card says what each check is`,/Code check.*passed.*Security check.*fault.*small phone.*asks the owner/.test(rows),rows);
  L.ok(`${w} ${scheme}: both grades of A1 are shown`,/Code check \(reviewer, R-\d+\): passed.*Security check \(architect, R-\d+\): failed/.test((await q.textContent('.crit-checks')).replace(/\s+/g,' ')));
  L.ok(`${w} ${scheme}: the card does not scroll sideways`,await q.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
  const shot=async name=>{const tall=await q.evaluate(()=>Math.min(5000,document.documentElement.scrollHeight+Math.max(0,...[...document.querySelectorAll('main, main *')].filter(e=>/auto|scroll/.test(getComputedStyle(e).overflowY)).map(e=>e.scrollHeight-e.clientHeight))));
    if(tall>h)await q.setViewportSize({width:w,height:tall});await q.screenshot({path:`${L.OUT}/checks-${name}-${w}-${scheme}.png`});await q.setViewportSize({width:w,height:h})};
  await shot('card');
  await q.goto(B+'/card/LSHOP-2');await q.waitForSelector('[data-checks]',{state:'attached'});
  const back=(await q.$$eval('[data-check]',r=>r.map(x=>x.textContent.replace(/\s+/g,' ')))).join(' | ');
  L.ok(`${w} ${scheme}: a card that went back says what each check said`,/Code check.*passed.*Security check.*fault.*small phone.*passed/.test(back)&&!/runs again/.test(back),back);
  L.ok(`${w} ${scheme}: it says those are the last round's`,/in the last round/.test(await q.textContent('[data-checks]')));
  L.ok(`${w} ${scheme}: it still shows both grades`,await q.$('.crit-checks')&&/Code check \(reviewer, R-\d+\): passed.*Security check \(architect, R-\d+\): failed/.test((await q.textContent('.crit-checks')).replace(/\s+/g,' ')));
  L.ok(`${w} ${scheme}: the card that went back does not scroll sideways`,await q.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
  await shot('back');
  await q.goto(B+'/card/LSHOP-4');await q.waitForSelector('[data-pane]',{state:'attached'});
  const asked=(await q.textContent('[data-pane]')).replace(/\s+/g,' ');
  L.ok(`${w} ${scheme}: the request names each escalated check with its reason`,/Code check \(reviewer\) escalated: the delivery promise.*Security check \(architect\) escalated: the carrier/.test(asked),asked);
  L.ok(`${w} ${scheme}: the request does not scroll sideways`,await q.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
  await shot('escalated');
  await q.goto(B+'/card/LSHOP-3');await q.waitForSelector('[data-checks]',{state:'attached'});
  const open=(await q.$$eval('[data-check]',r=>r.map(x=>x.textContent.replace(/\s+/g,' ')))).join(' | ');
  L.ok(`${w} ${scheme}: a check that could not start has no result`,/small phone.*no result/.test(open),open);
  await q.goto(B+'/workflows/'+SLUG);await q.waitForSelector('[data-nid="ks"]',{state:'attached'});
  if(w>=768){await q.dispatchEvent('[data-nid="ks"]','pointerdown',{button:0,bubbles:true});await q.dispatchEvent('[data-nid="ks"]','pointerup',{bubbles:true});} // fitted small, the palette may lie over the node
  await q.screenshot({path:`${L.OUT}/checks-editor-${w}-${scheme}.png`});
  await c.close();
}
L.ok('no console error',errs.length===0,errs.join(' | '));await L.done(b)})();
