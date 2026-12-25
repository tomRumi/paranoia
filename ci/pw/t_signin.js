// PAR-196: Claude is signed in inside Paranoia. Adds a provider by sign-in (a wrong code, then the good one), changes its key the same way, cancels once, and starts again from a sign-in the app has forgotten; at 1440 and 390 px, with a
// picture of each step in OUT. The sign-in container is the stand-in of ci/fake/podman-signin.sh. Run: testdb ci/ui/run.sh test t_signin.js. Needs BASE, LOGIN, PASSWORD, BROWSER, OUT.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 for(const [width,height] of [[1440,900],[390,844]]){
  const ctx=await b.newContext({viewport:{width,height}});const p=await ctx.newPage();
  const errors=[];p.on('pageerror',e=>errors.push(e.message));p.on('console',m=>{if(m.type()==='error')errors.push(m.text())});
  const shot=async n=>{for(const s of ['light','dark']){await p.emulateMedia({colorScheme:s});await p.waitForTimeout(400);await p.screenshot({path:`${L.OUT}/signin-${n}-${width}-${s}.png`,fullPage:true})}await p.emulateMedia({colorScheme:'light'})};
  const wide=async n=>L.ok(`${width} ${n}: no sideways scroll`,await p.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
  await L.login(p);await L.left(p);

  await p.goto(B+'/integrations/providers/new?module=claude');
  const name='signin-'+width+'-'+Date.now()%100000;
  await p.fill('input[name="name"]',name);await shot('add');await wide('add');
  await p.click('#prov-signin');await p.waitForSelector('#signin-code');
  const link=p.locator('#signin-link');
  L.ok(`${width}: the link is Claude's and opens in a new tab`,(await link.getAttribute('href')).startsWith('https://claude.com/')&&await link.getAttribute('target')==='_blank');
  await shot('link');await wide('link');
  // the page asks for news every 2 s: what is typed stays
  await p.fill('#signin-code','wrong#code');await p.waitForTimeout(4500);
  L.ok(`${width}: the field keeps what is typed`,await p.inputValue('#signin-code')==='wrong#code');
  await p.click('#signin-send');
  await p.waitForSelector('#signin-note',{timeout:20000});await p.waitForSelector('#signin-code');
  await shot('refused');await wide('refused');
  await p.fill('#signin-code','good#code');await p.click('#signin-send');
  await p.waitForURL(/\/integrations\/providers\/.*done=signedin/,{timeout:30000});
  L.ok(`${width}: the provider says Claude answered`,(await p.innerText('body')).includes('Claude answered with this token.'));
  await shot('done');await wide('done');

  await p.goto(B+`/integrations/providers/${name}/key`);await shot('key');await wide('key');
  await p.click('#prov-signin');await p.waitForSelector('#signin-cancel');
  await p.click('#signin-cancel');await p.waitForSelector('#signin-again');
  L.ok(`${width}: cancel says so`,(await p.innerText('body')).includes('You cancelled it.'));
  await shot('cancelled');await wide('cancelled');
  // as after a restart: the app knows nothing of this sign-in, and the page still has the button
  await p.goto(p.url().replace(/signin\/[0-9a-f]{24}/,'signin/'+'0'.repeat(24)));
  L.ok(`${width}: a forgotten sign-in says so`,(await p.innerText('body')).includes('no longer open'));
  await shot('forgotten');await wide('forgotten');
  await p.click('#signin-again');await p.waitForSelector('#signin-code');
  await p.click('#signin-cancel');await p.waitForSelector('#signin-again');
  L.ok(`${width}: no error in the console`,!errors.length,errors.join(' | '));
  await ctx.close();
 }
 await L.done(b);
})();
