// test/create-repo.test.js: journey 3.8 makes the project's repository through the GUI, never from a fixture (realrun-2026-11-22 item 1). node test/create-repo.test.js (no browser:
// a stand-in for the code-host page and the pages around it). Two products: one with the "Create a repository" action and one without (what main was): the step must pass on the
// first and say what is missing on the second, and j3 must call it (not pickCodeHost, whose fixture repository a --test-modules install makes).
'use strict';
const fs = require('fs'), path = require('path');
const S = require('../../steps.js');

// A stand-in product: screens by address, each with the selectors it answers (text, inputs, what a click leads to). create: the pick page offers Create.
function product(create, log) {
  let screen = 'project', typed = {};
  const SLUG = 'jr1';
  const screens = () => ({
    project: { [`a[href="/projects/${SLUG}/code-host"]`]: { go: 'pick' } },
    pick: { '#pick-form': {}, '#pick-repo-typed': {}, '#pick-save': { go: 'refused' }, ...(create ? { '#create-form': {}, '#create-name': { value: SLUG }, '#create-save': { go: 'picked' } } : {}) },
    refused: { '#pick-form': {}, '#pick-refusal': { text: create ? 'Refused. The bot cannot push to nobody/jr1-missing. Create a repository below, or pick one of its repositories.' : '' },
      '#pick-repo-typed': {}, '#pick-save': { go: 'refused' }, ...(create ? { '#create-form': {}, '#create-name': { value: SLUG }, '#create-save': { go: 'picked' } } : {}) },
    picked: { '#picked-created': { text: 'Repository paranoia-bot/jr1 created' }, '#picked-health': { text: 'health ok The bot can read and push to paranoia-bot/jr1' }, '#picked-webhook': { text: 'webhook Forgejo calls Paranoia when CI ends' } },
    settings: { '#code-host-current': { text: 'forgejo · paranoia-bot/jr1' }, '#code-host-webhook': { text: 'webhook made' } },
  })[screen] || {};
  const loc = sel => {
    const e = screens()[sel];
    const o = { count: async () => (e ? 1 : 0), first: () => o, innerText: async () => { if (!e || e.text === undefined) throw new Error('no ' + sel); return e.text; },
      inputValue: async () => (e && e.value !== undefined ? e.value : typed[sel] || ''), click: async () => { if (e && e.go) { log.push('click ' + sel); screen = e.go; } } };
    return o;
  };
  const page = { locator: loc, url: () => `http://x/projects/${SLUG}${screen === 'project' ? '' : screen === 'settings' ? '/settings' : '/code-host'}`, waitForNavigation: async () => {}, waitForLoadState: async () => {},
    waitForResponse: async () => ({}), click: async sel => loc(sel).click(), fill: async (sel, v) => { typed[sel] = v; log.push(`fill ${sel}=${v}`); }, selectOption: async () => {} };
  return { page, SLUG, s: { projectOk: true, codeHost: 'forgejo' }, go: async u => { screen = u.endsWith('/settings') ? 'settings' : u === `/projects/${SLUG}` ? 'project' : screen; return 200; },
    here: () => new URL(page.url()).pathname, text: async () => Object.values(screens()).map(e => e.text || '').join(' '), selectOptions: async () => [] };
}

(async () => {
  const bad = [];
  const ok = (name, cond, more) => { console.log(`${cond ? 'ok  ' : 'FAIL'} ${name}${cond ? '' : ' ' + (more || '')}`); if (!cond) bad.push(name); };
  ok('steps.js has createCodeHostRepo', typeof S.createCodeHostRepo === 'function');
  if (typeof S.createCodeHostRepo === 'function') {
    const l1 = [], l2 = [];
    const green = await S.createCodeHostRepo(product(true, l1)), red = await S.createCodeHostRepo(product(false, l2));
    ok('3.8 passes when the pick page offers Create: refuses the missing repository, creates, health green', green.status === 'PASS' && /fill #pick-repo-typed=nobody\/jr1-missing\|click #pick-save\|click #create-save$/.test(l1.join('|')), JSON.stringify({ green, l1 }));
    ok('3.8 is BLOCKED and names the missing Create action when the page has none (what main was)', red.status === 'BLOCKED' && /no "Create a repository" action/.test(red.reason), JSON.stringify(red));
  }
  const j3 = fs.readFileSync(path.join(__dirname, '..', 'j3-project.js'), 'utf8');
  ok('j3 3.8 calls createCodeHostRepo', /'3\.8'[^\n]*createCodeHostRepo/.test(j3));
  ok('j3 does not pick the fixture repository', !/pickCodeHost|acceptance-app/.test(j3.replace(/\/\/[^\n]*/g, '')));
  const j4 = fs.readFileSync(path.join(__dirname, '..', 'j4-work.js'), 'utf8');
  ok('j4 does not pick the fixture repository', !/pickCodeHost|acceptance-app/.test(j4.replace(/\/\/[^\n]*/g, '')));
  process.exit(bad.length ? 1 : 0);
})();
