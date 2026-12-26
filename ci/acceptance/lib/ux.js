// lib/ux.js: the automated half of the UX checklist (release plan 2026-11-20), run on every page a GUI script visits. Generic: it knows no screen of the product.
//   const ux = require('./lib/ux.js'); const audit = ux.attach(page, { outDir, prefix: 'j2' });
//   await audit.check('label')       // the current page: overflow at 1440 and 390 px, console errors, broken same-origin links, 4 screenshots
//   audit.pages                      // one record per checked page: {path, label, overflow: {1440: [...], 390: [...]}, console: [...], broken: [...], shots: [...]}
// Checks (each a finding, never a throw):
//   overflow  the shared measure of ci/pw/t_overflow.js at 1440x900 and 390x844: the page or main pane scrolls sideways, an element's content runs past its box, text is crushed
//             (a word broken inside, one word a line), a control is cut off in a sideways strip
//   readable  the shared measure of ci/pw/readable.js at both widths, light and dark: text under 13 px, or too faint against what it sits on
//   console   console.error messages and uncaught page errors since the last check (with the URL they happened on)
//   links     every same-origin a[href], link[href], img[src] and script[src] of the page, each URL fetched once per run (HEAD, then GET when HEAD is refused) with the page's
//             cookies: a status of 400 or more is broken. Event streams (/stream, /events) and /logout are not fetched.
//   shots     <prefix>-<nn>-<path>-<width>-<light|dark>.png, full page (cut at 4000 px), light and dark through prefers-color-scheme
// A page is audited once per path AND content state: the key is the path plus a hash of what the page shows (its element structure and its text, digits ignored), so a list
// page checked empty is checked again once it is filled, and a reload of the same state is not (MAX_STATES per path bounds a page that never settles; a state skipped for that is listed in audit.capped and in results.json ux_summary.state_cap). check() with
// { again: true } audits anyway. finding(rec) is the one list of what is wrong on a page; audit.findings() lists them for every audited page.
// The measuring (overflow) is the shared measure of ci/pw/t_overflow.js; attach(page, { measure }) can swap it.
'use strict';
const path = require('path'), fs = require('fs');

const WIDTHS = [[1440, 900], [390, 844]], SCHEMES = ['light', 'dark'], MAX_H = 4000;
const MAX_STATES = 6; // audits of one path in different states
const SKIP_LINK = /\/(stream|events|logout)(\?|$)/;

// The measuring is the shared measure of ci/pw/t_overflow.js (one set of rules and exemptions: the sideways strips, the workflow canvas, text that does not wrap...). It runs in
// the page and returns [{el, px, kind, text}]; at most MAX_FOUND are kept per width and per page, the rest are counted.
const overflowIn = require('../../pw/t_overflow.js').measure;
const readable = require('../../pw/readable.js');
const MAX_FOUND = 8;
const capped = os => os.length > MAX_FOUND ? [...os.slice(0, MAX_FOUND), { el: `${os.length - MAX_FOUND} more`, px: 0, kind: 'not listed', text: '' }] : os;

// stateIn runs in the page: a hash of what it shows now (element structure and text with digit runs folded, so a clock does not make a new state)
function stateIn() {
  let s = '';
  for (const e of document.body.querySelectorAll('*')) s += e.tagName + (e.id ? '#' + e.id : '') + '|';
  s += '\n' + document.body.innerText.replace(/\d+/g, '#').replace(/\s+/g, ' ');
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) { h ^= s.charCodeAt(i); h = Math.imul(h, 16777619) >>> 0; }
  return h.toString(16);
}

// finding lists what is wrong on one audited page, in words
const finding = rec => [
  ...Object.entries(rec.overflow).flatMap(([w, os]) => os.map(o => `${w}px: ${o.el} ${o.kind}${o.px ? ` by ${o.px}px` : ''}${o.text ? ` (${o.text})` : ''}`)),
  ...Object.entries(rec.readable || {}).flatMap(([at, fs]) => fs.map(f => `${at}: ${readable.fmt(f)}`)),
  ...rec.console.map(e => `console: ${e.text} (on ${new URL(e.url).pathname})`),
  ...rec.broken.map(b => `broken link: ${b.url} (${b.status})`),
];

function attach(page, { outDir, prefix = 'ux', base = 'light', measure = overflowIn } = {}) {
  const pages = [], done = new Set(), linkStatus = new Map(), states = new Map(), capMap = new Map();
  let errors = [], n = 0;
  // a form's refusal is the page, not a broken resource: the product answers a refused POST with the page and 422 (web/core, every form), and Chromium logs that document as
  // "Failed to load resource". The step judges the refusal's words; any other failed load, and any 422 that is not the main frame's own POST answer, stays a finding.
  const refusals = new Set();
  page.on('response', r => { const q = r.request(); if (r.status() === 422 && q.method() === 'POST' && q.isNavigationRequest() && q.frame() === page.mainFrame()) refusals.add(r.url()); });
  const real = es => es.filter(e => !(e.loc && refusals.has(e.loc) && /^Failed to load resource: the server responded with a status of 422/.test(e.text)));
  page.on('console', m => { if (m.type() === 'error') errors.push({ url: page.url(), text: m.text().slice(0, 300), loc: (m.location() || {}).url }); });
  page.on('pageerror', e => errors.push({ url: page.url(), text: ('uncaught: ' + (e.message || e)).slice(0, 300) }));
  fs.mkdirSync(outDir, { recursive: true });

  async function links() {
    const origin = new URL(page.url()).origin;
    const urls = await page.evaluate(o => [...new Set([...document.querySelectorAll('a[href], link[href], img[src], script[src]')]
      .map(e => { try { const u = new URL(e.getAttribute('href') || e.getAttribute('src'), location.href); u.hash = ''; return u.origin === o ? u.href : ''; } catch { return ''; } }).filter(Boolean))], origin);
    const broken = [];
    for (const u of urls) {
      if (SKIP_LINK.test(new URL(u).pathname)) continue;
      if (!linkStatus.has(u)) {
        let st = 0;
        try {
          const r = await page.context().request.fetch(u, { method: 'HEAD', timeout: 10000, failOnStatusCode: false });
          st = r.status();
          if (st === 405 || st === 501) st = (await page.context().request.get(u, { timeout: 10000, failOnStatusCode: false })).status();
        } catch (e) { st = -1; }
        linkStatus.set(u, st);
      }
      const st = linkStatus.get(u);
      if (st >= 400 || st < 0) broken.push({ url: u.slice(origin.length), status: st < 0 ? 'no answer' : st });
    }
    return { count: urls.length, broken };
  }

  // check runs every check on the current page; label names the page in the record and the screenshots
  async function check(label = '', { again = false } = {}) {
    const u = new URL(page.url()), urlPath = u.pathname;
    if (!/^https?:$/.test(u.protocol)) return null; // about:blank: no page yet
    await page.waitForLoadState('load').catch(() => {});
    const hash = await page.evaluate(stateIn).catch(() => ''), key = urlPath + '#' + hash, seen = states.get(urlPath) || 0;
    if (!again && !done.has(key) && seen >= MAX_STATES) { // a path that keeps changing: this state is not audited; the record says so
      const c = capMap.get(urlPath) || { path: urlPath, audited: seen, max: MAX_STATES, skipped: 0, labels: [] };
      c.skipped++; if (c.labels.length < 5 && !c.labels.includes(label)) c.labels.push(label); capMap.set(urlPath, c);
    }
    if (!again && (done.has(key) || seen >= MAX_STATES)) {
      const rec = [...pages].reverse().find(p => p.path === urlPath);
      if (rec && real(errors).length) { rec.console.push(...real(errors)); errors = []; rec.findings = finding(rec); }
      return rec;
    }
    done.add(key); states.set(urlPath, seen + 1);
    const vp = page.viewportSize() || { width: WIDTHS[0][0], height: WIDTHS[0][1] };
    const rec = { n: ++n, path: urlPath, state: hash, query: u.search, label, title: await page.title().catch(() => ''), overflow: {}, readable: {}, console: [], broken: [], shots: [] };
    const slug = (urlPath.replace(/^\/|\/$/g, '').replace(/[^a-z0-9]+/gi, '-') || 'home').slice(0, 60);
    try {
      for (const [w, h] of WIDTHS) {
        await page.setViewportSize({ width: w, height: h });
        for (const scheme of SCHEMES) {
          await page.emulateMedia({ colorScheme: scheme });
          const hard = await readable.look(page); // waits for the fades: the overflow and the picture below are of the settled page too
          if (scheme === SCHEMES[0]) rec.overflow[w] = capped(await page.evaluate(measure));
          rec.readable[`${w}px ${scheme}`] = hard.slice(0, MAX_FOUND);
          const hgt = Math.min(MAX_H, await page.evaluate(() => document.documentElement.scrollHeight));
          const shot = `${prefix}-${String(rec.n).padStart(2, '0')}-${slug}-${w}-${scheme}.png`;
          await page.screenshot({ path: path.join(outDir, shot), fullPage: true, clip: { x: 0, y: 0, width: w, height: Math.max(hgt, h) } });
          rec.shots.push(shot);
        }
      }
    } finally {
      await page.setViewportSize(vp);
      await page.emulateMedia({ colorScheme: base });
    }
    const l = await links();
    rec.links = l.count; rec.broken = l.broken;
    rec.console = real(errors); errors = [];
    rec.findings = finding(rec);
    pages.push(rec);
    return rec;
  }
  // findings: every finding of every audited page, {n, path, label, finding}
  const findings = () => pages.flatMap(p => (p.findings || []).map(f => ({ n: p.n, path: p.path, label: p.label, finding: f })));
  // stateCap: the paths that hit MAX_STATES and had a later state left unaudited, {path, audited, max, skipped, labels}
  return { check, pages, linkStatus, findings, get capped() { return [...capMap.values()]; } };
}

module.exports = { attach, overflowIn, stateIn, finding };
