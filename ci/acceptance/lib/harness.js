// lib/harness.js: what every GUI acceptance script shares: the live-instance guard, Playwright and the browser, the page helpers (go, here, text, selectOptions), the
// owner's sign-in through the login form, and the config export's tar reader. first-run.js and the owner journeys (journeys/) build their run context with ctx().
'use strict';
const fs = require('fs');

// refuseLive exits 2 for a live instance (the box's production port 8310, its https 8443 or its tailnet name) unless ACCEPTANCE_ALLOW_LIVE=1: the scripts write projects and cards.
function refuseLive(base, who) {
  if (/:(8310|8443)(\/|$)|\.ts\.net/.test(base) && process.env.ACCEPTANCE_ALLOW_LIVE !== '1') {
    console.error(`${who}: ${base} looks like a live instance; it creates projects and cards (set ACCEPTANCE_ALLOW_LIVE=1 to run anyway)`);
    process.exit(2);
  }
}

// launch starts Chromium (PW_CORE: a playwright-core module, CHROMIUM: an executable; both optional) and returns {pw, browser}.
async function launch() {
  const pw = require(process.env.PW_CORE || 'playwright-core');
  const browser = await pw.chromium.launch({ executablePath: process.env.CHROMIUM || undefined, args: ['--no-sandbox'] });
  return { pw, browser };
}

// ctx is the run context of one page: the helpers every step uses. base is the instance's URL.
function ctx(page, base) {
  const url = p => base.replace(/\/$/, '') + p;
  const c = {
    page, base, url,
    // the page's own content, without the navigation (whose labels, like "Skills", would match every check)
    text: async () => (await page.locator((await page.locator('main').count()) ? 'main' : 'body').first().innerText()).replace(/\s+/g, ' '),
    go: async p => { const r = await page.goto(url(p)); return r ? r.status() : 0; },
    here: () => new URL(page.url()).pathname,
    selectOptions: async sel => page.locator(sel + ' option').evaluateAll(os => os.map(o => o.value || o.textContent.trim())),
  };
  return c;
}

const sleep = ms => new Promise(r => setTimeout(r, ms));
const readSecret = f => fs.readFileSync(f, 'utf8').replace(/\r?\n$/, '');

// signIn fills the login form (#l, #p) and returns where the owner landed ('' when the form refused). The password is read by the caller, never printed.
async function signIn(c, login, pass) {
  const { page } = c;
  await c.go('/login');
  await page.fill('#l', login); await page.fill('#p', pass);
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && /\/login$/.test(r.url())), page.click('#go, button[type=submit]')]);
  await page.waitForLoadState('load');
  return c.here() !== '/login' ? c.here() : '';
}

// untar reads a ustar archive (the config export's, pkg/configexport Pack) into {path: text}; PAX header entries are skipped.
function untar(buf) {
  const out = {};
  for (let at = 0; at + 512 <= buf.length;) {
    const h = buf.subarray(at, at + 512), str = (a, b) => h.subarray(a, b).toString('utf8').replace(/\0.*$/s, '');
    if (!h.some(b => b)) break;
    const size = parseInt(str(124, 136).trim() || '0', 8), type = str(156, 157), name = (str(345, 500) ? str(345, 500) + '/' : '') + str(0, 100);
    if (type === '0' || type === '') out[name] = buf.subarray(at + 512, at + 512 + size).toString('utf8');
    at += 512 + Math.ceil(size / 512) * 512;
  }
  return out;
}

// refusal is the words of a refused POST's page ("Refused. ..."), from its HTML.
const refusal = async r => ((await r.text()).replace(/<[^>]+>/g, ' ').replace(/&#34;/g, '"').replace(/\s+/g, ' ').match(/Refused\.[^<]{0,400}/) || [''])[0];

module.exports = { refuseLive, launch, ctx, sleep, readSecret, signIn, untar, refusal };
