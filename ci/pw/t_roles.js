// F7 (design 12): only the owner role passes a gate. The owner (LOGIN) puts a card at its gate; a member (MEMBER_LOGIN) sees no Approve, is told why, and a raw POST of
// approve or send_back is refused with 403 and changes nothing. Needs BASE, LOGIN, PASSWORD, MEMBER_LOGIN, MEMBER_PASSWORD, BROWSER.
// NO_AGENTS=1 (ci/ui/run.sh): no card can reach a gate here, so the example card DEMO-901, which waits at one, is used and the send-back part (F12) is NOT RUN.
const L=require('./lib.js');const B=L.B;const noAgents=process.env.NO_AGENTS==='1';
(async()=>{const member=L.member();const b=await L.launch();
const octx=await b.newContext({viewport:{width:1440,height:900}});const op=await octx.newPage();
await L.login(op);await L.left(op);await op.goto(B+'/board/demo'); // the project of this test, not whichever the seed lists first
let key='DEMO-901';
if(!noAgents){await op.click('#nav-new');await op.waitForSelector('#dlgf');
const title='Roles '+Date.now();await op.fill('#f-title',title);await op.fill('#f-criteria','The work is done');await op.click('#dlg-ok');await op.waitForSelector('#okbar');
key=((await op.textContent('#okbar')).match(/DEMO-\d+/)||[])[0];
const ock=(await octx.cookies())[0];const OH={Cookie:ock.name+'='+ock.value,Origin:B};
const placed=await op.request.post(B+`/cards/${key}/move`,{form:{to:'build'},headers:OH,maxRedirects:0});
L.ok('owner: the card is placed in Build',placed.status()<400,'status '+placed.status())}
let r,gate=false;for(let i=0;i<60&&!gate;i++){await op.goto(B+'/card/'+key);gate=(await op.locator('form[action$="/gate"]').count())>0;if(!gate)await L.sleep(1000)}
L.ok('owner: the card page offers Approve at the gate',gate);
// the member
const mctx=await b.newContext({viewport:{width:1440,height:900}});const mp=await mctx.newPage();
const lr=await L.login(mp,...member);L.ok('member: signs in',lr.status()<400,'status '+lr.status());
await mp.goto(B+'/card/'+key);
L.ok('member: the card page shows the card and no Approve or Send back form',(await mp.textContent('body')).includes(key)&&(await mp.locator('form[action$="/gate"]').count())===0);
await mp.goto(B+'/inbox');await mp.click(`.ili:has-text("${key}")`);await mp.waitForSelector('#not-owner');
L.ok('member: the Inbox item has no Approve and says only the owner can',(await mp.locator('#approve').count())===0&&/Only the owner/.test(await mp.textContent('#not-owner')));
const mck=(await mctx.cookies())[0];const MH={Cookie:mck.name+'='+mck.value,Origin:B};
const open0=await mp.locator('.ili').count();
for(const action of ['approve','send_back']){
  r=await mp.request.post(B+`/cards/${key}/gate`,{form:{action,node:'n4',placement:'1',reason:'no'},headers:MH,maxRedirects:0});
  L.ok(`member: a raw POST of ${action} is refused with 403`,r.status()===403,'status '+r.status()+' '+(await r.text()).replace(/\s+/g,' ').slice(0,100));
}
await op.goto(B+'/card/'+key);
L.ok('the card is still waiting at its gate after the member\'s attempts',gate&&(await op.locator('form[action$="/gate"]').count())>0);
if(noAgents)console.log('NOT RUN  F12 (send back past the cap): needs agents; ci/features/cards/board.sh runs it');
else{
// F12: the owner sends the work back until the project's cap (1 round in this run) is passed: the Inbox gets ONE question with buttons, a member cannot answer it, the owner can
const sendBack=async()=>{for(let i=0;i<60;i++){await op.goto(B+'/card/'+key);if(await op.locator('[id^=gate-back-]').count())break;await L.sleep(1000)}
  await op.fill('#owner-waits .pane textarea','not yet');await op.click('[id^=gate-back-]');await L.sleep(800)};
await sendBack();await sendBack();
let q=false;for(let i=0;i<40&&!q;i++){await op.goto(B+'/inbox');q=(await op.locator(`.ili:has-text("${key}")`).count())>0&&/needs a person/.test(await op.textContent('#inbox-list'));if(!q)await L.sleep(1000)}
L.ok('F12: past the cap the Inbox has the question "the spec needs a person" (a decision item)',q);
await op.click(`.ili:has-text("${key}")`);await op.waitForSelector('#decide-continue');
L.ok('F12: the question has its options as buttons: continue and stop',(await op.locator('#decide-continue').count())===1&&(await op.locator('#decide-stop').count())===1);
L.ok('F12: and no failure notice beside it for the same card',(await op.locator(`.ili:has-text("${key}")`).count())===1);
await mp.goto(B+'/inbox');await mp.click(`.ili:has-text("${key}")`);await mp.waitForSelector('#not-owner');
L.ok('member: the question shows no buttons, only that the owner answers it',(await mp.locator('#decide-continue').count())===0&&/Only the owner/.test(await mp.textContent('#not-owner')));
await op.click('#decide-continue');await L.sleep(1500);
let back=false;for(let i=0;i<60&&!back;i++){await op.goto(B+'/card/'+key);back=(await op.locator('[id^=gate-approve-]').count())>0;if(!back)await L.sleep(1000)}
L.ok('F12: continue sent the work back and the card is at its gate again, the question is gone',back&&(await op.goto(B+'/inbox').then(()=>op.locator('#decide-continue').count()))===0);
}
// the owner still passes
await op.goto(B+'/card/'+key);await op.click('[id^=gate-approve-]');await L.sleep(1500);
await op.goto(B+'/card/'+key);
L.ok('owner: Approve takes the card off that gate',(await op.textContent('body')).includes(key)&&(await op.locator('form[action$="/gate"] input[name=node][value=n4]').count())===0);
await L.done(b)})().catch(e=>{console.log('FAIL  script error: '+e.message);process.exit(1)});
