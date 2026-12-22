// The environment tabs (design v3 M4 §4; slice 4 split the form over Container, Websites and Secrets) in a real browser: together they show the five parts a run gets (image, harness, skills, credentials, tool servers) with network and
// limits, each section links to where its choices are registered, every slot the workflow asks for is a select (no slot name is typed), and one Save makes one new version
// that the page then shows. PROJECT (default demo) is the project; its environment gets one version. Needs BASE, LOGIN (an owner), PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;const P=process.env.PROJECT||'demo';
(async()=>{const b=await L.launch();
 for(const [w,h] of [[1440,900],[375,812]]){
  const ctx=await b.newContext({viewport:{width:w,height:h}});const p=await ctx.newPage();
  await L.login(p);await L.left(p);
  const where={'env-image':'container','env-tools':'container','env-skills':'container','env-harness':'container','env-limits':'container','env-network':'websites','env-secrets':'secrets'};
  const have=[];
  for(const [id,tab] of Object.entries(where)){await p.goto(B+`/projects/${P}/${tab}`);have.push(await p.locator('#'+id).count())}
  L.ok(`${w}px: every section is on its tab`,have.every(n=>n===1),Object.keys(where).filter((_,i)=>have[i]!==1).join(','));
  await p.goto(B+`/projects/${P}/container`);
  L.ok(`${w}px: the page says what an environment is, in the GUI's words`,/an image.*a harness.*skills.*credentials.*tool servers/s.test(await p.locator('#env-model').innerText()));
  const links=await p.locator('#env-tools-link,#env-skills-link,#env-credentials-link,#env-image-link').evaluateAll(es=>es.map(e=>e.getAttribute('href')));
  L.ok(`${w}px: the sections link to where their choices are registered`,['/integrations/tools','/integrations/skills',`/projects/${P}/environment/image`].every(x=>links.includes(x)),links.join(' '));
  L.ok(`${w}px: no slot name is typed: each asked slot is a select, except the target, which the Targets tab answers`,await p.locator('#env-slots input[type=text]').count()===0&&await p.locator('#env-slots [data-slot]:not([data-slot="target"])').count()===await p.locator('#env-slots select').count()&&await p.locator('#env-targets-link').count()<=1);
  L.ok(`${w}px: the page does not scroll sideways`,await p.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
  const before=Number((await p.locator('h1 [data-env-version]').innerText()).match(/version (\d+)/)[1]);
  for(const s of await p.locator('#env-slots select').all()) await s.selectOption({label:'None: this project has none'});   // a real pick, as a person does
  const note=`t_envform ${w}`;await p.fill('#note',note);
  await p.locator('#save').scrollIntoViewIfNeeded();
  await Promise.all([p.waitForURL(/\/container\?saved=\d+/),p.click('#save')]);   // a real click at the button's centre
  const after=Number((await p.locator('h1 [data-env-version]').innerText()).match(/version (\d+)/)[1]);
  L.ok(`${w}px: one Save made one new version`,after===before+1,`${before} -> ${after}`);
  const nones=await p.locator('#env-slots select').evaluateAll(es=>es.map(e=>e.value));
  L.ok(`${w}px: the page shows what was saved`,await p.inputValue('#note')===note&&nones.every(v=>v==='(none)'),nones.join(','));
  await p.goto(B+`/projects/${P}/settings`);
  L.ok(`${w}px: project Settings has no slot form; it links to the Container tab`,await p.locator(`form[action="/projects/${P}/mcp/slot"]`).count()===0&&await p.locator(`a[href="/projects/${P}/container#env-slots"]`).count()===1);
  await ctx.close()}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
