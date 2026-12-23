// PAR-111: an agent's page. The exposure box and its warning show only while "Open web access" is ticked, and only for a subscription sign-in; the model list holds the newest of each family and the
// one held; Settings and Instructions are two tabs, one press each at 1440 and 390 px and from the keyboard; the Agents list marks an accepted exposure. Saves nothing.
// Needs BASE, LOGIN, PASSWORD, BROWSER and the example data of ci/ui/example.sql: testdb ci/ui/run.sh test t_agentsettings.js
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 for(const [width,height] of [[1440,900],[390,844]]){
  const ctx=await b.newContext({viewport:{width,height}});const p=await ctx.newPage();const at=width+' px: ';
  await L.login(p);await L.left(p);
  const box=p.locator('#accept_token_exposure'),warn=p.getByText('A bad page could make it send that sign-in out.');
  const shown=async()=>[await box.isVisible(),await warn.isVisible()].join();
  await p.goto(B+'/agents/researcher/config');
  L.ok(at+'open web ticked: the box and the warning show',await p.isChecked('#open_web')&&await shown()==='true,true');
  await p.uncheck('#open_web');L.ok(at+'unticked: both are gone, without a save',await shown()==='false,false');
  await p.check('#open_web');L.ok(at+'ticked again: both are back',await shown()==='true,true');
  const models=await p.$$eval('#model option',o=>o.map(x=>x.textContent.trim()));
  L.ok(at+'the older model held is listed, marked',models.includes('claude-opus-5-5 (older)')&&models.includes('claude-opus-5-10'),JSON.stringify(models));
  const subs=await p.$$eval('#subagent_model option',o=>o.map(x=>x.value));
  L.ok(at+'the subagent list has no older version',!subs.includes('claude-opus-5-5'),JSON.stringify(subs));
  await p.goto(B+'/agents/tester/config');await p.check('#open_web');
  L.ok(at+'a key the broker holds: no box with open web on',await box.count()===0&&await warn.count()===0);
  const on=async()=>(await p.locator('#agent-tabs [aria-current="page"]').textContent()).trim();
  L.ok(at+'the page opens on Settings',await on()==='Settings');
  await Promise.all([p.waitForURL('**/instructions'),p.click('#agent-tabs >> text=Instructions')]);
  L.ok(at+'one press: Instructions',await on()==='Instructions'&&await p.locator('#instructions-form, textarea').count()>0);
  await Promise.all([p.waitForURL('**/config'),p.click('#agent-tabs >> text=Settings')]);
  L.ok(at+'one press: back to Settings',await on()==='Settings');
  await p.focus('#agent-tabs a[href$="/config"]');await p.keyboard.press('Tab');
  await Promise.all([p.waitForURL('**/instructions'),p.keyboard.press('Enter')]);
  L.ok(at+'keyboard: Tab and Enter open Instructions',await on()==='Instructions');
  await p.goto(B+'/agents');
  const marked=await p.$$eval('tr:has([data-exposed]) a.fw-semibold',a=>a.map(x=>x.textContent.trim()));
  L.ok(at+'the list marks the researcher and nobody else',marked.join()==='researcher'&&await p.locator('[data-exposed]').isVisible(),JSON.stringify(marked));
  await ctx.close();}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
