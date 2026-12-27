// The shared list (web/core/templates/table.html) on Decisions and the Inbox, and the logo in the header: screenshots at 1440 and 375 px into OUT as tables-<page>-<width>.png,
// a click on a header sorts (and stays sorted after a reload), a header dragged onto another moves its column with its cells (and stays after a reload), at 375 px rows stack as
// label: value with the header row hidden, the wordmark is top right at 28-32 px and the icon is the favicon. Needs BASE, LOGIN, PASSWORD, BROWSER; at least 3 decided Decisions and 3 Inbox items.
const L=require('./lib.js');const B=L.B;
const heads=p=>p.$$eval('table[data-table] thead th',e=>e.map(x=>x.dataset.col));
const firstRow=p=>p.$$eval('table[data-table] tbody tr:not(.e):first-child td',e=>e.map(x=>x.dataset.col));
const col=(p,k)=>p.$$eval(`table[data-table] tbody td[data-col="${k}"]`,e=>e.map(x=>x.dataset.v||x.textContent.trim()));
const sorted=(a,dir)=>{const s=[...a].sort((x,y)=>x.localeCompare(y,undefined,{numeric:true,sensitivity:'base'}));if(dir<0)s.reverse();return JSON.stringify(s)===JSON.stringify(a)};
(async()=>{const b=await L.launch();
 // desktop
 {const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
  await L.login(p);await L.left(p);
  await p.goto(B+'/decisions');await p.screenshot({path:`${L.OUT}/tables-decisions-open-1440.png`});
  L.ok('1440: Waiting for you is a table with a header row',(await p.locator('#dec-all table[data-table="decisions"] thead th').count())>=6);
  await p.goto(B+'/decisions?f=decided');await p.screenshot({path:`${L.OUT}/tables-decisions-decided-1440.png`});
  const n=await p.locator('tr[data-dec]').count();L.ok('1440: Decided lists the seeded rows',n>=3,`${n} rows`);
  // the logo: top right of the header, 28-32 px tall, loaded; the favicon is the icon
  const ph=await p.locator('#ph').boundingBox(),lg=await p.locator('#logo').boundingBox();
  const loaded=await p.$eval('#logo',i=>i.complete&&i.naturalWidth>0);
  L.ok('the wordmark is loaded, 28-32 px tall, at the right end of the header',loaded&&lg.height>=28&&lg.height<=32&&ph.x+ph.width-(lg.x+lg.width)<=24&&lg.y>=ph.y&&lg.y+lg.height<=ph.y+ph.height,JSON.stringify({lg,ph}));
  L.ok('the favicon is the icon',(await p.$eval('link[rel="icon"]',l=>l.getAttribute('href')))==='/static/paranoia-icon.svg'&&(await p.request.get(B+'/static/paranoia-icon.svg')).ok());
  await p.screenshot({path:`${L.OUT}/tables-header-1440.png`,clip:{x:ph.x,y:ph.y,width:ph.width,height:ph.height}});
  // sort: a click sorts ascending, a second descending; the choice survives a reload
  await p.click('th[data-col="decision"]');let t=await col(p,'decision');
  L.ok('a click on Decision sorts the rows ascending',sorted(t,1)&&(await p.getAttribute('th[data-col="decision"]','aria-sort'))==='ascending',t.join(' | '));
  await p.click('th[data-col="when"]');await p.click('th[data-col="when"]');t=await col(p,'when');
  L.ok('two clicks on When sort it descending',sorted(t,-1)&&(await p.getAttribute('th[data-col="when"]','aria-sort'))==='descending',t.join(' | '));
  await p.screenshot({path:`${L.OUT}/tables-decisions-sorted-1440.png`});
  await p.reload();t=await col(p,'when');
  L.ok('the last sort is kept after a reload (this browser)',sorted(t,-1)&&(await p.getAttribute('th[data-col="when"]','aria-sort'))==='descending');
  // drag: When dropped on Decision moves When first, the cells follow, and the order stays after a reload
  const before=await heads(p);await p.dragAndDrop('th[data-col="when"]','th[data-col="decision"]');await L.sleep(300);
  const after=await heads(p),cells=await firstRow(p);
  L.ok('dragging the When header onto Decision moves the column',after[0]==='when'&&after.length===before.length&&JSON.stringify(cells)===JSON.stringify(after),`${before} -> ${after}; row ${cells}`);
  await p.screenshot({path:`${L.OUT}/tables-decisions-dragged-1440.png`});
  await p.reload();L.ok('the column order is kept after a reload',JSON.stringify(await heads(p))===JSON.stringify(after)&&JSON.stringify(await firstRow(p))===JSON.stringify(after));
  // the Inbox: the same table; a click on a row opens the item
  await p.goto(B+'/inbox');await p.screenshot({path:`${L.OUT}/tables-inbox-1440.png`});
  const items=await p.locator('#inbox-list tr.ili[data-item]:not([data-item^="call-"])').count();
  L.ok('1440: the Inbox is a table with a header row and the items',(await p.locator('#inbox-list table[data-table="inbox"] thead th').count())===3&&items>=3,`${items} items`);
  await p.click('#inbox-list tr.ili:not([data-item^="call-"]) >> nth=0 >> td[data-col="when"]') // a waiting call's line leads to its session, not to an item
  await p.waitForURL('**/inbox/*');
  L.ok('a click anywhere on a row opens the item',/\/inbox\/\d+/.test(p.url()),p.url());
  await p.screenshot({path:`${L.OUT}/tables-inbox-item-1440.png`});
  await ctx.close()}
 // phone
 {const ctx=await L.phone(b);const p=await ctx.newPage();
  await L.login(p);await L.left(p);
  for(const [pg,url] of [['decisions-decided','/decisions?f=decided'],['inbox','/inbox']]){
   await p.goto(B+url);await p.screenshot({path:`${L.OUT}/tables-${pg}-375.png`,fullPage:true});
   const s=await p.$eval('table[data-table] tbody tr:not(.e) td',td=>({head:getComputedStyle(td.closest('table').tHead).display,disp:getComputedStyle(td).display,before:getComputedStyle(td,'::before').content,label:td.dataset.label}));
   L.ok(`375: ${pg} rows stack as label: value, no header row`,s.head==='none'&&s.disp==='block'&&s.before.includes(s.label+': '),JSON.stringify(s));
   L.ok(`375: ${pg} has no sideways scroll`,await p.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth+1));
  }
  await ctx.close()}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
