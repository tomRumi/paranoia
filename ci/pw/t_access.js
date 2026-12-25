// A session about a project (PAR-110), at 1440 and 390 px: the project chosen at New session, the request, typed text kept while the thread redraws itself, Allow, Refuse and Take back.
// It needs the session of ci/ui/example.sql and a fresh app: testdb ci/ui/run.sh test t_access.js
const L = require('./lib.js');

const overflow = p => p.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);

(async () => {
  const b = await L.launch();
  try {
    const c = await b.newContext({ viewport: { width: 1440, height: 900 } });
    const p = await c.newPage(), errors = [];
    p.on('pageerror', e => errors.push(e.message));
    await L.login(p); await L.left(p);
    await p.goto(L.B + '/chat/architect');
    L.ok('the project is named at the top', (await p.textContent('#about')).includes('About project demo'));
    L.ok('the allowed server is listed with Take back', await p.locator('#about .chat-allowed li').count() === 1);
    L.ok('two requests wait', await p.locator('[data-request]').count() === 2);
    const shop = p.locator('[data-request]', { hasText: 'live-shop (demo_shop)' }), box = p.locator('[data-request]', { hasText: 'demo_box' });
    const shopText = await shop.textContent();
    L.ok('a request shows what, the project, why and that it is read only', ['in project demo', 'not yet shipped', 'Read only'].every(s => shopText.includes(s)), shopText);
    const boxText = await box.textContent();
    L.ok('the SSH request shows user, host and fingerprint', ['SSH as deploy on box.example.org:22', 'SHA256:'].every(s => boxText.includes(s)), boxText);

    // Allow without a login: the line stays in the thread and the next answer starts; the other request's typed text stays while the thread is redrawn
    await shop.getByRole('button', { name: 'Allow for this session' }).click();
    await p.locator('.chat-access', { hasText: 'allowed live-shop (demo_shop) for this session, read only' }).waitFor();
    await box.locator('textarea').fill('typed but not sent');
    await box.locator('textarea').focus();
    let polls = 0;
    p.on('request', r => { if (r.url().endsWith('/thread')) polls++; });
    await L.sleep(5000);
    L.ok('the thread was redrawn', polls >= 1, polls);
    L.ok('typed text is still there after the redraws', await box.locator('textarea').inputValue() === 'typed but not sent');
    L.ok('and the focus too', await p.evaluate(() => document.activeElement.name === 'ssh_key'));
    L.ok('both are listed as allowed', await p.locator('#about .chat-allowed li').count() === 2);

    await box.getByRole('button', { name: 'Refuse' }).click();
    await p.locator('.chat-access', { hasText: 'refused SSH as deploy' }).waitFor();
    L.ok('no request waits', await p.locator('[data-request]').count() === 0);

    let asked = '';
    p.once('dialog', d => { asked = d.message(); d.accept(); });
    await p.getByRole('button', { name: 'Take back demo_tracker' }).click();
    await p.locator('.chat-access', { hasText: 'taken back: demo_tracker' }).waitFor();
    L.ok('the dialog says a sent command cannot be recalled', asked.includes('cannot be recalled'), asked);
    L.ok('one is left allowed', await p.locator('#about .chat-allowed li').count() === 1);
    L.ok('nothing wider than the window at 1440', await overflow(p) <= 0);

    await p.setViewportSize({ width: 390, height: 844 });
    await p.goto(L.B + '/chat/architect');
    L.ok('nothing wider than the window at 390', await overflow(p) <= 0);
    L.ok('Take back is on the phone too', await p.locator('#about .chat-allowed button').isVisible());

    // the project is chosen at New session; none is the default, and a session cannot change it afterwards
    await p.goto(L.B + '/chat/researcher/new');
    L.ok('none is chosen by default', await p.locator('select[name=about]').inputValue() === '');
    await p.selectOption('select[name=about]', { label: 'project demo' });
    await p.fill('textarea[name=text]', 'What is in the shop?');
    await p.click('button.send');
    await p.locator('#about', { hasText: 'About project demo' }).waitFor();
    L.ok('an open session has no project choice', await p.locator('select[name=about]').count() === 0);
    L.ok('no script error', errors.length === 0, errors.join('; '));
  } catch (e) { L.ok('the test ran to its end', false, e.message); }
  await L.done(b);
})();
