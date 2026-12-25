// The card's research (PAR-170): questions, the folded answer, the warning on the card and in the gate pane, and nothing wider than a phone or a desk.
// Needs the example data (ci/ui/example.sql): testdb ci/ui/run.sh test t_research.js
'use strict';
const L = require('./lib.js');

(async () => {
  const b = await L.launch(), p = await b.newPage();
  await L.login(p); await L.left(p);
  const go = path => p.goto(L.B + path, { waitUntil: 'load' });
  for (const w of [1440, 390]) {
    await p.setViewportSize({ width: w, height: 900 });
    await go('/card/DEMO-901');
    L.ok(`${w}px: two questions, each with who asked`, await p.locator('.research-item').count() === 2 && (await p.locator('#card-research').innerText()).includes('Asked by the architect'));
    L.ok(`${w}px: the warning is on the card and in the gate pane`, await p.locator('.research-warning').count() >= 2);
    const answer = p.locator('#card-research details');
    L.ok(`${w}px: the answer starts folded`, await answer.evaluate(e => !e.open));
    await answer.locator('summary').click();
    const past = await p.locator('#card-research').evaluate(e => Math.max(...[e, ...e.querySelectorAll('*')].map(x => x.getBoundingClientRect().right)) - document.documentElement.clientWidth);
    L.ok(`${w}px: the opened answer stays inside the page`, past <= 0, String(past));
  }
  await go('/card/DEMO-902');
  // the example's third question is left open in the data: the app closes it as it starts, and the card says why
  const closed = await p.locator('#card-research').innerText();
  L.ok('a research cut off by a restart says why there is no answer', closed.includes('No answer: the app restarted'));
  await L.done(b);
})().catch(e => { console.log('SCRIPT ERROR', e.message); process.exit(2); });
