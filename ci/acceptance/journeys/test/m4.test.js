// test/m4.test.js: m4.js reads a refused save's page in words: a quote in the page's HTML (&#34;) shows as a quote, not as the entity. node test/m4.test.js (no browser).
'use strict';
const m4 = require('../../m4.js');
const html = '<html><body><p class="refused">Refused. The goal &#34;ship it&#34; is not a goal.</p></body></html>';
const r = { status: () => 422, text: async () => html };
(async () => {
  const got = typeof m4.refusedWords === 'function' ? await m4.refusedWords(r) : '(m4.refusedWords is not there)';
  const want = 'HTTP 422: Refused. The goal "ship it" is not a goal.';
  const ok = got === want, none = typeof m4.refusedWords === 'function' && (await m4.refusedWords({ status: () => 200, text: async () => html })) === '';
  console.log(`${ok && none ? 'ok  ' : 'FAIL'} m4 refusal words${ok ? '' : ': got ' + JSON.stringify(got) + ', want ' + JSON.stringify(want)}`);
  // journey 3.7: the owner follows the plan page's evidence-kind link, picks files and saves; a plan page without that problem is left alone (no browser: a stand-in page)
  const stub = (hasLink, log) => {
    const page = {
      locator: sel => ({ first: () => ({ count: async () => (hasLink && sel.includes('#evidence_kind') ? 1 : 0), click: async () => log.push('click link') }) }),
      waitForLoadState: async () => {}, selectOption: async (s, v) => log.push(`select ${s}=${v}`),
      waitForResponse: async () => ({ status: () => 200, text: async () => '', request: () => ({ method: () => 'POST' }), url: () => '' }), click: async s => log.push(`click ${s}`),
    };
    return { page, SLUG: 'jr1', go: async u => log.push(`go ${u}`) };
  };
  const l1 = [], l2 = [];
  const did = await m4.evidenceFromPlan(stub(true, l1)), nothing = await m4.evidenceFromPlan(stub(false, l2));
  const fp = did.found && did.picked === 'files' && !did.refused && l1.join('|') === 'go /projects/jr1/environment/plan|click link|select #evidence_kind=files|click #save' && !nothing.found && l2.length === 1;
  console.log(`${fp ? 'ok  ' : 'FAIL'} m4 evidence from the plan page: follows the link, picks files, saves${fp ? '' : ' ' + JSON.stringify({ did, nothing, l1, l2 })}`);
  // the same for the goals: a fresh project has none, the plan page lists it with a link to the field, the owner writes them there and saves
  const g1 = [], g2 = [];
  const gstub = (hasLink, log) => { const s = stub(false, log); s.page.locator = sel => ({ first: () => ({ count: async () => (hasLink && sel.includes('#goals') ? 1 : 0), click: async () => log.push('click link') }) }); s.page.fill = async (sel, v) => log.push(`fill ${sel}=${v}`); return s; };
  const gdid = typeof m4.goalsFromPlan === 'function' ? await m4.goalsFromPlan(gstub(true, g1)) : {}, gnothing = typeof m4.goalsFromPlan === 'function' ? await m4.goalsFromPlan(gstub(false, g2)) : {};
  const gp = gdid.found && !gdid.refused && /^go \/projects\/jr1\/environment\/plan\|click link\|fill #goals=.+\|click #save$/.test(g1.join('|')) && !gnothing.found && g2.length === 1;
  console.log(`${gp ? 'ok  ' : 'FAIL'} m4 goals from the plan page: follows the link, writes the goals, saves${gp ? '' : ' ' + JSON.stringify({ gdid, gnothing, g1, g2 })}`);
  process.exit(ok && none && fp && gp ? 0 : 1);
})();
