// The deputy-owner's pane beside a page (PAR-49). Needs BASE, LOGIN, PASSWORD, PW_CORE, CHROMIUM and the example data (ci/ui/example.sql, which holds the session it reads):
// testdb ci/ui/run.sh test t_pane.js
// No engine runs there: a sent message is stored and waits, which is all this test needs.
'use strict';
const L = require('./lib.js'), over = require('./t_overflow.js'), readable = require('./readable.js');
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
const open = p => p.evaluate(() => !!document.querySelector('#pane.show:not(.hiding)'));
const settle = p => p.waitForTimeout(450);
const press = async p => { await p.click('#pane-btn'); await settle(p); };
const side = async (p, href) => {
  if (!await p.locator(`#side a[href="${href}"]`).first().isVisible()) { await p.goto(L.B + href, { waitUntil: 'load' }); return; }
  await Promise.all([p.waitForURL(u => u.pathname === href), p.locator(`#side a[href="${href}"]`).first().click()]);
};
// no id twice, and nothing of the pane answers to an id of the Chat page
const twice = p => p.evaluate(() => { const n = {}; for (const e of document.querySelectorAll('[id]')) n[e.id] = (n[e.id] || 0) + 1; return Object.keys(n).filter(k => n[k] > 1); });

(async () => {
  const b = await L.launch(), errors = [];
  const c = await b.newContext({ viewport: { width: 1440, height: 900 } }), p = await c.newPage();
  p.on('console', m => { if (m.type() === 'error') errors.push(`${new URL(p.url()).pathname}: ${m.text()}`); });
  p.on('pageerror', e => errors.push(`${new URL(p.url()).pathname}: ${e.message}`));
  // what the pane sends, read in the page: a browser does not show the body of a form with a file to the test
  const asked = []; p.on('request', r => { if (r.url().includes('/chat')) asked.push(`${r.method()} ${r.url()} ${r.postData() || ''}`); });
  await c.exposeFunction('sentBody', s => asked.push('BODY ' + s));
  await c.addInitScript(() => { const f = window.fetch; window.fetch = function (u, o) { const b = o && o.body; if (b && b.forEach) { const l = []; b.forEach((v, k) => l.push(`${k}=${v && v.name !== undefined ? v.name : v}`)); window.sentBody(`${u} ${l.join('&')}`); } return f.apply(this, arguments); }; });
  await L.login(p); await L.left(p);

  await p.goto(L.B + '/inbox');
  L.ok('closed by default, the button says so', !await open(p) && await p.getAttribute('#pane-btn', 'aria-expanded') === 'false');
  await press(p); await p.waitForSelector('#pane-chat-input');
  L.ok('one press opens the pane', await open(p));
  L.ok('a pressed-open pane takes the focus into its field', await p.evaluate(() => document.activeElement.id === 'pane-chat-input'));
  L.ok('no aria-modal while the page is usable', await p.getAttribute('#pane', 'aria-modal') === null);
  L.ok('the list leaves out what the Chat page leaves out', !/No messages|New session/.test((await p.locator('.pane-head select option').allInnerTexts()).join('|')), (await p.locator('.pane-head select option').allInnerTexts()).join('|'));
  L.ok('the thread of the last session is shown, lists and bold drawn', await p.locator('#pane-msgs .rich li').count() === 3 && await p.locator('#pane-msgs .rich strong').count() === 1);
  L.ok('the page line names this page', /Inbox[\s\S]*\(\/inbox\)/.test(await p.innerText('#pane-ctx')), await p.innerText('#pane-ctx'));
  L.ok('the page makes room from 1200px', await p.evaluate(() => document.getElementById('app').getBoundingClientRect().right - parseFloat(getComputedStyle(document.getElementById('app')).paddingRight) <= document.getElementById('pane').getBoundingClientRect().left + 1));
  // between 1200 and 1440px the sidebar gives the page its width while the pane is open
  const sideWidth = () => p.evaluate(() => Math.round(document.getElementById('side').getBoundingClientRect().width));
  await p.setViewportSize({ width: 1280, height: 900 }); await settle(p);
  L.ok('at 1280 the open pane narrows the sidebar to icons, each still named', await sideWidth() < 80 && await p.getAttribute('#side a[href="/board"]', 'title') === 'Board', `${await sideWidth()}`);
  await press(p);
  L.ok('and closing the pane gives the sidebar back', await sideWidth() > 200, `${await sideWidth()}`);
  await press(p);
  await p.setViewportSize({ width: 1440, height: 900 }); await settle(p);
  L.ok('at 1440 both stay whole', await sideWidth() > 200);
  const href = await p.getAttribute('.pane-head a', 'href');
  await press(p);
  L.ok('one press closes it', !await open(p) && await p.getAttribute('#pane-btn', 'aria-expanded') === 'false');
  await press(p);

  // A8: pane, thread, typed text and scroll stay over navigation
  await p.fill('#pane-chat-input', 'half a thought');
  await p.evaluate(() => { document.getElementById('pane-msgs').scrollTop = 40; }); await p.waitForTimeout(100);
  const top = await p.evaluate(() => document.getElementById('pane-msgs').scrollTop);
  await side(p, '/runs'); await settle(p);
  L.ok('the pane is open on the next page, drawn by the server', await open(p));
  L.ok('the typed text is still there', await p.inputValue('#pane-chat-input') === 'half a thought');
  L.ok('the thread is where it was', Math.abs(await p.evaluate(() => document.getElementById('pane-msgs').scrollTop) - top) < 2, `${top}`);
  L.ok('a page drawn with the pane does not steal the focus', await p.evaluate(() => document.activeElement.id !== 'pane-chat-input'));
  await press(p);
  L.ok('one press closes a pane the server drew open', !await open(p));
  await p.reload(); L.ok('and it stays closed', !await open(p));
  await press(p);
  await p.setViewportSize({ width: 1000, height: 800 }); await settle(p);
  L.ok('a resize does not close it', await open(p));
  await p.setViewportSize({ width: 1440, height: 900 }); await settle(p);

  // A10: the page line can be taken off and put back
  await p.click('#pane-ctx button');
  L.ok('the page can be taken off', await p.inputValue('#pane-ctx input') === '' && /not sent/.test(await p.innerText('#pane-ctx')));
  await p.reload(); await p.waitForSelector('#pane-ctx.off');
  L.ok('off lasts over a reload of the same page', await p.inputValue('#pane-ctx input') === '');
  await side(p, '/inbox'); await p.waitForSelector('#pane-ctx');
  L.ok('and another page starts with it on', await p.inputValue('#pane-ctx input') === '1');

  // A11: links of an answer
  L.ok('an external link opens a new tab', await (async () => { const [t] = await Promise.all([c.waitForEvent('page'), p.click('#pane-msgs .rich a[href^="https://example.org/guide"]')]); await t.close(); return true; })());
  await Promise.all([p.waitForURL(u => u.pathname === '/integrations/providers'), p.click('#pane-msgs .rich a[href="/integrations/providers"]')]);
  L.ok('an app link opens beside the pane at 1440', await open(p));

  // A10: a secret typed into the page is in no request of the pane
  await p.goto(L.B + '/integrations/providers/keyed/key');
  const secret = p.locator('#k-new');
  L.ok('the provider page has a key field', await secret.count() === 1);
  await secret.fill('SECRET-MARKER-49'); asked.length = 0;
  // the dialog-free way a message goes: Enter in the pane, with a picture
  await p.setInputFiles('#pane-attach-file', { name: 'a.png', mimeType: 'image/png', buffer: PNG });
  await p.fill('#pane-chat-input', 'What is this page for?');
  await p.press('#pane-chat-input', 'Shift+Enter');
  L.ok('Shift+Enter does not send', !asked.some(a => a.startsWith('POST')));
  await Promise.all([p.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/chat/')), p.press('#pane-chat-input', 'Enter')]);
  await p.waitForSelector('#pane-msgs .pics img');
  const post = asked.find(a => a.startsWith('BODY')) || '';
  L.ok('the send carries the page', /&page=\/integrations\/providers\/keyed\/key&/.test(post) && /&with_page=1(&|$)/.test(post) && /&file=a\.png(&|$)/.test(post), post);
  L.ok('no request of the pane holds the secret field value', !asked.some(a => a.includes('SECRET-MARKER-49')));
  L.ok('and the field on the page keeps it', await secret.inputValue() === 'SECRET-MARKER-49');
  L.ok('the field is empty after a send', await p.inputValue('#pane-chat-input') === '');
  L.ok('the thread is the pane’s own, no id twice', await p.locator('#pane-thread #pane-msgs #pane-msgl').count() === 1 && !(await twice(p)).length, (await twice(p)).join(' '));
  L.ok('the message says where it was sent from', await p.locator('#pane-msgs .mu-at a[href="/integrations/providers/keyed/key"]').count() === 1);

  // A9: the Chat page shows the same session, and a send with the page taken off stores none
  await p.click('#pane-ctx button'); await p.fill('#pane-chat-input', 'Without the page');
  await Promise.all([p.waitForResponse(r => r.request().method() === 'POST' && r.url().includes('/chat/')), p.click('#pane .send')]);
  await p.waitForSelector('#pane-msgs .mu-b:has-text("Without the page")');
  await p.goto(L.B + href);
  L.ok('no button and no pane on the Chat page itself', await p.locator('#pane-btn, #pane').count() === 0);
  L.ok('the Chat page shows what the pane sent', await p.locator('#msgs .mu-b:has-text("What is this page for?")').count() === 1);
  L.ok('one line says where from: the example and the one send', await p.locator('#msgs .mu-at').count() === 2, `${await p.locator('#msgs .mu-at').count()}`);
  await p.goto(L.B + '/inbox'); await p.waitForSelector('#pane-chat-form');
  L.ok('and the pane returns on the next page', await open(p));

  // another session, and a new one
  const first = await p.getAttribute('#pane-chat-form', 'hx-post');
  const stored = () => p.locator('.pane-head select option:not([value="new"])').count(), before = await stored(), at = p.url();
  await p.click('#pane-new');
  await p.waitForFunction(() => { const e = document.getElementById('pane-chat-form'); return e && e.getAttribute('hx-post').endsWith('/new'); });
  L.ok('New session starts an empty one, page line and all, and stays on the page', await p.locator('#pane-msgs .empty').count() === 1 && await p.locator('#pane-ctx').count() === 1 && p.url() === at);
  L.ok('and stores nothing yet', await stored() === before, `${await stored()} of ${before}`);
  await p.reload(); await p.waitForSelector('#pane-chat-form');
  L.ok('the new one is still shown on a reload', (await p.getAttribute('#pane-chat-form', 'hx-post')).endsWith('/new'));
  await p.fill('#pane-chat-input', 'a first message from the pane');
  await p.press('#pane-chat-input', 'Enter');
  await p.waitForSelector('#pane-msgs .mu-b:has-text("a first message from the pane")');
  L.ok('the first message stores the session and the head lists it', await stored() === before + 1 && await p.locator('#pane-msgs .mu-b:has-text("a first message from the pane")').count() === 1 && p.url() === at);
  // Stop in the pane is web/screens/chat/pane_test.go: with no engine a turn ends before it can be pressed
  L.ok('still no id twice', !(await twice(p)).length, (await twice(p)).join(' '));
  await p.click('#pane-new'); await p.waitForFunction(() => document.getElementById('pane-chat-form').getAttribute('hx-post').endsWith('/new'));
  L.ok('the sent text is not left behind as a draft of the next new session', await p.inputValue('#pane-chat-input') === '');
  await p.selectOption('.pane-head select', first.split('/').pop());
  await p.waitForFunction(f => { const e = document.getElementById('pane-chat-form'); return e && e.getAttribute('hx-post') === f; }, first);
  L.ok('the session choice goes back to the first', await p.locator('#pane-msgs .rich li').count() === 3);

  // the layers of the app are above the pane
  await p.goto(L.B + '/board/demo');
  await p.click('text=New card'); await p.waitForSelector('#ov-root .ov, .modal.show', { timeout: 5000 });
  L.ok('the New card layer lies above the pane', await p.evaluate(() => { const r = document.getElementById('pane').getBoundingClientRect(), e = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2); return !!e && !e.closest('#pane'); }));

  // keyboard only
  await p.goto(L.B + '/inbox'); await press(p); // close
  await p.focus('#pane-btn'); await p.keyboard.press('Enter'); await settle(p); await p.waitForSelector('#pane-chat-input');
  L.ok('Enter on the button opens it and the field has the focus', await open(p) && await p.evaluate(() => document.activeElement.id === 'pane-chat-input'));
  await p.keyboard.press('Escape'); await settle(p);
  L.ok('Escape closes it and the focus is back on the button', !await open(p) && await p.evaluate(() => document.activeElement.id === 'pane-btn'));
  await press(p);

  // the measures with the pane open, light and dark, desktop and phone
  const state = await c.storageState();
  for (const w of [1440, 1280, 1200, 390]) for (const scheme of ['light', 'dark']) {
    const x = await b.newContext({ viewport: { width: w, height: w > 800 ? 900 : 844 }, colorScheme: scheme, storageState: state, ...(w < 800 && L.NAME !== 'firefox' ? { isMobile: true, hasTouch: true } : {}) }), q = await x.newPage();
    await q.goto(L.B + '/inbox');
    // every screen of the sidebar, and pages one level in
    const paths = [...new Set([...await q.$$eval('#side a[href^="/"]', a => a.map(x => x.getAttribute('href'))), '/card/DEMO-901', '/card/DEMO-902', '/decisions?f=decided', '/integrations/providers/keyed', '/integrations/providers/keyed/models', '/agents/engineer/config', '/agents/researcher/config', '/projects/demo/settings', '/projects/demo/environment'])].filter(h => !h.startsWith('/chat/deputy-owner') && h !== '/logout');
    for (const path of paths) {
      await q.goto(L.B + path, { waitUntil: 'load' }); await q.waitForSelector('#pane.show #pane-chat-form'); await q.waitForTimeout(200);
      const s = (await readable.look(q)).map(readable.fmt), f = (await q.evaluate(over.measure)).map(over.fmt);
      L.ok(`${w}px ${scheme} ${path} with the pane open: nothing overflows or is crushed`, !f.length, f.slice(0, 5).join('; '));
      L.ok(`${w}px ${scheme} ${path} with the pane open: readable`, !s.length, s.slice(0, 4).join('; '));
    }
    await q.goto(L.B + '/inbox', { waitUntil: 'load' }); await q.screenshot({ path: `${L.OUT}/pane-${w}-${scheme}.png` });
    if (w < 800) {
      L.ok('phone: the pane is full width', await q.evaluate(() => Math.round(document.getElementById('pane').getBoundingClientRect().width) === innerWidth));
      await q.fill('#pane-chat-input', 'kept');
      await Promise.all([q.waitForURL(u => u.pathname === '/integrations/providers'), q.click('#pane-msgs .rich a[href="/integrations/providers"]')]);
      L.ok('below 1200 an app link closes the pane', !await open(q));
      await q.screenshot({ path: `${L.OUT}/header-${w}-${scheme}.png` });
      await press(q); await q.waitForSelector('#pane-chat-input');
      L.ok('and the typed text is kept', await q.inputValue('#pane-chat-input') === 'kept');
      await q.click('#pane .btn-close'); await settle(q);
      L.ok('the close button closes it', !await open(q));
      await press(q);
    }
    // the Chat page has no pane; its thread holds a failed turn's long line
    await q.goto(L.B + href, { waitUntil: 'load' });
    const chat = (await q.evaluate(over.measure)).map(over.fmt);
    L.ok(`${w}px ${scheme} the Chat page with a failed turn: nothing overflows or is crushed`, await q.locator('#msgl .badge').count() > 0 && !chat.length, chat.slice(0, 5).join('; '));
    await x.close();
  }

  // PAR-255: an alert session takes no message, so the button never opens on one; picked in the pane it is read there
  await p.goto(L.B + '/health');
  const look = await p.locator('a[href^="/chat/deputy-owner/"]').first().getAttribute('href'), lookID = look.split('/').pop();
  const writable = () => p.waitForFunction(() => { const i = document.getElementById('pane-chat-input'); return !!i && i.offsetParent !== null && document.activeElement === i; }, null, { timeout: 5000 }).then(() => true, () => false);
  const reading = () => p.waitForFunction(id => { const s = document.querySelector('.pane-head select'), i = document.getElementById('pane-chat-input'), t = document.getElementById('pane').innerText; return !!s && s.value === id && !!i && i.offsetParent === null && /It can be read, not written to/.test(t) && /I looked at the alert/.test(t); }, lookID, { timeout: 5000 }).then(() => true, () => false);
  const pick = async () => { await p.selectOption('.pane-head select', lookID); return reading(); };
  if (await open(p)) await press(p);
  await p.goto(L.B + look); await p.goto(L.B + '/inbox'); await press(p);
  L.ok('after an alert session was read on the Chat page, the button opens a field with the focus', await writable() && await p.inputValue('.pane-head select') !== lookID);
  L.ok('an alert session picked in the list is read in the pane', await pick());
  await side(p, '/runs'); await settle(p);
  L.ok('and it is still shown on the next page, the pane left open', await reading());
  await press(p); await press(p);
  L.ok('closed and pressed on the same page: a field with the focus', await writable());
  await pick(); await press(p);
  await p.goto(L.B + '/inbox'); await press(p);
  L.ok('closed and pressed on the next page: a field with the focus', await writable());

  // nothing typed stays behind after sign out
  await p.goto(L.B + '/inbox'); await p.waitForSelector('#pane-chat-input'); await p.fill('#pane-chat-input', 'private');
  await p.evaluate(() => document.querySelector('form[action="/logout"]').requestSubmit()); await p.waitForURL(u => u.pathname === '/login');
  const left = await p.evaluate(() => Object.keys(sessionStorage).filter(k => k.startsWith('ao.pane.'))), ck = (await c.cookies()).filter(k => k.name.startsWith('ao_pane')).map(k => k.name);
  L.ok('sign out leaves no draft and no pane cookie', !left.length && !ck.length, left.concat(ck).join(' '));
  L.ok('no console error', !errors.length, errors.slice(0, 4).join('; '));
  await L.done(b);
})();
