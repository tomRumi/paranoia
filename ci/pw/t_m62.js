// M6.2 part 3 in a real browser (run by ci/features/publish/restore.sh against the CI instance with a CI-only publish workflow (ci/pw/publish-ci.json), the fake connector, and Pi against the scripted model as the Live check; design 4.6, R14, 13.4):
//   a) the publish state is unknown: the Live check looks, the Inbox item carries what it saw, and its two buttons are clicked through both ways (mark done, publish again)
//   b) the Live check fails after the publish: the Inbox item offers restore / keep, both clicked
//   c) the owner's Restore button: visible, a confirm step naming both points, the chosen point restored, history; a member sees no button and a raw POST is 403
// The stack's state that no page can set (the connector's mode, what the scripted model says in the Live check, a second restore point) is asked of the script that runs this suite
// through files in OUT: m62.req holds one line, m62.done appears when it is done (ci/features/publish/restore.sh, m62_driver). Needs BASE, LOGIN, PASSWORD, MEMBER_LOGIN, MEMBER_PASSWORD, BROWSER.
const L=require('./lib.js');const fs=require('fs');const B=L.B;
const ask=async line=>{try{fs.unlinkSync(L.OUT+'/m62.done')}catch(e){}fs.writeFileSync(L.OUT+'/m62.req',line);
  for(let i=0;i<200;i++){if(fs.existsSync(L.OUT+'/m62.done')){fs.unlinkSync(L.OUT+'/m62.done');return}await L.sleep(300)}throw new Error('the driver did not answer: '+line)};
(async()=>{const b=await L.launch();
const octx=await b.newContext({viewport:{width:1440,height:900}});const op=await octx.newPage();
const errs=[];op.on('pageerror',e=>errs.push(e.message));
await L.login(op);await L.left(op);
const ck=(await octx.cookies())[0];const OH={Cookie:ck.name+'='+ck.value,Origin:B};
const newCard=async title=>{await op.goto(B+'/board/pub');await op.click('#nav-new');await op.waitForSelector('#dlgf');await op.fill('#f-title',title+' '+Date.now());await op.fill('#f-criteria','The change shows on the site');
  await op.click('#dlg-ok');await op.waitForSelector('#okbar');return ((await op.textContent('#okbar')).match(/PUB-\d+/)||[])[0]};
const out=()=>fs.readFileSync(L.OUT+'/m62.out','utf8').trim();
const waitState=async(key,want,secs=90)=>{for(let i=0;i<secs;i++){await ask('state '+key);if(out()===want)return true;await L.sleep(1000)}return false};
// a new card is placed in Publish by the owner and approved at the Publish gate (the engine took the restore point before asking); what follows is the engine's
const send=async title=>{const key=await newCard(title);const r=await op.request.post(B+`/cards/${key}/move`,{form:{to:'publish',cmd:'m62-'+key},headers:OH,maxRedirects:0});
  if(r.status()>=400)throw new Error('placing '+key+' answered '+r.status()+': '+(await r.text()).replace(/<[^>]*>/g,' ').replace(/\s+/g,' ').slice(0,400));return key};
const approve=async key=>{for(let i=0;i<90;i++){await op.goto(B+'/card/'+key);if(await op.locator('[id^=gate-approve-]').count()){await op.click('[id^=gate-approve-]');await op.waitForLoadState('load');return true}await L.sleep(1000)}return false};
const cardText=async key=>{await op.goto(B+'/card/'+key);return op.textContent('body')};
const waitCard=async(key,re,secs=90)=>{let t='';for(let i=0;i<secs&&!re.test(t);i++){t=await cardText(key);if(!re.test(t))await L.sleep(1000)}return re.test(t)};
// the Inbox item of a card, opened; waits until the engine has filed it
const openItem=async(key,title,secs=120)=>{for(let i=0;i<secs;i++){await op.goto(B+'/inbox');
    if(await op.locator(`.ili:has-text("${key}")`).filter({hasText:title}).count()){await op.locator(`.ili:has-text("${key}")`).filter({hasText:title}).first().click();await op.waitForSelector('.pane');return true}
    await L.sleep(1000)}return false};
const button=text=>op.locator('.pane button',{hasText:text});

// a1) unknown publish, mark done
await ask('mode unknown');await ask('llm pass');
const a1=await send('Unknown, mark done');
L.ok('a) the card waits at the Publish gate and the owner approves',await approve(a1));
L.ok('a) the unknown publish files a question in the Inbox with the Live check\'s words',await openItem(a1,'the publish state is unknown'));
let body=await op.textContent('body');
L.ok('a) the item says what the Live check saw',/Live check/i.test(body)&&/submitted by the scripted model/.test(body));
L.ok('a) the item has the two buttons: mark done and publish again',await button('mark done').count()===1&&await button('publish again').count()===1);
L.ok('a) the card page says it is blocked and asks (no second publish by itself)',await waitState(a1,'blocked',5));
await openItem(a1,'the publish state is unknown',5);await ask('llm pass');await button('mark done').click();await L.sleep(1500);
await ask('mode unknown');
L.ok('a) mark done: the question is gone from the Inbox',await (async()=>{await op.goto(B+'/inbox');return (await op.locator(`.ili:has-text("${a1}")`).filter({hasText:'the publish state is unknown'}).count())===0})());
L.ok('a) mark done: the card goes on (Live check again, then Done) and nothing was published',await waitState(a1,'done',240)&&(await ask('published '+a1).then(out))==='0');
// a2) unknown publish, publish again (the connector can say by then)
await ask('mode unknown');
await ask('llm pass');
const a2=await send('Unknown, publish again');await approve(a2);
L.ok('a) a second card: the same question',await openItem(a2,'the publish state is unknown'));
await ask('mode idempotent');await ask('llm pass');
await button('publish again').click();await L.sleep(1500);
L.ok('a) publish again: the card publishes once, under a new key, and goes to Done',await waitState(a2,'done',240)&&(await ask('published '+a2).then(out))==='1');

// b) the Live check fails after a publish
await ask('mode idempotent');await ask('llm fail');
const b1=await send('Live check fails, keep');await approve(b1);
L.ok('b) a failed Live check files "restore or keep" in the Inbox',await openItem(b1,'the Live check failed'));
L.ok('b) with the buttons restore and keep',await button('restore').count()===1&&await button('keep').count()===1);
const mctx=await b.newContext({viewport:{width:1440,height:900}});const mp=await mctx.newPage();
const lr=await L.login(mp,process.env.MEMBER_PASSWORD,process.env.MEMBER_LOGIN);L.ok('member: signs in',lr.status()<400);
await mp.goto(B+'/inbox');await mp.click(`.ili:has-text("${b1}")`);await mp.waitForSelector('#not-owner');
L.ok('member: the question shows no buttons, only that the owner answers',await mp.locator('.pane button').count()===0&&/Only the owner/.test(await mp.textContent('#not-owner')));
await button('keep').click();await L.sleep(1500);
L.ok('b) keep: the change stays and the card is Done',await waitState(b1,'done',60)&&(await ask('restored '+b1).then(out))==='0');
await ask('llm fail');
const b2=await send('Live check fails, restore');await approve(b2);
L.ok('b) a second failed Live check: the same question',await openItem(b2,'the Live check failed'));
await button('restore').click();await L.sleep(1500);
L.ok('b) restore: the connector restored the point once and the card is Blocked, saying so',await waitCard(b2,/Restored to restore point/,60)&&(await ask('restored '+b2).then(out))==='1');

// c) the owner's Restore button, on the card b1 (Done, holds the point of the publish) after a second point is added by the driver
await ask('startpoint '+b1);
await op.goto(B+'/card/'+b1);
L.ok('c) the owner sees Restore on the card page',await op.locator('#restore').count()===1);
await mp.goto(B+'/card/'+b1);
L.ok('c) a member sees no Restore',(await mp.locator('#restore').count())===0&&(await mp.locator('#restore-box').count())===0);
const mck=(await mctx.cookies())[0];const MH={Cookie:mck.name+'='+mck.value,Origin:B};
let r=await mp.request.post(B+`/cards/${b1}/restore`,{form:{point:'gate',cmd:'m62-member-'+Date.now()},headers:MH,maxRedirects:0});
L.ok('c) a member\'s raw POST of restore is refused with 403',r.status()===403,'status '+r.status());
await ask('restored '+b1);const before=out();
await op.click('#restore');await op.waitForSelector('#restore-box');
L.ok('c) a confirm step names both points and what each undoes',await op.locator('#restore-start').count()===1&&await op.locator('#restore-gate').count()===1&&/Undoes everything this card wrote/.test(await op.textContent('#restore-box'))&&/Undoes only what changed after the gate/.test(await op.textContent('#restore-box')));
await ask('restored '+b1);
L.ok('c) nothing was restored before the owner confirmed',out()===before);
await Promise.all([op.waitForURL(u=>!u.search.includes('restore=1')),op.click('#restore-cancel')]);
L.ok('c) Cancel leaves the card as it was',(await op.locator('#restore-box').count())===0);
// the click starts a form POST: wait for its response, not for a 'load' that the page being left has already had (webkit then let the next goto cancel the POST before it was sent)
await op.click('#restore');await op.waitForSelector('#restore-start');await Promise.all([op.waitForResponse(x=>x.request().method()==='POST'&&/\/cards\/[^/]+\/restore$/.test(x.url())),op.click('#restore-start')]);await op.waitForLoadState('load');
L.ok('c) confirming restores the point before Implement and the card is Blocked, saying what was undone',await waitCard(b1,/everything this card wrote on the target is undone/,60));
await ask('history '+b1);
L.ok('c) the history has the owner\'s click and the restore',/restore.asked/.test(out())&&/restore.done/.test(out()));
L.ok('no page error',errs.length===0,errs.slice(0,2).join(' | '));
await L.done(b)})().catch(e=>{console.log('FAIL  script error: '+e.message);process.exit(1)});
