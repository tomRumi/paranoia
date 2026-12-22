// j2: connect the outside world (release plan 2026-11-20, journey 2): a model provider, a code host, a skill source, a tool server and a credential. Each has a Check
// that answers green, or red with a plain-words reason and what to do. The green half reuses the acceptance's steps (steps.js); the red half sets up one broken thing
// of a kind on purpose, reads its Check and takes it away again (a destructive action: it must ask first).
'use strict';
const S = require('../steps.js'), { judgeRed, redReason } = require('./words.js'), { fixLinksOf } = require('./rules.js');

const id = 'j2', title = 'Connect the outside world';

// removeConfirmed presses a Remove button, says whether the page asked first and answers it, and says whether the object is gone: the checklist's "destructive actions confirm".
// Asking is the product's Remove dialog (a Bootstrap modal, #remove-modal, whose #remove-go posts and goes back to the list) or a native confirm. The dialog's button counts only when
// it is on (it stays off while a holder needs a replacement), and the object counts as removed only when the button is no longer on the page it went back to.
const CONFIRM_BTN = '.modal.show #remove-go, dialog[open] button, [role=alertdialog] button';
async function removeConfirmed(c, sel) {
  const { page } = c;
  if (!(await page.locator(sel).count())) return { removed: false, asked: false, why: `no Remove button (${sel})` };
  let asked = false;
  const onDialog = d => { asked = true; d.accept(); };
  page.on('dialog', onDialog);
  try {
    await page.locator(sel).first().click();
    await page.waitForLoadState('load');
    const btn = page.locator(CONFIRM_BTN).filter({ hasText: /remove|release|yes|confirm|delete/i }).first();
    await btn.waitFor({ timeout: 3000 }).catch(() => {});
    if (await btn.count()) {
      asked = true;
      for (let i = 0; i < 20 && !(await btn.isEnabled()); i++) await page.waitForTimeout(250);
      if (!(await btn.isEnabled())) return { removed: false, asked, why: 'the dialog asked, but its Remove stays off (Remove did not go on)' };
      await Promise.all([page.waitForNavigation({ timeout: 15000 }).catch(() => {}), btn.click()]);
      await page.waitForLoadState('load'); await page.waitForTimeout(500);
    }
  } finally { page.off('dialog', onDialog); }
  const left = await page.locator(sel).count();
  return left ? { removed: false, asked, why: `the Remove button (${sel}) is still on ${c.here()} after the answer` } : { removed: true, asked };
}
// fixLinks: every red Check must link to the page that fixes it: the links inside the element that holds the red words, or inside its own row or card (the nearest row,
// list item, table row or card that holds it). Never its parent at large: a banner passes on the links of a neighbouring card or of the page only by accident.
const FIX_SCOPE = '.sr, tr, li, article, .card, [data-credential], [data-code-host], [data-skill-source], [data-provider]';
async function fixLinks(c, sel) {
  const hrefs = await c.page.locator(sel).first().evaluate((e, scope) => { const own = e.closest(scope) || e; return [...new Set([...e.querySelectorAll('a[href]'), ...own.querySelectorAll('a[href]')])].map(a => a.getAttribute('href')); }, FIX_SCOPE).catch(() => []);
  return fixLinksOf(hrefs, c.here());
}
const linkNote = l => l.length ? '' : '; the red Check links to no page that fixes it';
const confirmNote = r => !r.removed ? `; could not take it away: ${r.why}` : r.asked ? '' : '; Remove took it away without asking first';

// credentialCheck is step 2.5: press Check on the credential of 2.4 (c.made.tool) on the Credentials page and read what it answers. Green (a use answers "ok") passes. Red passes only
// when its words are plain (no internal terms, say what to do) and a link in its row goes to the page that fixes it. A credential nothing uses answers neither, and a page with no
// Check button has nothing to press: both are BLOCKED, with what the owner met.
async function credentialCheck(c) {
  const { page } = c, name = c.made.tool;
  await c.go('/integrations/credentials');
  const check = page.locator(`[data-credential="${name}"] button, [data-credential="${name}"] a`).filter({ hasText: /check|test|verify/i });
  if (!(await check.count())) return { status: 'BLOCKED', reason: `the credential ${name} has no Check: the page shows its versions only, nothing says whether the value works or where it is used` };
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && /\/integrations\/credentials\/check$/.test(r.url()), { timeout: 60000 }), check.first().click()]);
  await page.waitForLoadState('load');
  const rows = page.locator(`[data-credential="${name}"] [data-cred-use], [data-cred-use]`);
  const n = await rows.count();
  if (!n) {
    const said = (await page.locator('[data-nothing], [data-cred-checked]').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
    return { status: 'BLOCKED', reason: `the Check of ${name} answered neither green nor red${/nothing uses/i.test(said) ? ': nothing uses it, so there is nothing to check it against' : ''}: "${said.slice(0, 200)}"` };
  }
  const out = [], bad = [];
  for (let i = 0; i < n; i++) {
    const row = rows.nth(i), ok = await row.locator('.spill.ok').count(), red = await row.locator('.spill.bad').count();
    const words = (await row.innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
    if (ok && !red) { out.push(`green: ${words.slice(0, 120)}`); continue; }
    if (!red) { bad.push(`a use of ${name} answered neither green nor red: "${words.slice(0, 160)}"`); continue; }
    const j = judgeRed(words.replace(/^.*?failed\s*/i, '')), hrefs = await row.locator('a[href]').evaluateAll(as => as.map(a => a.getAttribute('href')));
    const fix = fixLinksOf(hrefs.slice(1), c.here());   // the first link names the use (a tool server); the others are the fix
    if (!j.ok) bad.push(redReason(`the Check of ${name}`, j));
    else if (!fix.length) bad.push(`the Check of ${name} failed in plain words but links to no page that fixes it: "${j.said.slice(0, 160)}"`);
    else out.push(`red: "${j.said.slice(0, 160)}", fix: ${fix.join(', ')}`);
  }
  const red = out.some(x => x.startsWith('red')) || bad.length > 0;
  return bad.length ? { status: 'BLOCKED', red, reason: bad.join('; ') } : { status: 'PASS', red, reason: out.join('; ') };
}

async function run(J) {
  const { c, page } = J, step = (n, name, fn, o) => J.step(id, n, name, fn, o), signed = ['1.4'];
  const bad = { provider: `jr-bad-${c.SLUG}`, tool: `acc_bad_${c.SLUG.replace(/[^a-z0-9]/g, '_')}`, source: `jr-bad-src-${c.SLUG}`.slice(0, 31) };

  // 2.1 a model provider: added from the installed modules, Check answers ok, the agent page offers it
  await step('2.1', 'model provider: add and Check', () => S.provider(c), { needs: signed });

  // 2.2 a provider whose key is wrong (OpenRouter, a made-up key): its Check answers red with a reason in plain words and what to do; then Remove asks first
  await step('2.2', 'model provider: a failing Check says why and what to do', async () => {
    const st = await c.go('/integrations/providers/new?module=openrouter');
    if (st !== 200 || !(await page.locator('#prov-add-form').count())) return { status: 'BLOCKED', reason: `no OpenRouter add form (HTTP ${st})` };
    await page.fill('#p-name', bad.provider);
    if (await page.locator('#p-key').count()) await page.fill('#p-key', 'made-up-key-of-journey-2');
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/providers'), { timeout: 60000 }), page.click('#prov-add-save')]);
    await page.waitForLoadState('load');
    const words = (await page.locator('#prov-detail [data-check], #prov-refusal, .refuse').first().innerText().catch(() => '')).replace(/\s+/g, ' ');
    const red = await page.locator('#prov-detail [data-check] .bad, #prov-detail .spill.bad, #prov-refusal, .refuse').count();
    await J.audit.check(`${id} 2.2 red`, { again: true });
    const j = judgeRed(words), fix = await fixLinks(c, '#prov-detail [data-check], #prov-refusal, .refuse'), rm = await removeConfirmed(c, '#prov-remove');
    if (!red && /\bok\b/.test(words)) return { status: 'BLOCKED', words, reason: `a made-up OpenRouter key was checked ok: "${words}"` };
    return { status: j.ok && rm.asked && fix.length ? 'PASS' : 'BLOCKED', words, judge: j, fix_links: fix, remove: rm, reason: (j.ok ? `red: "${j.said.slice(0, 200)}", fix: ${fix.join(', ') || 'none'}` : redReason('OpenRouter with a made-up key', j)) + linkNote(fix) + confirmNote(rm) };
  }, { needs: signed });

  // 2.3 the code host the install registered (the bundled Forgejo and its bot), checked
  await step('2.3', 'code host: registered and checked', () => S.codeHost(c), { needs: signed });

  // 2.4 a shared credential (the test tool server's bearer), version 1
  await step('2.4', 'credential: add a shared credential', () => S.toolCredential(c), { needs: signed });

  // 2.6 the test tool server, signed in with that credential, Check ok
  await step('2.6', 'tool server: add and Check', () => S.httpToolServer(c), { needs: ['2.4'] });

  // 2.5 the credential has a Check that answers (the release plan: each of the five answers green or red). It runs after 2.6, because a credential Check tries the credential where
  // it is used: the tool server of 2.6 signs in with the credential of 2.4, so the Check has something to answer about
  await step('2.5', 'credential: Check', async () => {
    const r = await credentialCheck(c);
    if (r.red) await J.audit.check(`${id} 2.5 red`, { again: true });
    return r;
  }, { needs: ['2.4', '2.6'] });

  // 2.7 a tool server nobody answers on: its Check answers red with a reason in plain words and what to do; then Remove asks first
  await step('2.7', 'tool server: a failing Check says why and what to do', async () => {
    const r = await S.httpToolServer(c, bad.tool, 'http://127.0.0.1:9/mcp');
    if (r.check_ok) return { status: 'BLOCKED', reason: `a server nobody answers on was checked ok: ${r.check}` };
    if (c.here() !== `/integrations/tools/${bad.tool}`) return { status: 'BLOCKED', reason: r.reason };
    await J.audit.check(`${id} 2.7 red`, { again: true });
    const j = judgeRed(r.check), fix = await fixLinks(c, '[data-check], #t-check, .refuse'), rm = await removeConfirmed(c, '#t-remove, form[action$="/integrations/tools/remove"] button');
    return { status: j.ok && rm.asked && fix.length ? 'PASS' : 'BLOCKED', judge: j, fix_links: fix, remove: rm, reason: (j.ok ? `red: "${j.said.slice(0, 200)}", fix: ${fix.join(', ') || 'none'}` : redReason('a tool server on a closed port', j)) + linkNote(fix) + confirmNote(rm) };
  }, { needs: ['2.4'] });

  // 2.8 a skill source: the local one lists the shipped skills; the fixture repository is added, fetched and its skills listed
  await step('2.8', 'skill source: add and fetch', () => S.skillSource(c), { needs: signed });

  // 2.9 a skill source whose repository does not exist: its fetch answers red with a reason in plain words and what to do; then Remove asks first
  await step('2.9', 'skill source: a failing fetch says why and what to do', async () => {
    await c.go('/integrations/skills');
    if (!(await page.locator('#src-add summary').count())) return { status: 'BLOCKED', reason: 'no Add a skill source form' };
    await page.locator('#src-add summary').click();
    await page.fill('#s-name', bad.source); await page.fill('#s-url', 'http://127.0.0.1:3030/paranoia-bot/no-such-repository.git'); await page.fill('#s-ref', 'main');
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/skills'), { timeout: 60000 }), page.click('#s-save')]);
    await page.waitForLoadState('load');
    const words = (await page.locator(`[data-skill-source="${bad.source}"] [data-fetch], .refuse, #refusal`).first().innerText().catch(() => '')).replace(/\s+/g, ' ');
    await J.audit.check(`${id} 2.9 red`, { again: true });
    const j = judgeRed(words), fix = await fixLinks(c, `[data-skill-source="${bad.source}"] [data-fetch], .refuse, #refusal`);
    const rm = await removeConfirmed(c, `form[action$="/integrations/skills/remove"] button`);
    return { status: j.ok && rm.asked && fix.length ? 'PASS' : 'BLOCKED', at: c.here(), judge: j, fix_links: fix, remove: rm,
      reason: (j.ok ? `red: "${j.said.slice(0, 200)}", fix: ${fix.join(', ') || 'none'}` : redReason('a skill source with no repository', j)) + linkNote(fix) + confirmNote(rm) };
  }, { needs: signed });

  // 2.11 the setup list on the first page counts what the owner added (real run 4): the skill source of 2.8 was fetched and the tool server of 2.6 checked, both green on their own
  // pages, so the list's two lines say Done and name them. It reads the page the owner lands on while no project is open, which is why it runs before journey 3 makes one.
  await step('2.11', 'the setup list counts the skill source and the tool server', () => S.setupListCounts(c, { skills: c.made.source, tools: c.made.http }), { needs: ['2.6', '2.8'] });

  // 2.10 the code host with a wrong token (through the GUI: Add a code host, the bundled host's address and a made-up token): its Check answers red with a reason in plain words and
  // what to do, links to the page that fixes it; then Remove asks first
  await step('2.10', 'code host: a wrong token says why and what to do', async () => {
    const st = await c.go('/integrations/code-hosts');
    if (st !== 200 || !(await page.locator('#host-form').count())) return { status: 'BLOCKED', reason: `no Add a code host form (HTTP ${st})` };
    const name = `jr-bad-host-${c.SLUG}`.slice(0, 31);
    await page.selectOption('#host-module', 'forgejo');
    await page.fill('#host-url', c.s.codeHostUrl || '');
    await page.fill('#host-name', name);
    await page.fill('#host-token', 'made-up-token-of-journey-2');
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/code-hosts'), { timeout: 60000 }), page.click('#host-save')]);
    await page.waitForLoadState('load');
    const card = `[data-code-host="${name}"]`;
    if (await page.locator(`#host-check-${name}`).count() && !(await page.locator(`${card} [data-host-ok]`).count())) {
      await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/code-hosts/check'), { timeout: 60000 }), page.click(`#host-check-${name}`)]);
      await page.waitForLoadState('load');
    }
    const words = (await page.locator(`${card} [data-host-check], #host-refusal`).first().innerText().catch(() => '')).replace(/\s+/g, ' ');
    const ok = (await page.locator(`${card} [data-host-ok]`).first().innerText().catch(() => '')).trim();
    await J.audit.check(`${id} 2.10 red`, { again: true });
    if (ok === 'checked') return { status: 'BLOCKED', words, reason: `a made-up bot token was checked ok on ${name}` };
    const j = judgeRed(words), fix = await fixLinks(c, `${card} [data-host-check], #host-refusal`);
    const rm = await removeConfirmed(c, `#host-remove-${name}`);
    return { status: j.ok && rm.asked && fix.length ? 'PASS' : 'BLOCKED', words, judge: j, fix_links: fix, remove: rm,
      reason: (j.ok ? `red: "${j.said.slice(0, 200)}", fix: ${fix.join(', ') || 'none'}` : redReason('a code host with a made-up token', j)) + linkNote(fix) + confirmNote(rm) };
  }, { needs: ['1.4', '2.3'] });
}

module.exports = { id, title, run, fixLinks, removeConfirmed, credentialCheck, FIX_SCOPE };
