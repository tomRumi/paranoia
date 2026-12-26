// What is written in the chat is never lost, and a request that fails says why (PAR-189), on the Chat page and in the pane. Needs BASE, LOGIN, PASSWORD, PW_CORE, CHROMIUM and the example data:
// testdb ci/ui/run.sh test t_chattext.js
// No engine and no podman there: 502 and "no connection" are made by the browser, signing out is real, and a deleted session is a request sent to a session number that is not there.
'use strict';
const L = require('./lib.js'), { execFileSync } = require('child_process');
const sql = q => execFileSync('psql', [process.env.AO_DSN, '-qAt', '-v', 'ON_ERROR_STOP=1', '-c', q], { encoding: 'utf8' }).trim().split('\n')[0];
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
const pic = { name: 'shot.png', mimeType: 'image/png', buffer: PNG };
const SEND = '**/chat/deputy-owner/*';

(async () => {
  const b = await L.launch(), errors = [];
  const newPage = async c => { const p = await c.newPage(); p.on('pageerror', e => errors.push(e.message)); return p; };
  const c = await b.newContext({ viewport: { width: 1440, height: 900 } }), p = await newPage(c);
  await L.login(p); await L.left(p);

  const field = (x = '') => `#${x}chat-input`;
  const value = (x = '') => p.inputValue(field(x));
  const focused = (x = '') => p.evaluate(i => document.activeElement.id === i, x + 'chat-input');
  const line = () => p.locator('.chat-err');
  const mine = () => p.locator('.msgs .mu-b').allInnerTexts();
  const sent = async (text, x = '') => { await p.locator(`#${x}msgs .mu-b`, { hasText: text }).waitFor(); await L.sleep(300); };
  const pictures = (x = '') => p.locator(`#${x}chat-picked .pk-t`).count();

  // Enter sends, Shift+Enter is a new line, and the focus stays in the field
  await p.goto(L.B + '/chat/deputy-owner/new');
  await p.fill(field(), 'first line'); await p.press(field(), 'Shift+Enter'); await p.keyboard.type('second line');
  L.ok('Shift+Enter is a new line', await value() === 'first line\nsecond line');
  await p.press(field(), 'Enter'); await sent('second line');
  L.ok('Enter sends and empties the field', await value() === '', await value());
  L.ok('after sending the focus is in the field', await focused());
  const session = new URL(p.url()).pathname;
  L.ok('the session has its address', /\/chat\/deputy-owner\/\d+$/.test(session), session);

  // a failed send keeps the text, the picture and the thread, and says why
  const before = (await mine()).length;
  await p.fill(field(), 'kept over a 502'); await p.setInputFiles('#attach-file', pic);
  await p.route(SEND, r => r.request().method() === 'POST' ? r.fulfill({ status: 502, contentType: 'text/html', body: '<h1>Bad gateway</h1>' }) : r.fallback());
  await p.click('#chat-form button.send'); await line().waitFor();
  L.ok('502: the line says the server did not answer', /did not answer/.test(await line().innerText()), await line().innerText());
  L.ok('502: text, picture and thread stay', await value() === 'kept over a 502' && await pictures() === 1 && (await mine()).length === before);
  L.ok('the line is an alert beside the field, once', await line().getAttribute('role') === 'alert' && await line().count() === 1);
  await p.screenshot({ path: `${L.OUT}/chattext-502.png` });
  await L.sleep(4500); // two polls
  L.ok('the poll does not take the line of a failed send away', await line().count() === 1);
  await p.unroute(SEND);
  await p.route(SEND, r => r.request().method() === 'POST' ? r.abort('connectionrefused') : r.fallback());
  await p.click('#chat-form button.send'); await L.sleep(800);
  L.ok('no connection: the same words, the text stays', /did not answer/.test(await line().innerText()) && await value() === 'kept over a 502');
  await p.unroute(SEND);

  // signed out: a link to sign in, and the same form sends afterwards
  const cookies = await c.cookies();
  await c.clearCookies();
  await p.click('#chat-form button.send'); await p.locator('.chat-err a[href="/login"]').waitFor();
  L.ok('signed out: the line says so and links to the sign-in', /signed out/.test(await line().innerText()));
  L.ok('signed out: text and picture stay', await value() === 'kept over a 502' && await pictures() === 1);
  await c.addCookies(cookies);
  await p.click('#chat-form button.send'); await sent('kept over a 502');
  L.ok('signed in again: it is sent, the field and the picture go, the line too', await value() === '' && await pictures() === 0 && await line().count() === 0);

  // Stop and End keep what was not sent. A turn often fails at once here: with none waiting, the Stop button is added as the thread draws it (chat/thread.go "stop") and asks the real endpoint
  await p.evaluate(() => {
    if (document.getElementById('stop-session')) return;
    const t = document.createElement('template'), at = location.pathname;
    t.innerHTML = `<button type="button" id="stop-session" hx-status:4xx="swap:none" hx-status:5xx="swap:none" hx-post="${at}/stop" hx-include="#chat-input" hx-target="#thread" hx-swap="outerHTML">Stop</button>`;
    document.getElementById('msgl').appendChild(t.content); htmx.process(document.getElementById('stop-session'));
  });
  await p.fill(field(), 'typed before Stop'); await p.setInputFiles('#attach-file', pic);
  await p.click('#stop-session'); await p.locator('#stop-session').waitFor({ state: 'detached' }); await L.sleep(400);
  L.ok('after Stop the text and the picture are still there', await value() === 'typed before Stop' && await pictures() === 1, await value());
  L.ok('after Stop the focus is in the field', await focused());
  await p.click('#end-session'); await p.locator('#ended').waitFor(); await L.sleep(400);
  L.ok('after End session the text and the picture are still there', await value() === 'typed before Stop' && await pictures() === 1, await value());
  L.ok('after End session the focus is in the field', await focused());
  await p.fill(field(), '');

  // the session was deleted elsewhere: the thread says so and keeps the text; Send starts a new one. Deleting needs podman here, so the request is sent to a session
  // that does not exist, which the server answers as it answers a deleted one (chat/gone.go)
  const away = url => url.replace(/\/chat\/deputy-owner\/\d+/, '/chat/deputy-owner/999999');
  await p.goto(L.B + session);
  await p.fill(field(), 'for a session that went'); await p.setInputFiles('#attach-file', pic);
  await p.route(SEND, r => r.request().method() === 'POST' ? r.continue({ url: away(r.request().url()) }) : r.fallback());
  await p.click('#chat-form button.send'); await p.locator('#chat-form .chat-err', { hasText: 'deleted' }).waitFor(); await L.sleep(400);
  await p.unroute(SEND);
  await p.screenshot({ path: `${L.OUT}/chattext-deleted.png` });
  L.ok('a deleted session says so and keeps the text and the picture', await value() === 'for a session that went' && await pictures() === 1, await value());
  L.ok('and offers a new session at its address', new URL(p.url()).pathname === '/chat/deputy-owner/new');
  await p.click('#chat-form button.send'); await sent('for a session that went');
  L.ok('Send then starts a new session with it', /\/chat\/deputy-owner\/\d+$/.test(new URL(p.url()).pathname) && await value() === '');

  // the same, found by the poll while an answer is awaited
  await p.goto(L.B + session);
  await p.fill(field(), 'typed while it went');
  await p.evaluate(() => {
    const t = document.createElement('template');
    t.innerHTML = '<div id="probe-poll" class="msgl" hx-status:4xx="swap:none" hx-status:5xx="swap:none" hx-get="/chat/deputy-owner/999999/thread" hx-trigger="load" hx-target="#msgs" hx-swap="innerHTML"></div>';
    document.getElementById('msgl').appendChild(t.content); htmx.process(document.getElementById('probe-poll'));
  });
  await p.locator('#gone-new').waitFor();
  L.ok('the poll says the session was deleted and leaves the field alone', await value() === 'typed while it went');
  await p.click('#gone-new'); await p.waitForURL(u => u.pathname === '/chat/deputy-owner/new'); await L.sleep(400);
  L.ok('New session carries the typed text', await value() === 'typed while it went' && await focused(), await value());

  // the pane
  await p.goto(L.B + '/inbox'); await p.click('#pane-btn'); await p.waitForSelector('#pane-chat-input');
  await p.selectOption('.pane-head select', 'new').catch(() => p.click('#pane-new')); await L.sleep(500);
  await p.fill(field('pane-'), 'from the pane'); await p.press(field('pane-'), 'Enter'); await sent('from the pane', 'pane-');
  L.ok('pane: Enter sends, the focus stays', await value('pane-') === '' && await focused('pane-'));
  await p.fill(field('pane-'), 'pane text kept');
  await p.route(SEND, r => r.request().method() === 'POST' ? r.fulfill({ status: 502, body: '' }) : r.fallback());
  await p.click('#pane-chat-form button.send'); await line().waitFor();
  L.ok('pane: a failed send keeps the text and says why', await value('pane-') === 'pane text kept' && /did not answer/.test(await line().innerText()));
  await p.unroute(SEND);
  await p.route(SEND, r => r.request().method() === 'POST' ? r.continue({ url: away(r.request().url()) }) : r.fallback());
  await p.click('#pane-chat-form button.send'); await p.locator('#pane-chat-form .chat-err', { hasText: 'deleted' }).waitFor(); await L.sleep(400);
  await p.unroute(SEND);
  L.ok('pane: a deleted session says so and keeps the text', await value('pane-') === 'pane text kept', await value('pane-'));
  await p.reload(); await p.waitForSelector('#pane-chat-input'); await L.sleep(400);
  L.ok('pane: it is still the draft after a reload', await value('pane-') === 'pane text kept', await value('pane-'));

  // a long thread in the pane: what the server itself refuses is said above the field, not among the messages out of sight
  for (let i = 1; i <= 6; i++) {
    await p.fill(field('pane-'), `long ${i}\n` + 'line\n'.repeat(12)); await p.press(field('pane-'), 'Enter'); await sent(`long ${i}`, 'pane-');
  }
  await p.fill(field('pane-'), 'with a file that is no picture');
  await p.setInputFiles('#pane-attach-file', { name: 'x.png', mimeType: 'image/png', buffer: Buffer.from('not a picture') });
  await p.click('#pane-chat-form button.send'); await p.locator('#pane-chat-form .chat-err').waitFor(); await L.sleep(2500);
  const seen = await p.evaluate(() => {
    const r = document.querySelector('#pane-chat-form .chat-err').getBoundingClientRect(), t = document.getElementById('pane-chat-input').getBoundingClientRect();
    const m = document.getElementById('pane-msgs');
    return { top: r.top, gap: t.top - r.bottom, height: innerHeight, long: m.scrollHeight - m.clientHeight };
  });
  await p.screenshot({ path: `${L.OUT}/chattext-refused-pane.png` });
  L.ok('pane: the thread is long', seen.long > 200, JSON.stringify(seen));
  L.ok('pane: a refused file is explained on screen, right above the field', seen.top >= 0 && seen.gap >= 0 && seen.gap < 40 && seen.top < seen.height, JSON.stringify(seen));
  L.ok('pane: and the text is kept', await value('pane-') === 'with a file that is no picture', await value('pane-'));
  L.ok('the reason is said once', await line().count() === 1);

  // a reason goes once the next button works, and the poll does not take away why a file was refused. Two held writes, the first decided elsewhere; a waiting message makes the thread poll
  const id = session.split('/').pop(), run = sql('SELECT min(id) FROM ao.runs');
  for (const x of ['', 'pane-']) {
    const held = () => sql(`INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args) VALUES (${id},${run},'toolserver','site','update_page','{}') RETURNING id`);
    const gone = held(), good = held();
    if (x) { await p.goto(L.B + '/inbox'); await p.waitForSelector('#pane-chat-input'); await p.selectOption('.pane-head select', id); }
    else await p.goto(L.B + session);
    await p.locator(`#${x}proposal-drop-${good}`).waitFor();
    sql(`UPDATE ao.proposals SET status='dropped' WHERE id=${gone}`);
    await p.click(`#${x}proposal-drop-${gone}`); await p.locator(`#${x}chat-form .chat-err`, { hasText: 'already decided' }).waitFor();
    await p.click(`#${x}proposal-drop-${good}`); await p.locator(`#${x}proposal-drop-${good}`).waitFor({ state: 'detached' }); await L.sleep(400);
    L.ok(`${x || 'page '}a reason goes when the next button works`, await line().count() === 0, (await line().allInnerTexts()).join());
    const waiting = sql(`INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT ${id},'user','waiting',id FROM ao.users WHERE login='uitest' RETURNING id`);
    await p.reload(); await p.locator(`#${x}msgl[hx-get]`).waitFor();
    await p.setInputFiles(`#${x}attach-file`, { name: 'x.png', mimeType: 'image/png', buffer: Buffer.from('not a picture') });
    await p.click(`#${x}chat-form button.send`); await p.locator(`#${x}chat-form .chat-err`).waitFor(); await L.sleep(4500); // two polls
    L.ok(`${x || 'page '}a refused file is still explained after a poll`, await line().count() === 1 && await p.locator(`#${x}msgl[hx-get]`).count() === 1);
    sql(`DELETE FROM ao.messages WHERE id=${waiting}`);
  }

  // a phone: Enter is a new line, and a long failure is read whole
  const m = await b.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true }), q = await newPage(m);
  await L.login(q); await L.left(q);
  await q.goto(L.B + '/chat/deputy-owner/new');
  await q.fill(field(), 'one'); await q.press(field(), 'Enter'); await q.keyboard.type('two'); await L.sleep(400);
  L.ok('phone: Enter is a new line', await q.inputValue(field()) === 'one\ntwo' && await q.locator('.msgs .mu-b').count() === 0);
  await q.click('#chat-form button.send');
  await q.locator('.msgl .badge.spill', { hasText: 'could not start' }).waitFor();
  const wide = await q.evaluate(() => {
    const s = document.querySelector('.msgl .badge.spill');
    return { right: s.getBoundingClientRect().right, over: s.scrollWidth - s.clientWidth, page: document.documentElement.scrollWidth, width: innerWidth };
  });
  await q.screenshot({ path: `${L.OUT}/chattext-failed-390.png` });
  L.ok('390px: a failed turn\'s message is inside the screen, not cut', wide.right <= wide.width && wide.over <= 0 && wide.page <= wide.width, JSON.stringify(wide));

  L.ok('no script error', !errors.length, errors.join(' | '));
  await L.done(b);
})().catch(e => { console.log('FAIL', e.message); process.exit(1); });
