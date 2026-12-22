// fn-ui1 bug 1 (and fn-ui2 R6-11, the card view): the main pane scrolls. At a short window every long page overflows; a wheel over the main pane must move something inside the panel (the pane itself or the page's own scroll box),
// at desktop and phone width. Needs BASE, LOGIN, PASSWORD, BROWSER. Pages: Setup, project settings, Health, Decisions > Decided (6 seeded rows by ci/features/agents/model-and-scroll.sh).
const L=require('./lib.js');const B=L.B;
const routes=['/setup','/projects/demo/settings','/health','/decisions?f=decided'];
(async()=>{const b=await L.launch();
 for(const [w,h] of [[1440,420],[375,520]]){
  const ctx=await b.newContext({viewport:{width:w,height:h}});const p=await ctx.newPage();
  await L.login(p);await L.left(p);
  for(const r of routes){
   await p.goto(B+r);
   const over=await p.evaluate(()=>{const v=document.querySelector('#view');return [v,...v.querySelectorAll('.scroll')].some(e=>e.scrollHeight>e.clientHeight+20)||v.lastElementChild.getBoundingClientRect().bottom>v.getBoundingClientRect().bottom+20});
   const vb=await p.locator('#view').boundingBox();
   await p.mouse.move(vb.x+vb.width/2,vb.y+vb.height/2);await p.mouse.wheel(0,2000);await L.sleep(300);
   const moved=await p.evaluate(()=>{const v=document.querySelector('#view');const r=v.getBoundingClientRect();let e=document.elementFromPoint(r.x+r.width/2,r.y+r.height/2),m=0;for(;e&&e!==document.documentElement;e=e.parentElement)m=Math.max(m,e.scrollTop);return m});
   L.ok(`${w}px ${r}: the page is longer than the window (the check means something)`,over);
   L.ok(`${w}px ${r}: the main pane scrolls under the wheel`,moved>0,'scrollTop '+moved)}
  // fn-ui2 R6-11: the card view scrolls in its own box (#card-scroll); the outer pane must hold no blank space past it (the hidden file input sat at the comment box, far below the visible page).
  await p.goto(B+'/board/demo');const href=await p.locator('a[href^="/card/"]').first().getAttribute('href');await p.goto(B+href);await p.waitForSelector('#card-comp');
  const extra=await p.evaluate(()=>{const v=document.querySelector('#view');return v.scrollHeight-v.clientHeight});
  L.ok(`${w}px ${href}: the card view has no blank space beyond the window (outer pane scrolls at most 20 px)`,extra<=20,'extra '+extra+' px');
  await ctx.close()}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
