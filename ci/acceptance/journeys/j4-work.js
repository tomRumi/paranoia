// j4: get work done (release plan 2026-11-20, journey 4): a card reaches Done; its run shows what it got (plan against received); a failed run says why and links to the
// page that fixes it.
'use strict';
const S = require('../steps.js'), m4 = require('../m4.js'), { NODE } = require('./j3-project.js'), { judgeRed } = require('./words.js');

const id = 'j4', title = 'Get work done';

async function run(J) {
  const { c, page } = J, step = (n, name, fn, o) => J.step(id, n, name, fn, o);
  let on = null;

  // 4.1 the project is turned on in its Settings: goals written, the connector picked (the fake test connector: the harness is the fake one), Active ticked. The evidence kind
  // was set at 3.7 from the plan page, so the turn-on succeeds; the refusal of a turn-on without it is covered by the unit tests of the settings page (web/screens/setup).
  await step('4.1', 'turn the project on', async () => {
    on = await m4.projectOn(c);
    return on.active && on.evidence === 'files' ? { status: 'PASS', settings: on, reason: `active, connector ${on.connector}, evidence kind ${on.evidence} (set at 3.7)` }
      : { status: 'BLOCKED', settings: on, reason: `the project could not be turned on${on.refused ? ': ' + on.refused : ''}${on.evidence === 'files' ? '' : `; its evidence kind is "${on.evidence}"`}` };
  }, { needs: ['3.1'] });

  // 4.2 a card on the project's board (New card)
  await step('4.2', 'create a card', () => S.placeCard(c), { needs: ['3.1'] });

  // 4.3 the card reaches Done (moved to the first working stage on its page; the engine takes it on)
  await step('4.3', 'the card reaches Done', () => S.cardToDone(c, on || { connectors: [], active: false }), { needs: ['4.1', '4.2'] });

  // 4.4 its run of the engineer's step shows what it got: the recorded plan equals what the plan page said (3.7), "Matches the plan", and what the harness received
  await step('4.4', 'the run shows what it got (plan against received)', async () => {
    if (!c.s.said) return { status: 'ERROR', reason: 'no plan page read (step 3.7)' };
    return m4.gotWhatThePageSaid(c, c.s.key, NODE, c.s.said, { skills: c.s.skill ? [c.s.skill.split('/').pop()] : ['acc-greet'], tools: [c.s.targetServer || c.made.http], files: [c.made.file] });
  }, { needs: ['4.3', '3.6'] });

  // 4.4a the run's refusals are the agent's (real run 4: "7 refusals" on every run, the client's own server/discover probes): none of the run's Network refusals or Tool calls is such a probe,
  // and the card's Network line counts the same broker refusals as the run's page lists
  await step('4.4a', "the run's refusals are the agent's, not the client's probes", () => S.runRefusals(c), { needs: ['4.4'] });

  // 4.4b plant a failure through the GUI so 4.5 always has a failed run to read: the engineer's agent page gets a skill that no source has, a second card is placed and started,
  // and the agent's page is put back as it was. No skills field on the agent page: BLOCKED (the owner has no way to make a run fail on purpose either).
  await step('4.4b', 'plant a failing run (an agent with a missing skill)', async () => {
    await c.go('/agents');
    const agent = (await page.locator('a[href$="/config"]').evaluateAll(as => as.map(a => a.getAttribute('href').split('/')[2]))).find(a => a === 'engineer') || '';
    if (!agent) return { status: 'BLOCKED', reason: 'no engineer agent listed on /agents' };
    const field = '#skills, input[name="skills"], textarea[name="skills"]';
    await c.go(`/agents/${agent}/config`);
    if (!(await page.locator(field).count())) return { status: 'BLOCKED', agent, reason: `/agents/${agent}/config has no skills field: no way in the GUI to give an agent a skill that is missing` };
    const before = await page.locator(field).first().inputValue();
    const save = async () => { await Promise.all([page.waitForResponse(r => r.request().method() === 'POST', { timeout: 30000 }).catch(() => null), page.locator(`form:has(${field.split(',')[0]}) button[type=submit], #save`).first().click()]); await page.waitForLoadState('load'); };
    const key = c.s.key;
    try {
      await page.locator(field).first().fill((before ? before + ',' : '') + 'no-such-source/no-such-skill');
      await save();
      c.s.key = null; const placed = await S.placeCard(c);
      if (placed.status !== 'PASS') return { status: 'BLOCKED', reason: `the second card could not be placed: ${placed.reason}` };
      c.s.failKey = c.s.key;
      await S.cardToDone(c, on || { connectors: [], active: false }); // it must NOT reach done: blocked, or a failed run
      await c.go(`/card/${c.s.failKey}`);
      const stage = await page.locator('#card-stage').inputValue().catch(() => '');
      const failed = (await page.locator('a[href^="/runs/"]').evaluateAll(as => as.map(a => a.innerText))).some(t => /fail|block|error|refus/i.test(t)) || /\b\d+ Failed\b/.test(await c.text());
      return stage === 'blocked' || failed ? { status: 'PASS', agent, failKey: c.s.failKey, reason: `card ${c.s.failKey} on ${agent} with a missing skill is ${stage}${failed ? ' and has a failed run' : ''}` }
        : { status: 'BLOCKED', agent, reason: `card ${c.s.failKey} with a missing skill on ${agent} is ${stage || '?'} and has no failed run` };
    } finally {
      await c.go(`/agents/${agent}/config`);
      if (await page.locator(field).count()) { await page.locator(field).first().fill(before); await save(); }
      c.s.key = key;
    }
  }, { needs: ['4.4'] });

  // 4.5 a failed or blocked run says why, in plain words, and links to the page that fixes it: on the card (its blocked reason) and on the run's page. The failing card is the one
  // 4.4b planted: with no failed run there is nothing to read and the step is BLOCKED.
  await step('4.5', 'a failed run says why and links to the fix', async () => {
    const key = c.s.failKey;
    await c.go(`/card/${key}`);
    const stage = await page.locator('#card-stage').inputValue().catch(() => '');
    const runs = await page.locator('a[href^="/runs/"]').evaluateAll(as => as.map(a => ({ href: a.getAttribute('href'), text: a.innerText.replace(/\s+/g, ' ').trim() })));
    const failed = runs.filter(r => /fail|block|error|refus/i.test(r.text));
    const failedOnCard = /\b\d+ Failed\b/.test(await c.text());
    if (stage !== 'blocked' && !failed.length && !failedOnCard) return { status: 'BLOCKED', stage, runs, reason: `no failed run to read: card ${key} is ${stage || '?'} and its runs passed` };
    const gaps = [], facts = { stage, runs };
    if (stage === 'blocked') {
      const box = page.locator('#blocked-text').first();
      const why = (await box.innerText().catch(() => '')).replace(/\s+/g, ' ').trim();
      const links = await page.locator('#blocked-text a[href], #blocked-text ~ a[href]').evaluateAll(as => as.map(a => a.getAttribute('href')));
      const j = judgeRed(why);
      Object.assign(facts, { blocked_reason: why, blocked_links: links, judge: j });
      if (!why) gaps.push('the card is blocked and says nothing of why');
      else {
        if (!links.filter(h => !/^\/inbox/.test(h)).length) gaps.push(`the card's reason ("${why.slice(0, 160)}") links to no page that fixes it${links.length ? ` (only ${links.join(', ')})` : ''}`);
        if (j.jargon.length) gaps.push(`it uses internal terms: ${j.jargon.join(', ')}`);
        if (!j.action) gaps.push('it does not say what to do');
      }
    }
    const run = (failed[0] || runs[0] || {}).href;
    if (run) {
      await c.go(run);
      const box = page.locator('#run-reason').first();
      const why = (await box.innerText().catch(() => '')).replace(/\s+/g, ' ').replace(/^Why it ended\s*/, '').trim();
      const fix = await page.locator('#run-reason a[href]').evaluateAll(as => as.map(a => a.getAttribute('href')));
      const j = judgeRed(why);
      Object.assign(facts, { run, run_reason: why, run_fix_links: fix, run_judge: j });
      if (!why) gaps.push(`the run page ${run} does not say why it ended`);
      else {
        if (!fix.length) gaps.push(`the run page's reason ("${why.slice(0, 200)}") links to no page that fixes it`);
        if (j.jargon.length) gaps.push(`the run's reason uses internal terms: ${j.jargon.join(', ')}`);
        if (!j.action) gaps.push("the run's reason does not say what to do");
      }
    } else gaps.push(`the card ${key} links to no run`);
    return { status: gaps.length ? 'BLOCKED' : 'PASS', ...facts, reason: gaps.length ? gaps.join('; ') : `the card and ${run} say why and link to ${facts.run_fix_links.join(', ')}` };
  }, { needs: ['4.4b'] });
}

module.exports = { id, title, run };
