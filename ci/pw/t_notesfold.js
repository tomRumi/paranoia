// A memory note folded away on a thread stays folded when the thread is drawn again every 2 s (PAR-178).
// Needs BASE, LOGIN, PASSWORD, PW_CORE, CHROMIUM and the example data (ci/ui/example.sql): testdb ci/ui/run.sh test t_notesfold.js
'use strict';
const L = require('./lib.js');
(async () => {
  const b = await L.launch();
  const p = await b.newPage({ viewport: { width: 1440, height: 900 } });
  await L.login(p);
  await L.left(p);
  await p.goto(L.B + '/chat/deputy-owner');
  const notes = p.locator('[data-note] > details');
  await notes.first().waitFor();
  await notes.first().locator('summary').click();
  // the thread's own request, made here: how long it keeps polling depends on what the app's loop has done with the notes
  const redraw = async () => {
    await p.evaluate(async () => {
      const form = document.querySelector('[hx-post^="/chat/deputy-owner/"]');
      document.querySelector('[data-note]').dataset.old = '1';
      await htmx.ajax('GET', '/chat/deputy-owner/' + form.getAttribute('hx-post').split('/')[3] + '/thread', { target: '#msgs', swap: 'innerHTML' });
    });
    await p.waitForFunction(() => !document.querySelector('[data-note]').dataset.old, null, { timeout: 10000 });
  };
  for (let i = 1; i <= 2; i++) {
    await redraw();
    const open = await notes.evaluateAll(all => all.map(d => d.open));
    L.ok(`after redraw ${i} the folded note stays folded, the others open`, !open[0] && open.slice(1).every(Boolean), String(open));
  }
  await notes.first().locator('summary').click();
  await redraw();
  L.ok('a note opened again stays open', await notes.first().evaluate(d => d.open), '');
  await L.done(b);
})();
