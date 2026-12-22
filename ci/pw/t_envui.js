// The Secrets tab's "Secrets given to a run" (D1 of acceptance run base1): one readable row per secret, the checkbox takes a REAL mouse click (no script click), and the list holds only
// the secrets this project may give a run (its own and shared ones; the rule is the broker's). The secrets are made by ci/features/environments/envui.sh. Needs BASE, LOGIN, PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 for(const [w,h] of [[1440,900],[375,812]]){
  const ctx=await b.newContext({viewport:{width:w,height:h}});const p=await ctx.newPage();
  await L.login(p);await L.left(p);
  await p.goto(B+'/projects/demo/secrets');
  const own=p.locator('[data-secret="envui-own"]'),shared=p.locator('[data-secret="envui-shared"]');
  L.ok(`${w}px: the project's own secret and the shared one are listed`,await own.count()===1&&await shared.count()===1);
  L.ok(`${w}px: another project's secret and a connector-only one are not`,await p.locator('[data-secret="envui-other"]').count()===0&&await p.locator('[data-secret="envui-conn"]').count()===0);
  const box=own.locator('input[type=checkbox]').first(),name=own.locator('[data-secret-name]'),file=own.locator('input[type=text]');
  await box.scrollIntoViewIfNeeded();
  const bb=await box.boundingBox(),nb=await name.boundingBox(),fb=await file.boundingBox();
  L.ok(`${w}px: the checkbox has a size and the name is on one line, readable`,bb.width>=8&&nb.height<=24,JSON.stringify({bb,nb}));
  L.ok(`${w}px: the file-name input does not cover the checkbox or the name`,(fb.x>=bb.x+bb.width||fb.y>=bb.y+bb.height)&&(fb.x>=nb.x+nb.width||fb.y>=nb.y+nb.height),JSON.stringify({bb,nb,fb}));
  await box.click();   // a real click at the box's centre, as a person does
  L.ok(`${w}px: the real click ticked the checkbox`,await box.isChecked());
  await ctx.close()}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
