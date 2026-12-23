// ci/ui/look.js : look at every page of a running app and say what is wrong on it. Started by ci/ui/run.sh look [PATH...]. Needs BASE, LOGIN, PASSWORD, OUT, PW_CORE, CHROMIUM.
// Findings: overflow and crushed text (the shared measure of ci/pw/t_overflow.js), and what makes text hard to read (ci/pw/readable.js), console errors, pages that do not answer.
// The findings, most places first: 40 on the screen, all of them in OUT/findings.txt.
// Pictures: OUT/<page>-<width>-<light|dark>.png, the whole page. A person or an agent looks at them; this script judges only what it can measure.
'use strict';
const L = require('../pw/lib.js'), over = require('../pw/t_overflow.js'), readable = require('../pw/readable.js');
const SKIP = /\/logout|\/download|\/export|\/raw|\/static\/|\/stream|\/events|\.tar|\.json$/, shape = h => h.replace(/[?#].*/, '').replace(/\/[^/]*\d[^/]*(?=\/|$)/g, '/N');
(async () => {
  const b = await L.launch(), first = await b.newContext({ viewport: { width: 1440, height: 900 } }), p = await first.newPage();
  await L.login(p); await L.left(p);
  let pages = process.argv.slice(2);
  if (!pages.length) {
    const seen = new Map(), add = h => { h = h.replace(/#.*/, ''); if (!SKIP.test(h) && !seen.has(shape(h))) seen.set(shape(h), h); };
    for (const h of await p.$$eval('#side a[href^="/"]', a => a.map(x => x.getAttribute('href')))) add(h);
    for (const lvl of [0, 1]) for (const h of [...seen.values()]) { void lvl; const r = await p.goto(L.B + h).catch(() => null); if (!r || r.status() !== 200) continue;
      for (const x of await p.$$eval('#view a[href^="/"], #section-tabs a[href^="/"]', a => a.map(e => e.getAttribute('href')))) add(x); }
    pages = [...seen.values()];
  }
  const state = await first.storageState(); await first.close();
  console.log(`${pages.length} pages: ${pages.join(' ')}`);
  const all = new Map(); const put = (what, where) => { if (!all.has(what)) all.set(what, []); all.get(what).push(where); };
  for (const [w, h] of [[1440, 900], [390, 844]]) for (const scheme of ['light', 'dark']) {
    const c = await b.newContext({ viewport: { width: w, height: h }, storageState: state, colorScheme: scheme, ...(w < 800 ? { isMobile: true, hasTouch: true } : {}) }), q = await c.newPage();
    let here = ''; q.on('console', m => { if (m.type() === 'error') put(`console error: ${m.text().slice(0, 200)}`, here); }); q.on('pageerror', e => put(`uncaught: ${String(e.message || e).slice(0, 200)}`, here));
    for (const path of pages) {
      here = `${path} ${w} ${scheme}`;
      const r = await q.goto(L.B + path, { waitUntil: 'load' }).catch(e => ({ status: () => String(e.message).split('\n')[0] }));
      if (r.status() !== 200) { put(`answers ${r.status()}`, here); continue; }
      await q.waitForTimeout(150);
      if (scheme === 'light') for (const f of await q.evaluate(over.measure)) put(over.fmt(f), here);
      for (const f of await q.evaluate(readable.measure, readable.RULES)) put(readable.fmt(f), here);
      // the app scrolls inside its panes: the window grows by the longest one's hidden part, so the picture holds all of it
      const tall = Math.min(5000, await q.evaluate(() => document.documentElement.scrollHeight + Math.max(0, ...[...document.querySelectorAll('main, main *')].filter(e => /auto|scroll/.test(getComputedStyle(e).overflowY)).map(e => e.scrollHeight - e.clientHeight))));
      if (tall > h) await q.setViewportSize({ width: w, height: tall });
      await q.screenshot({ path: `${L.OUT}/${(path.replace(/^\/|\/$/g, '').replace(/[^a-z0-9]+/gi, '-') || 'home').slice(0, 60)}-${w}-${scheme}.png` });
      if (tall > h) await q.setViewportSize({ width: w, height: h });
    }
    await c.close();
  }
  const lines = [...all].sort((x, y) => y[1].length - x[1].length).map(([what, where]) => `FIND  ${what}\n        ${where.length} place(s): ${where.slice(0, 4).join(', ')}${where.length > 4 ? ' ...' : ''}`);
  require('fs').writeFileSync(`${L.OUT}/findings.txt`, lines.join('\n') + '\n');
  console.log(lines.slice(0, 40).join('\n') + (lines.length > 40 ? `\n${lines.length - 40} more in ${L.OUT}/findings.txt` : '')); console.log(`pictures: ${L.OUT}`);
  console.log(all.size ? `LOOK RESULT: ${all.size} finding(s) on ${pages.length} pages` : `LOOK RESULT: nothing found on ${pages.length} pages`);
  await Promise.race([b.close(), L.sleep(4000)]); process.exit(all.size ? 1 : 0);
})().catch(e => { console.log('SCRIPT ERROR', e.message); process.exit(2); });
