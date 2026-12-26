// PAR-109: a row that opens one page is the link (data-go); any other row keeps its own links and does not light up. Saves nothing.
// Needs BASE, LOGIN, PASSWORD, BROWSER and the example data of ci/ui/example.sql: testdb ci/ui/run.sh test t_rows.js
const L=require('./lib.js');const B=L.B;const {faded,WAIT}=require('./readable.js');
const bg=r=>r.evaluate(e=>[e,...e.children].map(x=>getComputedStyle(x).backgroundColor+getComputedStyle(x).boxShadow).join());
async function lights(p,row){const still=()=>p.evaluate(faded,WAIT);await p.mouse.move(0,0);await still();const a=await bg(row);await row.hover({position:{x:4,y:4}});await still();return a!==await bg(row)}
(async()=>{const b=await L.launch();
 for(const [width,height] of [[1440,900],[390,844]]){
  const ctx=await b.newContext({viewport:{width,height}});const p=await ctx.newPage();const at=width+' px: ';
  await L.login(p);await L.left(p);
  const list=async()=>{await p.goto(B+'/agents')},rows=p.locator('#agents-table tbody tr'),name=rows.first().locator('a').first(),cell=rows.first().locator('td').nth(2);
  await list();
  const href=await name.getAttribute('href');
  L.ok(at+'no Instructions button on the list',await p.locator('#agents-table a[href$="/instructions"]').count()===0);
  L.ok(at+'the name has the link colour',await name.evaluate(a=>getComputedStyle(a).color!==getComputedStyle(a.closest('td').nextElementSibling.parentElement).color));
  L.ok(at+'an agent row lights up',await lights(p,rows.first()));
  await cell.click();await p.waitForURL(B+href,{timeout:5000}).catch(()=>{});
  L.ok(at+'a click beside the name opens the agent',p.url()===B+href,p.url());
  if(p.url()!==B+href)await p.goto(B+href);
  await Promise.all([p.waitForURL('**/instructions'),p.click('#agent-tabs >> text=Instructions')]);
  L.ok(at+'Instructions are one click from the agent',await p.locator('#instructions').count()===1);
  await list();
  const n=await rows.count(),seen=[];
  await name.focus();
  for(let i=0;i<n;i++){seen.push(await p.evaluate(()=>document.activeElement.closest('#agents-table tr')?.dataset.agent));await p.keyboard.press('Tab')}
  L.ok(at+'Tab reaches each row once',new Set(seen).size===n&&!seen.includes(undefined),JSON.stringify(seen));
  await name.focus();await Promise.all([p.waitForURL(B+href),p.keyboard.press('Enter')]);
  L.ok(at+'Enter opens the agent',p.url()===B+href);
  await list();
  // along the first line of the text: a drag between two wrapped lines selects nothing
  const box=await cell.evaluate(c=>{const r=document.createRange();r.selectNodeContents(document.createTreeWalker(c,NodeFilter.SHOW_TEXT).nextNode());const q=r.getClientRects()[0];return {x:q.x,y:q.y,width:q.width,height:q.height}}),y=box.y+box.height/2;
  await p.mouse.move(box.x+1,y);await p.mouse.down();await p.mouse.move(box.x+box.width-1,y,{steps:8});await p.mouse.up();await L.sleep(500);
  const sel=await p.evaluate(()=>String(getSelection()).trim());
  L.ok(at+'dragging over text selects it and stays',sel!==''&&p.url()===B+'/agents',JSON.stringify(sel)+' '+p.url());
  await list();
  for(const [name,opts] of [['Ctrl-click',{modifiers:['ControlOrMeta']}],['middle-click',{button:'middle'}]]){
   const before=ctx.pages().length;await cell.click(opts);await L.sleep(800);
   const opened=ctx.pages().slice(before);for(const o of opened)await o.waitForLoadState();
   L.ok(at+name+' opens one new tab and keeps the list',opened.length===1&&opened[0].url()===B+href&&p.url()===B+'/agents',opened.map(o=>o.url()).join()+' '+p.url());
   for(const o of opened)await o.close();
  }
  await cell.click({button:'right'});await L.sleep(500);
  L.ok(at+'the right button opens nothing',ctx.pages().length===1&&p.url()===B+'/agents');
  await p.keyboard.press('Escape');
  await rows.first().evaluate(r=>r.cells[2].insertAdjacentHTML('beforeend','<details><summary id="t-sum">more</summary>x</details>'));
  await p.click('#t-sum');await L.sleep(500);
  L.ok(at+'opening a details in a row stays on the page',p.url()===B+'/agents'&&await p.locator('details[open] #t-sum').count()===1);
  // a failed check's fold (check_details) in a row: its text is read and selected there, so a click in it stays
  await p.goto(B+'/integrations/tools');
  await p.locator('[data-tool-server][data-go]').first().evaluate(r=>r.insertAdjacentHTML('beforeend','<details><summary id="t-sum">Details</summary><pre class="code" id="t-err">connection refused</pre></details>'));
  await p.click('#t-sum');await p.click('#t-err');await L.sleep(500);
  L.ok(at+'a click in an opened error fold stays on the list',p.url()===B+'/integrations/tools',p.url());
  // a row whose check failed offers fix buttons, so it keeps its name as the link and does not light up
  await p.goto(B+'/integrations/tools');
  const bad=p.locator('[data-tool-server]').filter({has:p.locator('[data-fix]')}).first();
  L.ok(at+'a tool server with fix buttons is not a link but its name is',await bad.count()===1&&await bad.getAttribute('data-go')===null&&await bad.locator('a.link').count()===1&&!(await lights(p,bad)));
  if(await bad.count()){await bad.click({position:{x:4,y:4}});await L.sleep(500);
   L.ok(at+'a click on it stays on the list',p.url()===B+'/integrations/tools',p.url())}
  // the lists whose rows each open one page: the row is the link, and the name is its one link to that page
  for(const [path,sel] of [['/integrations/tools','[data-tool-server]:not(:has([data-fix]))'],['/integrations/skills/local','#src-skills tr[data-skill]']]){
   await p.goto(B+path);const r=p.locator(sel).first(),total=await p.locator(sel).count(),go=total?await r.getAttribute('data-go'):null;
   const links=go?await r.locator('a[href="'+go+'"]').count():0;
   L.ok(at+path+': every row is a link with one link to its page',total>0&&await p.locator(sel+'[data-go]').count()===total&&links===1,total+' rows, '+links+' links to '+go);
   if(!go)continue;
   L.ok(at+path+': the pointer and hover colour',await r.evaluate(e=>getComputedStyle(e).cursor)==='pointer'&&await lights(p,r));
   // the row's own padding, left of the name
   await r.click({position:{x:4,y:4}});await p.waitForURL(u=>u.pathname!==path,{timeout:5000}).catch(()=>{});
   L.ok(at+path+': a click on the row opens its page',p.url()!==B+path,p.url());
  }
  for(const path of ['/runs','/workflows','/decisions','/projects','/integrations/tools','/integrations/providers','/integrations/providers/claude-max/models','/integrations/skills/local']){
   await p.goto(B+path);
   const all=p.locator('main table tbody tr, main .sr'),total=await all.count(),wrong=[];
   for(let i=0;i<total;i++){const r=all.nth(i);if(!await r.isVisible())continue;
    const go=await r.getAttribute('data-go');if(await lights(p,r)!==!!go)wrong.push(i+(go?' opens '+go+' and does not light':' opens nothing and lights'))}
   L.ok(at+path+': a row lights up only if it opens a page',total>0&&!wrong.length,total+' rows '+wrong.join('; '));
  }
  await ctx.close();}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
