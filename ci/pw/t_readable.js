// The design tokens hold on the real screens (PAR-50): text is reading size, it follows the reader's own size, the dense screens stay dense at 1440 px, every control is a finger's size on a phone.
// Needs BASE, LOGIN, PASSWORD, PW_CORE, CHROMIUM and the example data (ci/ui/example.sql): testdb ci/ui/run.sh test t_readable.js
'use strict';
const L = require('./lib.js'), over = require('./t_overflow.js'), readable = require('./readable.js');
const PAGES = ['/inbox', '/board/demo', '/card/DEMO-902', '/projects/demo/settings'];
const WARNED = ['/card/DEMO-902', '/agents/engineer/config', '/integrations/providers'];
const FORMS = '/integrations/tools/new', FILTERED = ['/inbox', '/board/demo', '/runs', '/decisions'];
// a warning is what a warning class marks, or any sentence painted in the bad or warn colour, whatever small class sits beside it; a tag, a count and a control are not sentences
const warnings = () => {
  const paint = v => { const e = document.body.appendChild(document.createElement('i')); e.style.color = `var(${v})`; const c = getComputedStyle(e).color; e.remove(); return c; };
  const red = [paint('--bad'), paint('--warn-fg'), paint('--high-fg')], out = [];
  for (const e of document.querySelectorAll('body *')) {
    if (!e.getClientRects().length || getComputedStyle(e).visibility === 'hidden' || e.closest('.badge,.spill,.chip,.btn,button,.dropdown-item,.ni,.live,.ring,svg,.diff,.logb,.nd')) continue;
    if (![...e.childNodes].some(n => n.nodeType === 3 && n.textContent.trim())) continue;
    const c = getComputedStyle(e);
    if (!e.closest('.text-danger,.health-bad,.tiny-bad,.warn,.alert-warning,.alert-danger,.refuse .m,.health-refused') && !red.includes(c.color)) continue;
    const lead = e.matches('b,strong'); // the one word that leads an alert ("Refused.")
    if (Math.abs(parseFloat(c.fontSize) - 16) > 0.1 || (!lead && +c.fontWeight > 500)) out.push(`${e.tagName.toLowerCase()}.${e.className} ${c.fontSize}/${c.fontWeight} "${e.textContent.trim().slice(0, 30)}"`);
  }
  return out;
};
const sizes = () => {
  const out = [], shown = e => e.getClientRects().length && getComputedStyle(e).visibility !== 'hidden';
  const px = e => parseFloat(getComputedStyle(e).fontSize);
  // a cell or field that says it is meta or small text (a class of its own) is not body text
  for (const e of document.querySelectorAll('body, td, input:not([type=hidden]):not([type=checkbox]):not([type=radio]), select, textarea, .alert'))
    if (shown(e) && !e.matches('.small,.mu,.note,.num,.mono,.form-control-sm,.form-select-sm')) out.push({ tag: e.tagName.toLowerCase(), cls: e.className, px: px(e) });
  return { out, label: [...document.querySelectorAll('.form-label')].filter(shown).map(px) };
};
// a control: what a finger presses. A link inside running text does not count; a checkbox or radio counts with its label
const targets = () => {
  const out = [], seen = new Set();
  for (let e of document.querySelectorAll('button, input:not([type=hidden]), select, textarea, summary, .btn, .nav-link, .tab, .ni, .bn a, .dropdown-item, [role=tab], [role=menuitem]')) {
    if (!e.getClientRects().length || getComputedStyle(e).visibility === 'hidden' || e.closest('[inert],.visually-hidden')) continue;
    let r = e.getBoundingClientRect();
    if (/^(checkbox|radio)$/.test(e.type)) for (const l of e.labels || []) { const q = l.getBoundingClientRect(); if (q.height > r.height) r = q; }
    if (r.width < 2 || r.right <= 0 || r.left >= innerWidth || seen.has(e)) continue; seen.add(e);
    if (r.height < 43.5) out.push(`${e.tagName.toLowerCase()}.${String(e.className).trim().replace(/\s+/g, '.')} "${(e.innerText || e.value || e.getAttribute('aria-label') || '').trim().slice(0, 30)}" ${r.height.toFixed(1)} px`);
  }
  return out;
};
(async () => {
  const b = await L.launch(), c = await b.newContext({ viewport: { width: 1440, height: 900 } }), p = await c.newPage();
  await L.login(p); await L.left(p);
  const go = async (q, path) => { const r = await q.goto(L.B + path, { waitUntil: 'load' }); L.ok(`${path} answers`, r.status() === 200, r.status()); await q.evaluate(readable.faded, readable.WAIT); };

  for (const path of PAGES) {
    await go(p, path);
    const s = await p.evaluate(sizes), off = s.out.filter(x => Math.abs(x.px - 16) > 0.1);
    L.ok(`A1 ${path}: body, cells, fields, warnings are 16px`, !off.length, off.slice(0, 5).map(x => `${x.tag}.${x.cls} ${x.px}`).join('; '));
    const small = (await readable.look(p)).map(readable.fmt);
    L.ok(`A1 ${path}: nothing under 13px, nothing too faint`, !small.length, small.slice(0, 4).join('; '));
  }

  for (const path of WARNED) {
    await go(p, path);
    const off = await p.evaluate(warnings);
    L.ok(`A1 ${path}: warnings are 16px and not bold`, !off.length, off.slice(0, 5).join('; '));
  }
  // the one the example data has no provider for: a sign-in that no installed harness takes
  await go(p, '/integrations/providers');
  const none = await p.$$eval('[data-pairs] .text-danger', a => a.length), bold = await p.$$eval('[data-pairs] b', a => a.length);
  L.ok('A1 /integrations/providers: a harness warning is not bold', !bold, `${bold} bold, ${none} marked`);

  for (const path of PAGES) {
    await go(p, path);
    await p.evaluate(() => { document.documentElement.style.fontSize = '20px'; });
    await p.evaluate(readable.faded, readable.WAIT);
    const s = await p.evaluate(sizes), off = s.out.filter(x => Math.abs(x.px - 20) > 0.1), lab = s.label.filter(x => Math.abs(x - 17.5) > 0.1);
    L.ok(`A3 ${path}: at a 20px root, body and fields are 20px, labels 17.5px`, !off.length && !lab.length, off.slice(0, 5).map(x => `${x.tag}.${x.cls} ${x.px}`).concat(lab.map(x => `label ${x}`)).join('; '));
    const f = (await p.evaluate(over.measure)).map(over.fmt);
    L.ok(`A3 ${path}: nothing overflows at a 20px root`, !f.length, f.slice(0, 4).join('; '));
  }

  for (const path of FILTERED) {
    await go(p, path);
    const r = await p.evaluate(() => {
      const nav = document.querySelector('#view .nav-pills, #ph .nav-pills, main .nav-pills');
      if (!nav) return null;
      const links = [...nav.querySelectorAll('.nav-link')], tops = new Set(links.map(a => Math.round(a.getBoundingClientRect().top)));
      const list = document.querySelector('#inbox-list > *'); // the list with its sortable header row
      const gap = list ? list.getBoundingClientRect().top - nav.getBoundingClientRect().bottom : null;
      // the word and its count stand apart
      const touch = links.filter(a => { const c = a.querySelector('.badge,.ct,span'); if (!c) return false; const t = document.createRange(); t.setStartBefore(a.firstChild); t.setEndBefore(c); return c.getBoundingClientRect().left - t.getBoundingClientRect().right < 3; }).map(a => a.innerText.trim());
      return { n: links.length, rows: tops.size, gap, touch };
    });
    L.ok(`A5 ${path}: the filters are in one row`, r && r.n > 1 && r.rows === 1, r ? `${r.n} filters, ${r.rows} rows` : 'no filters');
    L.ok(`A5 ${path}: no filter count touches its word`, r && !r.touch.length, r && r.touch.join(', '));
    if (path === '/inbox') L.ok('A5 /inbox: the list starts at most 16px below the filters', r && r.gap !== null && r.gap <= 16.5, r && `${r.gap} px`);
  }
  await go(p, '/board/demo');
  const col = await p.evaluate(() => {
    const card = document.querySelector('.bcol .cd[href*="DEMO-902"], .bcol .cd a[href*="DEMO-902"]');
    if (!card) return null;
    const one = card.closest('.cd'), box = one.parentElement, column = one.closest('.bcol');
    for (const x of [...box.querySelectorAll(':scope > .cd')]) if (x !== one) x.remove();
    for (let i = 0; i < 9; i++) box.appendChild(one.cloneNode(true));
    let bottom = innerHeight;
    for (let e = box; e; e = e.parentElement) if (getComputedStyle(e).overflowY !== 'visible') bottom = Math.min(bottom, e.getBoundingClientRect().bottom);
    return { name: column.innerText.split('\n')[0], whole: [...box.querySelectorAll(':scope > .cd')].filter(x => x.getBoundingClientRect().bottom <= bottom).length };
  });
  L.ok('A5 /board/demo: the Build column shows at least 3 whole cards', col && col.whole >= 3, col ? `${col.name}: ${col.whole}` : 'DEMO-902 is not on the board');
  const hidden = await p.$$eval('#side a, #side button', a => a.filter(e => e.getClientRects().length && !e.closest('.offcanvas-header')).filter(e => {
    const r = e.getBoundingClientRect(); let top = 0, bottom = innerHeight;
    for (let x = e.parentElement; x; x = x.parentElement) if (getComputedStyle(x).overflowY !== 'visible') { const q = x.getBoundingClientRect(); top = Math.max(top, q.top); bottom = Math.min(bottom, q.bottom); }
    return r.top < top - 1 || r.bottom > bottom + 1;
  }).map(e => e.innerText.trim()));
  L.ok('A5 every sidebar entry is visible without scrolling', !hidden.length, hidden.join(', '));

  // the dense pages at the widths between a phone and 1440: nothing crushed, cut or past its box (QA R-435, review R-437)
  for (const w of [1024, 1280, 1366, 1440]) {
    await p.setViewportSize({ width: w, height: 900 }); await go(p, '/runs');
    const t = await p.evaluate(() => { const t = document.querySelector('[data-table=runs]'), ix = k => [...t.tHead.rows[0].cells].findIndex(h => h.dataset.col === k), rows = [...t.tBodies[0].rows];
      const lines = e => { const r = document.createRange(); r.selectNodeContents(e); return [...r.getClientRects()].map(q => q.top).sort((a, b) => a - b).filter((y, i, a) => !i || y - a[i - 1] > 8).length; };
      return { reason: t.tHead.rows[0].cells[ix('reason')].offsetWidth, model: Math.max(...rows.map(r => lines(r.cells[ix('model')]))), started: Math.max(...rows.map(r => lines(r.cells[ix('started')]))),
        named: rows.every(r => { const m = r.cells[ix('model')], s = m.querySelector('[title]'); return s && s.title === m.textContent.trim(); }), side: t.scrollWidth - t.parentElement.clientWidth, cols: [...t.tHead.rows[0].cells].map(h => h.dataset.col + ':' + h.offsetWidth).join(' ') }; });
    L.ok(`/runs at ${w}px: Reason is at least 15rem, Model one line with its full name, Started at most two`, t.reason >= 240 && t.model === 1 && t.named && t.started <= 2 && (w < 1280 || t.side <= 0), JSON.stringify(t));
  }
  await p.setViewportSize({ width: 1280, height: 900 }); await go(p, '/workflows');
  const templates = await p.$$eval('a[href^="/workflows/"]', a => [...new Set(a.map(x => x.getAttribute('href')))]);
  const across = [];
  for (const path of templates) {
    await go(p, path);
    across.push(...await p.evaluate(path => [...document.querySelectorAll('.crumbs .breadcrumb-item')].filter(e => e.getClientRects().length && e.scrollWidth > e.clientWidth + 1 && (getComputedStyle(e).overflowX === 'visible' || e.matches('.cur'))).map(e => `${path}: "${e.innerText.trim()}"`), path));
  }
  L.ok(`the header at 1280px: no crumb runs over the next, the page name is whole, ${templates.length} workflow pages`, templates.length > 0 && !across.length, across.slice(0, 6).join('; '));
  // the board's link to its workflow wraps rather than being cut, and leaves the project switcher whole and clickable, also with the longest project name (30 characters)
  for (const long of [false, true]) {
    const hit = [];
    for (const w of [320, 360, 390, 430, 768, 820, 900, 1024, 1199, 1200, 1280]) {
      await p.setViewportSize({ width: w, height: 900 }); await go(p, '/board/demo');
      hit.push(...await p.evaluate(([w, long]) => { const b = document.getElementById('proj-pick'), a = document.getElementById('board-workflow'), out = [];
        if (long) { const n = 'm'.repeat(10) + '-project-name-30-long'.slice(0, 20); b.firstChild.textContent = n; a.lastChild.textContent = ` ${n}'s own workflow, copied from software-full`; }
        const r = b.getBoundingClientRect(); let n = 0;
        for (const x of [.05, .3, .5, .7, .95]) for (const y of [.2, .5, .8]) if (b.contains(document.elementFromPoint(r.left + x * r.width, r.top + y * r.height))) n++;
        if (w >= 768 && n !== 15) out.push(`the switcher at ${w}px: ${n}/15`);
        const t = document.createRange(); t.selectNodeContents(a.lastChild);
        if ([...t.getClientRects()].some(q => q.left < 0 || q.right > Math.min(innerWidth, a.getBoundingClientRect().right) + 1)) out.push(`the workflow label is cut at ${w}px`);
        if (document.getElementById('logo').getBoundingClientRect().right > document.getElementById('ph').getBoundingClientRect().right + 1) out.push(`the logo runs past the header at ${w}px`);
        return out; }, [w, long]));
    }
    L.ok(`/board/demo${long ? ' with a 30-character name' : ''}: the workflow label is read whole from 320 to 1280 px, the project switcher clickable from 768 px`, !hit.length, hit.join('; '));
  }
  // the editor's header at every width beside the sidebar: no button under the logo or past the edge, also with a 40-letter name (R-439)
  for (const path of ['/projects/demo/workflow', '/workflows/software-full']) for (const long of [false, true]) {
    await go(p, path);
    if (long) await p.evaluate(() => { const c = [...document.querySelectorAll('.crumbs .breadcrumb-item')], e = c[c.length - 2].querySelector('a,span') || c[c.length - 2]; (c.length > 2 ? e : c[c.length - 1]).textContent = 'm'.repeat(40); });
    const hit = [];
    for (const w of [768, 853, 900, 1024, 1280, 1440]) {
      await p.setViewportSize({ width: w, height: 900 });
      hit.push(...await p.evaluate(w => ['wf-undo', 'wf-redo', 'wf-validate', 'wf-save'].map(id => { const e = document.getElementById(id); e.disabled = false; const r = e.getBoundingClientRect(); let n = 0;
        for (const x of [.1, .5, .9]) for (const y of [.2, .5, .8]) if (document.elementFromPoint(r.left + x * r.width, r.top + y * r.height) === e) n++;
        return n === 9 ? '' : `${id} at ${w}px: ${n}/9`; }).filter(Boolean), w));
      // an ordinary name stays whole beside them, and the logo stays inside its header
      hit.push(...await p.evaluate(([w, long]) => { const n = document.querySelector('.crumbs .breadcrumb-item.cur'), l = document.getElementById('logo').getBoundingClientRect(), h = document.getElementById('ph').getBoundingClientRect(), out = [];
        // its natural width against the width it got: an ellipsis shows for a fraction of a pixel, which scrollWidth rounds away
        const got = n.getBoundingClientRect().width; n.style.flex = 'none'; const natural = n.getBoundingClientRect().width; n.style.flex = '';
        if (!long && (natural > got + 0.01 || n.getBoundingClientRect().right > n.closest('.crumbs').getBoundingClientRect().right + 1)) out.push(`the name is cut at ${w}px`);
        if (l.right > h.right + 1) out.push(`the logo runs past the header at ${w}px`);
        return out; }, [w, long]));
    }
    L.ok(`${path}${long ? ' with a 40-letter name' : ''}: the header from 768 to 1440 px: every button can be clicked, the name and the logo are whole`, !hit.length, hit.slice(0, 6).join('; '));
  }
  await p.setViewportSize({ width: 1024, height: 900 }); await go(p, '/projects/demo/settings');
  const tabs = await p.$$eval('.tabs', a => a.map(e => ({ past: e.scrollWidth - e.clientWidth, low: [...e.querySelectorAll('.tab')].filter(t => t.offsetHeight < 36).length })));
  L.ok('/projects/demo/settings at 1024px: every tab is inside the strip and a row high', tabs.length && tabs.every(t => t.past <= 0 && !t.low), JSON.stringify(tabs));
  for (const w of [768, 900, 1024, 1280]) {
    await p.setViewportSize({ width: w, height: 900 }); await go(p, '/card/DEMO-902');
    const s = await p.evaluate(() => { const f = document.querySelector('#card-comp .cf').getBoundingClientRect(), b = document.querySelector('#comment-send').getBoundingClientRect(); return { gap: Math.round(f.right - b.right), past: Math.round(b.right - document.querySelector('#card-comp').getBoundingClientRect().right) }; });
    L.ok(`/card/DEMO-902 at ${w}px: Send is inside the comment box, at its right`, s.gap >= 0 && s.gap <= 1 && s.past <= 0, JSON.stringify(s));
  }
  await p.setViewportSize({ width: 1440, height: 900 });

  const state = await c.storageState();
  const ph = await b.newContext({ viewport: { width: 390, height: 844 }, storageState: state, isMobile: true, hasTouch: true }), q = await ph.newPage();
  for (const path of [...PAGES, FORMS]) {
    await go(q, path);
    const low = await q.evaluate(targets);
    L.ok(`A6 ${path} at 390px: every control is at least 44px`, !low.length, low.slice(0, 6).join('; '));
  }
  await go(q, '/settings/config');
  const conf = await q.evaluate(targets);
  L.ok('A6 /settings/config at 390px: every control is at least 44px', !conf.length, conf.slice(0, 6).join('; '));
  await go(q, '/board/demo');
  await q.click('#bn-more'); await q.waitForTimeout(500);
  await q.locator('text=New card >> visible=true').first().click(); await q.waitForSelector('#dlgf #f-file'); await q.waitForTimeout(300);
  const dlg = await q.evaluate(targets);
  L.ok('A6 the New card dialog at 390px: every control is at least 44px', !dlg.length, dlg.slice(0, 6).join('; '));
  await go(q, '/inbox');
  await q.click('#bn-more'); await q.waitForTimeout(500);
  const menu = await q.evaluate(targets);
  L.ok('A6 the phone menu: every row is at least 44px', !menu.length, menu.slice(0, 6).join('; '));
  await L.done(b);
})().catch(e => { console.log('SCRIPT ERROR', e.message); process.exit(2); });
