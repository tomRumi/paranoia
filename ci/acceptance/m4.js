// m4.js: the M4 steps of first-run.js (design v3 M4 §9): 6 the project's environment on the one form, the read of what each run gets, and 16 the run got what the page said.
// Each function takes the run's context c: {page, go, here, text, selectOptions, SLUG} and what the steps before it made; it returns a step record {status, reason, ...facts}.
'use strict';
const { refusal } = require('./lib/harness.js');

// the sections the Environment form must show (design v3 M4 §4): image, network, tools, skills, credentials, harness
// the parts of the environment, one tab each (Container, Websites, Secrets): where each section is and the tab that saves it
const SECTIONS = { image: ['container', '#env-image'], network: ['websites', '#env-network'], tools: ['container', '#env-tools'], skills: ['container', '#env-skills'], credentials: ['secrets', '#env-secrets'], harness: ['container', '#env-harness'] };
const words = s => (s || '').trim() === 'none' || !(s || '').trim() ? [] : s.trim().replace(/\.$/, '').split(/,\s*/).sort();
const same = (a, b) => JSON.stringify([].concat(a || []).filter(Boolean).sort()) === JSON.stringify([].concat(b || []).filter(Boolean).sort());
const list = a => [].concat(a || []).filter(Boolean).join(', ') || 'none';
// textOf is a locator's text, or '' when the page has no such element (never a wait for one)
const textOf = async l => ((await l.count()) ? (await l.first().innerText()).trim() : '');

// readBlock reads one plan block (the plan page's per-step block or the run page's "What this run got"): the image, network hosts, tool servers, skills and secret files.
async function readBlock(page, root) {
  const at = page.locator(root).first();
  if (!(await at.count())) return null;
  const attrs = async (sel, a) => at.locator(sel).evaluateAll((es, a) => es.map(e => e.getAttribute(a)), a);
  return { image: await textOf(at.locator('[data-plan-where] .mono')), egress: (await attrs('[data-plan-host]', 'data-plan-host')).sort(),
    tools: (await attrs('[data-plan-tool]', 'data-plan-tool')).sort(), skills: (await attrs('[data-plan-skill]', 'data-plan-skill')).sort(),
    files: (await attrs('[data-plan-file]', 'data-plan-file')).sort() };
}

// answer picks a slot's answer from its list: a server by name, or None (never a name typed). It returns the options offered.
async function answer(page, slot, server) {
  const sel = `select[name="slot_${slot}"]`;
  const opts = await page.locator(sel + ' option').evaluateAll(os => os.map(o => ({ value: o.value, label: o.textContent.trim() })));
  const none = opts.find(o => /^None\b/.test(o.label));
  const pick = server ? opts.find(o => o.value === server) : none;
  if (pick) await page.selectOption(sel, pick.value);
  return { offered: opts.map(o => o.value), picked: pick ? pick.value : '', none: none ? none.value : '' };
}

// saveForm presses "Save as a new version" and returns the version the page says it saved, or the refusal's words.
async function saveForm(c, tab = 'container') {
  const [r] = await Promise.all([c.page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${c.SLUG}/${tab}`)), c.page.click('#save')]);
  if (r.status() >= 300 && r.status() < 400) await c.page.waitForURL(/[?&]saved=\d+/).catch(() => null); else await c.page.waitForLoadState('load');
  const saved = (await textOf(c.page.locator('#saved'))).match(/version (\d+)/);
  return saved ? { version: +saved[1] } : { refusal: (await textOf(c.page.locator('#refusal'))) || (await c.text()).slice(0, 300) };
}

// environment is step 6: on the Container tab /projects/<p>/container, target -> the test tool server (step 11), every other slot -> None (playwright: the image does not carry it, and the
// form says so), the fixture skill <source>/acc-greet (step 12) and the secret file of step 10 (in read-only runs too: the engineer's step n6 is read-only). Saved as one
// version, then read back from the page.
async function environment(c, made) {
  const { page, SLUG } = c, gaps = [];
  const parts = {};
  for (const [k, [tab, sel]] of Object.entries(SECTIONS)) { await c.go(`/projects/${SLUG}/${tab}`); parts[k] = (await page.locator(sel).count()) > 0; }
  await c.go(`/projects/${SLUG}/container`);
  const missing = Object.keys(parts).filter(k => !parts[k]);
  if (missing.length) gaps.push(`the project's environment tabs have no ${missing.join(', ')} section`);
  const all = await page.locator('[data-slot]').evaluateAll(es => es.map(e => e.getAttribute('data-slot')));
  // the slot target is answered by the project's targets (step 3.5b): the form shows it read-only, with the link to the Targets tab, and has no select for it
  if (!all.includes('target')) gaps.push(`the form asks for no slot target (slots: ${all.join(', ') || 'none'})`);
  else {
    if (await page.locator('select[name="slot_target"]').count()) gaps.push('the form still lets the owner answer the slot target');
    if (!(await page.locator('#env-targets-link[href$="/targets"]').count())) gaps.push('the slot target does not link to the project\'s Targets tab');
  }
  const slots = all.filter(s => s !== 'target');
  const answers = {};
  for (const s of slots) answers[s] = await answer(page, s, '');
  for (const s of slots) if (!answers[s].picked) gaps.push(`the slot ${s} offers no None`);
  const notCarried = (await page.locator(`[data-mcp="${made.stdio}"] [data-mcp-image="missing"]`).count()) > 0;
  if (slots.includes('playwright') && !notCarried) gaps.push(`the form does not say that this image does not carry the browser server ${made.stdio}`);
  const skills = await page.locator('[data-skill]').evaluateAll(es => es.map(e => e.getAttribute('data-skill')));
  const skill = skills.find(n => n === `${made.source}/acc-greet`);
  if (skill) await page.check(`[data-skill="${skill}"] input[name="skill"]`); else gaps.push(`the skill ${made.source}/acc-greet is not offered (offers: ${skills.join(', ') || 'none'})`);
  await page.fill('#note', 'acceptance: the environment of the M4 exit');
  let saved = await saveForm(c, 'container');
  if (!saved.version) gaps.push(`the Container save was refused: ${saved.refusal}`);
  await c.go(`/projects/${SLUG}/container`); // read back what the page holds now
  const back = {};
  for (const s of slots) back[s] = await page.locator(`select[name="slot_${s}"]`).inputValue();
  for (const s of slots) if (back[s] !== answers[s].picked) gaps.push(`the slot ${s} reads back ${back[s] || 'unanswered'}, not ${answers[s].picked}`);
  if (skill && !(await page.locator(`[data-skill="${skill}"] input[name="skill"]`).isChecked())) gaps.push(`the skill ${skill} is not ticked after the save`);
  // the secret file is the Secrets tab's own part: its own save, its own version (the Container save kept the others)
  await c.go(`/projects/${SLUG}/secrets`);
  const row = page.locator(`.secrow[data-secret="${made.cred}"]`);
  if (await row.count()) {
    await row.locator('input[name^="sec_use_"]').check();
    await row.locator('input[name^="sec_file_"]').fill(made.file);
    await row.locator('input[name^="sec_ro_"]').check();
  } else gaps.push(`the secret file ${made.cred} (step 10) is not offered`);
  // the secret-file picker (design v3 M3 §3.5) offers only secret-file credentials of this project and shared ones: never a memory token, never another project's
  const lines = await page.locator('.secrow[data-secret]').evaluateAll(es => es.map(e => ({ name: e.getAttribute('data-secret') || '', text: e.innerText.replace(/\s+/g, ' ') })));
  const foreign = lines.filter(l => /^memory\//.test(l.name) || (/\bproject ([a-z0-9-]+)/.exec(l.text) || [, SLUG])[1] !== SLUG).map(l => l.name);
  if (foreign.length) gaps.push(`the secret picker offers other projects' or managed tokens (${foreign.join(', ')})`);
  await page.fill('#note', 'acceptance: the secret file of the M4 exit');
  saved = await saveForm(c, 'secrets');
  if (!saved.version) gaps.push(`the Secrets save was refused: ${saved.refusal}`);
  await c.go(`/projects/${SLUG}/secrets`);
  if ((await row.count()) && !(await row.locator('input[name^="sec_use_"]').isChecked())) gaps.push(`the secret file ${made.cred} is not ticked after the save`);
  return { status: gaps.length ? 'BLOCKED' : 'PASS', parts, slots: back, skill, saved: saved.version || 0, browser_not_carried: notCarried,
    reason: gaps.length ? gaps.join('; ') : `saved as version ${saved.version}: ${slots.map(s => `${s} -> ${back[s]}`).join(', ')} (picked from the lists), skill ${skill}, secret file ${made.cred} at /run/secrets/${made.file}; sections ${Object.keys(parts).join(', ')}` };
}

// readPlan reads the plan page's block of node (what a run of that step would get now). With twin (the red twin), the skill is then taken off the form before the card starts,
// so the run's recorded plan differs from what the page said: step 16 must then fail.
async function readPlan(c, node, twin, skill) {
  await c.go(`/projects/${c.SLUG}/environment/plan`);
  const plan = await readBlock(c.page, `[data-plan-node="${node}"]`);
  if (!plan || !twin || !skill) return { plan };
  await c.go(`/projects/${c.SLUG}/container`);
  await c.page.uncheck(`[data-skill="${skill}"] input[name="skill"]`);
  await c.page.fill('#note', 'acceptance: the red twin takes the skill off after the plan page was read');
  return { plan, twin: await saveForm(c) };
}

// judgeReceived is step 16's rule on what the harness received, against the run's recorded plan (got, the plan block of the run page): for skills, tools and secret files the received
// names equal the plan's (nothing undisclosed; nothing planned left out), and want (what this journey put in the project) is among them. The product also delivers what it
// adds itself (the role's skill, the project memory servers): the plan lists them, so they are no gap. Name forms, on the pages: the plan block names a skill as source/skill
// (web/screens/environment/templates/plan.html:26 data-plan-skill, Name), the received block by its folder (pkg/domain/environment/compare.go:117 Delivered, MountName :151),
// a tool by its server name (plan.html:24 data-plan-tool; received :12 data-got="tools") and a secret file by its file name (plan.html:27 data-plan-file; received data-got="files").
// The factory server is the product's own and never planned (compare.go:184), so it is not counted. unlisted: planned skills the harness leaves out of its list on purpose
// (plan.html:13 #run-received-unlisted, "user-invocable: false"): not a difference.
function judgeReceived(got, received, want, unlisted = []) {
  const base = n => String(n).split('/').pop(), gaps = [];
  const planned = { skills: (got.skills || []).map(base), tools: got.tools || [], files: got.files || [] };
  for (const k of ['skills', 'tools', 'files']) {
    const have = [].concat(received[k] || []).filter(n => !(k === 'tools' && n === 'factory')), skip = k === 'skills' ? unlisted : [];
    const extra = have.filter(n => !planned[k].includes(n)), missing = planned[k].filter(n => !have.includes(n) && !skip.includes(n));
    const lost = (want[k] || []).filter(n => !have.includes(n));
    if (extra.length) gaps.push(`received ${k} not in the run's plan: ${list(extra)}`);
    if (missing.length) gaps.push(`planned ${k} not received: ${list(missing)}`);
    if (lost.length) gaps.push(`received ${k} ${list(have)} lack ${list(lost)}`);
  }
  return gaps;
}

// gotWhatThePageSaid is step 16: the run of node on the card: its recorded plan equals what the plan page said (image, network, tools, skills, secret files), its page says
// "Matches the plan", and what it received (the fake harness: as seen in the container) equals that recorded plan for skills, tools and secret files (judgeReceived) and holds
// the skill, the test tool server and the secret file the journey made (want).
async function gotWhatThePageSaid(c, key, node, said, want) {
  const { page } = c;
  await c.go(`/card/${key}`);
  const runs = await page.locator(`a[data-run-node="${node}"]`).evaluateAll(as => as.map(a => a.getAttribute('href')));
  if (!runs.length) return { status: 'BLOCKED', reason: `the card ${key} has no run of ${node}` };
  await c.go(runs[0]);
  const got = await readBlock(page, '#run-plan'), gaps = [];
  if (!got) return { status: 'BLOCKED', run: runs[0], reason: `${runs[0]} shows no recorded plan ("What this run got")` };
  for (const k of Object.keys(said)) if (!same(said[k], got[k])) gaps.push(`${k}: the plan page said ${list(said[k])}, the run's plan holds ${list(got[k])}`);
  const recv = page.locator('[data-received-harness]');
  const field = async (k, a) => { const l = recv.locator(`[data-got="${k}"]`); return !(await l.count()) ? '' : a ? (await l.first().getAttribute(a)) || '' : textOf(l); };
  const received = { source: await field('source'), skills: words(await field('skills')), tools: words(await field('tools')), files: words(await field('files')) };
  const unlisted = words(await textOf(page.locator('#run-received-unlisted .mono')));
  const matches = (await page.locator('#run-matches').count()) > 0, diffs = await page.locator('[data-received-diff]').allInnerTexts();
  if (!matches) gaps.push(`the run page does not say "Matches the plan"${diffs.length ? ': ' + diffs.join(' ') : ''}`);
  if (!/^fake\b/.test(received.source)) gaps.push(`what the run received was not reported by the fake harness (${received.source || 'no harness half'})`);
  gaps.push(...judgeReceived(got, received, want, unlisted));
  return { status: gaps.length ? 'BLOCKED' : 'PASS', run: runs[0], said, got, received,
    reason: gaps.length ? gaps.join('; ') : `${runs[0]} (${node}): its recorded plan is what the plan page said; "Matches the plan"; received equals that plan (skills ${list(received.skills)}; tools ${list(received.tools)}; files ${list(received.files)}), among them ${want.skills.join(', ')}, ${want.tools.join(', ')}, ${want.files.join(', ')} (${received.source})` };
}

// refusedWords is a refused save's words, from its page's HTML (lib/harness.js refusal strips the tags and decodes the quote entity), or '' when the save went through
const refusedWords = async r => r.status() >= 400 ? `HTTP ${r.status()}: ${(await refusal(r)).trim()}` : '';

// evidenceFromPlan is the owner at the plan page (journey 3.7): the page lists a problem "no evidence kind" with a link to the project's Evidence field; the owner follows that link,
// picks files and saves, as a project of the fake test connector does. Returns what happened; found is false when the plan page lists no such problem (nothing to do).
async function evidenceFromPlan(c, kind = 'files') {
  const { page, SLUG } = c, href = `/projects/${SLUG}/settings#evidence_kind`;
  await c.go(`/projects/${SLUG}/environment/plan`);
  const link = page.locator(`[data-plan-problem] a[href="${href}"]`).first();
  if (!(await link.count())) return { found: false, href };
  await Promise.all([page.waitForLoadState('load'), link.click()]);
  await page.selectOption('#evidence_kind', kind);
  const [r] = await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${SLUG}/settings`)), page.click('#save')]);
  await page.waitForLoadState('load');
  return { found: true, href, picked: kind, refused: await refusedWords(r) };
}

// goalsFromPlan is the same for the goals (journey 3.7): a fresh project has none, a run needs them, so the plan page lists it with a link to the Goals field; the owner follows it, writes them and saves.
async function goalsFromPlan(c, text = 'Acceptance of the M4 exit: do what each card asks, and nothing else.') {
  const { page, SLUG } = c, href = `/projects/${SLUG}/settings#goals`;
  await c.go(`/projects/${SLUG}/environment/plan`);
  const link = page.locator(`[data-plan-problem] a[href="${href}"]`).first();
  if (!(await link.count())) return { found: false, href };
  await Promise.all([page.waitForLoadState('load'), link.click()]);
  await page.fill('#goals', text);
  const [r] = await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${SLUG}/settings`)), page.click('#save')]);
  await page.waitForLoadState('load');
  return { found: true, href, refused: await refusedWords(r) };
}

// projectOn is what the owner does on the project's Settings before the first card runs: writes its goals (a run of a project without goals is refused), picks the fake
// connector (a test module) and turns the project on (refused in words while its workflow cannot run). Two saves: a new connector's settings appear only after the first.
// A workflow with a tester is ready only once the project declares its evidence kind: the journey sets it at 3.7 from the plan page (evidenceFromPlan); a rig that did not
// picks files here.
async function projectOn(c) {
  const { page, SLUG } = c, save = async () => {
    const [r] = await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && r.url().endsWith(`/projects/${SLUG}/settings`)), page.click('#save')]);
    await page.waitForLoadState('load');
    return { words: await refusedWords(r) };
  };
  await c.go(`/projects/${SLUG}/settings`);
  const connectors = (await page.locator('#connector').count()) ? await c.selectOptions('#connector') : [];
  if (!(await page.inputValue('#goals'))) await page.fill('#goals', 'Acceptance of the M4 exit: do what each card asks, and nothing else.');
  if (connectors.includes('fake')) await page.selectOption('#connector', 'fake');
  if ((await page.locator('#evidence_kind').count()) && !(await page.inputValue('#evidence_kind'))) await page.selectOption('#evidence_kind', 'files');
  const first = await save();
  await c.go(`/projects/${SLUG}/settings`);
  await page.check('input[name="active"]');
  const second = await save();
  await c.go(`/projects/${SLUG}/settings`);
  return { connectors, connector: (await page.locator('#connector').count()) ? await page.inputValue('#connector') : '', active: await page.isChecked('input[name="active"]'),
    evidence: (await page.locator('#evidence_kind').count()) ? await page.inputValue('#evidence_kind') : '', refused: [first.words, second.words].filter(Boolean).join('; ') };
}

module.exports = { environment, readPlan, gotWhatThePageSaid, judgeReceived, projectOn, refusedWords, evidenceFromPlan, goalsFromPlan };
