// Every overlay of the app against the approved mockup, in the same browser: the same elements, the same computed styles. Review item 8 (the new card modal had no padding).
// The mockup is /m/index.html (ci/mockup). Each pair is opened the way a person opens it; the style values are read from the browser, not from the CSS files.
// Sizes, and the muted and brand colours, are the design tokens (web/README.md), not the mockup's: for those the app is held to the token value below, for all else to the mockup.
// Screenshots of both go to the output folder for a person to look at (modal-<name>-app|mock-<browser>.png).
const L=require('./lib.js');const B=L.B;
const PROPS=['display','flexDirection','width','maxWidth','maxHeight','paddingTop','paddingRight','paddingBottom','paddingLeft','marginTop','marginBottom','gap','rowGap','columnGap','borderTopWidth','borderBottomWidth','borderTopColor','borderRadius','backgroundColor','boxShadow','fontSize','fontWeight','lineHeight','color','justifyContent','alignItems','overflowY'];
const TEXT={fontSize:'16px',lineHeight:'22px'},SIDES={paddingRight:'12px',paddingLeft:'12px'},MUTED='rgb(90, 89, 100)';
const BTN={...TEXT,...SIDES,gap:'8px',rowGap:'8px',columnGap:'8px'};
const TOKEN={'the dialog box':TEXT,'its title':{paddingTop:'12px'},'its body':TEXT,'its footer':TEXT,
 'a label':{fontSize:'14px',lineHeight:'19.25px',color:MUTED,borderTopColor:MUTED},
 'a text input':{...TEXT,...SIDES,borderTopColor:'rgb(0, 102, 206)'},'the notes box':{...TEXT,...SIDES,lineHeight:'24px'},'a select':{...TEXT,paddingLeft:'12px'},
 'the primary button':BTN,'the Cancel button':BTN,'the menu':TEXT,'a menu row':TEXT};
const read=(p,sel)=>p.evaluate(([sel,props])=>{const e=document.querySelector(sel);if(!e)return null;const c=getComputedStyle(e);const o={};props.forEach(k=>o[k]=c[k]);const r=e.getBoundingClientRect();o.__w=Math.round(r.width);o.__h=Math.round(r.height);return o},[sel,PROPS]);
(async()=>{const b=await L.launch();
 for(const [w,h] of [[1440,900],[375,812]]){
  const ctx=await b.newContext({viewport:{width:w,height:h}});const app=await ctx.newPage();await L.login(app);await L.left(app);await app.goto(L.B+'/board/demo'); // the board of the project, not the setup list the owner lands on while setup is incomplete
  const mock=await ctx.newPage();await mock.goto('file:///m/index.html#/board/'+await mock.evaluate(()=>Object.keys(PROJECTS)[0]).catch(()=>''));
  // an unlisted mockup route is fine: the board of its first project
  await mock.goto('file:///m/index.html');const first=await mock.evaluate(()=>Object.keys(PROJECTS)[0]);await mock.goto('file:///m/index.html#/board/'+first);await mock.waitForTimeout(400);
  // 1 New card
  // the C key opens it on both (at 375 the sidebar is a sheet, off screen)
  await app.keyboard.press('c');await app.waitForSelector('#dlgf');await mock.locator('body').click({position:{x:5,y:5}});await mock.keyboard.press('c');await mock.waitForSelector('#dlgf');
  await app.screenshot({path:`${L.OUT}/modal-newcard-app-${L.NAME}-${w}.png`});await mock.screenshot({path:`${L.OUT}/modal-newcard-mock-${L.NAME}-${w}.png`});
  const pairs=[['the dialog box','.dlg'],['its title','.dlg-h'],['its body','.dlg-b'],['its footer','.dlg-f'],['a label','.dlg-b .lbl'],['a text input','.dlg-b .inp'],['the notes box','.dlg-b .ta'],['a select','.dlg-b .sel'],['the primary button','.dlg-f .btn.d'],['the Cancel button','.dlg-f .btn.o']];
  for(const [name,sel] of pairs){const a=await read(app,sel),m=await read(mock,sel);
   if(!a||!m){L.ok(`${w}px new card, ${name}: present in both`,false,`app ${!!a} mockup ${!!m}`);continue}
   const want={...m,...TOKEN[name]},button=name.endsWith('button'); // a button's width follows its text size: its height is held to the control token instead (2.25rem, a phone 2.75rem)
   const same=(k)=>a[k]===want[k]||(button&&(k==='width'||k==='__w'))||(k==='maxWidth'&&m[k]==='none'&&a[k]==='100%'); // max-width:100% on a phone button (app.css: a long label wraps inside it) is no cap at all: the width compared below is the same
   const diff=PROPS.concat(['__w']).filter(k=>!same(k)).map(k=>`${k}: app ${a[k]} / wanted ${want[k]}`);
   if(button&&a.__h!==(w===375?44:36))diff.push(`height: app ${a.__h} / wanted ${w===375?44:36}`);
   L.ok(`${w}px new card, ${name}: the mockup's box and type, the tokens' sizes`,diff.length===0,diff.join('; '))}
  const labels=(sel)=>sel.evaluate(()=>[...document.querySelectorAll('#dlgf .lbl')].map(x=>x.textContent.trim()));
  const la=await labels(app.locator('body')),lm=await labels(mock.locator('body'));
  // the fields are the app's current form, not the mockup's: the owner decided the criteria table (Scope, and Acceptance criteria one per line, where the mockup has one "Scope and acceptance criteria" box); the label also says what Start needs (commit 504573f4, web/screens/work/templates/dialog.html:5: a card needs a criterion to be placed in a working stage)
  const FIELDS=['Title','Notes','Scope','Acceptance criteria, one per line (Start needs at least one)','Tags','Attachments','Project','Backlog list'];
  L.ok(`${w}px new card: the decided fields in their order (${FIELDS.join(', ')})`,la.join('|')===FIELDS.join('|'),`app ${la.join(',')} / mockup ${lm.join(',')}`);
  await app.keyboard.press('Escape');await mock.keyboard.press('Escape');
  L.ok(`${w}px: Escape closes the dialog`,(await app.locator('#dlgf').count())===0);
  // 2 the project menu
  await app.click('#proj-pick');await app.waitForSelector('#menu');await mock.click('#proj-pick');await mock.waitForSelector('#menu');
  await app.screenshot({path:`${L.OUT}/modal-projmenu-app-${L.NAME}-${w}.png`});await mock.screenshot({path:`${L.OUT}/modal-projmenu-mock-${L.NAME}-${w}.png`});
  for(const [name,sel] of [['the menu','#menu'],['a menu row','#menu .mi']]){const a=await read(app,sel),m=await read(mock,sel);
   const diff=a&&m?PROPS.filter(k=>!['width','maxWidth','__w','marginTop','marginBottom'].includes(k)&&a[k]!==({...m,...TOKEN[name]})[k]).map(k=>`${k}: app ${a[k]} / wanted ${({...m,...TOKEN[name]})[k]}`):['missing'];
   L.ok(`${w}px project menu, ${name}: the mockup's box and type, the tokens' sizes`,diff.length===0,diff.join('; '))}
  // 3 the phone drawer: New card pressed inside the open drawer closes it, and the form is on top (a click on its first field reaches the field, not the menu under it)
  if(w===375){await app.goto(L.B+'/board/demo');await app.click('#bn-more');await app.waitForSelector('#side.show:not(.showing)');await app.click('#nav-new');await app.waitForSelector('#f-title');
   const hit=await app.click('#f-title',{timeout:3000}).then(()=>true,()=>false);if(hit)await app.keyboard.type('typed in the form');
   L.ok('375px: New card from the open drawer shows the form above the drawer (a click on #f-title reaches it)',hit&&(await app.inputValue('#f-title'))==='typed in the form');
   await app.waitForSelector('#side:not(.show)',{timeout:3000}).catch(()=>{});L.ok('375px: the drawer is closed once the form is open',(await app.locator('#side.show').count())===0)}
  await ctx.close()}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
