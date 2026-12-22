// Screenshots of the approved mockup's routes (ci/mockup/index.html) at 1440 and 375, plus the rendered HTML of #view. The reference for M1.3.
// The routes are found in the mockup's own sample data (first project with a card waiting at a gate, its inbox item), so this file names no project.
const L=require('./lib.js');const fs=require('fs');
(async()=>{const b=await L.launch();
const p0=await b.newPage({viewport:{width:1440,height:900}});await p0.goto('file:///m/index.html');
const pick=await p0.evaluate(()=>{const c=CARDS.find(c=>c.waiting&&(c.gate||{})[c.stage]==='waiting')||CARDS[0];const i=INBOX.find(i=>i.card===c.id)||INBOX[0];return{project:c.project,card:c.id,item:i.id}});
await p0.close();
const routes=[['board','board/'+pick.project],['card','card/'+pick.card],['inbox','inbox/'+pick.item]];
for(const w of [1440,375]){const p=await b.newPage({viewport:{width:w,height:w===1440?900:812}});
 for(const [name,route] of routes){await p.goto('file:///m/index.html#/'+route);await p.waitForTimeout(500);
  await p.screenshot({path:`${L.OUT}/mock-${name}-${w}.png`});
  if(w===1440)fs.writeFileSync(`${L.OUT}/mock-${name}.html`,await p.evaluate(()=>'<!--side-->'+document.getElementById('side').outerHTML+'\n<!--ph-->'+document.getElementById('ph').outerHTML+'\n<!--view-->'+document.getElementById('view').outerHTML+'\n<!--bn-->'+document.getElementById('bn').outerHTML));
  L.ok(`mockup ${name} at ${w}`,true)}
 await p.close()}
await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
