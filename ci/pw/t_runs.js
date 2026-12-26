// The overview's box about who starts cards (PAR-136), for both kinds of project: the sentence, the link to "Who may move what" with the deputy-owner's row open, the state, the next card,
// the order, Pause and Resume, and no switch in Settings. Needs two projects with Backlog cards: OWNER_PROJECT (default demo), whose workflow leaves starting to the owner and whose order
// holds two cards, and DEPUTY_PROJECT (default check), whose workflow lets the deputy-owner start and whose last action is in the history. ci/ui/example.sql makes both:
// testdb ci/ui/run.sh test t_runs.js
const L=require('./lib.js');const B=L.B;const O=process.env.OWNER_PROJECT||'demo',D=process.env.DEPUTY_PROJECT||'check';
(async()=>{const b=await L.launch();
 const p=await (await b.newContext({viewport:{width:1440,height:900}})).newPage();
 await L.login(p);await L.left(p);
 const box=p.locator('#runs');const press=s=>Promise.all([p.waitForNavigation(),p.locator(s).click()]);
 const order=()=>p.locator('#run-order [data-card]').evaluateAll(x=>x.map(e=>e.dataset.card));
 for(const [slug,head] of [[O,'Only the owner starts cards'],[D,'The deputy-owner starts the next card']]){
  await p.goto(B+'/projects/'+slug);
  L.ok(slug+': the sentence',(await box.locator('.box-h').first().textContent()).includes(head));
  L.ok(slug+': a state and why',['running','waiting','stopped','paused'].includes(await box.getAttribute('data-state'))&&(await p.locator('#run-why').textContent()).length>10);
  L.ok(slug+': the next card',/-\d+ /.test(await p.locator('#run-next').textContent()));
  L.ok(slug+': the order',(await order()).length>=2);
  await press('#run-moves');
  L.ok(slug+': the link opens Who may move what with the deputy-owner open',p.url().endsWith('/workflows/project-'+slug+'/moves?role=deputy-owner')&&(await p.locator('#mv-roles .active').textContent()).includes('deputy-owner'),p.url());
  await p.goto(B+'/projects/'+slug);
  await press('#run-pause');
  L.ok(slug+': Pause holds',await box.getAttribute('data-state')==='paused'&&await p.locator('#run-resume').count()===1);
  await press('#run-resume');
  L.ok(slug+': Resume ends it',await box.getAttribute('data-state')!=='paused'&&await p.locator('#run-pause').count()===1);
  await p.goto(B+'/projects/'+slug+'/settings');
  L.ok(slug+': Settings has no switch or bound for it',!/starts the next card|cards per day|who starts cards/i.test(await p.locator('body').textContent()));
 }
 L.ok(D+': the last actions carry their reasons',await p.goto(B+'/projects/'+D).then(async()=>/next card of the owner's order/.test(await p.locator('#run-acts').textContent())));
 const before=await order();const last=before[before.length-1];
 await press(`#run-order [data-card="${last}"] button[value="up"]`);
 L.ok('Up moves a card one place',(await order()).indexOf(last)===before.length-2,(await order()).join(' '));
 await press(`#run-order [data-card="${last}"] button[value="remove"]`);
 L.ok('Remove takes it out',!(await order()).includes(last));
 await p.locator('#run-add-card').selectOption(last);await press('#runs button[value="add"]');
 L.ok('Add puts it at the end',(await order()).slice(-1)[0]===last);
 // "after PAR-N" (PAR-225): the owner sets and removes it in the box; the card page and the board tile say it.
 const row=k=>p.locator(`#run-order [data-card="${k}"]`);const [first,second,third]=await order();
 await p.locator('#run-wait-card').selectOption(second);await p.locator('#run-wait-after').selectOption(first);await press('#runs button[value="wait"]');
 L.ok('Set: the row says what the card comes after',(await row(second).textContent()).includes('after '+first),await row(second).textContent());
 L.ok('every card of the Backlog waits: the box says so and names no next card',(await p.locator('#run-why').textContent()).includes(second+' after '+first)&&await p.locator('#run-next').count()===0,await p.locator('#run-why').textContent());
 await p.goto(B+'/card/'+second);L.ok('the card page says it',(await p.locator('#card-panel [data-after], [data-after]').first().textContent()).includes('after '+first));
 await p.goto(B+'/board/'+D);L.ok('the board tile says it',(await p.locator(`article[data-card="${second}"] [data-after]`).textContent()).includes('after '+first));
 await p.goto(B+'/projects/'+D);
 await p.locator('#run-wait-card').selectOption(second);await p.locator('#run-wait-after').selectOption(second);await press('#runs button[value="wait"]');
 L.ok('a wait that cannot be is refused with its reason',/cannot wait for itself/.test(await box.locator('.refuse').textContent()));
 await p.goto(B+'/projects/'+D);await press(`#run-order [data-card="${second}"] button[value="unwait"]`);
 L.ok('Remove wait takes it away',!(await row(second).textContent()).includes('after '));
 L.ok(third+' still waits for '+second,(await row(third).textContent()).includes('after '+second));
 const phone=await (await L.phone(b)).newPage();await L.login(phone);await L.left(phone);await phone.goto(B+'/projects/'+D);
 L.ok('on a phone the page does not scroll sideways',await phone.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth));
 await L.done(b)})();
