// Proof 0i, the browser half (ci/harness-proof/P0i-live-guard.sh): against a stand-in that sits on a LIVE port (it records every request and answers 200), a page may read, may write a work route
// (a card move), and may NOT write a config route (an agent's Config). The stand-in is never the owner's instance. Environment: BASE (the stand-in), BROWSER.
const L=require('./lib.js');
(async()=>{const b=await L.launch();const p=await (await b.newContext()).newPage();
await p.goto(L.B+'/');
const r=await p.evaluate(async()=>{const o={};for(const [k,u] of [['config','/agents/architect/config'],['work','/cards/CHK-1/move']]){try{o[k]=(await fetch(u,{method:'POST',body:'x=1'})).status}catch(e){o[k]='blocked'}}return o});
const seen=await p.evaluate(()=>fetch('/_seen').then(x=>x.text()));
L.ok('the browser reads the live port',seen.includes('GET /'));
L.ok('a browser write to a work route (a card move) goes through',r.work===200&&seen.includes('POST /cards/CHK-1/move'),JSON.stringify(r));
L.ok('a browser write to a config route (/agents/architect/config) is refused and never reaches the live port',r.config==='blocked'&&!seen.includes('POST /agents/architect/config'),JSON.stringify(r));
await L.done(b)})();
