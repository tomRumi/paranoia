// test/browser.test.js: the rules that need a browser, on fixture pages served from this process: lib/ux.js audits a page again when its content changed (a list checked empty,
// then filled) and finds overflow, console errors and broken links; steps.js createOwner passes only on a first-run form reached by clicking, never on words or a typed /setup, and
// the account it made is the one signInCreated signs in with. PW_CORE (playwright-core) and CHROMIUM are as for run.js. node test/browser.test.js OUTDIR
'use strict';
const http = require('http'), fs = require('fs'), os = require('os'), path = require('path');
const J1 = require('../j1-install-first-login.js'), J2 = require('../j2-connect.js'), H = require('../../lib/harness.js'), ux = require('../../lib/ux.js'), S = require('../../steps.js');
// the real stylesheet (the phone rows are judged with the product's own CSS): the gate mounts web/static as /web-static
const APP_CSS = process.env.APP_CSS || path.join(__dirname, '../../../../web/static/app.css');
// the two rows the 2026-11-21 run met crushed at 390 px (and, run p 2026-11-23, an unproven harness row whose long reason squeezed the name to 0 px at 1440): the Setup page's harness row (what the harness signs in with, beside its tags) and the skill source's table of skills
const PHONE = `<main class="panel"><div class="view" id="view"><div class="doc">
<div class="box"><div class="rows"><div class="sr"><div class="grow"><span class="b">claude 2.1</span> <span class="xs mu mono">tree 0123456789ab</span> <span class="xs mu">anthropic_oauth, anthropic_key, bearer, none</span></div><span class="tag">current</span><span class="tag">proven by release 2.0.60's CI, 2026-11-21</span></div><div class="sr wrap"><div class="grow"><span class="b">pi 1.5.0</span> <span class="xs mu mono">tree 3456789abcde</span> <span class="xs mu">bearer, none</span></div><span class="tag">not proven</span> <span class="xs why">This release ships it unproven: agents cannot use it. Install a release whose proof passed (<a class="link" href="/settings/deploy">Update Paranoia</a>), or give the agents another provider or harness on their <a class="link" href="/agents">Config</a>.</span></div></div></div>
<div class="box" id="src-skills"><div class="box-h">Skills</div><table class="tbl stk"><thead><tr><th>Name</th><th>Description</th><th>Listed by</th><th></th></tr></thead><tbody>
<tr><td class="b mono">agent-factory-practices</td><td class="xs">Use when designing a multi-agent setup.</td><td class="xs"><span class="mu">no list</span></td><td class="xs"><a href="/skills/agent-factory-practices">Open SKILL.md</a></td></tr>
<tr><td class="b mono">engine-hardening</td><td class="xs">Use when proving a workflow engine correct.</td><td class="xs"><span class="mu">no list</span></td><td class="xs"><a href="/skills/engine-hardening">Open SKILL.md</a></td></tr></tbody></table></div>
</div></div></main>`;
const OUT = process.argv[2] || fs.mkdtempSync(path.join(os.tmpdir(), 'jtest-'));
let bad = 0;
const expect = (name, got, want) => { const ok = JSON.stringify(got) === JSON.stringify(want); if (!ok) bad++; console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok ? '' : `: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`}`); };

const page = (body, head = '') => `<!doctype html><html><head><meta charset=utf-8><meta name=viewport content="width=device-width"><title>t</title>${head}</head><body><main>${body}</main></body></html>`;
function serve(withForm) {
  const state = { churn: 0, filled: false, accounts: {}, posts: 0 };
  const srv = http.createServer((req, res) => {
    let body = ''; req.on('data', d => body += d); req.on('end', () => {
      const u = new URL(req.url, 'http://x'), send = (code, html, type = 'text/html') => { res.writeHead(code, { 'content-type': type }); res.end(html); };
      const form = new URLSearchParams(body);
      if (req.method === 'POST' && u.pathname === '/first-run') { state.posts++; state.accounts[form.get('login')] = form.get('password'); return send(200, page('<h1>Owner made</h1><a href="/home">Continue</a>')); }
      if (req.method === 'POST' && u.pathname === '/login') { const ok = (state.accounts[form.get('l')] === form.get('p')) && form.get('p'); res.writeHead(ok ? 303 : 200, ok ? { location: '/home', 'set-cookie': 's=1' } : { 'content-type': 'text/html' }); return res.end(ok ? '' : page('<p>refused</p>')); }
      if (u.pathname === '/') return send(200, withForm ? page('<h1>Welcome</h1><p>Create the owner account</p><form method=post action=/first-run><input name=login type=text><input name=password type=password><button type=submit>Create</button></form>')
        : page('<h1>Create the owner account</h1><p>First run: set a password. Sign in below.</p><a href="/login">Sign in</a>'));
      if (u.pathname === '/setup') return send(200, page('<h1>First run</h1><form method=post action=/first-run><input name=login type=text><input name=password type=password><button type=submit>Create</button></form>'));
      if (u.pathname === '/login') return send(200, page('<form method=post action=/login><input id=l name=l><input id=p name=p type=password><button id=go>Sign in</button></form>'));
      if (u.pathname === '/home') return send(200, page('<h1>Home</h1>'));
      if (u.pathname === '/list') return send(200, page(state.filled ? '<ul><li>one</li><li>two</li><li>three</li></ul>' : '<p>Nothing here yet.</p>'));
      if (u.pathname === '/wide') return send(200, page('<div style="width:3000px;background:#ccc">wide</div>'));
      if (u.pathname === '/fix') return send(200, page(`
        <div id=list><div id=a-red class=refuse>Refused. Nobody answers.</div><div class=card id=b><a href="/integrations/credentials">Credentials</a></div></div>
        <div class=card id=c><div id=c-red class=refuse>Refused. Key wrong.</div><p><a href="/integrations/credentials">Credentials</a></p></div>
        <div class=card id=d><div class=sr><span id=d-red data-check>Refused.</span> <a href="/integrations/providers">Fix it here</a></div></div>
        <div class=card id=e><div id=e-red class=refuse>Refused. <a href="/integrations/credentials">Open credentials</a></div></div>
        <div id=f><p id=f-red class=refuse>Refused. Nothing to click.</p><a href="/other">Another page</a></div>`));
      if (u.pathname === '/churn') return send(200, page(`<p>state ${'x'.repeat(++state.churn)}</p>${'<i></i>'.repeat(state.churn)}`));
      if (u.pathname === '/crushed') return send(200, page('<div style="width:60px;font:16px sans-serif;word-break:break-all">Configuration</div>'));
      // journeys 2026-11-21 (bundle G): a code-like name (underscores, no space) in a narrow cell that may break anywhere: it fits a phone line, so a break inside it is crushed text
      if (u.pathname === '/perm-page') return send(200, page(fs.readFileSync(path.join(__dirname, 'fixtures/agent-config-perm.html'), 'utf8').replace(/^<main class="panel">|<\/main>\s*$/g, ''), '<link rel="stylesheet" href="/static/app.css">'));
      // bundle G: card JR-1 as the card page shows it (web/screens/work/templates/card.html:14-15): a Stage select, Start (#card-start), and at an owner gate the gate box with its Approve button
      // (#gate-approve, a POST to /cards/JR-1/gate). Stages: backlog, refinement (gate "Refinement gate"), build (gate "Approve the work"), done. state.noButton: the gate waits and the page shows none.
      if (u.pathname === '/card/JR-1') {
        const st = state.stage || 'backlog', gate = st === 'refinement' ? 'Refinement gate' : st === 'build' ? 'Approve the work' : '';
        return send(200, page(`<select id=card-stage>${['backlog', 'refinement', 'build', 'done', 'blocked'].map(o => `<option value=${o}${o === st ? ' selected' : ''}>${o}</option>`).join('')}</select>${st === 'backlog' ? '<form method=post action=/cards/JR-1/move><button id=card-start>Start</button></form>' : ''}
          <div id=gate-state>${gate ? `<div class=gate-b data-gatebox=n1><div class=row><span class="b grow">${gate}</span><span>Waiting for you</span></div>${state.noButton ? '' : '<form method=post action=/cards/JR-1/gate><button id=gate-approve>Approve</button></form>'}</div>` : ''}</div>`));
      }
      if (req.method === 'POST' && u.pathname === '/cards/JR-1/move') { state.stage = 'refinement'; res.writeHead(303, { location: '/card/JR-1' }); return res.end(); }
      if (req.method === 'POST' && u.pathname === '/cards/JR-1/gate' && state.refuse) return req.socket.destroy();   // no answer at all
      if (req.method === 'POST' && u.pathname === '/cards/JR-1/gate') { state.stage = state.stage === 'refinement' ? 'build' : 'done'; state.approved = (state.approved || 0) + 1; res.writeHead(303, { location: '/card/JR-1' }); return res.end(); }
      if (u.pathname === '/urlrow') return send(200, page('<div style="width:200px;font:13px monospace;overflow-wrap:anywhere">main changes only by the merge http://127.0.0.1:3030/bot/repo/src/branch/card/A-1</div>'));
      if (u.pathname === '/token') return send(200, page('<table style="width:160px;table-layout:fixed;border-collapse:collapse"><tr><td style="width:90px">Part</td><td style="width:70px;font:12px monospace;overflow-wrap:anywhere">add_criterion, edit_criterion</td></tr></table>'));
      if (u.pathname === '/token-ok') return send(200, page('<table style="width:300px;table-layout:fixed;border-collapse:collapse"><tr><td style="width:300px;font:13px monospace;overflow-wrap:anywhere">add_criterion, edit_criterion</td></tr></table><p style="width:200px;overflow-wrap:anywhere;font:13px monospace">0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef</p>'));
      if (u.pathname === '/tiny') return send(200, page('<p style="font:12px sans-serif">small print</p>'));
      if (u.pathname === '/faint') return send(200, page('<p style="color:#bbb;background:#fff">hard to see</p>'));
      if (u.pathname === '/refuse') return req.method === 'POST' ? send(422, page('<p>Refused: the repository cannot be read.</p>')) : send(200, page('<form method="post" action="/refuse"><button id="go">Save</button></form>'));
      if (u.pathname === '/badimg') return send(200, page('<p>x</p><img src="/nope.png" alt="">'));
      if (u.pathname === '/boom') return send(200, page('<p>x</p><script>console.error("boom")</script>'));
      if (u.pathname === '/links') return send(200, page('<a href="/missing">gone</a>'));
      // journeys 2026-11-21 (bundle D): a form whose controls are named like the element's own properties (value, innerText) shadows them, so the measure must not trust e.innerText
      // to be a string; the phone rows with the real app.css; the project page with and without its link to the code host pick
      if (u.pathname === '/shadow') return send(200, page('<form style="width:120px"><input name="value" type="text"><input name="innerText" type="text"><span style="display:block;width:480px;background:#eee">a line that runs far past its form</span></form>'));
      if (u.pathname === '/static/app.css') return send(200, fs.readFileSync(APP_CSS, 'utf8'), 'text/css');
      if (u.pathname === '/phone') return send(200, page(PHONE, '<link rel="stylesheet" href="/static/app.css">'));
      if (u.pathname === '/projects/jr1') return send(200, page('<h1>jr1</h1><a href="/projects/jr1/settings">Settings</a> <a href="/projects/jr1/code-host" id="p-code-host">Code host</a>'));
      if (u.pathname === '/projects/nolink') return send(200, page('<h1>nolink</h1><a href="/projects/nolink/settings">Settings</a>'));
      if (u.pathname === '/projects/jr1/code-host') return send(200, page('<h1>jr1 code host</h1><form id="pick-form" method="post"><select id="pick-repo"><option>paranoia-bot/acceptance-app</option></select></form>'));
      // journeys 2026-11-21 (bundle E): the real Credentials page (fixtures/credentials-page.html: rendered by the product with four credentials) under the product's own CSS; the
      // credential Check of step 2.5 on a page that answers as state.cc says
      // journeys 2026-11-21 (bundle F): the card page's right column (fixtures/card-panel.html: web/screens/work card_panel rendered by the product, a run and a gate that are running) under the
      // product's own CSS, in the 1440 px layout; the turning ring is held at 45 degrees, where a turned box is widest (CARD_PANEL names another fixture, to see the old markup red)
      if (u.pathname === '/card-page') return send(200, `<!doctype html><html><head><meta charset=utf-8><title>card</title><link rel="stylesheet" href="/static/app.css"><style>.spin{animation:none!important;transform:rotate(45deg)!important}</style></head><body><div class="withp" style="height:900px"><div class="main"></div><div class="rp">${fs.readFileSync(process.env.CARD_PANEL || path.join(__dirname, 'fixtures/card-panel.html'), 'utf8')}</div></div></body></html>`);
      // journeys 2026-11-22 (bundle I): the skill names of the Environment page and of a skill source, and an earlier version of a criterion on the card page (their markup, the product's CSS)
      if (u.pathname === '/words-page') return send(200, `<!doctype html><html><head><meta charset=utf-8><meta name=viewport content="width=device-width"><title>words</title><link rel="stylesheet" href="/static/app.css"></head><body><div class="withp" style="height:900px"><div class="main" style="max-width:520px">${fs.readFileSync(path.join(__dirname, 'fixtures/words-page.html'), 'utf8')}</div><div class="rp"></div></div></body></html>`);
      if (u.pathname === '/credentials-page') return send(200, fs.readFileSync(path.join(__dirname, 'fixtures/credentials-page.html'), 'utf8'));
      if (u.pathname === '/integrations/credentials') return send(200, page(`<div data-credential="jr-cred">${state.cc === 'nobutton' ? '' : '<form method=post action=/integrations/credentials/check data-check-form="jr-cred"><input type=hidden name=name value=jr-cred><button class="btn s o">Check</button></form>'}</div>`));
      if (req.method === 'POST' && u.pathname === '/integrations/credentials/check') {
        const row = { ok: '<span class="spill ok">ok</span> The tool server answered with this credential.',
          red: '<span class="spill bad">failed</span> The tool server did not accept the credential: its token is wrong. Type the right token for it. <a class="btn s o" href="/integrations/tools/jr-tool" data-fix>Open the tool server</a>',
          redbare: '<span class="spill bad">failed</span> The tool server did not accept the credential: its token is wrong. Type the right token for it.',
          redjargon: '<span class="spill bad">failed</span> rpc error: code = 401: context deadline exceeded <a class="btn s o" href="/integrations/tools/jr-tool" data-fix>Open</a>' }[state.cc];
        return send(200, page(`<div data-credential="jr-cred"><div data-cred-checked>${row ? `<div class="xs" data-cred-use><a href="/integrations/tools/jr-tool">The tool server jr-tool</a>: ${row}</div>` : '<p class="xs" data-nothing>Nothing uses this credential, so there is nothing to check it against. Pick it on a <a href="/integrations/tools">tool server</a>, then check it again.</p>'}</div></div>`));
      }
      if (u.pathname === '/rm-done') return send(200, page('<p>Removed.</p>'));
      if (req.method === 'POST' && u.pathname === '/rm-post') { res.writeHead(303, { location: '/rm-done' }); return res.end(); }
      if (u.pathname.startsWith('/rm-')) { // the Remove button as the product has it: a modal (#remove-modal.show, #remove-go), a native confirm, or none; stuck = the dialog's button stays off
        const kind = u.pathname.slice(4), go = kind === 'stuck' ? ' disabled' : '';
        const dlg = `<script>document.addEventListener('click',function(e){var b=e.target.closest('[data-remove-dialog]');if(!b)return;e.preventDefault();var m=document.createElement('div');m.id='remove-modal';m.className='modal fade show';m.style.display='block';m.innerHTML='<h2>Remove the thing</h2><form id=remove-form><button class="btn" id=remove-go type=button${go}>Remove</button></form>';document.body.appendChild(m);var g=m.querySelector('#remove-go');g.onclick=function(){location.href='/rm-done'};});</script>`;
        if (kind === 'modal' || kind === 'stuck') return send(200, page(`<form method=post action=/rm-post><button id=rm data-remove-dialog="/x">Remove…</button></form>${dlg}`));
        if (kind === 'native') return send(200, page('<form method=post action=/rm-post onsubmit="return confirm(\'Sure?\')"><button id=rm>Remove</button></form>'));
        if (kind === 'silent') return send(200, page('<form method=post action=/rm-post><button id=rm>Remove</button></form>'));
      }
      send(404, 'no');
    });
  });
  return new Promise(r => srv.listen(0, '127.0.0.1', () => r({ srv, state, base: `http://127.0.0.1:${srv.address().port}` })));
}

(async () => {
  const { browser } = await H.launch();
  try {
    // ---- ux.js
    { const { srv, state, base } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      const audit = ux.attach(p, { outDir: OUT, prefix: 'fx' });
      await c.go('/list'); await audit.check('empty');
      await c.go('/list'); await audit.check('reload, same state');
      expect('ux: the same state of a page is audited once', audit.pages.filter(x => x.path === '/list').length, 1);
      state.filled = true;
      await c.go('/list'); await audit.check('filled');
      expect('ux: a list page filled after it was checked empty is audited again', audit.pages.filter(x => x.path === '/list').length, 2);
      await c.go('/wide'); await audit.check('wide');
      await c.go('/boom'); await audit.check('boom');
      await c.go('/links'); await audit.check('links');
      await c.go('/refuse'); await Promise.all([p.waitForNavigation(), p.click('#go')]); await audit.check('refused');
      await c.go('/badimg'); await audit.check('badimg');
      const f = audit.findings().map(x => x.finding);
      expect('ux: a form refused with 422 (the page itself) is no console finding', audit.findings().filter(x => x.path === '/refuse' && /console/.test(x.finding)).length, 0);
      expect('ux: a resource that fails to load is still a console finding', audit.findings().some(x => x.path === '/badimg' && /console: Failed to load resource/.test(x.finding)), true);
      expect('ux: overflow is a finding', f.some(x => /sideways|overflow|past the right edge/.test(x)), true);
      expect('ux: a console error is a finding', f.some(x => /console: boom/.test(x)), true);
      expect('ux: a broken link is a finding', f.some(x => /broken link: \/missing \(404\)/.test(x)), true);
      expect('ux: no finding on the clean list page', audit.findings().filter(x => x.path === '/list').length, 0);
      for (let i = 0; i < 9; i++) { await c.go('/churn'); await audit.check('churn ' + i); }
      expect('ux: a path that keeps changing is audited at most MAX_STATES times', audit.pages.filter(x => x.path === '/churn').length, 6);
      expect('ux: results record that MAX_STATES stopped re-auditing it', audit.capped.map(k => [k.path, k.audited, k.skipped]), [['/churn', 6, 3]]);
      await c.go('/crushed'); await audit.check('crushed');
      expect('ux: the shared measure finds crushed text (t_overflow rules)', audit.findings().some(x => x.path === '/crushed' && /crushed text/.test(x.finding)), true);
      await c.go('/tiny'); await audit.check('tiny');
      await c.go('/faint'); await audit.check('faint');
      expect('ux: 12 px text is a finding (readable.js), light and dark', ['light', 'dark'].map(s => audit.findings().some(x => x.path === '/tiny' && new RegExp(`${s}: .*under 13 px`).test(x.finding))), [true, true]);
      expect('ux: weak contrast is a finding', audit.findings().some(x => x.path === '/faint' && /contrast|faint|:1/.test(x.finding)), true);
      await c.go('/token'); await audit.check('token');
      await c.go('/urlrow'); await audit.check('urlrow');
      expect('ux: a URL that wraps anywhere (app.css: a code-like value) is not crushed text', audit.findings().filter(x => x.path === '/urlrow' && /crushed/.test(x.finding)).map(x => x.finding.slice(0, 140)), []);
      expect('ux: a code-like name broken inside in a narrow cell is crushed text', audit.findings().some(x => x.path === '/token' && /crushed text.*edit_criterion|crushed text.*add_criterion/.test(x.finding)), true);
      await c.go('/token-ok'); await audit.check('token-ok');
      expect('ux: names that fit their cell, and a hash too long for any line, are not findings', audit.findings().filter(x => x.path === '/token-ok').map(x => x.finding.slice(0, 120)), []);
      expect('ux: the shared measure is t_overflow\'s', ux.overflowIn === require('../../../pw/t_overflow.js').measure, true);
      await ctxb.close(); srv.close(); }

    // ---- journeys 2026-11-21 (bundle D)
    { const { srv, base } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      const audit = ux.attach(p, { outDir: OUT, prefix: 'fy' });
      // 2.4 / 3.4: "(e.innerText || e.value || ...).replace is not a function": the page's own form controls shadow innerText and value, so the measure took a form for text
      let threw = '';
      await c.go('/shadow'); await audit.check('shadow').catch(e => { threw = String(e.message || e).slice(0, 120); });
      expect('measure: a form with controls named value and innerText does not make the audit throw', threw, '');
      expect('measure: ...and its overflow is still a finding', audit.findings().some(x => x.path === '/shadow' && /overflow|sideways/.test(x.finding)), true);
      // 6: crushed text at 390 px on the harness row and the skills table, with the product's own CSS
      await c.go('/phone'); await audit.check('phone');
      expect('phone: no crushed text on the harness row or the skills table', audit.findings().filter(x => x.path === '/phone' && /crushed/.test(x.finding)).map(x => x.finding.slice(0, 140)), []);
      await ctxb.close(); srv.close(); }
    // bundle G: the agent Config page's permission tables (what web/screens/setup agent_config renders) at 1440 and 390 px with the product's own CSS: tool names break nowhere, and the
    // table stacks at phone width
    { const { srv, base } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      const audit = ux.attach(p, { outDir: OUT, prefix: 'fg' });
      await c.go('/perm-page'); await audit.check('perm');
      expect('perm tables: no crushed text or overflow at 1440 and 390 px', audit.findings().filter(x => x.path === '/perm-page').map(x => x.finding.slice(0, 160)), []);
      await p.setViewportSize({ width: 390, height: 844 });
      const broken = await p.evaluate(() => [...document.querySelectorAll('#permissions td.mono')].filter(td => { const r = document.createRange(); r.selectNodeContents(td); return new Set([...r.getClientRects()].map(q => Math.round(q.top))).size > 1 && td.scrollWidth <= td.clientWidth && [...td.textContent.split(/[\s,]+/)].some(w => w.length > 8 && td.clientWidth < w.length * 7.3); }).map(td => td.textContent));
      expect('perm tables at 390: no tool name wraps inside a cell narrower than itself', broken, []);
      await p.screenshot({ path: path.join(OUT, 'perm-390.png'), fullPage: true });
      await ctxb.close(); srv.close(); }
    // bundle I (run e, UX check): a skill name, and a criterion's earlier text, never break inside a word, at 1440 and 390 px, with the product's own CSS
    { const { srv, base } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      const audit = ux.attach(p, { outDir: OUT, prefix: 'fi' });
      await c.go('/words-page'); await audit.check('words');
      expect('words: no skill name or criterion text breaks inside a word at 1440 and 390 px', audit.findings().filter(x => x.path === '/words-page' && /crushed|overflow|sideways/.test(x.finding)).map(x => x.finding.slice(0, 160)), []);
      await p.screenshot({ path: path.join(OUT, 'words-1440.png'), fullPage: true });
      await p.setViewportSize({ width: 390, height: 844 }); await p.screenshot({ path: path.join(OUT, 'words-390.png'), fullPage: true });
      await ctxb.close(); srv.close(); }
    // bundle G, 4.3 (run d): the card waits at the owner's gates; the journey does what the owner would, presses Approve on the card page each time, and records each gate
    for (const noButton of [false, true]) {
      const { srv, base, state } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      state.noButton = noButton; c.s = { key: 'JR-1', harnesses: ['fake'] };
      process.env.DONE_WAIT_S = noButton ? '3' : '60'; process.env.DONE_POLL_MS = '300';
      const r = await S.cardToDone(c, { connectors: ['fake'], active: true });
      if (!noButton) {
        expect('4.3 a card that waits at two owner gates reaches Done by Approve on its page', [r.status, r.stages], ['PASS', ['backlog', 'refinement', 'build', 'done']]);
        expect('4.3 each gate approved is a fact of the step', r.gates_approved, ['Refinement gate', 'Approve the work']);
      } else {
        expect('4.3 a gate with no Approve on the page stays BLOCKED, and says it waits for the owner', [r.status, /waits? for the owner|Waiting for you/.test(r.reason), r.gates_approved], ['BLOCKED', true, []]);
      }
      delete process.env.DONE_WAIT_S; delete process.env.DONE_POLL_MS;
      await ctxb.close(); srv.close();
    }
    // bundle H: a gate whose POST got no answer is not an approved gate: it is the step's refusal, and gates_approved stays empty
    { const { srv, base, state } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      state.refuse = true; c.s = { key: 'JR-1', harnesses: ['fake'] };
      process.env.DONE_WAIT_S = '60'; process.env.DONE_POLL_MS = '300';
      const r = await S.cardToDone(c, { connectors: ['fake'], active: true });
      expect('4.3 an Approve that got no answer is not an approved gate: BLOCKED, said so, nothing recorded', [r.status, /got no answer/.test(r.reason), r.gates_approved], ['BLOCKED', true, []]);
      delete process.env.DONE_WAIT_S; delete process.env.DONE_POLL_MS;
      await ctxb.close(); srv.close(); }
    // 3.8: the owner reaches the code host pick by clicking the project page's link, never a typed /projects/<slug>/code-host
    for (const [slug, want] of [['jr1', 'PASS'], ['nolink', 'BLOCKED']]) {
      const { srv, base } = await serve(false), ctxb = await browser.newContext(), p = await ctxb.newPage(), c = H.ctx(p, base);
      const r = await S.openPick(c, slug, 'forgejo');
      expect(`3.8 the project page ${want === 'PASS' ? 'has' : 'lacks'} the link: ${want}`, r.ok ? 'PASS' : 'BLOCKED', want);
      if (want === 'PASS') expect('3.8 the click lands on the pick form', [c.here(), await p.locator('#pick-form').count()], ['/projects/jr1/code-host', 1]);
      else expect('3.8 the reason names the missing link', /no link/.test(r.reason || ''), true);
      await ctxb.close(); srv.close();
    }

    // ---- journeys 2026-11-21 run b (bundle E)
    // 3: the Credentials page (the real markup, the product's own CSS): no overflow at 1440 px and nothing crushed at 390 px, with the "Change..." disclosures closed (as the audit meets them)
    { const { srv, base } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      const audit = ux.attach(p, { outDir: OUT, prefix: 'cr' });
      await c.go('/credentials-page'); await audit.check('credentials');
      expect('credentials page: no overflow and no crushed text at 1440 and 390 px', audit.findings().filter(x => x.path === '/credentials-page' && /overflow|crushed|sideways/.test(x.finding)).map(x => x.finding.slice(0, 140)), []);
      await ctxb.close(); srv.close(); }
    // 3b: the card page's right column with a running run and gate: the turning ring does not widen the box it sits in (run c: /card/JR-1 overflowed by 3 px at 1440)
    { const { srv, base } = await serve(false), ctxb = await browser.newContext({ viewport: { width: 1440, height: 900 } }), p = await ctxb.newPage(), c = H.ctx(p, base);
      const audit = ux.attach(p, { outDir: OUT, prefix: 'cd' });
      await c.go('/card-page'); await audit.check('card');
      expect('card page right column: no overflow at 1440 and 390 px with a turning ring', audit.findings().filter(x => x.path === '/card-page' && /overflow|sideways/.test(x.finding)).map(x => x.finding.slice(0, 140)), []);
      await ctxb.close(); srv.close(); }
    // 4: step 2.5, the credential Check: green passes; red passes only with a plain reason and a link to the page that fixes it; nothing uses it, no button, a bare red, a jargon red do not
    for (const [cc, want, why] of [['ok', 'PASS', /ok/], ['red', 'PASS', /fix/], ['redbare', 'BLOCKED', /links to no page/], ['redjargon', 'BLOCKED', /internal terms|does not say what to do/], ['nothing', 'BLOCKED', /nothing uses/i], ['nobutton', 'BLOCKED', /no Check/]]) {
      const { srv, state, base } = await serve(false), ctxb = await browser.newContext(), p = await ctxb.newPage(), c = Object.assign(H.ctx(p, base), { made: { tool: 'jr-cred' } });
      state.cc = cc;
      const r = await J2.credentialCheck(c);
      expect(`2.5 credential Check, ${cc}: ${want}`, r.status, want);
      expect(`2.5 credential Check, ${cc}: the reason says why`, why.test(r.reason || ''), true);
      await ctxb.close(); srv.close();
    }

    // ---- fixLinks (j2): only the links inside the red element or its own row or card count
    { const { srv, base } = await serve(false), ctxb = await browser.newContext(), p = await ctxb.newPage(), c = H.ctx(p, base);
      await c.go('/fix');
      expect('fixLinks: a refusal with no link next to another card\'s link FAILS', await J2.fixLinks(c, '#a-red'), []);
      expect('fixLinks: a banner whose own card holds a link PASSES', await J2.fixLinks(c, '#c-red'), ['/integrations/credentials']);
      expect('fixLinks: a red word in a row with a link PASSES', await J2.fixLinks(c, '#d-red'), ['/integrations/providers']);
      expect('fixLinks: a banner with its own link PASSES', await J2.fixLinks(c, '#e-red'), ['/integrations/credentials']);
      expect('fixLinks: a banner with an unrelated link in its parent FAILS', await J2.fixLinks(c, '#f-red'), []);
      await ctxb.close(); srv.close(); }


    // ---- removeConfirmed (j2): the Remove button asks first (the product's modal or a native confirm), the script answers it, and the object is gone after
    { const { srv, base } = await serve(false), ctxb = await browser.newContext(), p = await ctxb.newPage(), c = H.ctx(p, base);
      for (const [kind, want] of [['modal', { removed: true, asked: true }], ['native', { removed: true, asked: true }], ['silent', { removed: true, asked: false }], ['stuck', { removed: false, asked: true }]]) {
        await c.go('/rm-' + kind);
        const r = await J2.removeConfirmed(c, '#rm');
        expect(`removeConfirmed: ${kind}`, { removed: r.removed, asked: r.asked }, want);
        if (kind === 'stuck') expect('removeConfirmed: stuck says why', /Remove stays off|did not go on/.test(r.why || ''), true);
      }
      expect('removeConfirmed: no button', (await J2.removeConfirmed(c, '#nothing')).removed, false);
      await ctxb.close(); srv.close(); }

    // ---- createOwner + signInCreated
    for (const [withForm, want] of [[false, 'BLOCKED'], [true, 'PASS']]) {
      const { srv, state, base } = await serve(withForm), ctxb = await browser.newContext(), p = await ctxb.newPage(), c = Object.assign(H.ctx(p, base), { LOGIN: 'owner', s: {} });
      delete process.env.RIG_CLI_OWNER;
      const r = await S.createOwner(c, '/');
      expect(`1.3 ${withForm ? 'a first-run form on the printed URL' : 'words on / and a typed /setup form'}: ${want}`, r.status, want);
      if (withForm) {
        expect('1.3 the account holds the password the script chose', state.accounts.owner === c.s.ownerPassword && c.s.ownerPassword.length >= 20, true);
        const si = await S.signInCreated(c);
        expect('1.4 signs in with that account', [si.status, c.here()], ['PASS', '/home']);
      } else {
        expect('1.3 nothing was posted to /first-run', state.posts, 0);
        const si = await S.signInCreated(c);
        expect('1.4 is BLOCKED without that account (no CLI owner)', si.status, 'BLOCKED');
        const old = await S.firstRun(c);
        expect('(the old words-only firstRun would have passed this: why it is not used)', old.status, 'PASS');
      }
      await ctxb.close(); srv.close();
    }
  } finally { await browser.close(); }
  console.log(bad ? `FAILED: ${bad} checks` : 'browser: ok');
  process.exit(bad ? 1 : 0);
})().catch(e => { console.error(e); process.exit(2); });
