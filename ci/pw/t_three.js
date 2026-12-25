// The browser half of ci/features/cards/three-cards.sh (PAR-136): the owner makes three cards in the check project and puts them into an order on the overview (paused while doing it); after Resume nothing is pressed.
// Waits until the overview says the last card of the order is Done. Needs BASE, LOGIN, PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 const p=await (await b.newContext({viewport:{width:1440,height:900}})).newPage();
 await L.login(p);await L.left(p);
 const titles=[1,2,3].map(n=>`PAR-136 three ${n} ${Date.now()}`);
 for(const t of titles){await p.goto(B+'/board?project=check');await p.click('#nav-new');await p.waitForSelector('#dlgf');
  await p.fill('#f-title',t);await p.fill('#f-criteria','The work is done');await p.click('#dlg-ok');await p.waitForSelector('#okbar')}
 await p.goto(B+'/projects/check');
 L.ok('the workflow lets the deputy-owner start cards',await p.locator('#runs').getAttribute('data-starts')==='deputy');
 // paused while the order is made: a card done before the next one is in the order would end the run
 await Promise.all([p.waitForNavigation(),p.click('#run-pause')]);
 for(const t of titles){const key=(await p.locator('#run-add-card option').filter({hasText:t}).getAttribute('value'));
  await p.locator('#run-add-card').selectOption(key);await Promise.all([p.waitForNavigation(),p.locator('#runs button[value="add"]').click()])}
 await Promise.all([p.waitForNavigation(),p.click('#run-resume')]);
 let why='';for(let i=0;i<Number(process.env.THREE_TRIES||180);i++){await p.goto(B+'/projects/check');why=await p.locator('#run-why').textContent();if(/last card of the order is Done/.test(why))break;await L.sleep(2000)}
 L.ok('the three cards went to Done and the run stopped there',/last card of the order is Done/.test(why),why);
 await L.done(b)})();
