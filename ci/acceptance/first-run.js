// first-run.js: the design's §1 acceptance flow (fresh install -> a card reaches Done), driven through the GUI only, step by step. The steps are in steps.js and m4.js
// (shared with the owner journeys, journeys/run.js); the browser and page helpers in lib/harness.js.
// Usage: node ci/acceptance/first-run.js BASE OUTDIR
//   BASE    the app's URL, e.g. http://127.0.0.1:18410 (an ssh tunnel to a VM's loopback AO)
//   OUTDIR  where results.json and one screenshot per step go (made if missing)
// Environment:
//   PASSWORD_FILE  the owner's password, one line (read here, never printed); LOGIN the owner's login (default owner)
//   INSTALL_RESULTS the fresh install's RESULT lines (grep '^RESULT ' of ops/install.sh's output), step 15
//   SKILLS_TOKEN_FILE  the skill-source fixture's token (the test install's /etc/ao_app/acceptance/skills-fixture.token; read here, never printed); SKILLS_FIXTURE_URL its
//                  repository (default http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git, the bundled Forgejo as the VM's app reaches it)
//   PW_CORE        path to a playwright-core module (default: require('playwright-core'))
//   CHROMIUM       a Chromium or headless-shell executable (default: playwright-core's own)
//   PROJECT, PREFIX slug and card prefix of the project the run creates (default acc1, ACC); TEMPLATE its workflow template (default software); DONE_WAIT_S how long step 9 waits for Done (default 300)
// Each step is PASS, BLOCKED (the GUI lacks it: the screen and what is missing; that is the gap list) or ERROR (the script or a step it needs failed:
// the record of that step cannot be trusted). No status stops the run: later steps go as far as they can.
// A step keeps its number (results.json and the screenshots name it), not its place: the integrations (10 credentials, 11 tool server, 12 skill source) run before the
// environment (6) and the card (8, 9), since the Environment form picks from them (design v3 M4 §9). The order: 1-5, 7, 10, 11, 12, 6, 8, 9, 16, 13, 14, 15.
// Step 16 (M4): the run of the engineer's step (n6) got what the plan page said. Step 13 (the project picks the code host) and step 14 (the config export holds it all) come after
// the card; step 15 checks the install's own RESULT lines (INSTALL_RESULTS): an install that did not finish is ERROR. The run writes three credentials, two tool servers, a
// skill source, an environment version and the project's code host pick (with the repository's webhook) to the instance.
//   TEST_TOOL_URL  the test tool server (default http://127.0.0.1:8314/mcp: a test install's ao-testmcp.service, ci/fake/testmcp.py, bearer testtoken)
// M3_EXIT=1: the M3 exit run (design v3 §7): exit 1 unless steps 3, 4, 7 and 10-15 PASS (M3_EXIT_STEPS).
// M4_EXIT=1: the M4 exit run (design v3 M4 §9, on a fresh product install with --test-modules): exit 1 unless the M3 steps and 6, 9 and 16 PASS (M4_EXIT_STEPS).
// M4_RED_TWIN=1 (with its own PROJECT, e.g. acc2): the red twin of the M4 exit: the skill is taken off the form after the plan page was read and before the card starts, so the
// run's plan differs from what the page said. Its verdict is the M4 one, and it exits 0 only when that verdict is NOT MET by step 16 alone, with 6 and 9 PASS (seen red).
// Exit: 0 the record is complete (BLOCKED steps included), 1 a step is ERROR, 2 usage or browser; STRICT=1 also exits 1 on BLOCKED (a gate, M6).
// It refuses a live instance (the box's production port 8310, its https 8443 or its tailnet name) unless ACCEPTANCE_ALLOW_LIVE=1.
'use strict';
const fs = require('fs'), path = require('path');
const H = require('./lib/harness.js'), S = require('./steps.js'), m4 = require('./m4.js');
const [BASE, OUT] = process.argv.slice(2);
if (!BASE || !OUT) { console.error('usage: node first-run.js BASE OUTDIR'); process.exit(2); }
H.refuseLive(BASE, 'first-run');
const SLUG = process.env.PROJECT || 'acc1';
const PREFIX = process.env.PREFIX || SLUG.replace(/[^a-z]/g, '').toUpperCase().slice(0, 4).padEnd(2, 'X');
fs.mkdirSync(OUT, { recursive: true });

const results = { base: BASE, started: new Date().toISOString(), steps: [] };
// the steps the M3 exit run needs green (design v3 §7 M3; m3-integrations-design.md §9 row 8): every integration set up in the GUI only; M3_EXIT=1 exits 1 unless they PASS
const M3_EXIT_STEPS = ['model provider', 'code host and bot', 'agents', 'credentials', 'tool server', 'skill source', 'project picks the code host', 'config export holds the integrations', 'install finished'];
// the M4 exit (design v3 M4 §9): the M3 list and the environment, the card and the run that got what the page said
const M4_EXIT_STEPS = [...M3_EXIT_STEPS, 'project environment', 'card to Done (fake harness and connector)', 'the run got what the page said'];
const TWIN = process.env.M4_RED_TWIN === '1', NODE = 'n6'; // n6: the engineer's step of the software template (Propose)
let page;

// step runs step n, fn returning {status, reason, ...facts}; a throw is ERROR with the error. Every step ends with a screenshot of what it saw.
async function step(n, name, fn) {
  const rec = { n, name };
  try { Object.assign(rec, await fn()); } catch (e) { Object.assign(rec, { status: 'ERROR', reason: 'error: ' + String(e.message || e).split('\n')[0] }); }
  rec.screen = rec.screen || (page ? new URL(page.url()).pathname : '');
  rec.shot = `step${n}-${name.replace(/[^a-z0-9]+/gi, '-').toLowerCase()}.png`;
  try { await page.screenshot({ path: path.join(OUT, rec.shot) }); } catch { rec.shot = null; }
  results.steps.push(rec);
  console.log(`${rec.status.padEnd(7)} ${n}. ${name}  [${rec.screen}] ${rec.reason || ''}`);
  return rec;
}

(async () => {
  const { browser } = await H.launch();
  const bctx = await browser.newContext({ viewport: { width: 1280, height: 900 }, deviceScaleFactor: 1 });
  page = await bctx.newPage();
  // the run context the shared steps (steps.js, m4.js) use; c.s is what a step learns for the later ones
  const c = Object.assign(H.ctx(page, BASE), { SLUG, PREFIX, LOGIN: process.env.LOGIN || 'owner', made: S.made(SLUG), typed: [], s: {} });
  results.browser = browser.version();

  await step(1, 'first-run owner account', () => S.firstRun(c));
  await step(2, 'sign in', () => S.signInOwner(c));
  if (!c.s.signedIn) results.note = 'not signed in: the steps below record only what an anonymous visitor sees';
  await step(3, 'model provider', () => S.provider(c));
  await step(4, 'code host and bot', () => S.codeHost(c));
  await step(5, 'project from a template', () => S.project(c));
  await step(7, 'agents', () => S.agents(c));
  // A step keeps its number, not its place: the integrations (10, 11, 12) run before the environment (6) and the card (8, 9), since the Environment form picks from them.
  await step(10, 'credentials', () => S.credentials(c));
  await step(11, 'tool server', () => S.toolServer(c));
  await step(12, 'skill source', () => S.skillSource(c));
  // 6. The project's environment on the one form (m4.environment); then the plan page's block for the engineer's step (n6) is read: what a run of it would get now.
  // The red twin (M4_RED_TWIN=1) then takes the skill off the form.
  let said = null, skill = '';
  await step(6, 'project environment', async () => {
    if (!c.s.projectOk) return { status: 'ERROR', reason: 'no project (step 5)' };
    const rec = await m4.environment(c, c.made);
    skill = rec.skill || '';
    const read = await m4.readPlan(c, NODE, TWIN, skill);
    said = read.plan;
    if (!said) Object.assign(rec, { status: 'BLOCKED', reason: `${rec.reason}; the plan page has no block for ${NODE}` });
    return Object.assign(rec, { plan_said: said, red_twin: read.twin || null });
  });
  await step(8, 'place a card', () => S.placeCard(c));
  // 9. On the project's Settings the owner writes its goals, picks the fake connector and turns it on (m4.projectOn); then the card must reach Done.
  await step(9, 'card to Done (fake harness and connector)', async () => c.s.key ? S.cardToDone(c, await m4.projectOn(c)) : { status: 'ERROR', reason: 'no card (step 8)' });
  // 16. The run of n6 on the card got what the plan page said in step 6 (m4.gotWhatThePageSaid).
  await step(16, 'the run got what the page said', async () => {
    if (!c.s.key || !said) return { status: 'ERROR', reason: !c.s.key ? 'no card (step 8)' : 'no plan page read (step 6)' };
    return m4.gotWhatThePageSaid(c, c.s.key, NODE, said, { skills: skill ? [skill.split('/').pop()] : ['acc-greet'], tools: [c.s.targetServer || c.made.http], files: [c.made.file] });
  });
  await step(13, 'project picks the code host', () => S.pickCodeHost(c));
  await step(14, 'config export holds the integrations', () => S.configExport(c));
  await step(15, 'install finished', () => S.installFinished());

  // the exit verdicts: the steps of an exit that did not PASS (a step that did not run is MISSING)
  const unmet = list => list.map(name => results.steps.find(s => s.name === name) || { name, status: 'MISSING' }).filter(s => s.status !== 'PASS');
  const verdict = (label, list, u) => u.length ? `${label}: NOT MET: ${u.map(s => `${s.n || '?'}. ${s.name} ${s.status}`).join('; ')}` : `${label}: MET (${list.length} steps PASS)`;
  const m3 = unmet(M3_EXIT_STEPS), m4u = unmet(M4_EXIT_STEPS), at = no => results.steps.find(s => s.n === no) || {};
  // the red twin is seen red when its environment and card passed and step 16 failed on the skill taken off the form after the plan page was read
  const red = TWIN && at(6).status === 'PASS' && at(9).status === 'PASS' && at(16).status === 'BLOCKED' && /\bskills: the plan page said/.test(at(16).reason || '');
  if (TWIN) results.red_twin = red ? 'seen red' : 'not seen red';
  results.finished = new Date().toISOString();
  results.summary = results.steps.slice().sort((a, b) => a.n - b.n).map(s => `${s.n}. ${s.name}: ${s.status}`);
  fs.writeFileSync(path.join(OUT, 'results.json'), JSON.stringify(results, null, 2) + '\n');
  await browser.close();
  const blocked = results.steps.filter(s => s.status === 'BLOCKED').length, errors = results.steps.filter(s => s.status === 'ERROR').length;
  console.log(`ACCEPTANCE: ${results.steps.length - blocked - errors} PASS, ${blocked} BLOCKED (the gap list), ${errors} ERROR of ${results.steps.length} steps`);
  if (process.env.M3_EXIT === '1') console.log(verdict('M3 EXIT', M3_EXIT_STEPS, m3));
  if (process.env.M4_EXIT === '1' || TWIN) console.log(verdict('M4 EXIT', M4_EXIT_STEPS, m4u));
  if (TWIN) {
    console.log(red ? 'RED TWIN: SEEN RED (steps 6 and 9 PASS; step 16 caught the skill taken off the form after the plan page was read)'
      : `RED TWIN: NOT SEEN RED (6 ${at(6).status}, 9 ${at(9).status}, 16 ${at(16).status}: ${at(16).reason || ''})`);
    process.exit(red ? 0 : 1);
  }
  const exitUnmet = (m3.length && process.env.M3_EXIT === '1') || (m4u.length && process.env.M4_EXIT === '1');
  process.exit(errors ? 1 : ((blocked && process.env.STRICT === '1') || exitUnmet) ? 1 : 0);
})().catch(e => { console.error('first-run:', e.message); process.exit(2); });
