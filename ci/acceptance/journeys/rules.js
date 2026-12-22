// journeys/rules.js: the gate's strict rules as pure functions of what a run recorded, so a recorded results.json (or a fixture) can show each one failing:
//   urlsPrinted(text)         the distinct URLs in what install.sh printed to the owner (step 1.1: exactly one)
//   judgeNextSteps(lists)     step 1.5: a next-step list whose items link to the setup pages
//   judgeImageGreen(text)     step 3.7: the image page's positive statement
//   fixLinksOf(links, here)   a red Check's links to a page that can fix it (journey 2)
//   verdict(results, strict)  the exit of run.js: ERROR always; under strict also a journey that did not run (all of j1-j4 are needed), every FAIL/BLOCKED step, every step that needed a typed URL and every UX finding
// Tested by test/rules.test.js.
'use strict';

// urlsPrinted: every http(s) URL in the owner-facing output (RESULT lines included), trailing punctuation off, distinct
const urlsPrinted = text => [...new Set((String(text || '').match(/https?:\/\/[^\s<>"')\]]+/g) || []).map(u => u.replace(/[.,;:!?]+$/, '')))];

// the setup pages the first page must lead to
const SETUP_LINK = /^\/(integrations|projects\/new)(\/|\?|$)/;
const NEXT_WORDS = /\b(next|get started|start (by|here|with)|first,|to begin|step 1|set up)\b/i;
// judgeNextSteps: lists = [{ around: text of the list's section, items: [{ text, hrefs: [..] }] }] read from the first page. PASS needs one list with at least 3 items, each
// with a link, every link a setup page, at least 2 different targets, and words around it that say it is what to do next.
function judgeNextSteps(lists) {
  const gaps = [];
  if (!lists.length) return { ok: false, reason: 'the page has no list of next steps (a list whose items link to the setup pages)' };
  for (const l of lists) {
    const g = [], links = l.items.flatMap(i => i.hrefs);
    if (l.items.length < 3) g.push(`the list has ${l.items.length} item(s), not 3 or more`);
    const bare = l.items.filter(i => !i.hrefs.length);
    if (bare.length) g.push(`${bare.length} item(s) have no link ("${bare[0].text.slice(0, 60)}")`);
    const off = links.filter(h => !SETUP_LINK.test(h));
    if (off.length) g.push(`links that are not setup pages: ${[...new Set(off)].join(', ')}`);
    if (new Set(links).size < 2) g.push('the links lead to fewer than 2 setup pages');
    if (!NEXT_WORDS.test(l.around)) g.push('nothing around the list says it is what to do next');
    if (!g.length) return { ok: true, reason: `a next-step list of ${l.items.length} items linking to ${[...new Set(links)].join(', ')}`, links: [...new Set(links)] };
    gaps.push(g.join(', '));
  }
  return { ok: false, reason: gaps.join('; ') };
}

// the positive green statement of the image page (web/screens/image/image.html): not the absence of red words
const IMAGE_GREEN = /\bhas what the harnesses need\b/i;
const judgeImageGreen = text => IMAGE_GREEN.test(text || '');

// fixLinksOf: the hrefs of a red Check's neighbourhood that go to another page of the product
const fixLinksOf = (hrefs, here) => [...new Set(hrefs.filter(h => /^\/[^/]/.test(h) && h.split(/[?#]/)[0] !== here && !/^\/(login|logout)\b/.test(h)))];

// verdict: what run.js exits with, and why. results is the record (results.json): journeys[].steps[], pages[] (the UX audit). strict: STRICT=1.
const JOURNEY_IDS = ['j1', 'j2', 'j3', 'j4'];
function verdict(results, strict) {
  const steps = (results.journeys || []).flatMap(j => j.steps || []);
  const reasons = [];
  const errors = steps.filter(r => r.status === 'ERROR');
  for (const r of errors) reasons.push(`ERROR ${r.journey} ${r.step} ${r.name}: ${r.reason || ''}`);
  const red = steps.filter(r => r.status === 'FAIL' || r.status === 'BLOCKED');
  const typed = steps.filter(r => r.status === 'PASS' && (r.typed_urls || []).length);
  const ux = (results.pages || []).flatMap(p => (p.findings || []).map(f => ({ path: p.path, label: p.label, finding: f })));
  if (strict) {
    // the release verdict is about the whole path: a JOURNEYS subset, or a journey with no recorded step, is not one
    const ran = new Set((results.journeys || []).filter(j => (j.steps || []).length).map(j => j.id));
    const missing = JOURNEY_IDS.filter(j => !ran.has(j));
    if (missing.length) reasons.push(`the journeys ${missing.join(', ')} did not run: the release verdict needs all of ${JOURNEY_IDS.join(', ')} (JOURNEYS is for working on one journey, not for the gate)`);
    for (const r of red) reasons.push(`${r.status} ${r.journey} ${r.step} ${r.name}: ${r.reason || ''}`);
    for (const r of typed) reasons.push(`FAIL ${r.journey} ${r.step} ${r.name}: it only worked through a typed URL (${r.typed_urls.join(' ')}); the owner navigates by clicking`);
    for (const f of ux) reasons.push(`UX ${f.path} (${f.label}): ${f.finding}`);
  }
  return { exit: reasons.length ? 1 : 0, errors: errors.length, red: red.length, typed: typed.length, ux, reasons };
}

// redactTokens blanks the first-run token in a string, in the query or the fragment (the printed access URL carries it; it is spent, but logs and results.json are kept and shared).
const redactTokens = s => s.replace(/([?&#]token=)[^&#\s"'<>)\\]+/g, '$1REDACTED');

// unprovenHarnesses: the harnesses an install left with no proof, read from its own `harness: <name> <version> installed, tree <sha>, contract_ok=false (...)` lines (cmd/ao/harness.go:64).
// A release built without `ops/release-build.sh --prove` carries no proof, so every harness is unproven and the agents' Harness list is empty. A release built with --prove=fake leaves claude and
// pi unproven and is fine: the list is empty only when NO harness line is proven, which is the product's own condition, so the runner refuses on that and on nothing less.
const harnessLines = text => [...String(text || '').matchAll(/harness: (\S+) \S+ installed[^\n]*contract_ok=(true|false)/g)].map(m => ({ name: m[1], ok: m[2] === 'true' }));
const unprovenHarnesses = text => {
  const lines = harnessLines(text);
  return lines.length && !lines.some(l => l.ok) ? [...new Set(lines.map(l => l.name))] : [];
};
// releaseRefusal is what the runner says instead of running on such a release: the rig must build it as the box's own deploy does (ci/acceptance/README.md, "The rig's release").
const releaseRefusal = names => `the release was built without proof: ${names.join(', ')} installed with contract_ok=false and none is proven, so no agent can run and journeys 3 and 4 cannot go green. Build the rig's release with ops/release-build.sh --prove or --prove=fake (the procedure is in ci/acceptance/README.md, "The rig's release"), install it on a fresh VM, and run again.`;

// keysBlock: does the install output still hold the vault keys' block (ops/install-keys.sh)? The rig's output file must never hold the keys (README step 4): they are dropped from the
// stream before it is written (ci/acceptance/drop-keys.sh), and a file that has the block is refused, not cleaned by hand.
const keysBlock = text => /PARANOIA VAULT KEYS: SHOWN ONCE/.test(String(text || ''));
const keysRefusal = () => 'INSTALL_OUTPUT holds the vault keys\' block: the keys were written to a file on this host. Delete that file, and install again with the output piped through ci/acceptance/drop-keys.sh before the file is written (ci/acceptance/README.md, step 4). Nothing was run.';

module.exports = { keysBlock, keysRefusal, unprovenHarnesses, releaseRefusal, redactTokens, JOURNEY_IDS, urlsPrinted, judgeNextSteps, judgeImageGreen, fixLinksOf, verdict, SETUP_LINK };
