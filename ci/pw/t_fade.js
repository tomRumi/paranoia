// The colour check judges a page once its fades are over (PAR-172): a button still fading is not reported, one really too faint is, and a fade that does not end is said.
// Needs PW_CORE and CHROMIUM, its pages are its own: testdb ci/ui/run.sh test t_fade.js
'use strict';
const L = require('./lib.js'), readable = require('./readable.js');
(async () => {
  const b = await L.launch(), p = await (await b.newContext()).newPage();
  const page = style => p.setContent(`<style>body{background:#fff;font-size:16px}button{background:#fff;color:#eee}button.dark{color:#111}${style}</style><button>Save</button>`);
  const fade = () => p.evaluate(() => { const e = document.querySelector('button'); getComputedStyle(e).color; e.className = 'dark'; });
  const faint = f => f.filter(x => x.kind.startsWith('contrast'));

  await page('button{transition:color 1s linear}'); await fade();
  const early = faint(await p.evaluate(readable.measure, readable.RULES));
  L.ok('the fade is real: measured at once the button is too faint', early.length === 1, JSON.stringify(early));
  const done = await readable.look(p);
  L.ok('a button still fading has no finding', !done.length, done.map(readable.fmt).join('; '));

  await page('');
  const bad = await readable.look(p);
  L.ok('a button that is too faint is found', bad.length === 1 && faint(bad).length === 1, bad.map(readable.fmt).join('; '));

  await page('@keyframes spin{to{opacity:.9}}button{animation:spin 1s infinite}');
  const spin = await readable.look(p, readable.RULES, 2000);
  L.ok('an animation without an end is not waited for', spin.length === 1 && faint(spin).length === 1, spin.map(readable.fmt).join('; '));

  await page('button{transition:color 60s linear}'); await fade();
  const long = await readable.look(p, readable.RULES, 500);
  L.ok('a fade that does not end is said, and no colour is judged', long.length === 1 && /the fades did not end within 0.5 s/.test(long[0].kind), long.map(readable.fmt).join('; '));

  await L.done(b);
})().catch(e => { console.log('SCRIPT ERROR', e.message); process.exit(1); });
