// The page settles after load (review item 1, 6). The owner's real Chrome froze on the board: a MutationObserver callback rewrote text it was observing, which is itself
// a mutation, so it called itself for ever. This check loads the board and then requires, on the page itself:
//   1. the main thread answers (a frozen page never answers a script round trip), and
//   2. no DOM mutation happens in a quiet window (an endless rewrite loop makes mutations without end, even where the browser keeps answering).
// SCRIPT=old serves ci/pw/fixtures/app-freezing-3c1efb5-parent.js in place of the app's script: the check must FAIL on it in at least one browser (ci/features/cards/board.sh asks).
// Environment: BASE LOGIN PASSWORD BROWSER SCRIPT(new|old). Exit 0 = settled, 1 = it did not.
const L=require('./lib.js');const fs=require('fs');
const alive=(p,ms)=>Promise.race([p.evaluate(()=>1).then(()=>true,()=>false),L.sleep(ms).then(()=>false)]);
const quiet=(p,ms)=>Promise.race([p.evaluate(w=>new Promise(res=>{let c=0,kinds={};const first=[];const mo=new MutationObserver(m=>{c+=m.length;m.forEach(x=>{kinds[x.type]=(kinds[x.type]||0)+1;if(first.length<3)first.push(x.type+' '+(x.target.id?'#'+x.target.id:(x.target.nodeName||'')+'.'+(x.target.className||''))+(x.attributeName?' '+x.attributeName+'='+(x.target.getAttribute&&x.target.getAttribute(x.attributeName)):''))})});
  mo.observe(document,{subtree:true,childList:true,attributes:true,characterData:true});setTimeout(()=>{mo.disconnect();res({c,kinds,first})},w)}),ms),L.sleep(ms+6000).then(()=>null)]);
(async()=>{const b=await L.launch();const old=process.env.SCRIPT==='old';
 console.log(`SCRIPT ${old?'OLD (the script that froze the owner\'s Chrome)':'current'}`);
 let bad=0;const res=(n,v,x)=>{L.ok(n,v,x);if(!v)bad++};
 for(const [w,h] of [[1440,900],[375,812]]){
  const ctx=await b.newContext({viewport:{width:w,height:h}});const p=await ctx.newPage();
  await L.login(p);await L.left(p);
  if(old){const src=fs.readFileSync('/t/fixtures/app-freezing-3c1efb5-parent.js','utf8');await p.route('**/static/app.js',r=>r.fulfill({status:200,contentType:'application/javascript',body:src}))}
  const t0=Date.now();let nav=true;await p.goto(L.B+'/board/demo',{waitUntil:'domcontentloaded',timeout:15000}).catch(()=>{nav=false});
  res(`${w}px: the board loads`,nav,`${Date.now()-t0} ms`);
  await L.sleep(1500); // the script has had its time to start and to settle
  const a1=await alive(p,5000);res(`${w}px: the page answers a script round trip after load`,a1,a1?'':'main thread blocked: the page is frozen');
  if(a1){const q=await quiet(p,2000);res(`${w}px: no DOM mutation in a quiet 2 s window after load`,q!==null&&q.c===0,q===null?'the page stopped answering during the window':`${q.c} mutations ${JSON.stringify(q.kinds)} first: ${q.first.join(' | ')}`)}
  // the same after the page reacts to the world: a resize and a scroll of the board
  if(a1){await p.setViewportSize({width:w===1440?1100:340,height:h}).catch(()=>{});await L.sleep(2000); // the page may react once to the new size (the scroll cue); it must not keep reacting
   let q=null,n=0,seen=0;do{q=await quiet(p,1000);n++;if(q)seen+=q.c}while(q&&q.c>0&&n<6); // the page may react to the new size once (browsers deliver the resize late); a loop never reaches a quiet second
   res(`${w}px: the page reaches a quiet second after a resize (and does not mutate for ever)`,q!==null&&q.c===0,q===null?'frozen':`${seen} mutations over ${n} s before it went quiet`)}
  if(!a1)break; // a frozen page cannot be asked anything more, and the browser may not close
 }
 console.log(bad?`SETTLE FAILED in ${L.NAME}`:`SETTLE OK in ${L.NAME}`);
 await Promise.race([b.close(),L.sleep(3000)]);process.exit(bad?1:0)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(2)});
