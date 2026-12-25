// PAR-191: tags on cards. A card is made with tags (the project's names offered), they show on its tile at 390 px, the board is filtered by one and that address opens again, the card page adds
// and removes one, the project's settings rename and delete one. Makes its own card and tags. Run: testdb ci/ui/run.sh test t_tags.js. Needs BASE, LOGIN, PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 const ctx=await b.newContext({viewport:{width:1280,height:900}});const p=await ctx.newPage();
 const errors=[];p.on('pageerror',e=>errors.push(e.message));p.on('console',m=>{if(m.type()==='error')errors.push(m.text())});
 await L.login(p);await L.left(p);await p.goto(B+'/board/demo');
 const id=Date.now()%100000,one='One'+id,two='Two'+id,three='Three'+id,title='Tagged card '+id;

 // New card: Enter and a comma each add a tag
 await p.click('#nav-new');await p.waitForSelector('#f-tags');
 await p.fill('#f-title',title);await p.selectOption('#f-project','demo');
 await p.fill('#f-tags',one);await p.press('#f-tags','Enter');
 await p.locator('#f-tags').pressSequentially(two+',');
 L.ok('the dialog keeps both tags as chips and stays open',await p.locator('.tagbox input[name="tag"][type="hidden"]').count()===2&&await p.locator('#dlg-ok').count()===1);
 L.ok('the dialog offers the names of the project',await p.locator(`datalist#tags-demo option[value="UI"]`).count()===1);
 await p.fill('textarea[name="criteria"]','it is tagged');
 await p.click('#dlg-ok');
 await p.waitForTimeout(800);await p.goto(B+'/board/demo');
 const tile=p.locator('.cd',{hasText:title});
 L.ok('the tile shows both words',(await tile.locator('.tags').innerText()).includes(one)&&(await tile.locator('.tags').innerText()).includes(two));
 const key=await tile.getAttribute('data-card');

 // filter by a click, and the address again
 await tile.locator('a.ctag',{hasText:one}).click();await p.waitForURL(/tag=\d+/);
 const url=p.url();
 L.ok('a click filters the board to the tag',await p.locator('.cd').count()===1&&await tile.count()===1,url);
 const q=await ctx.newPage();await q.goto(url);
 L.ok('the address opens the same view again',await q.locator('.cd').count()===1&&await q.locator('#tagrow>a.on',{hasText:one}).count()===1);
 await q.click('#tagrow>a.on');await q.waitForURL(u=>!u.search.includes('tag='));
 L.ok('the chosen tag clears the filter',await q.locator('.cd').count()>1);await q.close();

 // the card page: add one (the live push must not eat what is typed), remove one
 await p.goto(B+'/card/'+key);
 await p.fill('#card-tag-add',three);await p.press('#card-tag-add','Enter');
 await p.waitForSelector(`#card-tags .ctag:has-text("${three}")`);
 L.ok('a tag is added on the card page',true);
 await p.click(`button[aria-label="Remove the tag ${two}"]`);
 await p.waitForSelector(`button[aria-label="Remove the tag ${two}"]`,{state:'detached'});
 L.ok('a tag is removed on the card page, the others stay',await p.locator('#card-tags .ctag').count()===2);

 // a change by another writer shows without a reload, and typed text stays
 const r=await (await b.newContext()).newPage();await L.login(r);await L.left(r);await r.goto(B+'/card/'+key);
 await p.fill('#card-tag-add','half typed');
 await r.fill('#card-tag-add',two);await r.press('#card-tag-add','Enter');
 const live=await p.waitForSelector(`#card-tags .ctag:has-text("${two}")`,{timeout:15000}).then(()=>true,()=>false);
 L.ok('an open card page shows a tag set elsewhere without a reload',live);
 L.ok('and keeps what was being typed',await p.inputValue('#card-tag-add')==='half typed');await r.close();

 // phone: words readable, nothing wider than the screen
 const m=await (await L.phone(b)).newPage();await L.login(m);await L.left(m);await m.goto(B+'/board/demo');
 const mt=m.locator('.cd',{hasText:title}).first();await mt.scrollIntoViewIfNeeded();
 const box=await mt.boundingBox(),tags=await mt.locator('.tags').boundingBox();
 L.ok('at phone width the tags add no more than two lines to the tile',tags.height<=56,`tile ${Math.round(box.height)}px, tags ${Math.round(tags.height)}px`);
 L.ok('and the page does not scroll sideways',await m.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
 await m.screenshot({path:`${L.OUT}/tags-phone.png`});

 // the row stays one line at every width from a tablet up and pushes the board no further down than a board without it
 for(const w of [768,900,1024,1280,1440]){
  await p.setViewportSize({width:w,height:900});await p.goto(B+'/board/demo');await p.waitForTimeout(300);
  const g=await p.evaluate(()=>{const nav=document.querySelector('#tagrow'),top=()=>document.querySelector('#board').getBoundingClientRect().top;
   const h=nav.getBoundingClientRect().height,a=top();nav.hidden=true;const c=top();nav.hidden=false;return {h,pushed:a-c}});
  L.ok(`${w}px: the tag row is one line and does not push the board down`,g.h<40&&g.pushed<=0,`row ${g.h}px, pushed ${g.pushed}px`);
 }
 await p.setViewportSize({width:1280,height:900});

 // the priority stands with the key, above the title and the tags
 await p.goto(B+'/board/demo');
 L.ok('the priority is beside the key',await p.locator('.cd[data-card="DEMO-901"] .top .chip.high').count()===1&&await p.locator('.cd .ch .chip',{hasText:/^High$/}).count()===0);

 // the board's row of tags: the rest is behind "more", opens whole below the row, and stays open when the live board redraws it
 for(const [pg,w] of [[m,390],[p,1280]]){
  await pg.goto(B+'/board/demo');
  const cols=()=>pg.evaluate(()=>document.querySelector('#board').getBoundingClientRect().top);
  const before=await cols();await pg.click('#tagrow .tagmore>summary');
  const cut=await pg.evaluate(()=>[...document.querySelectorAll('#tagrow .ctag, #tagrow summary')].filter(e=>e.getClientRects().length).filter(e=>{const r=e.getBoundingClientRect();return r.left<0||r.right>innerWidth||!e.contains(document.elementFromPoint(r.left+r.width/2,r.top+r.height/2))}).map(e=>e.textContent));
  L.ok(`${w}px: "more" opens, every tag is wholly in view and the board does not move`,await pg.locator('#tagrow .tagmore .ctag:visible').count()>0&&!cut.length&&await cols()===before,cut.join(', '));
  await pg.screenshot({path:`${L.OUT}/tags-more-${w}.png`});
 }
 await p.evaluate(()=>document.querySelector('#tagrow').setAttribute('data-old','1'));
 const s2=await (await b.newContext()).newPage();await L.login(s2);await L.left(s2);await s2.goto(B+'/card/'+key);
 await s2.fill('#card-tag-add','Live'+id);await s2.press('#card-tag-add','Enter');
 const redrawn=await p.waitForSelector('#tagrow:not([data-old])',{timeout:15000}).then(()=>true,()=>false);
 await p.waitForTimeout(200);
 L.ok('"more" stays open when the live board redraws the row',redrawn&&await p.locator('#tagrow .tagmore[open]').count()===1);await s2.context().close();

 // settings: rename, then delete after a question
 await p.goto(B+'/projects/demo/settings');
 const row=n=>p.locator(`#project-tags [data-tag="${n}"]`);
 await row(one).locator('input[name="name"]').fill(one+'x');await row(one).locator('button:has-text("Rename")').click();
 await row(one+'x').waitFor();
 await p.goto(B+'/card/'+key);
 L.ok('a rename changes the word on the card',await p.locator('#card-tags .ctag',{hasText:one+'x'}).count()===1);
 await p.goto(B+'/projects/demo/settings');
 let asked='';p.on('dialog',d=>{asked=d.message();d.accept()});
 await row(one+'x').locator('button:has-text("Delete")').click();
 await row(one+'x').waitFor({state:'detached'});
 L.ok('the delete asks first',asked.includes('Delete the tag '+one+'x'),asked.replace(/\s+/g,' '));
 await p.goto(B+'/card/'+key);
 L.ok('and the card no longer has it',await p.locator('#card-tags .ctag',{hasText:one}).count()===0);
 L.ok('no script error',errors.length===0,errors.join(' | '));
 await ctx.close();await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
