// Chat sessions by keyboard alone, at 1440 and 390 px: rename, the delete question, end, archived, delete, and on the phone the Sessions panel. Every step checks that the focus can be seen.
// It needs the sessions of ci/ui/example.sql: testdb ci/ui/run.sh test t_sessions.js
const L = require('./lib.js');

const seen = p => p.evaluate(() => { const e = document.activeElement, s = e && getComputedStyle(e); return !!s && ((s.outlineStyle !== 'none' && parseFloat(s.outlineWidth) > 0) || s.boxShadow !== 'none'); });
const label = p => p.evaluate(() => document.activeElement.getAttribute('aria-label') || document.activeElement.id || document.activeElement.textContent.trim());
// press Tab until the focus is on the element the selector names
async function tab(p, sel, name) {
  for (let i = 0; i < 90; i++) {
    if (await p.evaluate(s => document.activeElement.matches(s), sel)) { L.ok(name + ': reached by Tab, focus visible', await seen(p), await label(p)); return; }
    await p.keyboard.press('Tab');
  }
  L.ok(name + ': reached by Tab', false, 'focus on ' + await label(p));
  throw new Error('not reachable: ' + sel);
}
// open the actions of one session and pick an item of its menu
async function pick(p, id, item, at) {
  await tab(p, '#session-menu-' + id, at + ' actions of session ' + id);
  await p.keyboard.press('Enter');
  await p.locator('#session-menu-' + id + ' + .dropdown-menu.show').waitFor();
  await p.keyboard.press('ArrowDown');
  if (item === 'Delete') await p.keyboard.press('ArrowDown');
  L.ok(at + ' menu item ' + item + ' has the focus', (await label(p)).startsWith(item + ' session '), await label(p));
  await p.keyboard.press('Enter');
}
const own = p => p.$$eval('#sessions > .cs-row .cs-m', a => a.map(e => e.id.replace('session-menu-', '')));

(async () => {
  const b = await L.launch();
  try {
    for (const at of ['1440', '390']) {
      const phone = at === '390';
      const c = phone ? await b.newContext({ viewport: { width: 390, height: 844 } }) : await b.newContext({ viewport: { width: 1440, height: 900 } });
      const p = await c.newPage(), errors = [];
      p.on('pageerror', e => errors.push(e.message));
      await L.login(p); await L.left(p);
      const open = async () => { if (!phone) return; await tab(p, '#sessions-open', at + ' Sessions button'); await p.keyboard.press('Enter'); await p.locator('#chat-side.show').waitFor(); await L.sleep(400); };
      await p.goto(L.B + '/chat/engineer'); await open();
      // at 1440 two open sessions; on the phone the open one and one that ended (1440 ended one), which is under Archived
      const ids = await own(p), first = ids[0], second = phone ? (await p.$$eval('#archived .cs-m', a => a[0] && a[0].id.replace('session-menu-', ''))) : ids[1];
      L.ok(at + ' two sessions of the user to work with', !!first && !!second && first !== second);
      const unfold = async () => { if (!phone) return; await tab(p, '#archived > summary', at + ' Archived'); await p.keyboard.press('Enter'); };

      // rename, and Escape leaving a rename as it was
      await pick(p, first, 'Rename', at);
      await p.locator('#session-title').waitFor();
      await p.keyboard.press('Escape');
      await p.locator('#session-menu-' + first).waitFor();
      L.ok(at + ' Escape leaves the rename, focus back on the actions', await p.evaluate(i => document.activeElement.id === 'session-menu-' + i, first), await label(p));
      await p.keyboard.press('Enter'); await p.locator('#session-menu-' + first + ' + .dropdown-menu.show').waitFor();
      await p.keyboard.press('ArrowDown'); await p.keyboard.press('Enter');
      await p.locator('#session-title').waitFor();
      const name = 'Renamed at ' + at;
      await p.keyboard.press('Control+a'); await p.keyboard.type(name); await p.keyboard.press('Enter');
      await p.locator(`[data-session="${first}"] .cs-l`, { hasText: name }).waitFor();
      await p.reload(); await open();
      L.ok(at + ' the name stays after a reload', (await p.textContent(`[data-session="${first}"] .cs-l`)) === name);

      // the delete question, cancelled
      await unfold();
      await pick(p, second, 'Delete', at);
      await p.locator('#delete-session').waitFor(); await L.sleep(400);
      const q = await p.textContent('#session-modal');
      L.ok(at + ' the question says what goes, what stays and the backups', /Deleted now/.test(q) && /Stays:/.test(q) && /daily and \d+ weekly/.test(q));
      await p.keyboard.press('Escape');
      await p.locator('#session-modal').waitFor({ state: 'hidden' }); await L.sleep(400);
      L.ok(at + ' focus returns after the question', await p.evaluate(s => document.activeElement.matches(s), phone ? '#sessions-open' : '#session-menu-' + second), await label(p));

      if (!phone) {
        // end the open session: it goes under Archived and can be opened and renamed there
        await p.goto(L.B + '/chat/engineer/' + first);
        await p.fill('#chat-input', 'not sent yet'); // End session keeps what was typed
        await tab(p, '#end-session', at + ' End session');
        await p.keyboard.press('Enter');
        await p.locator('#ended').waitFor(); await L.sleep(400);
        L.ok(at + ' ending leaves one thread and one message box', (await p.locator('#thread').count()) === 1 && (await p.locator('#chat-input').count()) === 1);
        L.ok(at + ' focus goes to the message field', await p.evaluate(() => document.activeElement.id === 'chat-input'), await label(p));
        L.ok(at + ' the unsent text is still in the field', await p.inputValue('#chat-input') === 'not sent yet', await p.inputValue('#chat-input'));
        await p.fill('#chat-input', '');
        L.ok(at + ' the ended session is under Archived', (await p.locator(`#archived [data-session="${first}"]`).count()) === 1);
        L.ok(at + ' writing is offered to open it again', /opens it again/.test(await p.textContent('#ended')));
        await p.goto(L.B + '/chat/engineer');
        L.ok(at + ' Archived is closed on another session', !(await p.evaluate(() => document.querySelector('#archived').open)));
        await tab(p, '#archived > summary', at + ' Archived');
        await p.keyboard.press('Enter');
        await pick(p, first, 'Rename', at);
        await p.locator('#session-title').waitFor();
        L.ok(at + ' an archived session can be renamed', true);
      } else {
        // delete for real
        await p.goto(L.B + '/chat/engineer'); await open();
        await unfold();
        await pick(p, second, 'Delete', at);
        await p.locator('#delete-session').waitFor(); await L.sleep(400);
        await tab(p, '#delete-session', at + ' Delete session button');
        await Promise.all([p.waitForNavigation(), p.keyboard.press('Enter')]);
        L.ok(at + ' the deleted session is gone from the list', (await p.locator(`[data-session="${second}"]`).count()) === 0);
        const r = await p.goto(L.B + '/chat/engineer/' + second);
        L.ok(at + ' its address answers not found', r.status() === 404, String(r.status()));
        await p.goto(L.B + '/chat/engineer');
        L.ok(at + ' the page does not scroll sideways', await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      }
      L.ok(at + ' no script error', errors.length === 0, errors.join('; '));
      await c.close();
    }
  } catch (e) { L.ok('the test ran to its end', false, e.message.split('\n')[0]); }
  await L.done(b);
})();
