// Read-only look at a deployed instance (the owner's): sign in, the board, a card page, the Inbox and the project menu load, with no console error, no CSP violation and no
// horizontal overflow at 1440 and 375. It creates, moves and approves nothing (review R11). Environment: BASE LOGIN PASSWORD BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();const errs=[];
 for(const [w,h] of [[1440,900],[375,812]]){
  const ctx=await b.newContext({viewport:{width:w,height:h}});const p=await ctx.newPage();
  p.on('console',m=>{if(m.type()==='error')errs.push(m.text()+' @ '+m.location().url)});p.on('pageerror',e=>errs.push(e.message));
  await L.login(p);await L.left(p);
  L.ok(`${w}px: signed in, the project board is there`,(await p.locator('#board').count())===1,p.url());
  L.ok(`${w}px: no horizontal overflow on the board`,await p.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
  await p.screenshot({path:`${L.OUT}/app-board-${L.NAME}-${w}.png`});
  const card=await p.$eval('.cd a.ti',a=>a.getAttribute('href')).catch(()=>null);
  if(card){await p.goto(B+card);L.ok(`${w}px: a card page loads`,(await p.locator('#card-body').count())===1,card);await p.screenshot({path:`${L.OUT}/app-card-${L.NAME}-${w}.png`})}
  await p.goto(B+'/inbox');L.ok(`${w}px: the Inbox loads`,(await p.locator('#inbox-list').count())===1);await p.screenshot({path:`${L.OUT}/app-inbox-${L.NAME}-${w}.png`});
  await ctx.close()}
 const unexpected=errs.filter(e=>!/ERR_INCOMPLETE_CHUNKED|ERR_CONNECTION|htmx:sse:error|NetworkError when attempting to fetch|Error in input stream|Load failed/.test(e)); // a stream cut by a page change is logged by Firefox and WebKit
 L.ok('no console errors or CSP violations',unexpected.length===0,unexpected.join(' | ').slice(0,400));
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
