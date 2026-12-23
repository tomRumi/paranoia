// steps.js: the GUI steps of the acceptance, shared by first-run.js (design v3 §1, the M3/M4 exits) and the owner journeys (journeys/). Each takes the run context c
// (lib/harness.js ctx, plus SLUG, PREFIX, LOGIN, made, typed and the run's state c.s) and returns a step record {status, reason, ...facts}: PASS, BLOCKED (the GUI lacks
// it: the screen and what is missing) or ERROR (a step it needs failed). What a step learns for the later ones goes to c.s: projectOk, binding, codeHost, harnesses, key.
'use strict';
const fs = require('fs');
const { sleep, readSecret, signIn, untar, refusal } = require('./lib/harness.js');

// made is what a run of project slug makes: the HTTP tool server, the stdio one, the skill source, the secret-file credential and its file under /run/secrets
const made = slug => ({ http: `acc_http_${slug.replace(/[^a-z0-9]/g, '_')}`, stdio: `acc_browser_${slug.replace(/[^a-z0-9]/g, '_')}`, source: `acc-skills-${slug}`.slice(0, 31),
  cred: `acc-file-${slug}`, file: 'acc-file', tool: `acc-tool-${slug}` });
const TEST_TOOL_URL = () => process.env.TEST_TOOL_URL || 'http://127.0.0.1:8314/mcp';
// merge joins the records of a step made of parts: PASS only when every part passed
const merge = (...recs) => { const bad = recs.filter(r => r.status !== 'PASS'); return Object.assign({}, ...recs, { status: bad.length ? (bad.some(r => r.status === 'ERROR') ? 'ERROR' : 'BLOCKED') : 'PASS', reason: (bad.length ? bad : recs).map(r => r.reason).join('; ') }); };

// 1. A fresh install has no user. The GUI must offer a first-run screen (owner account, one-time token) without a shell.
async function firstRun(c) {
  const root = await c.go('/');
  const atRoot = c.here();
  await c.go('/setup');
  const atSetup = c.here();
  const t = await c.text();
  const offers = await c.page.locator('a, button').evaluateAll(es => es.map(e => e.textContent.trim()).filter(Boolean));
  const firstRun = /create (the )?owner|first run|create account|set a password|one-time/i.test(t);
  if (firstRun) return { status: 'PASS', reason: 'a first-run screen is offered', offers };
  return { status: 'BLOCKED', screen: atSetup,
    reason: `no first-run screen: / -> ${atRoot} (HTTP ${root}), /setup -> ${atSetup}; the login page offers only "Sign in" (${offers.join(', ')}); the owner can only be made on the CLI (ao admin set-password)` };
}

// 1b. The owner creates their account on the first-run form that the URL install.sh printed leads to (journey 1, step 1.3). Starting from startPath (the printed URL) and
// clicking only, the script finds a form with a password field that is not the sign-in form, fills it with a password it chose itself (random, kept in c.s.ownerPassword,
// never printed or written), and submits it. PASS only when that form took it; 1.4 then signs in with this account. No such form: BLOCKED, with what the page offers instead.
// Words about a first-run screen, or a typed /setup, are not a pass.
const FIRST_RUN_LINK = /create (the )?(owner )?account|create (the )?owner|first run|set up (the )?(owner|account)|get started/i;
async function findFirstRunForm(c) {
  const { page } = c;
  const form = () => page.locator('form:has(input[type=password]):not(:has(#p))'); // the sign-in form has #l and #p
  if (await form().count()) return { form: form().first(), via: 'the page itself' };
  const link = page.locator('main a[href], a[href]').filter({ hasText: FIRST_RUN_LINK }).first();
  if (await link.count()) {
    const text = (await link.innerText()).trim().replace(/\s+/g, ' ');
    await Promise.all([page.waitForLoadState('load'), link.click()]);
    if (await form().count()) return { form: form().first(), via: `the link "${text}"` };
  }
  return null;
}
async function createOwner(c, startPath) {
  const { page } = c;
  const st = await c.go(startPath);
  const landed = c.here(), offers = await page.locator('a, button').evaluateAll(es => es.map(e => e.textContent.trim()).filter(Boolean)).catch(() => []);
  const hit = st < 400 ? await findFirstRunForm(c) : null;
  if (!hit) return { status: 'BLOCKED', screen: landed, offers,
    reason: `no first-run form: ${startPath} (HTTP ${st}) opens ${landed}, which offers ${offers.length ? offers.slice(0, 8).join(', ') : 'nothing'} and no form that creates the owner account (found without typing a URL); the owner can only be made on the CLI (ao admin set-password)` };
  const pw = require('crypto').randomBytes(18).toString('base64url');
  const { form, via } = hit, login = c.LOGIN;
  for (const inp of await form.locator('input').all()) {
    const type = ((await inp.getAttribute('type')) || 'text').toLowerCase(), name = ((await inp.getAttribute('name')) || '') + ((await inp.getAttribute('id')) || '');
    if (type === 'password') await inp.fill(pw);
    else if (type === 'email') await inp.fill(`${login}@example.test`);
    else if (type === 'text' && !/token|code/i.test(name)) await inp.fill(login);
    else if (type === 'checkbox' && /terms|agree|confirm/i.test(name)) await inp.check();
  }
  const [r] = await Promise.all([page.waitForResponse(r => r.request().method() === 'POST', { timeout: 30000 }).catch(() => null), form.locator('button[type=submit], button:not([type]), input[type=submit]').first().click()]);
  await page.waitForLoadState('load');
  const alert = page.locator('[role=alert], .refuse, .error'), refused = (await alert.count()) ? await alert.first().innerText() : '';   // count first: an absent element costs the default 30 s wait
  const stillForm = await page.locator('form:has(input[type=password]):not(:has(#p))').count();
  if (!r || r.status() >= 400 || refused || stillForm) return { status: 'BLOCKED', screen: c.here(), via, reason: `the first-run form (${via}) did not take the account: ${r ? 'HTTP ' + r.status() : 'no answer'}${refused ? ', "' + refused.replace(/\s+/g, ' ').slice(0, 160) + '"' : ''}` };
  c.s.ownerLogin = login; c.s.ownerPassword = pw;
  return { status: 'PASS', screen: c.here(), via, reason: `the first-run form (${via}) made the owner account ${login} with a password the script chose; landed on ${c.here()}` };
}

// 2b. Sign in as the owner for the journeys: with the account step 1.3 made (c.s.ownerPassword). With none there is no account to sign in as: BLOCKED. RIG_CLI_OWNER=1 then
// uses the CLI-made owner (PASSWORD_FILE, `ao admin set-password`) so the later steps can run; the record says it was the rig, the step stays BLOCKED, never PASS, and the gate stays red.
async function signInCreated(c) {
  if (c.s.ownerPassword) {
    await c.page.context().clearCookies();
    const at = await signIn(c, c.s.ownerLogin, c.s.ownerPassword);
    c.s.signedIn = !!at;
    return at ? { status: 'PASS', reason: `signed in as ${c.s.ownerLogin}, the account step 1.3 made, landed on ${at}` } : { status: 'BLOCKED', reason: 'sign-in with the account step 1.3 made was refused: still on /login' };
  }
  if (process.env.RIG_CLI_OWNER !== '1') return { status: 'BLOCKED', reason: 'no owner account: step 1.3 made none (the owner can only be made on the CLI), so there is no account to sign in as' };
  if (!process.env.PASSWORD_FILE) return { status: 'ERROR', reason: 'RIG_CLI_OWNER=1 but no PASSWORD_FILE: no owner to sign in as' };
  const at = await signIn(c, c.LOGIN, readSecret(process.env.PASSWORD_FILE));
  c.s.signedIn = !!at;
  return at ? { status: 'BLOCKED', rig_ok: true, reason: `RIG ONLY: signed in as ${c.LOGIN}, made on the CLI (1.3 made no account), landed on ${at}; the later steps run on it` } : { status: 'BLOCKED', reason: 'sign-in refused: still on /login' };
}

// 2. Sign in as the owner (PASSWORD_FILE: made by the one allowed shell step while step 1 is BLOCKED).
async function signInOwner(c) {
  if (!process.env.PASSWORD_FILE) return { status: 'ERROR', reason: 'no PASSWORD_FILE: no owner to sign in as' };
  const at = await signIn(c, c.LOGIN, readSecret(process.env.PASSWORD_FILE));
  c.s.signedIn = !!at;
  return at ? { status: 'PASS', reason: `signed in as ${c.LOGIN}, landed on ${at}` } : { status: 'BLOCKED', reason: 'sign-in refused: still on /login' };
}

// 3. Model provider (D-7: OpenRouter or Claude, as installable modules; M3 PR 3b). The page lists the installed modules; the fake-provider test module (installed by
// install.sh --test-modules) is added through its form, Check now answers ok, and the agent config page offers it. No real key is entered: Claude and OpenRouter are recorded
// as offered (the Claude form's Max token words included); the RC run adds Claude with a real `claude setup-token` token.
async function provider(c) {
  const { page } = c;
  const st = await c.go('/integrations/providers');
  if (st !== 200 || !(await page.locator('#prov-modules').count())) return { status: 'BLOCKED', reason: `no Model providers page (/integrations/providers: HTTP ${st})` };
  const mods = await page.locator('[data-add-module]').evaluateAll(es => es.map(e => e.getAttribute('data-add-module')));
  const offered = { modules: mods, openrouter: mods.includes('openrouter'), claude: mods.includes('claude') };
  if (offered.claude) {
    await c.go('/integrations/providers/new?module=claude');
    const t = await c.text();
    offered.claude_max_default = await page.locator('#auth-anthropic_oauth:checked').count() > 0;
    offered.claude_words = /setup-token/.test(t) && /agent can read it/i.test(t) && /Anthropic does not allow it to be proxied/.test(t);
  }
  const gaps = [];
  if (!offered.openrouter || !offered.claude) gaps.push(`the page offers the modules [${mods.join(', ')}], not both OpenRouter and Claude`);
  if (offered.claude && !(offered.claude_max_default && offered.claude_words)) gaps.push('the Claude form does not default to the Max token with its words (setup-token; the agent can read it; Anthropic does not allow it to be proxied)');
  if (!mods.includes('fake-provider')) return { status: 'BLOCKED', offered, reason: [...gaps, 'the fake-provider test module is not installed (install.sh --test-modules)'].join('; ') };
  await c.go('/integrations/providers');
  const have = await page.locator('[data-provider="fake-provider"]').count();
  if (!have) {
    await c.go('/integrations/providers/new?module=fake-provider');
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/providers')), page.click('#prov-add-save')]);
    await page.waitForLoadState('load');
  }
  await c.go('/integrations/providers/fake-provider');
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && /\/check$/.test(r.url())), page.click('#prov-check')]);
  await page.waitForLoadState('load');
  const check = (await page.locator('#prov-detail [data-check]').first().innerText().catch(() => '')).replace(/\s+/g, ' ');
  if (!/\bok\b/.test(check)) gaps.push(`Check now on fake-provider did not answer ok (${check || 'no check shown'})`);
  const agents = await (async () => { await c.go('/agents'); return page.locator('a[href$="/config"]').evaluateAll(as => as.map(a => a.getAttribute('href').split('/')[2])); })();
  const agent = agents.includes('engineer') ? 'engineer' : agents[0];
  let providers = [];
  if (agent) { await c.go(`/agents/${agent}/config`); providers = await c.selectOptions('#provider'); }
  if (!providers.includes('fake-provider')) gaps.push(`the agent config page (${agent || 'no agent'}) offers the providers [${providers.join(', ')}], not fake-provider`);
  Object.assign(offered, { check, agent_config_providers: providers });
  return { status: gaps.length ? 'BLOCKED' : 'PASS', offered, reason: gaps.length ? gaps.join('; ') : `fake-provider added on /integrations/providers, checked (${check}), offered on /agents/${agent}/config; Claude (Max token by default) and OpenRouter offered` };
}

// 4. Code host and its bot (design v3 M3 PR 5; Forgejo is bundled on the VM): Integrations → Code hosts lists the Forgejo the install registered with its bot (ops/forgejo/bot.sh,
// paranoia-bot), checked. Without a registered host the step registers one through the page's form when REGISTER_URL and REGISTER_TOKEN_FILE are given (a Forgejo that is
// not the bundled one; the token is read from the file, never printed). The pick of a repository for the project is step 13 (the project is made in step 5).
async function codeHost(c) {
  const { page } = c;
  const st = await c.go('/integrations/code-hosts');
  if (st !== 200 || !(await page.locator('#hosts-list').count())) return { status: 'BLOCKED', screen: '/integrations/code-hosts', reason: `no Code hosts page (HTTP ${st})` };
  let names = await page.locator('[data-code-host]').evaluateAll(es => es.map(e => e.getAttribute('data-code-host')));
  if (!names.length && process.env.REGISTER_URL && process.env.REGISTER_TOKEN_FILE) {
    await page.selectOption('#host-module', 'forgejo');
    await page.fill('#host-url', process.env.REGISTER_URL);
    await page.fill('#host-token', fs.readFileSync(process.env.REGISTER_TOKEN_FILE, 'utf8').trim());
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/code-hosts')), page.click('#host-save')]);
    await page.waitForLoadState('load');
    names = await page.locator('[data-code-host]').evaluateAll(es => es.map(e => e.getAttribute('data-code-host')));
  }
  if (!names.length) return { status: 'BLOCKED', reason: 'no code host is registered: the product install registers the bundled Forgejo with its bot (ops/forgejo/bot.sh, AO_FORGEJO=yes)' };
  const host = c.s.codeHost = names.includes('forgejo') ? 'forgejo' : names[0];
  c.s.codeHostUrl = (await page.locator(`[data-code-host="${host}"] [data-host-url]`).first().innerText().catch(() => '')).trim();
  const card = sel => page.locator(`[data-code-host="${host}"] ${sel}`).first().innerText().catch(() => '');
  if (!/checked/.test(await card('[data-host-ok]')) && await page.locator(`#host-check-${host}`).count()) { // not checked yet, or failed: check now, once
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/code-hosts/check')), page.click(`#host-check-${host}`)]);
    await page.waitForLoadState('load');
  }
  const facts = { host, url: await card('[data-host-url]'), ok: await card('[data-host-ok]'), bot: await card('[data-host-bot]'), token: await card('[data-host-token]'),
    scopes: await card('[data-host-scopes]'), check: await card('[data-host-check]'), webhook: await card('[data-host-webhook]') };
  const gaps = [];
  if (facts.ok.trim() !== 'checked') gaps.push(`the host ${host} is not checked ok: ${facts.check}`);
  if (!/^[A-Za-z0-9_.-]+$/.test(facts.bot.trim())) gaps.push(`the card names no bot (${facts.bot.trim()})`);
  if (/no bot token/.test(facts.token)) gaps.push('the host has no bot token');
  return { status: gaps.length ? 'BLOCKED' : 'PASS', ...facts, reason: gaps.length ? gaps.join('; ') : `${host} (${facts.url}) registered and checked: bot ${facts.bot.trim()}, scopes ${facts.scopes}` };
}

// 5. A first project from a shipped template (TEMPLATE, default software).
async function project(c) {
  const { page, SLUG, PREFIX } = c;
  await c.go('/projects/new');
  const templates = await c.selectOptions('#f-workflow');
  const want = process.env.TEMPLATE || 'software', tpl = templates.includes(want) ? want : templates[0];
  await page.fill('#f-slug', SLUG); await page.fill('#f-prefix', PREFIX);
  await page.selectOption('#f-workflow', tpl);
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST', { timeout: 120000 }), page.click('#create-project')]);
  await page.waitForLoadState('load');
  const t = await c.text(), landed = c.here();
  await c.go('/projects');
  c.s.projectOk = (await c.text()).includes(SLUG);
  if (!c.s.projectOk) return { status: 'BLOCKED', templates, reason: `Create project did not make ${SLUG}: ${t.slice(0, 300)}` };
  await c.go(`/projects/${SLUG}`);
  c.s.binding = (await page.locator('#missing-summary').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();   // what the project page says is missing (journey 3.2)
  return { status: 'PASS', templates, template: tpl, binding: c.s.binding, landed, reason: `project ${SLUG} (prefix ${PREFIX}) made from template "${tpl}"; templates offered: ${templates.join(', ')}`, after_create: t.slice(0, 400) };
}

// 7. Agents: each role's provider, model and harness are chosen in the GUI.
async function agents(c) {
  await c.go('/agents');
  const names = await c.page.locator('a[href$="/config"]').evaluateAll(as => as.map(a => a.getAttribute('href').split('/')[2]));
  const agent = names.includes('engineer') ? 'engineer' : names[0];
  if (!agent) return { status: 'BLOCKED', reason: 'no agents listed' };
  await c.go(`/agents/${agent}/config`);
  const providers = await c.selectOptions('#provider');
  const harnesses = c.s.harnesses = await c.selectOptions('#harness');
  const models = await c.selectOptions('#model');
  const facts = { agents: names, providers, models, harnesses };
  if (!harnesses.length) return { status: 'BLOCKED', ...facts, reason: `/agents/${agent}/config: the Harness list is empty (the seed set "fake", the page offers nothing to choose); providers offered: ${providers.join(', ') || 'none'}` };
  return { status: 'PASS', ...facts, reason: `agents ${names.join(', ')}; harnesses ${harnesses.join(', ')}; providers ${providers.join(', ')}` };
}

// addCredential adds one credential on Integrations → Credentials (name, scope: '' shared or a project, class tool or file, its one field "value") and returns what its
// row says of the value ("version 1"). The value is pushed to c.typed (step 14 checks that no export holds it) and never printed.
async function addCredential(c, name, scope, cls, v) {
  const { page } = c;
  await c.go('/integrations/credentials');
  await page.locator('#cred-add > summary').click();
  await page.fill('#c-name', name);
  await page.selectOption('#c-scope', scope);
  await page.check(`#c-class-${cls}`);
  await page.fill('input[name="field_1"]', 'value');
  c.typed.push(v);
  await page.fill('textarea[name="value_1"]', v);
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/credentials')), page.click('#cred-add-save')]);
  await page.waitForLoadState('load');
  return page.locator(`[data-credential="${name}"] [data-value]`).first().innerText().catch(() => '');
}
const credentialsPage = async c => {
  const st = await c.go('/integrations/credentials');
  return st !== 200 || !(await c.page.locator('#cred-add-form').count()) ? { status: 'BLOCKED', reason: `no Credentials page with an add form (/integrations/credentials: HTTP ${st})` } : null;
};

// 10a. A shared tool credential holding the test tool server's public bearer "testtoken" (step 11 signs in with it, design v3 M4 §9) shows version 1.
async function toolCredential(c) {
  const no = await credentialsPage(c); if (no) return no;
  const v = await addCredential(c, c.made.tool, '', 'tool', 'testtoken');
  return /version 1\b/.test(v) ? { status: 'PASS', reason: `${c.made.tool} (tool, shared) at version 1` }
    : { status: 'BLOCKED', reason: `the shared tool credential ${c.made.tool} does not show version 1 (${v || 'not listed'})` };
}

// 10b. A secret file of the project (a random value, never printed or recorded) shows version 1; the project's Secrets tab offers it and not the tool credential.
async function fileCredential(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  const no = await credentialsPage(c); if (no) return no;
  const { SLUG, made } = c, file = made.cred;
  const v = await addCredential(c, file, SLUG, 'file', require('crypto').randomBytes(18).toString('base64url'));
  await c.go(`/projects/${SLUG}/secrets`);
  const offered = await c.page.locator('.secrow').evaluateAll(es => es.map(e => e.getAttribute('data-secret')));
  const gaps = [];
  if (!/version 1\b/.test(v)) gaps.push(`the project file credential ${file} does not show version 1 (${v || 'not listed'})`);
  if (!offered.includes(file)) gaps.push(`the Secrets tab picker does not offer ${file} (offers: ${offered.join(', ') || 'nothing'})`);
  if (offered.includes(made.tool)) gaps.push(`the Secrets tab picker offers the tool credential ${made.tool}, which agents must never see`);
  return { status: gaps.length ? 'BLOCKED' : 'PASS', offered, reason: gaps.length ? gaps.join('; ') : `${file} (secret file, ${SLUG}) at version 1; the picker offers ${file} only` };
}

// 10. Credentials (design v3 M3 PR 1b): the shared tool credential and the project secret file.
async function credentials(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  const no = await credentialsPage(c); if (no) return no;
  return merge(await toolCredential(c), await fileCredential(c));
}

const saveTool = async c => { await Promise.all([c.page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/tools')), c.page.click('#t-save')]); await c.page.waitForLoadState('load'); };
const toolForm = async c => {
  const st = await c.go('/integrations/tools/new');
  return st !== 200 || !(await c.page.locator('#tool-form').count()) ? { status: 'BLOCKED', reason: `no Tool servers page with an add form (/integrations/tools/new: HTTP ${st})` } : null;
};
// checkTool presses Check on a tool server's page and returns {ok, words}: ok is the page's own success signal (#tool-check is an okbar when the check answered, a refuse bar
// when not: web/screens/integrations/templates/toolservers.html, CheckOK).
async function checkTool(c) {
  await Promise.all([c.page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/tools/check')), c.page.click('#t-check')]);
  await c.page.waitForLoadState('load');
  return { ok: (await c.page.locator('#tool-check.okbar').count()) > 0, words: (await c.page.locator('#tool-check').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim() };
}

// classReadTools does what the Check tells the owner ("Class them below"): the test tool server declares no readOnlyHint, so its tools start as write, and a read-only run needs one classed read
// (the card's run stops at readiness otherwise: "has no tool classed read"). The owner picks read on the server's form and saves; the form is read back. Returns the gaps.
async function classReadTools(c, name, tools) {
  const { page } = c, gaps = [];
  for (const t of tools) {
    if (!(await page.locator(`#t-cls-${t}`).count())) { gaps.push(`the form of ${name} does not list the tool ${t} to class (the Check said it offered it)`); continue; }
    await page.selectOption(`#t-cls-${t}`, 'read');
  }
  if (gaps.length) return gaps;
  await saveTool(c);
  for (const t of tools) if ((await page.locator(`#t-cls-${t}`).inputValue().catch(() => '')) !== 'read') gaps.push(`${t} is not classed read after saving the form of ${name} (${c.here()}): ${(await c.text()).slice(0, 200)}`);
  return gaps;
}

// 11a. The test tool server (TEST_TOOL_URL) added as an HTTP server signed in with the shared tool credential (picked from the list) and checked: the check answers ok.
async function httpToolServer(c, name = c.made.http, toolURL = TEST_TOOL_URL(), classRead = name === c.made.http ? ['echo'] : []) {
  const no = await toolForm(c); if (no) return no;
  const { page } = c, gaps = [], cred = `credentials/${c.made.tool}/value`;
  await page.fill('#t-name', name); await page.check('#t-kind-http'); await page.fill('#t-url', toolURL);
  await page.selectOption('#t-signin', 'fixed');
  const creds = await c.selectOptions('#t-cred');
  if (creds.includes(cred)) await page.selectOption('#t-cred', cred); else gaps.push(`the sign-in picker does not offer the tool credential ${cred} (offers: ${creds.join(', ') || 'nothing'})`);
  await saveTool(c);
  let check = { ok: false, words: '' };
  if (c.here() !== `/integrations/tools/${name}`) gaps.push(`adding ${name} did not open its page (${c.here()}): ${(await c.text()).slice(0, 300)}`);
  else {
    check = await checkTool(c);
    if (!check.ok) gaps.push(`the check of ${name} (${toolURL}) did not answer ok: ${check.words || 'it says nothing'}`);
    else if (classRead.length) gaps.push(...await classReadTools(c, name, classRead));
  }
  return { status: gaps.length ? 'BLOCKED' : 'PASS', check: check.words, check_ok: check.ok, reason: gaps.length ? gaps.join('; ') : `${name} (${toolURL}, credential ${cred}) added; check: ${check.words}${classRead.length ? `; ${classRead.join(', ')} classed read` : ''}` };
}

// 11b. A server started inside the run (stdio) of this project is added; the Environment tab then offers it and the HTTP server.
async function projectToolServer(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  const no = await toolForm(c); if (no) return no;
  const { page, SLUG } = c, { http, stdio } = c.made, gaps = [];
  await page.fill('#t-name', stdio); await page.check('#t-kind-stdio'); await page.fill('#t-command', 'npx\n@playwright/mcp'); await page.selectOption('#t-scope', SLUG);
  await saveTool(c);
  if (c.here() !== `/integrations/tools/${stdio}`) gaps.push(`adding ${stdio} did not open its page (${c.here()}): ${(await c.text()).slice(0, 300)}`);
  await c.go('/integrations/tools');
  const listed = await page.locator('[data-tool-server]').evaluateAll(es => es.map(e => e.getAttribute('data-tool-server')));
  await c.go(`/projects/${SLUG}/container`);
  const offered = await page.locator('[data-mcp]').evaluateAll(es => es.map(e => e.getAttribute('data-mcp')));
  for (const n of [http, stdio]) if (!offered.includes(n)) gaps.push(`the Container tab does not offer ${n} (offers: ${offered.join(', ') || 'nothing'})`);
  const fixed = await page.locator('#env-mcp-fixed').innerText().catch(() => '');
  return { status: gaps.length ? 'BLOCKED' : 'PASS', listed, offered, fixed, reason: gaps.length ? gaps.join('; ') : `${stdio} (stdio, only ${SLUG}) added; the Container tab offers ${http} and ${stdio}` };
}

// 11c. A target of the project (design v3 "Targets"): the project's Targets tab adds it together with its own MCP server (the HTTP test server's address, the tool credential of step 10),
// asks the server once, and shows one card with what the agents may do, the server, its tools split read and write, the check and the restore-point connector.
async function addTarget(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  const { page, SLUG } = c, gaps = [], name = 'accsite', url = TEST_TOOL_URL(), cred = `credentials/${c.made.tool}/value`;
  const st = await c.go(`/projects/${SLUG}/targets`);
  if (st !== 200 || !(await page.locator('#target-add').count())) return { status: 'BLOCKED', reason: `no Targets tab with an Add target button (/projects/${SLUG}/targets: HTTP ${st})` };
  await page.click('#target-add');
  await page.fill('#t-name', name); await page.fill('#t-url', url); await page.selectOption('#t-may', 'change');
  await page.selectOption('#t-signin', 'fixed');
  const creds = await c.selectOptions('#t-cred');
  if (creds.includes(cred)) await page.selectOption('#t-cred', cred); else gaps.push(`the sign-in picker does not offer the tool credential ${cred} (offers: ${creds.join(', ') || 'nothing'})`);
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${SLUG}/targets`)), page.click('#t-add')]);
  await page.waitForLoadState('load');
  const card = page.locator(`[data-target="${name}"]`);
  if (!(await card.count())) return { status: 'BLOCKED', reason: `adding the target ${name} showed no card for it (${c.here()}): ${(await page.locator('#target-refusal').first().innerText().catch(() => '')).slice(0, 300)}` };
  const words = async sel => (await card.locator(sel).first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
  const may = await words('[data-agents-may]'), tools = await words('[data-tools]'), check = await words('[data-check]'), server = await card.getAttribute('data-server');
  if (may !== 'change it') gaps.push(`the card says agents may "${may}", not "change it"`);
  if (!(await card.locator('[data-badge="mcp"]').count())) gaps.push('the card has no MCP badge');
  if (!/checked/.test(check) || /failed/.test(check)) gaps.push(`the card's check says "${check}" (${url})`);
  if (!/\d+ tools|no tools seen/.test(tools)) gaps.push(`the card says "${tools}" of the tools`);
  await c.go('/integrations/tools');
  const badge = await page.locator(`[data-tool-server="${server}"] [data-target-of]`).first().innerText().catch(() => '');
  if (badge !== `Target of ${SLUG}`) gaps.push(`the Tool servers list does not mark ${server} "Target of ${SLUG}" (it says "${badge}")`);
  await c.go(`/integrations/tools/${server}`); // classReadTools works on the server's own form, not the list
  gaps.push(...await classReadTools(c, server, ['echo'])); // the read-only step n6 needs a tool of it classed read, as the test server of step 11 has
  c.s.targetServer = server; // the run's plan lists this server (the project's target), where the slot used to give it the test tool server of step 11
  return { status: gaps.length ? 'BLOCKED' : 'PASS', may, tools, check, server, reason: gaps.length ? gaps.join('; ') : `target ${name} added with its server ${server}: ${may}; ${tools}; ${check}; the Tool servers list says "${badge}"; it stays, so the steps after bind and run through it` };
}

// 11. Tool server (design v3 M3 PR 4, M4 §9): the HTTP test server, checked ok, and the project's stdio server, both offered on the Environment tab.
async function toolServer(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  return merge(await httpToolServer(c), await projectToolServer(c));
}

// 12. Skill source (design v3 M3 PR 7): Integrations → Skill sources lists the local source (this box's skills.git) with the shipped skills; the fixture repository
// paranoia-bot/acceptance-skills on the VM's bundled Forgejo (made by the test install, ops/forgejo/acceptance-fixture.sh) is added with a tool credential holding the
// fixture's token (SKILLS_TOKEN_FILE, read here and never printed, like the owner's password), fetched, and its two skills are listed with their descriptions.
async function skillSource(c) {
  const { page, SLUG } = c;
  const st = await c.go('/integrations/skills');
  if (st !== 200 || !(await page.locator('[data-skill-source="local"]').count())) return { status: 'BLOCKED', reason: `no Skill sources page with the local source (/integrations/skills: HTTP ${st})` };
  const gaps = [];
  const localCount = +((await page.locator('[data-skill-source="local"] [data-skill-count]').innerText().catch(() => '')).match(/\d+/) || [0])[0];
  await c.go('/integrations/skills/local');
  const localSkills = await page.locator('[data-skill]').evaluateAll(es => es.map(e => e.getAttribute('data-skill')));
  if (!localSkills.length || localCount !== localSkills.length) gaps.push(`the local source lists ${localSkills.length} skill(s) (card says ${localCount}): ${localSkills.join(', ') || 'none'}`);
  const fixtureURL = process.env.SKILLS_FIXTURE_URL || 'http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git', want = ['acc-greet', 'acc-review'];
  if (!process.env.SKILLS_TOKEN_FILE) {
    gaps.push('no SKILLS_TOKEN_FILE: the fixture token of the test install (/etc/ao_app/acceptance/skills-fixture.token on the VM) was not given, so the fixture source was not added');
    return { status: 'BLOCKED', local: localSkills, reason: gaps.join('; ') };
  }
  const cred = `acc-skills-${SLUG}`, credName = `credentials/${cred}/value`, source = c.made.source;
  await c.go('/integrations/credentials');
  await page.locator('#cred-add > summary').click();
  await page.fill('#c-name', cred); await page.selectOption('#c-scope', ''); await page.check('#c-class-tool');
  await page.fill('input[name="field_1"]', 'value');
  await page.fill('textarea[name="value_1"]', fs.readFileSync(process.env.SKILLS_TOKEN_FILE, 'utf8').trim());
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/credentials')), page.click('#cred-add-save')]);
  await page.waitForLoadState('load');
  await c.go('/integrations/skills');
  await page.locator('#src-add summary').click();
  const creds = await c.selectOptions('#s-cred');
  if (!creds.includes(credName)) gaps.push(`the credential picker does not offer ${credName} (offers: ${creds.join(', ') || 'nothing'})`);
  if (creds.some(x => /acc-file/.test(x))) gaps.push('the credential picker offers the secret file of step 10, which is not a tool credential');
  await page.fill('#s-name', source); await page.fill('#s-url', fixtureURL); await page.fill('#s-ref', 'main');
  if (creds.includes(credName)) await page.selectOption('#s-cred', credName);
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith('/integrations/skills')), page.click('#s-save')]);
  await page.waitForLoadState('load');
  if (c.here() !== `/integrations/skills/${source}`) gaps.push(`adding ${source} did not open its page (${c.here()}): ${(await c.text()).slice(0, 300)}`);
  const fetchWords = await page.locator(`[data-skill-source="${source}"] [data-fetch]`).first().innerText().catch(() => '');
  const listed = await page.locator('[data-skill]').evaluateAll(es => es.map(e => ({ name: e.getAttribute('data-skill'), desc: (e.querySelector('[data-desc]') || {}).textContent || '' })));
  for (const w of want) {
    const l = listed.find(x => x.name === w);
    if (!l) gaps.push(`the fixture skill ${w} is not listed (listed: ${listed.map(x => x.name).join(', ') || 'none'}; fetch: ${fetchWords})`);
    else if (!/fixture of the skill-source step/.test(l.desc)) gaps.push(`${w} is listed without its description (${l.desc})`);
  }
  return { status: gaps.length ? 'BLOCKED' : 'PASS', local: localSkills, listed: listed.map(x => x.name), fetch: fetchWords,
    reason: gaps.length ? gaps.join('; ') : `local lists ${localSkills.join(', ')}; ${source} (${fixtureURL}, credential ${credName}) fetched: ${want.join(', ')} listed with their descriptions` };
}

// 8. Place a card in the project (the board's New card dialog, list "qualified").
async function placeCard(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  const { page, SLUG, PREFIX } = c;
  await c.go(`/board/${SLUG}`);
  await page.click('#nav-new');
  await page.waitForSelector('#f-title');
  await page.fill('#f-title', 'Acceptance: add a hello file');
  await page.fill('#f-body', 'Add a file hello.txt with the text hello.');
  await page.fill('#f-criteria', 'hello.txt exists and says hello');
  const projects = await c.selectOptions('#f-project');
  if (projects.includes(SLUG)) await page.selectOption('#f-project', SLUG);
  const lists = await c.selectOptions('#f-list');
  if (lists.includes('qualified')) await page.selectOption('#f-list', 'qualified');
  await page.click('#dlg-ok');
  await sleep(2000);
  await c.go(`/board/${SLUG}`);
  const hrefs = await page.locator('a[href^="/card/"]').evaluateAll(as => as.map(a => a.getAttribute('href')));
  const key = c.s.key = (hrefs.find(h => h.includes(PREFIX + '-')) || hrefs[0] || '').split('/')[2] || null;
  if (!key) return { status: 'BLOCKED', projects, lists, reason: `the New card dialog did not put a card on /board/${SLUG}` };
  return { status: 'PASS', projects, lists, key, reason: `card ${key} placed in "qualified"` };
}

// 9. The card reaches Done with the shipped fake harness and fake connector. on is what the owner did on the project's Settings first (m4.projectOn: goals, the fake
// connector, turned on); the card is moved to the first working stage on its page, and the engine must take it to Done within DONE_WAIT_S (default 300).
async function cardToDone(c, on) {
  const key = c.s.key;
  if (!key) return { status: 'ERROR', reason: 'no card (step 8)' };
  const { page } = c, connectors = on.connectors, DONE_WAIT_S = +(process.env.DONE_WAIT_S || 300), POLL_MS = +(process.env.DONE_POLL_MS || 15000);
  const stage = async () => { await c.go(`/card/${key}`); return page.locator('#card-stage').inputValue(); };
  const seen = [await stage()];
  let moved = '';
  const stages = await c.selectOptions('#card-stage');
  const work = stages.find(x => !['backlog', 'done', 'blocked'].includes(x));
  if (seen[0] === 'backlog' && work) {
    // the owner presses Start on the card (it moves the card to its first working stage); a card page without it is moved by the Stage select, as before
    const start = (await page.locator('#card-start').count()) > 0;
    const [r] = await Promise.all([page.waitForResponse(r => r.url().endsWith(`/cards/${key}/move`) && r.request().method() === 'POST', { timeout: 15000 }).catch(() => null), start ? page.click('#card-start') : page.selectOption('#card-stage', work)]);
    if (r && r.status() >= 400) moved = `moving it to ${work} was refused (HTTP ${r.status()}): ` + await refusal(r);
    await sleep(2000);
  }
  const until = Date.now() + DONE_WAIT_S * 1000;
  let runs = '', blockedWhy = '', gateWhy = '';
  const gates = []; // the owner's gates this step approved, in order
  while (true) {
    const st = await stage();
    if (seen[seen.length - 1] !== st) seen.push(st);
    // a card that waits at an owner gate shows the gate box with Approve (card.html #gate-approve, "Waiting for you"): the owner presses it, as the Inbox's decide link would lead to; each gate is recorded
    if (st !== 'done' && st !== 'blocked' && !moved && Date.now() <= until && (await page.locator('[id^="gate-approve"]').count()) > 0) {
      const name = ((await page.locator('.gate-b:has([id^="gate-approve"]) .b').first().innerText().catch(() => '')) || 'a gate').replace(/\s+/g, ' ').trim();
      const [g] = await Promise.all([page.waitForResponse(r => /\/cards\/[^/]+\/gate$/.test(r.url()) && r.request().method() === 'POST', { timeout: 15000 }).catch(() => null), page.locator('[id^="gate-approve"]').first().click()]);
      if (!(g && g.status() < 400)) { moved = g ? `approving "${name}" was refused (HTTP ${g.status()}): ` + await refusal(g) : `approving "${name}" got no answer from the app`; break; }   // a gate counts as approved only when the POST was answered ok
      gates.push(name);
      await sleep(2000);
      continue;
    }
    gateWhy = st !== 'done' && st !== 'blocked' && /Waiting for you/.test(await c.text()) ? 'the card waits for the owner ("Waiting for you") and its page shows no Approve' : '';
    runs = ((await c.text()).match(/Execution log (\d+[^.]*\.)/) || [, ''])[1];
    // the card page's blocked reason (web/screens/work/templates/card.html #blocked-text), read whether or not it keeps its WIP place
    if (st === 'blocked') { blockedWhy = (await page.locator('#blocked-text').first().innerText().catch(() => '')).replace(/\s+/g, ' ').replace(/ This card keeps its WIP place\.| Inbox item$/g, '').trim(); break; }
    if (st === 'done' || moved || Date.now() > until) break;
    await sleep(POLL_MS);
  }
  const done = seen[seen.length - 1] === 'done';
  const why = [];
  if (!(c.s.harnesses || []).length) why.push('the agent page offers no harness to choose (step 7)');
  if (connectors.length && !connectors.some(x => /fake/.test(x))) why.push(`the project's Connector list offers only [${connectors.filter(x => x && !/^none/.test(x)).join(', ')}]: the shipped fake connector is not installed, and forgejo needs the code host and bot of step 4`);
  if (!on.active) why.push(`the project could not be turned on in Settings${on.refused ? ': ' + on.refused : ''}`);
  if (!done && gateWhy) why.unshift(gateWhy);
  if (blockedWhy) why.unshift(`the engine blocked it: "${blockedWhy}"`);
  // the newest run's own words (the run page's "Why it ended"), when the card did not get there
  let lastRun = '', lastWhy = '';
  if (!done) {
    lastRun = (await page.locator('a[href^="/runs/"]').first().getAttribute('href').catch(() => null)) || '';
    if (lastRun) { await c.go(lastRun); lastWhy = (await page.locator('#run-reason').first().innerText().catch(() => '')).replace(/\s+/g, ' ').replace(/^Why it ended\s*/, '').trim(); }
    if (lastWhy) why.push(`its newest run ${lastRun} ended: "${lastWhy.slice(0, 300)}"`);
  }
  return { status: done ? 'PASS' : 'BLOCKED', settings: on, stages: seen, gates_approved: gates, refused: moved, execution_log: runs, blocked_reason: blockedWhy, last_run: lastRun, last_run_reason: lastWhy,
    reason: done ? `card ${key} reached Done` : `card ${key} did not reach Done${moved ? '' : ` in ${DONE_WAIT_S}s`} (stages ${seen.join(' -> ')}${moved ? '; ' + moved : ''}; execution log: ${runs || '?'}); ${why.join('; ')}` };
}

// 13. The project picks the code host and a repository (design v3 M3 PR 5): on /projects/<p>/code-host the repositories come from the bot's list (repo_list); CODEHOST_REPO
// (default paranoia-bot/acceptance-app, the fixture repository a test install makes, ops/forgejo/bot.sh) is picked with base main. The pick runs the connector's health
// (green: the bot can push) and makes the repository's webhook (the bot owns the fixture repository, so it is its admin); the Settings page then shows the host and repository.
// openPick is how the owner gets to the code host pick: the project page's "Code host" link, then (when the box has more than one host) the host in the list and "Show its
// repositories". Never the typed /projects/<slug>/code-host?host=...; a project page without that link is a gap in the product, said as one.
async function openPick(c, slug, host) {
  const { page } = c;
  const st = await c.go(`/projects/${slug}`);
  const link = page.locator(`a[href="/projects/${slug}/code-host"]`).first();
  if (st !== 200 || !(await link.count())) return { ok: false, reason: `the project page /projects/${slug} (HTTP ${st}) has no link to the code host pick: the owner could only reach it by typing /projects/${slug}/code-host` };
  await Promise.all([page.waitForNavigation({ waitUntil: 'load' }), link.click()]);
  await c.go(c.here() + new URL(page.url()).search);   // the page the click reached, audited like every page of the run (the same address: not a typed URL)
  if (!(await page.locator('#pick-form').count()) && host && (await page.locator('#pick-host-list').count())) {
    await page.selectOption('#pick-host-list', host);
    await Promise.all([page.waitForNavigation({ waitUntil: 'load' }), page.click('#pick-host-show')]);
  }
  if (!(await page.locator('#pick-form').count())) return { ok: false, reason: `no pick form on ${c.here()}: ${(await c.text()).slice(0, 300)}` };
  return { ok: true };
}
async function pickCodeHost(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  if (!c.s.codeHost) return { status: 'BLOCKED', reason: 'no code host (step 4)' };
  const { page, SLUG } = c, host = c.s.codeHost;
  const want = process.env.CODEHOST_REPO || 'paranoia-bot/acceptance-app';
  const opened = await openPick(c, SLUG, host);
  if (!opened.ok) return { status: 'BLOCKED', reason: opened.reason };
  const repos = (await page.locator('#pick-repo').count()) ? await c.selectOptions('#pick-repo') : [];
  if (!repos.includes(want)) return { status: 'BLOCKED', repos, reason: `the bot's repositories on ${host} do not include ${want} (offered: ${repos.join(', ') || 'none'}); a test install makes it (ops/forgejo/bot.sh)` };
  await page.selectOption('#pick-repo', want);
  await page.fill('#pick-base', 'main');
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${SLUG}/code-host`)), page.click('#pick-save')]);
  await page.waitForLoadState('load');
  const health = await page.locator('#picked-health').innerText().catch(() => ''), webhook = await page.locator('#picked-webhook').innerText().catch(() => '');
  await c.go(`/projects/${SLUG}/settings`);
  const current = await page.locator('#code-host-current').innerText().catch(() => ''), line = await page.locator('#code-host-webhook').innerText().catch(() => '');
  const gaps = [];
  if (!/health ok/.test(health)) gaps.push(`the connector's health after the pick is not green: ${health.replace(/\s+/g, ' ')}`);
  if (!/calls Paranoia when CI ends/.test(webhook)) gaps.push(`no webhook was made: ${webhook.replace(/\s+/g, ' ')}`);
  if (!current.includes(want)) gaps.push(`the Settings page does not show the host's repository (${current || 'no code host line'})`);
  return { status: gaps.length ? 'BLOCKED' : 'PASS', repos, health, webhook, current, line,
    reason: gaps.length ? gaps.join('; ') : `${SLUG} is on ${host}, repository ${want}: health green, webhook made; Settings: ${current.replace(/\s+/g, ' ')}` };
}

// 13b. The project makes its own repository from the GUI (the owner's path on a fresh install, which has no fixture repository and where the owner has no login on the bundled
// Forgejo: realrun-2026-11-22 item 1). On the project's code-host page the owner first saves a repository that does not exist: refused in words, nothing saved, and the page
// offers "Create a repository". Then Create (the name prefilled from the project's slug): the bot makes it, it is picked as if chosen, health green, webhook made, Settings shows
// it. No fixture repository, no CODEHOST_REPO: a --test-modules install must not hide a missing Create action again (the fixture is for the tests that need one elsewhere).
async function createCodeHostRepo(c) {
  if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
  if (!c.s.codeHost) return { status: 'BLOCKED', reason: 'no code host (step 4)' };
  const { page, SLUG } = c, host = c.s.codeHost, gaps = [];
  const opened = await openPick(c, SLUG, host);
  if (!opened.ok) return { status: 'BLOCKED', reason: opened.reason };
  // a repository that is not there: refused with a way out, not "Saved" with a red health
  const missing = `nobody/${SLUG}-missing`;
  await page.fill('#pick-repo-typed', missing);
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${SLUG}/code-host`)), page.click('#pick-save')]);
  await page.waitForLoadState('load');
  const refusal = (await page.locator('#pick-refusal').innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
  if (!refusal) gaps.push(`saving ${missing}, which is not on ${host}, was not refused (the page says: ${(await c.text()).replace(/\s+/g, ' ').slice(0, 200)})`);
  else if (!/Create a repository/.test(refusal)) gaps.push(`the refusal of ${missing} does not offer "Create a repository": "${refusal.slice(0, 200)}"`);
  if (!(await page.locator('#create-form').count())) return { status: 'BLOCKED', refusal, reason: `the code-host page of ${SLUG} has no "Create a repository" action (#create-form): a fresh owner cannot get a repository${gaps.length ? '; ' + gaps.join('; ') : ''}` };
  const name = await page.locator('#create-name').inputValue();
  if (name !== SLUG) gaps.push(`the name is not prefilled from the project's slug (${name || 'empty'}, want ${SLUG})`);
  await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${SLUG}/code-host/create`), { timeout: 120000 }), page.click('#create-save')]);
  await page.waitForLoadState('load');
  const made = await page.locator('#picked-created').innerText().catch(() => ''), health = await page.locator('#picked-health').innerText().catch(() => ''), webhook = await page.locator('#picked-webhook').innerText().catch(() => '');
  await c.go(`/projects/${SLUG}/settings`);
  const current = await page.locator('#code-host-current').innerText().catch(() => ''), line = await page.locator('#code-host-webhook').innerText().catch(() => '');
  if (!made) gaps.push(`the page does not say the repository was made: ${(await c.text()).replace(/\s+/g, ' ').slice(0, 200)}`);
  if (!/health ok/.test(health)) gaps.push(`the connector's health after the create is not green: ${health.replace(/\s+/g, ' ')}`);
  if (!/calls Paranoia when CI ends/.test(webhook)) gaps.push(`no webhook was made: ${webhook.replace(/\s+/g, ' ')}`);
  if (!current.includes(`/${SLUG}`)) gaps.push(`the Settings page does not show the new repository (${current || 'no code host line'})`);
  c.s.repo = (made.match(/\S+\/\S+/) || [''])[0];
  return { status: gaps.length ? 'BLOCKED' : 'PASS', refusal, made, health, webhook, current, line,
    reason: gaps.length ? gaps.join('; ') : `${SLUG} is on ${host}: the unreadable ${missing} was refused with a way to Create; Create made ${c.s.repo}: health green, webhook made; Settings: ${current.replace(/\s+/g, ' ')}` };
}

// 14. The config export holds every integration the run set up (M3 exit): Settings → Config export downloads one .tar.gz; it names the provider, the code host, the skill
// source, both tool servers, the credentials (by name) and the project's code host and repository, and holds none of the values the run typed.
async function configExport(c) {
  const { page, SLUG, made } = c, host = c.s.codeHost;
  const st = await c.go('/settings/config');
  if (st !== 200 || !(await page.locator('#config-export-go').count())) return { status: 'BLOCKED', reason: `no Export button on /settings/config (HTTP ${st})` };
  const [dl] = await Promise.all([page.waitForEvent('download'), page.click('#config-export-go')]);
  const files = untar(require('zlib').gunzipSync(fs.readFileSync(await dl.path())));
  const names = Object.keys(files).sort(), has = (n, re) => files[n] !== undefined && (!re || re.test(files[n]));
  const safe = SLUG.replace(/[^a-z0-9]/g, '_'), gaps = [];
  const want = [['providers/fake-provider/provider.json'], [`code-hosts/${host}.json`], ['skill-sources.json', new RegExp(`"acc-skills-${SLUG}`)], [`mcp/acc_http_${safe}.json`],
    [`mcp/acc_browser_${safe}.json`, new RegExp(`"project": "${SLUG}"`)], ['secret-refs.json', new RegExp(`"credentials/acc-tool-${SLUG}/value"`)],
    [`projects/${SLUG}/settings.json`, new RegExp(`"code_host": "${host}"`)]];
  for (const [n, re] of want) if (!has(n, re)) gaps.push(files[n] === undefined ? `the export has no ${n}` : `${n} does not hold ${re}`);
  // M4: the project's skills and slot answers travel with its env version (envs/<slug>.json), a server by name and "none" for None
  const env = (() => { try { return JSON.parse(files[`envs/${SLUG}.json`] || '{}').version || {}; } catch { return {}; } })();
  if (!(env.skills || []).includes(`${made.source}/acc-greet`)) gaps.push(`envs/${SLUG}.json does not list the skill ${made.source}/acc-greet (skills: ${(env.skills || []).join(', ') || 'none'})`);
  if ((env.slots || {}).playwright !== 'none') gaps.push(`envs/${SLUG}.json's slots are ${JSON.stringify(env.slots || {})}, not playwright none`);
  const secrets = [...c.typed, ...['SKILLS_TOKEN_FILE', 'REGISTER_TOKEN_FILE'].filter(k => process.env[k]).map(k => fs.readFileSync(process.env[k], 'utf8').trim())];
  if (secrets.some(v => v && Object.values(files).some(f => f.includes(v)))) gaps.push('the export holds a value the run typed into a credential');
  return { status: gaps.length ? 'BLOCKED' : 'PASS', files: names.length, names,
    reason: gaps.length ? gaps.join('; ') : `${names.length} files: the provider, code host ${host}, the skill source, both tool servers, the credentials by name, ${SLUG}'s code host and its env's skills and slots; no value` };
}

// 15. The install finished (the M3 exit run's guard: an install path that fails on a fresh machine must fail this run, not need a workaround). INSTALL_RESULTS is the
// fresh install's RESULT lines (grep '^RESULT ' of ops/install.sh's output: they hold no secret; the vault keys' block has none). ops/install.sh stops at its first failure
// (set -e) and prints access_url as its very last line, so any other last RESULT line is an install that did not finish: ERROR, which fails every run.
async function installFinished() {
  const f = process.env.INSTALL_RESULTS;
  if (!f) return { status: 'BLOCKED', reason: "INSTALL_RESULTS not given: the install's own result is not checked (the M3 exit run needs it)" };
  const lines = fs.readFileSync(f, 'utf8').split('\n').filter(l => l.startsWith('RESULT ')), last = lines[lines.length - 1] || '';
  if (!last.startsWith('RESULT access_url=')) return { status: 'ERROR', last, lines, reason: `ops/install.sh did not finish: its last RESULT line is "${last || 'none'}", not access_url` };
  return { status: 'PASS', last, lines, access_url: last.slice('RESULT access_url='.length).trim(), reason: `${lines.length} RESULT lines; the last: ${last}` };
}

// 7b. The harness follows the provider (real run 4: picking claude-max left the harness on fake). The owner picks another provider on an agent's Config page, the Harness select shows the one
// made for its sign-in (read from the provider's own label: anthropic_* -> claude, bearer or none -> pi; with that harness not on the list, one that is), Save as a new version, and the
// config page, opened again, shows provider and harness as saved. The agent is put back as it was. The page is the real one: the select's change goes through htmx to the fragment
// that redraws the model and harness selects, so a fix that only works in the fragment's own test does not pass here.
async function harnessFollowsProvider(c) {
  const { page } = c, val = sel => page.locator(sel).first().inputValue();
  await c.go('/agents');
  const names = await page.locator('a[href$="/config"]').evaluateAll(as => as.map(a => a.getAttribute('href').split('/')[2]));
  const agent = names.find(n => n === 'reviewer') || names.find(n => n !== 'engineer') || names[0];
  if (!agent) return { status: 'BLOCKED', reason: 'no agents listed' };
  const cfg = `/agents/${agent}/config`;
  await c.go(cfg);
  const orig = { provider: await val('#provider'), model: await val('#model'), sub: await val('#subagent_model'), harness: await val('#harness') };
  const opts = await page.locator('#provider option').evaluateAll(os => os.map(o => ({ value: o.value, label: o.textContent.trim() })));
  const kind = o => (o.label.match(/\(([a-z_]+)\)\s*$/) || [])[1] || '';
  // the harnesses made for each kind of sign-in (their manifests' auth); the page picks the first of its list that works (agents.PickHarness), so with more than one any of them is right
  const want = { anthropic_oauth: ['claude'], anthropic_key: ['claude'], bearer: ['pi'], none: ['fake', 'pi'] };
  const others = opts.filter(o => o.value !== orig.provider);
  const order = [...others.filter(o => /^anthropic_/.test(kind(o))), ...others.filter(o => kind(o) === 'bearer'), ...others].filter((o, i, a) => a.indexOf(o) === i);
  if (!order.length) return { status: 'BLOCKED', reason: `${cfg} offers no other provider than ${orig.provider} to pick` };
  let target = order[0];
  const saveWords = async () => (await page.locator('#refusal, .refuse, #okbar, .okbar').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
  const pickProvider = async name => {
    await Promise.all([page.waitForResponse(r => /\/config\/models\?/.test(r.url()), { timeout: 30000 }), page.selectOption('#provider', name)]);
    await page.waitForTimeout(400);   // the swap of the model and harness selects
  };
  const save = async () => {
    await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && /\/config$/.test(r.url()), { timeout: 60000 }), page.click('#save')]);
    await page.waitForLoadState('load');
  };
  const gaps = [], facts = { agent, from: orig, picked: target.value };
  try {
    for (const o of order) {   // the first provider with a model to save (a Config needs one: a provider with none cannot be saved, which is not what this step looks at)
      target = o; facts.picked = o.value;
      await pickProvider(o.value);
      if (await page.locator('#model option').count()) break;
    }
    const offered = await c.selectOptions('#harness'), shown = await val('#harness');
    const wantH = (want[kind(target)] || []).filter(h => offered.includes(h));
    Object.assign(facts, { offered, shown, kind: kind(target) });
    if (!offered.length) gaps.push(`the Harness select is empty after picking ${target.value}`);
    else if (wantH.length && !wantH.includes(shown)) gaps.push(`after picking ${target.value} (${kind(target)}) the Harness select shows ${shown}, not ${wantH.join(' or ')}, though the page says the harness follows the provider`);
    else if (!wantH.length && !offered.includes(shown)) gaps.push(`after picking ${target.value} the Harness select shows ${shown}, which is not on its list`);
    await save();
    await c.go(cfg);
    const saved = { provider: await val('#provider'), harness: await val('#harness') };
    Object.assign(facts, { saved });
    if (saved.provider !== target.value) gaps.push(`the saved Config shows provider ${saved.provider}, not ${target.value} (${await saveWords()})`);
    else if (saved.harness !== shown) gaps.push(`the saved Config shows harness ${saved.harness}, not the ${shown} the form showed when it was saved`);
  } finally {
    try {   // the agent as it was
      await c.go(cfg);
      if ((await val('#provider')) !== orig.provider) await pickProvider(orig.provider);
      for (const [sel, v] of [['#model', orig.model], ['#subagent_model', orig.sub], ['#harness', orig.harness]]) if (await page.locator(`${sel} option[value="${v}"]`).count()) await page.selectOption(sel, v);
      await save();
    } catch (e) { gaps.push('the agent could not be put back as it was: ' + String(e.message || e).split('\n')[0]); }
  }
  return { status: gaps.length ? 'BLOCKED' : 'PASS', ...facts,
    reason: gaps.length ? gaps.join('; ') : `${agent}: picking ${target.value} (${kind(target)}) showed harness ${facts.shown} (offered ${facts.offered.join(', ')}); saved, and the config page shows ${facts.saved.provider} with ${facts.saved.harness}; put back as ${orig.provider}/${orig.harness}` };
}

// 11c. The setup list on the first page counts what the owner added (real run 4). Once the owner's skill source was fetched ok and the owner's tool server checked ok (each answered green on its
// own page: the caller says which), their lines on the page that lists the steps say Done and name them. skills/tools: the names (null: not asked). The list is on the page the owner lands on
// while no project is open (/board): a page without it is BLOCKED with what is there.
async function setupListCounts(c, { skills = null, tools = null } = {}) {
  const { page } = c, gaps = [], seen = {};
  const st = await c.go('/board');
  if (!(await page.locator('#setup-next').count())) return { status: 'BLOCKED', reason: `no setup list on ${c.here()} (HTTP ${st}): ${(await c.text()).slice(0, 160)}` };
  for (const [key, name] of [['skills', skills], ['tools', tools]]) {
    if (!name) continue;
    const li = page.locator(`#setup-next li[data-step="${key}"]`);
    const pill = (await li.locator('.spill').first().innerText().catch(() => '')).trim(), counted = (await li.locator('[data-counted]').innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
    seen[key] = { pill, counted };
    if (pill !== 'Done') gaps.push(`the setup list says "${pill || 'nothing'}" for ${key} after the owner added ${name} and it answered green: "${counted}"`);
    else if (!counted.includes(name)) gaps.push(`the setup list says Done for ${key} but does not name ${name}: "${counted}"`);
  }
  return { status: gaps.length ? 'BLOCKED' : 'PASS', seen, reason: gaps.length ? gaps.join('; ') : Object.entries(seen).map(([k, v]) => `${k}: ${v.pill}, "${v.counted}"`).join('; ') };
}

// 16b. The run page's refusals are the agent's (real run 4: "7 refusals" on every run, server/discover "method is not served", next to "0 refused" at the proxy). On a run's page the Network
// section's Refusals list and the Tool calls list hold no refusal of an unserved method (the client's own probes at its start), the count in the heading is the list's, and the card's
// Network line counts the same broker refusals. href: the run's page (default: the first run of the card c.s.key).
async function runRefusals(c, href = null) {
  const { page } = c, gaps = [];
  if (!href) { await c.go(`/card/${c.s.key}`); href = (await page.locator('a[href^="/runs/"]').first().getAttribute('href').catch(() => '')) || ''; }
  if (!href) return { status: 'BLOCKED', reason: `no run to read (card ${c.s.key || '?'})` };
  await c.go(href);
  await page.locator('#egress-refusals').first().waitFor({ timeout: 15000 }).catch(() => null);
  const rows = await page.locator('#egress-refusals [data-wall]').evaluateAll(es => es.map(e => ({ wall: e.getAttribute('data-wall'), text: e.innerText.replace(/\s+/g, ' ').trim() })));
  const head = +(((await page.locator('#run-egress .box-h:has-text("Refusals") .num').first().innerText().catch(() => '')).match(/\d+/) || [-1])[0]);
  const calls = await page.locator('#tool-calls .sr').evaluateAll(es => es.map(e => e.innerText.replace(/\s+/g, ' ').trim()));
  const probe = t => /method is not served|server\/discover/.test(t);
  const inRefusals = rows.filter(r => probe(r.text)), inCalls = calls.filter(probe);
  if (inRefusals.length) gaps.push(`${href}: ${inRefusals.length} of ${rows.length} listed refusals are the client's own probes ("${inRefusals[0].text.slice(0, 120)}")`);
  if (inCalls.length) gaps.push(`${href}: the Tool calls list shows ${inCalls.length} probe(s) as refused calls ("${inCalls[0].slice(0, 120)}")`);
  if (head !== -1 && head !== rows.length) gaps.push(`${href}: the Refusals heading counts ${head}, the list shows ${rows.length}`);
  const broker = rows.filter(r => r.wall === 'broker').length;
  if (c.s.key) {
    await c.go(`/card/${c.s.key}`);
    const line = (await page.locator(`#evidence-runs a[href="${href}"]`).first().innerText().catch(() => '')).replace(/\s+/g, ' ');
    const n = +((line.match(/tool calls refused: (\d+)/) || [, -1])[1]);
    if (n !== -1 && n !== broker) gaps.push(`the card's Network line for ${href} says ${n} tool call(s) refused, the run's page lists ${broker}`);
  }
  return { status: gaps.length ? 'BLOCKED' : 'PASS', href, refusals: rows.length, probes_listed: inRefusals.length, reason: gaps.length ? gaps.join('; ') : `${href}: ${rows.length} refusal(s) listed, none a probe, heading and card line agree` };
}

module.exports = { harnessFollowsProvider, setupListCounts, runRefusals, made, merge, firstRun, createOwner, signInOwner, signInCreated, provider, codeHost, project, agents, addCredential, toolCredential, fileCredential, credentials,
  checkTool, httpToolServer, projectToolServer, addTarget, toolServer, skillSource, placeCard, cardToDone, pickCodeHost, createCodeHostRepo, configExport, installFinished, openPick };
