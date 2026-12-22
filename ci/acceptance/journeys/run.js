// journeys/run.js: the release gate (release plan 2026-11-20): the owner journeys 1-4, run in order on a fresh install, through the GUI only, each step as the owner does it.
// Usage: node ci/acceptance/journeys/run.js BASE OUTDIR
//   BASE    the instance's URL as this machine reaches it (for a VM, an ssh tunnel to the guest's loopback AO; journey 1 opens the path of the URL install.sh printed)
//   OUTDIR  gets results.json, one screenshot per step (<journey>-<step>.png) and the UX check's screenshots of every page visited (lib/ux.js)
// Environment: INSTALL_RESULTS (the install's RESULT lines), PASSWORD_FILE (the owner's password: made with `ao admin set-password` while journey 1 has no first-run screen;
//   read, never printed), SKILLS_TOKEN_FILE, PW_CORE, CHROMIUM, PROJECT (default jr1), PREFIX, TEMPLATE, DONE_WAIT_S, TEST_TOOL_URL: as first-run.js (ci/acceptance/README.md).
//   JOURNEYS=j1,j3 runs only those (a later one usually needs what an earlier one made). It is for working on a journey: under STRICT=1 a run without all four journeys exits 1.
// Each step is PASS, FAIL (the product lacks it or gets it wrong: the reason says what the owner met), BLOCKED (a step it needs did not pass) or ERROR (this script failed:
// fix the script, the record cannot be trusted). No status stops the run.
// Every page a step opens gets the UX checks (lib/ux.js: overflow at 1440 and 390 px, console errors, broken links, light and dark screenshots). A step that had to type
// a URL that no page it saw links to records it in typed_urls: the owner could not have got there by clicking.
// Exit (rules.js verdict): 0 the record is complete (FAIL and BLOCKED included: they are the red list), 1 a step is ERROR, 2 usage or browser. STRICT=1 (the release gate)
// also exits 1 on any FAIL or BLOCKED step, on any step that only worked through a typed URL (it is recorded FAIL) and on any UX finding on any page a journey visited
// (overflow, console error, broken link): results.json holds them as gate.reasons and ux_findings, and the summary lists them.
// INSTALL_OUTPUT (step 1.1): what install.sh printed to the owner (its output with the vault keys' block dropped before the file was written: ci/acceptance/drop-keys.sh; a file that has the block is refused); RIG_CLI_OWNER=1 (step 1.4): let the later steps run on the
// CLI-made owner (PASSWORD_FILE) while 1.3 has no first-run form; 1.4 stays BLOCKED, so the gate stays red.
'use strict';
const fs = require('fs'), path = require('path');
const O = require('./out.js');
O.maskOutput(console);   // the first-run token never printed: every line goes through the redaction
const H = require('../lib/harness.js'), S = require('../steps.js'), ux = require('../lib/ux.js'), R = require('./rules.js');
const STRICT = process.env.STRICT === '1';
const [BASE, OUT] = process.argv.slice(2);
if (!BASE || !OUT) { console.error('usage: node journeys/run.js BASE OUTDIR'); process.exit(2); }
H.refuseLive(BASE, 'journeys');
const SLUG = process.env.PROJECT || 'jr1';
const PREFIX = process.env.PREFIX || SLUG.replace(/[^a-z]/g, '').toUpperCase().slice(0, 4).padEnd(2, 'X');
const ALL = ['j1-install-first-login', 'j2-connect', 'j3-project', 'j4-work'];
const pick = (process.env.JOURNEYS || '').split(',').filter(Boolean);
const JOURNEYS = ALL.filter(j => !pick.length || pick.some(p => j.startsWith(p)));
fs.mkdirSync(OUT, { recursive: true });
// the rig's release must carry proof (README "The rig's release"): an install whose output shows no proven harness is refused before any journey runs; without INSTALL_OUTPUT this cannot be checked (1.1 is BLOCKED then)
if (process.env.INSTALL_OUTPUT && fs.existsSync(process.env.INSTALL_OUTPUT)) {
  if (R.keysBlock(fs.readFileSync(process.env.INSTALL_OUTPUT, 'utf8'))) { console.error('journeys: ' + R.keysRefusal()); process.exit(2); }   // the keys never in a file
  const bare = R.unprovenHarnesses(fs.readFileSync(process.env.INSTALL_OUTPUT, 'utf8'));
  if (bare.length) { console.error('journeys: ' + R.releaseRefusal(bare)); process.exit(2); }
}

(async () => {
  const { browser } = await H.launch();
  const bctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1, colorScheme: 'light' });
  const page = await bctx.newPage();
  const audit = ux.attach(page, { outDir: OUT, prefix: 'page' });
  const c = Object.assign(H.ctx(page, BASE), { SLUG, PREFIX, LOGIN: process.env.LOGIN || 'owner', made: S.made(SLUG), typed: [], s: {} });
  const results = { base: BASE, project: SLUG, started: new Date().toISOString(), browser: browser.version(), journeys: [] };
  const all = [];
  let cur = null; // the step running now

  // linked: every same-origin href the owner has seen on a page (the navigation included); a go() to a URL outside it is a typed URL
  const linked = new Set();
  const harvest = async () => {
    const hrefs = await page.locator('a[href]').evaluateAll(as => as.map(a => { const u = new URL(a.href, location.href); return u.origin === location.origin ? u.pathname + u.search : ''; })).catch(() => []);
    for (const h of hrefs) if (h) { linked.add(h); linked.add(h.split('?')[0]); }
  };
  // oneClickAway: the target is linked from a page the owner can already click to (a parent path of it they have seen): the owner gets there in one more click
  const oneClickAway = async t => {
    const parts = t.pathname.split('/').filter(Boolean), esc = s => s.replace(/&/g, '&amp;');
    for (let i = parts.length - 1; i >= 1; i--) {
      const parent = '/' + parts.slice(0, i).join('/');
      if (!linked.has(parent)) continue;
      const html = await page.context().request.get(c.url(parent), { timeout: 10000 }).then(r => r.text()).catch(() => '');
      for (const h of [t.pathname + t.search, t.pathname]) if (html.includes(`href="${esc(h)}"`)) { linked.add(h); return true; }
    }
    return false;
  };
  const rawGo = c.go;
  c.go = async p => {
    const t = new URL(c.url(p)), rel = t.pathname + t.search, from = c.here();
    if (cur && from !== t.pathname && !linked.has(rel) && !linked.has(t.pathname) && !(await oneClickAway(t))) cur.typed_urls.push(rel);
    const st = await rawGo(p);
    await harvest();
    if (cur) { const r = await audit.check(`${cur.journey} ${cur.step}`); if (r && !cur.ux_pages.includes(r.n)) cur.ux_pages.push(r.n); }
    return st;
  };
  c.seen = p => { linked.add(p); }; // the URL install.sh printed: the owner was given it

  // step runs one journey step. needs: the steps (ids) that must have PASSed, else this one is BLOCKED. fn returns {status, reason, ...facts} with the shared steps'
  // statuses (steps.js: BLOCKED is a product gap, here FAIL; an ERROR "no <thing> (step N)" is a missing earlier result, here BLOCKED).
  const J = { c, audit, page, ALL: all,
    status: id => (all.find(r => r.step === id) || {}).status || 'MISSING',
    async step(journey, id, name, fn, { needs = [] } = {}) {
      const rec = cur = { journey, step: id, name, status: '', reason: '', screen: '', typed_urls: [], ux_pages: [] };
      const unmet = needs.filter(n => J.status(n) !== 'PASS' && !(all.find(r => r.step === n) || {}).rig_ok); // rig_ok: 1.4 on the CLI-made owner, RIG_CLI_OWNER=1
      if (unmet.length) Object.assign(rec, { status: 'BLOCKED', reason: 'needs ' + unmet.map(n => `${n} (${(all.find(r => r.step === n) || {}).name || '?'}: ${J.status(n)})`).join(', ') });
      else {
        try {
          const r = await fn();
          const st = r.status === 'BLOCKED' ? 'FAIL' : r.status === 'ERROR' && /^no .*\(step \d+\)$/.test(r.reason || '') ? 'BLOCKED' : r.status;
          Object.assign(rec, r, { status: st });
        } catch (e) { Object.assign(rec, { status: 'ERROR', reason: 'error: ' + String(e.message || e).split('\n')[0] }); }
        await harvest();
        const last = await audit.check(`${journey} ${id}`).catch(() => null);
        if (last && !rec.ux_pages.includes(last.n)) rec.ux_pages.push(last.n);
      }
      rec.screen = rec.screen || c.here();
      rec.shot = `${journey}-${id}.png`;
      try { await page.screenshot({ path: path.join(OUT, rec.shot) }); } catch { rec.shot = null; }
      rec.screenshots = [rec.shot, ...rec.ux_pages.flatMap(n => (audit.pages.find(p => p.n === n) || { shots: [] }).shots)].filter(Boolean);
      if (rec.typed_urls.length) rec.typed_urls = [...new Set(rec.typed_urls)];
      if (STRICT && rec.status === 'PASS' && rec.typed_urls.length) { rec.status = 'FAIL'; rec.reason = `it only worked through a typed URL (${rec.typed_urls.join(' ')}): the owner navigates by clicking; ${rec.reason || ''}`.trim(); }
      all.push(rec); cur = null;
      console.log(`${rec.status.padEnd(7)} ${journey} ${id} ${name}  [${rec.screen}] ${rec.reason || ''}${rec.typed_urls.length ? `  (typed: ${rec.typed_urls.join(' ')})` : ''}`);
      return rec;
    } };

  for (const j of JOURNEYS) {
    const mod = require(`./${j}.js`);
    console.log(`== ${mod.id} ${mod.title}`);
    const before = all.length;
    try { await mod.run(J); } catch (e) { all.push({ journey: mod.id, step: '?', name: 'the journey script', status: 'ERROR', reason: 'error: ' + String(e.message || e).split('\n')[0] }); }
    const steps = all.slice(before), count = s => steps.filter(r => r.status === s).length;
    results.journeys.push({ id: mod.id, title: mod.title, pass: count('PASS'), fail: count('FAIL'), blocked: count('BLOCKED'), error: count('ERROR'), steps });
  }
  results.pages = audit.pages;
  results.finished = new Date().toISOString();
  results.summary = results.journeys.map(j => `${j.id} ${j.title}: ${j.pass} PASS, ${j.fail} FAIL, ${j.blocked} BLOCKED${j.error ? `, ${j.error} ERROR` : ''} of ${j.steps.length}`);
  results.ux_summary = { pages: audit.pages.length, with_findings: audit.pages.filter(p => p.findings.length).length,
    overflow: audit.pages.filter(p => Object.values(p.overflow).some(o => o.length)).map(p => p.path), console: audit.pages.filter(p => p.console.length).map(p => p.path),
    broken: [...new Set(audit.pages.flatMap(p => p.broken.map(b => `${b.url} (${b.status})`)))],
    state_cap: audit.capped };   // paths where MAX_STATES stopped re-auditing: a later state of the page was not looked at
  results.ux_findings = audit.findings();
  const v = R.verdict(results, STRICT);
  results.gate = { strict: STRICT, exit: v.exit, reasons: v.reasons };
  fs.writeFileSync(path.join(OUT, 'results.json'), O.resultsText(results));
  await browser.close();
  for (const l of results.summary) console.log('JOURNEY ' + l);
  console.log(`UX: ${results.ux_summary.pages} pages checked, ${results.ux_summary.with_findings} with findings`);
  for (const k of results.ux_summary.state_cap) console.log(`UX STATE CAP ${k.path}: ${k.audited} states audited, ${k.skipped} later state(s) not audited`);
  for (const f of results.ux_findings) console.log(`UX FINDING ${f.path} (${f.label}): ${f.finding}`);
  if (STRICT) for (const r of v.reasons) console.log('GATE ' + r.slice(0, 400));
  console.log(`GATE ${STRICT ? 'strict' : 'not strict'}: exit ${v.exit} (${v.errors} ERROR, ${v.red} FAIL/BLOCKED, ${v.typed} typed-URL, ${results.ux_findings.length} UX findings)`);
  process.exit(v.exit);
})().catch(e => { console.error('journeys:', e.message); process.exit(2); });
