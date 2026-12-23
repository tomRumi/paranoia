// The decision pane in a real browser, on a walled card of the `check` project whose runs hand in the decision (the fake harness): at 1440 and 375 px the Inbox and the card page show every part
// of it, nothing overflows and every control is reached with Tab; a scope with headings, a list and a table is drawn formatted and does not widen the page; own words typed in the Inbox send the
// work back, and Enter on Approve passes the gate. Env: BASE, LOGIN, PASSWORD (an owner-role login), PROJECT (default check).
const L=require('./lib.js');const B=L.B;const PRJ=process.env.PROJECT||'check';
const SCOPE=['# The plan','','- first step','- second step','','## The parts','','| Part | What happens to it | Who looks at it afterwards |','|---|---|---|',
  '| the page | it is **rewritten** with `a_rather_long_identifier_that_cannot_break_by_itself_at_a_space` | the owner |','','[the notes](https://example.invalid/a/very/long/address/that/has/no/space/in/it/at/all/so/it/must/wrap)'].join('\n');
const wide=p=>p.evaluate(()=>{const v=document.querySelector('#view');if(document.documentElement.scrollWidth>window.innerWidth)return 'the page scrolls sideways';if(v&&v.scrollWidth>v.clientWidth+1)return 'the main pane scrolls sideways';
  for(const e of document.querySelectorAll('.pane button,.pane textarea')){const r=e.getBoundingClientRect();if(r.left<0||r.right>window.innerWidth+1)return 'outside the window: '+(e.id||e.tagName)}return ''});
const parts=p=>p.$eval('.pane',s=>{const miss=[];const heads=[...s.querySelectorAll('.form-label')].map(e=>e.textContent);for(const h of ['What','Why now','Options','Recommendation'])if(!heads.includes(h))miss.push(h);
  const opts=[...s.querySelectorAll('.pane-opt')];if(opts.length<2)miss.push('two options');opts.forEach((o,i)=>{const dt=[...o.querySelectorAll('dt')].map(e=>e.textContent);for(const h of ['Pros','Cons','Cost and risk','Undo','Where it leads'])if(!dt.includes(h))miss.push(`option ${i+1} ${h}`);if(!o.querySelector(':scope>.rich'))miss.push(`option ${i+1} consequence`);if(!o.querySelector(':scope>button.pane-btn'))miss.push(`option ${i+1} button`)});
  if(s.querySelectorAll('.pane-opt.rec').length!==1)miss.push('one recommended');const rec=s.querySelector('.pane-rec .rich');if(!rec||!rec.textContent.trim())miss.push('the reason');return miss.join(', ')});
// from the top of the page, with Tab alone: every link, button, field and fold of the pane takes the focus
const unreached=async p=>{const n=await p.$$eval('.pane a[href],.pane button,.pane textarea,.pane summary',els=>{els.forEach((e,i)=>e.dataset.tab=i);document.activeElement.blur();return els.length});
  const got=new Set();for(let i=0;i<400&&got.size<n;i++){await p.keyboard.press('Tab');const t=await p.evaluate(()=>document.activeElement.dataset.tab);if(t!==undefined)got.add(t)}
  if(!n)return 'no control';return p.$$eval('.pane [data-tab]',(els,got)=>els.filter(e=>!got.includes(e.dataset.tab)).map(e=>e.id||e.tagName).join(', '),[...got])};
// a long option label: every button grows with its text, and on a phone each has a line of its own
const longLabels=p=>p.$$eval('.pane .pane-btn',bs=>{bs.forEach(e=>e.textContent='Publish the new form today and tell every customer what has changed in it');
  const cut=bs.filter(e=>e.scrollHeight>e.clientHeight+1||e.scrollWidth>e.clientWidth+1).map(e=>e.id);if(!bs.length)return 'no button';if(cut.length)return 'cut: '+cut.join(', ');
  if(window.innerWidth<576&&bs.some((e,i)=>i&&e.getBoundingClientRect().top<bs[i-1].getBoundingClientRect().bottom))return 'not one under the other';return ''});
// what an agent can write that does not wrap by itself: a code line, a word with no space, a wide table. None may widen the card page's pane (QA, R-359).
const hostile=p=>p.evaluate(()=>{const word='unbroken_'.repeat(30),code=`<pre><code>${word}</code></pre>`,table=`<table><tbody><tr>${'<td>a_wide_column_heading</td>'.repeat(12)}</tr></tbody></table>`;
  for(const e of document.querySelectorAll('#card-waits .pane .rich'))e.innerHTML=code+table;
  for(const e of document.querySelectorAll('#card-waits .pane-opt b,#card-waits .pane-btn,#card-waits .pane-lead'))e.textContent=word;
  const box=document.querySelector('#card-waits').getBoundingClientRect();
  return [...document.querySelectorAll('#card-waits .pane-wait,#card-waits .pane,#card-waits .pane-opt,#card-waits .pane-btn,#card-waits textarea')]
    .filter(e=>{const r=e.getBoundingClientRect();return r.left<box.left-1||r.right>box.right+1||r.right>window.innerWidth+1}).map(e=>e.id||e.className).slice(0,4).join(', ')});
// the server's own block with one more request on top, as one message of the page's event stream
const oneMore=p=>p.evaluate(()=>{const c=document.querySelector('#owner-waits').cloneNode(true),old=c.querySelector('.pane-wait'),n=old.cloneNode(true);n.id='wait-999999';
    for(const e of n.querySelectorAll('[id]'))e.id=e.id.replace(/\d+$/,'999999');for(const e of n.querySelectorAll('label'))e.htmlFor=e.htmlFor.replace(/\d+$/,'999999');
    for(const e of n.querySelectorAll('[form]'))e.setAttribute('form',e.getAttribute('form').replace(/\d+$/,'999999'));
    c.prepend(n);return c.outerHTML.split('\n').map(l=>'data: '+l).join('\n')+'\n\n'});
// a second request opens while a note is typed: the live redraw (the server's own block with one more request on top, sent down the page's event stream) leaves the note and the focus where they were
const keptNote=async(ctx,key)=>{const p=await ctx.newPage();let send;const body=new Promise(r=>send=r);
  await p.route(/\/events\?waits=/,async rt=>rt.fulfill({status:200,contentType:'text/event-stream',body:await body}));
  await p.goto(B+'/card/'+key);await p.fill('#card-waits textarea','half a note');const id=await p.$eval('#card-waits textarea',e=>e.id);
  send(await oneMore(p));
  await p.waitForSelector('#wait-999999');const got=await p.evaluate(id=>({kept:document.getElementById(id)?.value,focus:document.activeElement.id,other:document.querySelector('#wait-999999 textarea').value}),id);
  await p.close();return got.kept==='half a note'&&got.focus===id&&got.other===''?'':JSON.stringify(got)};
// the focus on a button stays on that request's button: the next Enter must not answer the one that just arrived
const keptFocus=async(ctx,key)=>{const p=await ctx.newPage();let send;const body=new Promise(r=>send=r);
  await p.route(/\/events\?waits=/,async rt=>rt.fulfill({status:200,contentType:'text/event-stream',body:await body}));
  await p.goto(B+'/card/'+key);await p.focus('#card-waits .pane-btn');const at=()=>p.evaluate(()=>[document.activeElement.id,document.activeElement.closest('.pane-wait')?.id].join(' in '));
  const before=await at();send(await oneMore(p));await p.waitForSelector('#wait-999999');const after=await at();await p.close();return before===after?'':before+' became '+after};
const openInbox=async(p,key)=>{await p.goto(B+'/inbox');await p.click(`.ili:has-text("${key}")`);await p.waitForSelector('.pane')};
const atGate=async(p,key,ms=120000)=>{const t=Date.now();while(Date.now()-t<ms){await p.goto(B+'/card/'+key);if(await p.locator('#owner-waits .pane').count())return true;await L.sleep(1000)}return false};
(async()=>{const b=await L.launch();const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
await L.login(p);await L.left(p);await p.goto(B+'/board/'+PRJ);
await p.click('#nav-new');await p.waitForSelector('#dlgf');await p.fill('#f-title','Decision pane '+Date.now());await p.fill('#f-criteria','The work is done');await p.click('#dlg-ok');await p.waitForSelector('#okbar');
const key=((await p.textContent('#okbar')).match(/[A-Z]+-\d+/)||[])[0];
await p.goto(B+'/card/'+key+'?edit=1');await p.fill('textarea[name=scope]',SCOPE);await p.click('#edit-save');await p.waitForSelector('#card-scope');
const ck=(await ctx.cookies())[0];const H={Cookie:ck.name+'='+ck.value,Origin:B};
const r=await p.request.post(B+`/cards/${key}/move`,{form:{to:'refinement'},headers:H,maxRedirects:0});L.ok('the card is placed in Refinement',r.status()<400,key+' status '+r.status());
L.ok('the run finishes and the card page shows the pane of the gate',await atGate(p,key));
const phone=await L.phone(b);const q=await phone.newPage();await L.login(q);await L.left(q);
for(const [w,pg] of [[1440,p],[375,q]])for(const [where,open] of [['Inbox',()=>openInbox(pg,key)],['card page',()=>pg.goto(B+'/card/'+key)]]){
  await open();const miss=await parts(pg);L.ok(`${w} px, ${where}: the pane has every part of the decision`,miss==='',miss);
  const o=await wide(pg);L.ok(`${w} px, ${where}: nothing overflows`,o==='',o);
  const k=await unreached(pg);L.ok(`${w} px, ${where}: every control of the pane is reached with Tab`,k==='',k);
  await pg.screenshot({path:`${L.OUT}/decision-${where.replace(' ','-')}-${w}.png`,fullPage:true});
  const l=await longLabels(pg);L.ok(`${w} px, ${where}: a long option label is shown whole`,l==='',l)}
for(const [w,pg] of [[1440,p],[375,q]]){await pg.goto(B+'/card/'+key);
  const n=await pg.$eval('#card-scope .rich',s=>['h1','h2','li','table','strong','code','a'].filter(t=>!s.querySelector(t)).join(', '));L.ok(`${w} px: the scope is drawn with headings, a list, a table, bold, code and a link`,n==='',n);
  const o=await wide(pg);L.ok(`${w} px: the formatted scope does not widen the page`,o==='',o)}
for(const [w,pg] of [[1440,p],[375,q]]){await pg.goto(B+'/card/'+key);const h=await hostile(pg);L.ok(`${w} px, card page: code, a long word and a wide table do not widen the pane`,h==='',h)}
const focus=await keptFocus(ctx,key);L.ok('the focused button stays with its request when another opens',focus==='',focus);
const kept=await keptNote(ctx,key);L.ok('a typed note stays in its box, with the focus, when another request opens',kept==='',kept);
// own words, typed in the Inbox: the work goes back and the gate is not passed
const words='Please name the second step '+Date.now();
const runs=async()=>{await p.goto(B+'/card/'+key);return ((await p.textContent('body')).match(/started R-\d+/g)||[]).length};const before=await runs();
await openInbox(q,key);await q.fill('.pane textarea',words);await q.focus('#send-back-words');await Promise.all([q.waitForLoadState('load'),q.keyboard.press('Enter')]);await L.sleep(1500);
await p.goto(B+'/card/'+key);L.ok('the words are on the card',(await p.textContent('body')).includes(words));
L.ok('the step ran again and the card waits at the same gate',await atGate(p,key)&&await runs()>before&&await p.$eval('#card-stage',e=>e.value)==='refinement',await p.$eval('#card-stage',e=>e.value));
await p.focus('[id^=gate-approve-]');await p.keyboard.press('Enter');
let on=false;for(let i=0;i<30&&!on;i++){await L.sleep(1000);await p.goto(B+'/card/'+key);on=await p.$eval('#card-stage',e=>e.value)!=='refinement'}
L.ok('Enter on Approve passes the gate',on);
await p.goto(B+'/card/'+key);const nav=p.waitForNavigation({waitUntil:'load'});await p.selectOption('#card-stage','backlog');await nav;
await L.done(b)})().catch(e=>{console.log('FAIL  script error: '+e.message);process.exit(1)});
