// fn-r5b: the owner's answer to an agent's question on a Blocked card is recorded and the card stays Blocked until Re-run (wake on answer is not in this release). The tile says so, next to the
// Re-run control, in plain words. ci/features/environments/envui.sh makes the Blocked card's question an answered choice Decision first. Needs BASE, LOGIN, PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 const ctx=await b.newContext({viewport:{width:1280,height:900}});const p=await ctx.newPage();
 await L.login(p);await p.goto(B+'/board/demo');await p.waitForSelector('.bcol[data-col="blocked"] .cd');
 const t=p.locator('.bcol[data-col="blocked"] .cd').first();
 const txt=(await t.innerText()).replace(/\s+/g,' ');
 L.ok('the Blocked tile whose question was answered says the answer is recorded',txt.includes('Answer recorded — press Re-run to continue'),txt);
 const rr=t.locator('button.rerun');
 L.ok('and its Re-run control is visible in the same tile',await rr.count()===1&&await rr.isVisible());
 await p.screenshot({path:`${L.OUT}/answered-blocked-tile.png`});
 await ctx.close();await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
