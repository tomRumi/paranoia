// R3-4 of acceptance run 3: at 375 px the control of a tile that waits for the owner (Decide / Answer) must be on screen without sideways scrolling, in the Blocked column and in a stage column
// (Waiting). ci/features/environments/envui.sh makes one Blocked card with a decision and one Build card that waits_owner with a question. Needs BASE, LOGIN, PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 const ctx=await L.phone(b);const p=await ctx.newPage();
 await L.login(p);await p.goto(B+'/board/demo');await p.waitForSelector('.bcol[data-col="blocked"] .cd');
 for(const [col,what] of [['blocked','Blocked tile'],['build','Waiting tile']]){
  const a=p.locator(`.bcol[data-col="${col}"] .cd a.decide`).first();
  L.ok(`375: the ${what} has a Decide/Answer control`,await a.count()===1,await a.textContent().catch(()=>'none'));
  await a.scrollIntoViewIfNeeded();
  const r=await a.boundingBox();
  L.ok(`375: the ${what} control lies within 0..375 px horizontally`,!!r&&r.x>=0&&r.x+r.width<=375,JSON.stringify(r));
  await p.screenshot({path:`${L.OUT}/phoneboard-${col}-375.png`});
 }
 const w=await p.evaluate(()=>({doc:document.documentElement.scrollWidth,board:document.getElementById('board').scrollWidth,boardC:document.getElementById('board').clientWidth}));
 L.ok('375: the page has no horizontal scroll, and neither has the board',w.doc<=375&&w.board<=w.boardC,JSON.stringify(w));
 // R4-3 of run 4: with cards only in Blocked (the other columns emptied here, the CSS reads the page as it is), the Decide button is in the FIRST screen, no scrolling. The empty columns above it
 // are a header each, so the owner is not made to scroll past five empty columns to the one thing to click.
 await p.goto(B+'/board/demo');await p.waitForSelector('.bcol[data-col="blocked"] .cd');
 await p.evaluate(()=>document.querySelectorAll('.bcol:not([data-col="blocked"]) .cd').forEach(e=>e.remove()));
 await p.evaluate(()=>window.scrollTo(0,0));
 const d=await p.locator('.bcol[data-col="blocked"] .cd a.decide').first().boundingBox();
 await p.screenshot({path:`${L.OUT}/phoneboard-blocked-first-screen-375.png`});
 L.ok('375x812: with cards only in Blocked its Decide button is inside the first screen',!!d&&d.y>=0&&d.y+d.height<=812,JSON.stringify(d));
 await ctx.close();await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
