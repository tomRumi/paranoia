// j1: install and first login (release plan 2026-11-20, journey 1). install.sh prints one URL; the owner opens it, creates their account and lands on a page that says
// what to do next. (Invites, users and roles are out of release 1.)
'use strict';
const fs = require('fs');
const S = require('../steps.js'), R = require('./rules.js');

const id = 'j1', title = 'Install and first login';

async function run(J) {
  const { c, page } = J, step = (n, name, fn, o) => J.step(id, n, name, fn, o);
  let printed = null;

  // 1.1 install.sh prints one URL: its last RESULT line is access_url, and it is the only URL in what the owner reads (INSTALL_OUTPUT: the install's output as printed, RESULT lines
  // included, the vault keys' block removed). Without that output only the RESULT lines can be read, and the step cannot say "one".
  await step('1.1', 'install.sh prints one URL', async () => {
    const r = await S.installFinished();
    if (r.status !== 'PASS') return r;
    const u = r.access_url.split(/\s+/)[0];
    printed = new URL(u);
    J.c.s.firstRunLine = (r.lines.find(l => l.startsWith('RESULT first_run=')) || '').replace(/^RESULT /, '');
    if (!process.env.INSTALL_OUTPUT) return { status: 'BLOCKED', access_url: r.access_url, reason: 'INSTALL_OUTPUT not given: what the owner reads is not checked, so "exactly one URL" cannot be said (the RESULT lines alone are not the owner-facing output)' };
    const urls = R.urlsPrinted(fs.readFileSync(process.env.INSTALL_OUTPUT, 'utf8'));
    if (urls.length !== 1) return { status: 'FAIL', access_url: r.access_url, urls_printed: urls, reason: `the install prints ${urls.length} URLs to the owner, not one: ${urls.join(', ')}` };
    return { status: 'PASS', access_url: r.access_url, urls_printed: urls, reason: `the install prints one URL: ${urls[0]}` };
  });

  // 1.2 the owner opens that URL (here through BASE: the same instance as this machine reaches it)
  let landed = '';
  await step('1.2', 'open the printed URL', async () => {
    const p = printed ? printed.pathname + printed.search : '/';
    c.seen(p);
    const st = await c.go(p);
    landed = c.here();
    const h = (await page.locator('h1, h2').first().innerText().catch(() => '')).trim();
    if (st >= 400 || !st) return { status: 'BLOCKED', reason: `${p} answers HTTP ${st}` };
    return { status: 'PASS', landed, heading: h, reason: `${p} -> ${landed} (HTTP ${st})${h ? `, heading "${h}"` : ', no heading'}` };
  }, { needs: ['1.1'] });

  // 1.3 the owner creates their account on the first-run form the printed URL leads to (clicks only, no typed /setup), with a password the script chose. PASS only when that form took it.
  await step('1.3', 'create the owner account', async () => {
    const r = await S.createOwner(c, printed ? printed.pathname + printed.search : '/');
    if (r.status === 'PASS') return r;
    return { ...r, install_says: c.s.firstRunLine, reason: `${r.reason}${c.s.firstRunLine ? `; the install itself says: "${c.s.firstRunLine.replace(/< <file.*$/, '<file>')}"` : ''}` };
  }, { needs: ['1.2'] });

  // 1.4 sign in with THAT account. With none (1.3 FAIL) this is BLOCKED; RIG_CLI_OWNER=1 lets the later steps run on the CLI-made owner and says so (see steps.js signInCreated).
  await step('1.4', 'sign in', () => S.signInCreated(c));

  // 1.5 the first page after sign-in says what to do next: a list of next steps whose items link to the setup pages (rules.js judgeNextSteps)
  await step('1.5', 'the first page says what to do next', async () => {
    const at = c.here(), t = await c.text();
    const lists = await page.locator('main ul, main ol, main [data-next-steps]').evaluateAll(ls => ls.map(l => ({
      around: ((l.closest('section, .box, .doc, main') || l.parentElement || l).innerText || '').replace(/\s+/g, ' ').slice(0, 600),
      items: [...l.children].map(i => ({ text: i.textContent.trim().replace(/\s+/g, ' '), hrefs: [...i.querySelectorAll('a[href]')].map(a => a.getAttribute('href')) })) })));
    const j = R.judgeNextSteps(lists);
    if (j.ok) return { status: 'PASS', at, setup_links: j.links, reason: `${at}: ${j.reason}` };
    return { status: 'BLOCKED', at, lists: lists.slice(0, 5), reason: `after sign-in the owner lands on ${at}: ${j.reason}; it opens with: "${t.slice(0, 160)}"` };
  }, { needs: ['1.4'] });
}

module.exports = { id, title, run };
