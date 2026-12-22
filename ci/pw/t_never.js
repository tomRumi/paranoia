// The never list in the GUI (fn-never): Settings (Limits) shows it and adds and removes a host by REAL clicks; the project's Websites tab shows the same list read-only with a link to Settings.
// The list starts as ["never-seed.test"] (ci/features/environments/never.sh seeds it from a never-hosts file, as a deploy does). Needs BASE, LOGIN (an owner), PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 for(const [w,h] of [[1440,900],[375,812]]){
  const ctx=await b.newContext({viewport:{width:w,height:h}});const p=await ctx.newPage();
  await L.login(p);await L.left(p);
  const host=`never-added-${w}.test`,row=h2=>p.locator(`#never-list [data-never="${h2}"]`);
  await p.goto(B+'/settings/limits');
  L.ok(`${w}px: Settings shows the never list with the seeded host`,await p.locator('#never-list').count()===1&&await row('never-seed.test').count()===1);
  L.ok(`${w}px: one line says the server's file comes back at each deploy`,/never-hosts file are put back at each deploy/.test(await p.locator('#never-list').innerText()));
  await p.fill('#never-host',host);
  await p.click('#never-add');   // a real click at the button's centre
  await p.waitForSelector(`#never-list [data-never="${host}"]`);
  L.ok(`${w}px: the host added by a real click is on the list after the page reloads`,await row(host).count()===1&&await row('never-seed.test').count()===1);
  await p.fill('#never-host','bad host');await p.click('#never-add');
  await p.waitForSelector('#refusal');
  L.ok(`${w}px: a host that is not a host name is refused in words`,/not a host name/.test(await p.locator('#refusal').innerText())&&await row('bad host').count()===0);
  L.ok(`${w}px: the page does not scroll sideways`,await p.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
  await p.goto(B+'/projects/demo/websites');
  const env=p.locator('#env-never');
  L.ok(`${w}px: the Websites tab shows both hosts`,await env.locator(`[data-never="${host}"]`).count()===1&&await env.locator('[data-never="never-seed.test"]').count()===1);
  L.ok(`${w}px: it is read-only there (no input, no button) and links to Settings`,await env.locator('input,button,textarea').count()===0&&await env.locator('a[href="/settings/limits#never-list"]').count()===1);
  await env.locator('a').click();await p.waitForURL('**/settings/limits#never-list');
  L.ok(`${w}px: the link lands on the list`,await p.locator('#never-list').isVisible());
  await row(host).locator('button').click();   // remove it again, by a real click
  await p.waitForFunction(h2=>!document.querySelector(`#never-list [data-never="${h2}"]`),host);
  L.ok(`${w}px: Remove took the host off the list`,await row(host).count()===0&&await row('never-seed.test').count()===1);
  await ctx.close()}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
