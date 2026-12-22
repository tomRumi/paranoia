// j3: set up a project (release plan 2026-11-20, journey 3): a project from a template brings its workflow and agents; the owner gives it an environment (skills,
// credentials, tool servers, image, harness) and sees readiness go green, or a page that names what is missing and links to where it is fixed.
'use strict';
const S = require('../steps.js'), m4 = require('../m4.js'), { judgeImageGreen } = require('./rules.js');

const id = 'j3', title = 'Set up a project';
const NODE = 'n6'; // the engineer's step of the software template (Propose): journey 4 reads its run

async function run(J) {
  const { c, page } = J, step = (n, name, fn, o) => J.step(id, n, name, fn, o), signed = ['1.4'];

  // 3.1 a project from a shipped template, on Projects → New
  await step('3.1', 'create a project from a template', () => S.project(c), { needs: signed });

  // 3.2 the template brought its workflow and its agents: the project's page shows both and links to them
  await step('3.2', 'the template brought its workflow and agents', async () => {
    await c.go(`/projects/${c.SLUG}`);
    const links = await page.locator('main a[href]').evaluateAll(as => as.map(a => a.getAttribute('href')));
    const wf = links.filter(h => /^\/(workflows\/|projects\/[^/]+\/workflow)/.test(h)), ag = [...new Set(links.filter(h => /^\/agents\//.test(h)))];
    const gaps = [];
    if (!wf.length) gaps.push('the project page does not link to its workflow');
    if (!ag.length) gaps.push('the project page names no agent (the template\'s agents are not shown on it)');
    return { status: gaps.length ? 'BLOCKED' : 'PASS', workflow: wf, agents: ag, binding: c.s.binding,
      reason: gaps.length ? gaps.join('; ') + (c.s.binding ? `; it says: "${c.s.binding.slice(0, 200)}"` : '') : `workflow ${wf[0]}, agents ${ag.join(', ')}` };
  }, { needs: ['3.1'] });

  // 3.3 the agents: provider, model and harness are chosen on the agent's page
  await step('3.3', 'agents: provider, model and harness', () => S.agents(c), { needs: signed });

  // 3.3b the harness follows the provider (real run 4): another provider is picked on an agent's Config page, the Harness select shows the one its sign-in works with, Save, and the
  // config page shows it; the agent is put back as it was
  await step('3.3b', 'agents: the harness follows the provider', () => S.harnessFollowsProvider(c), { needs: ['3.3'] });

  // 3.4 a secret file for the project (Credentials), offered by the Environment form
  await step('3.4', 'environment: a secret file of the project', () => S.fileCredential(c), { needs: ['3.1'] });

  // 3.5 a tool server of the project (started inside the run), offered by the Environment form with the shared one of journey 2
  await step('3.5', 'environment: a tool server of the project', () => S.projectToolServer(c), { needs: ['3.1', '2.6'] });

  // 3.5b a target of the project, added on its Targets tab with its own MCP server (the test server of 2.6, with its credential)
  await step('3.5b', 'targets: add a target with its MCP server', () => S.addTarget(c), { needs: ['3.1', '2.6'] });

  // 3.6 the Environment form: image, network, tools, skills, credentials and harness on one form; slots answered from their lists; saved as a version
  await step('3.6', 'environment: one form, saved', async () => { const r = await m4.environment(c, c.made); c.s.skill = r.skill || ''; return r; }, { needs: ['3.1', '2.6', '2.8', '3.4', '3.5b'] });

  // 3.7 readiness: the plan page says "No problems" for every step, and the image (Environment → Image, Check) holds what the harnesses need. Else the page names what is
  // missing and links to the field that fixes it. The plan page counts the image's check, so on a fresh install it first says the image is not checked and links to the Image page:
  // the owner follows that link, presses Check and reads the plan page again (bundle C; before, the page said "No problems" with the image unchecked and failing).
  await step('3.7', 'readiness is green', async () => {
    const problemsOf = async () => page.locator('[data-plan-problem]').evaluateAll(es => es.map(e => ({ text: e.innerText.replace(/\s+/g, ' ').trim(), href: (e.querySelector('a[href]') || {}).getAttribute ? e.querySelector('a[href]').getAttribute('href') : '' })));
    const first = await m4.readPlan(c, NODE, false, '');
    const firstProblems = await problemsOf(), firstOk = (await page.locator('#plan-no-problems').count()) > 0;
    // the image: the owner presses Check where the plan page's problem links to it, and reads what the image lacks
    await c.go(`/projects/${c.SLUG}/environment/image`);
    const imageBefore = (await page.locator('#image-check').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
    let checkedNow = false;
    if (await page.locator('#check-image').count()) {
      const t0 = Date.now();
      await Promise.all([page.waitForResponse(r => r.request().method() === 'POST' && /\/environment\/image\/check$/.test(r.url()), { timeout: 240000 }), page.click('#check-image')]);
      await page.waitForLoadState('load');
      checkedNow = Math.round((Date.now() - t0) / 1000);
    }
    await J.audit.check(`${id} 3.7 image`, { again: true });
    const refused = (await page.locator('#refusal, .refuse').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
    const refusedLinks = await page.locator('#refusal a[href], .refuse a[href]').evaluateAll(as => as.map(a => a.getAttribute('href')));
    const image = (await page.locator('#image-check').first().innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
    const imgLinks = await page.locator('#image-check a[href]').evaluateAll(as => as.map(a => a.getAttribute('href')));
    // the plan page names the missing evidence kind with a link to the field: the owner follows it, picks files and saves (the kind the fake project proves with)
    const goals = await m4.goalsFromPlan(c); // a fresh project has no goals: the plan page lists them with a link to the field, as it does the evidence kind
    const evidence = await m4.evidenceFromPlan(c);
    // the plan page again, after the check and the evidence kind
    const read = await m4.readPlan(c, NODE, false, '');
    c.s.said = read.plan;
    const ok = (await page.locator('#plan-no-problems').count()) > 0, problems = await problemsOf();
    const gaps = [];
    if (!ok) gaps.push(`the plan page lists ${problems.length} problem(s): ${problems.map(p => `"${p.text.slice(0, 120)}"${p.href ? '' : ' (no link to the fix)'}`).join('; ')}`);
    if (firstOk && /not checked|lacks/.test(imageBefore)) gaps.push(`the plan page said "No problems" while the image page said "${imageBefore.slice(0, 100)}"`);
    if (!c.s.said) gaps.push(`the plan page has no block for ${NODE}`);
    if (refused) gaps.push(`Check was refused: "${refused.slice(0, 300)}"${refusedLinks.length ? '' : ' (no link to where it is fixed)'}`);
    if (goals.refused) gaps.push(`saving the goals from the plan page's link was refused: ${goals.refused}`);
    if (evidence.refused) gaps.push(`saving the evidence kind from the plan page's link was refused: ${evidence.refused}`);
    if (!evidence.found && !ok) gaps.push(`the plan page named no evidence kind to set (${evidence.href}) and is not green`);
    if (!image) gaps.push('the image page says nothing of what the image holds');
    else if (!judgeImageGreen(image)) gaps.push(`the image ${checkedNow !== false ? `(Check pressed, ${checkedNow}s)` : '(no Check offered)'} says: "${image.slice(0, 220)}" and not "has what the harnesses need"${imgLinks.length ? '' : '; no link to where it is fixed'}`);
    return { status: gaps.length ? 'BLOCKED' : 'PASS', plan_ok: ok, plan_first_ok: firstOk, plan_first_problems: firstProblems, plan_first: first.plan, goals, evidence, problems, image, check_refused: refused, image_links: imgLinks, check_secs: checkedNow, plan_said: c.s.said,
      reason: gaps.length ? gaps.join('; ') : `the plan page said ${firstOk ? 'No problems' : firstProblems.length + ' problem(s), the first about the image'} before Check; ${evidence.found ? `its evidence-kind problem was followed to ${evidence.href} and ${evidence.picked} saved; ` : ''}it says No problems after; the image holds what the harnesses need ("${image.slice(0, 120)}")` };
  }, { needs: ['3.6'] });

  // 3.8 the project makes its own repository on the code host from the GUI (a fresh install has none, and the owner has no login on the bundled Forgejo): an unreadable one is
  // refused with a way to Create, Create makes it with the bot, health is green and the webhook made. Never the fixture repository of a --test-modules install: it hid a missing
  // Create action (realrun-2026-11-22 item 1).
  await step('3.8', 'the project creates its repository on the code host', () => S.createCodeHostRepo(c), { needs: ['3.1', '2.3'] });
}

module.exports = { id, title, run, NODE };
