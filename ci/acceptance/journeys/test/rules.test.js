// test/rules.test.js: each strictness rule of the gate, shown on a recorded results.json (fixtures/results-green.json with one defect planted) and on fixture sentences/lists.
// node test/rules.test.js (no browser); exit 1 when a rule does not behave.
'use strict';
const R = require('../rules.js'), green = require('./fixtures/results-green.json');
const clone = o => JSON.parse(JSON.stringify(o));
let bad = 0;
const expect = (name, got, want) => { const ok = JSON.stringify(got) === JSON.stringify(want); if (!ok) bad++; console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok ? '' : `: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`}`); };
const exits = (res) => [R.verdict(res, true).exit, R.verdict(res, false).exit];   // [STRICT=1, not strict]

// the green record passes both ways
expect('green record: exit 0 strict and not', exits(green), [0, 0]);

// 0. STRICT needs all four journeys to have run: a JOURNEYS subset (or a journey with no steps) is not a verdict
{ const r = clone(green); r.journeys = r.journeys.filter(j => j.id === 'j1' || j.id === 'j3');
  const v = R.verdict(r, true);
  expect('JOURNEYS subset j1,j3: STRICT exits 1 and says which did not run, not strict 0', [v.exit, R.verdict(r, false).exit, v.reasons.some(x => /journeys? .*j2.*j4.*not run|did not run.*j2.*j4/.test(x))], [1, 0, true]);
  const e = clone(green); e.journeys[3].steps = [];
  expect('a journey that recorded no step did not run: STRICT exits 1', exits(e), [1, 0]);
  expect('only the journeys, not the steps, are counted: all four with steps pass', exits(green), [0, 0]); }

// 1. a UX finding on a journey page fails the gate under STRICT, with every step PASS
for (const [name, mutate] of [
  ['overflow', p => { p.overflow['390'] = [{ el: 'table#t', px: 40, kind: 'the page scrolls sideways' }]; p.findings = ['390px: table#t the page scrolls sideways by 40px']; }],
  ['console error', p => { p.console = [{ url: 'http://x/integrations/providers', text: 'boom' }]; p.findings = ['console: boom (on /integrations/providers)']; }],
  ['broken link', p => { p.broken = [{ url: '/nope', status: 404 }]; p.findings = ['broken link: /nope (404)']; }],
]) {
  const r = clone(green); mutate(r.pages[1]);
  const v = R.verdict(r, true);
  expect(`UX ${name}: STRICT exits 1, not strict 0, and it is listed`, [v.exit, R.verdict(r, false).exit, v.reasons.some(x => /^UX \/integrations\/providers/.test(x))], [1, 0, true]);
}

// 2. a step PASS only through a typed URL fails under STRICT
{ const r = clone(green); r.journeys[1].steps[0].typed_urls = ['/integrations/providers/new?module=x'];
  expect('typed URL on a PASS step: STRICT exits 1, not strict 0', exits(r), [1, 0]); }

// 3. FAIL and BLOCKED steps fail under STRICT only; ERROR fails always
for (const [st, want] of [['FAIL', [1, 0]], ['BLOCKED', [1, 0]], ['ERROR', [1, 1]]]) {
  const r = clone(green); r.journeys[0].steps[0].status = st;
  expect(`${st} step`, exits(r), want);
}

// step 1.1: exactly one URL printed to the owner
const OWNER_OK = 'Paranoia is installed.\nOpen http://127.0.0.1:18410/ in your browser.\nRESULT healthz={"ok":true} port=18410';
const OWNER_MANY = 'RESULT box_serve=none (--access local): ssh -L 18410:127.0.0.1:18410 <box>, then http://127.0.0.1:18410\nRESULT test_tool_server=http://127.0.0.1:8314/mcp (answers tools/list)\nRESULT access_url=http://127.0.0.1:18410/ (through an SSH tunnel)';
expect('1.1 one URL printed', R.urlsPrinted(OWNER_OK), ['http://127.0.0.1:18410/']);
expect('1.1 the same URL twice is one', R.urlsPrinted('Open http://a:1/.\nOr http://a:1/.').length, 1);
expect('1.1 three URLs printed', R.urlsPrinted(OWNER_MANY), ['http://127.0.0.1:18410', 'http://127.0.0.1:8314/mcp', 'http://127.0.0.1:18410/']);

// step 1.5: a next-step list with links to the setup pages
const L = (around, ...items) => [{ around, items: items.map(([text, ...hrefs]) => ({ text, hrefs })) }];
expect('1.5 good list', R.judgeNextSteps(L('Next steps: set up Paranoia', ['Add a model provider', '/integrations/providers'], ['Add a code host', '/integrations/code-hosts'], ['Create a project', '/projects/new'])).ok, true);
expect('1.5 no list at all (a page with the word "set up")', R.judgeNextSteps([]).ok, false);
expect('1.5 list without links', R.judgeNextSteps(L('Next steps', ['Add a provider'], ['Add a host'], ['Create a project'])).ok, false);
expect('1.5 links that are not setup pages', R.judgeNextSteps(L('Next steps', ['a', '/agents'], ['b', '/board'], ['c', '/runs'])).ok, false);
expect('1.5 two items only', R.judgeNextSteps(L('Next steps', ['a', '/integrations/providers'], ['b', '/projects/new'])).ok, false);
expect('1.5 no words saying what to do next', R.judgeNextSteps(L('Welcome', ['a', '/integrations/providers'], ['b', '/integrations/code-hosts'], ['c', '/projects/new'])).ok, false);

// step 3.7: the positive green statement of the image
expect('3.7 positive statement', R.judgeImageGreen('has what the harnesses need checked 2026-11-20 10:00'), true);
expect('3.7 an empty page is not green', R.judgeImageGreen(''), false);
expect('3.7 no red words is not green', R.judgeImageGreen('The image is fine. Nothing was found.'), false);
expect('3.7 red words', R.judgeImageGreen('lacks git a harness that needs it is refused'), false);

// a red Check's links to the page that fixes it
expect('fix links: another page counts', R.fixLinksOf(['/integrations/credentials', '/login'], '/integrations/providers/x'), ['/integrations/credentials']);
expect('fix links: the same page, login and an external link do not', R.fixLinksOf(['/integrations/providers/x', '/login', 'https://example.com/'], '/integrations/providers/x'), []);

// the spent first-run token never reaches results.json
expect('redact: token in an URL', R.redactTokens('{"access_url":"https://h:8443/first-run?token=AbC_d-9xyz&x=1"}'), '{"access_url":"https://h:8443/first-run?token=REDACTED&x=1"}');
expect('redact: nothing to redact', R.redactTokens('{"a":"/first-run"}'), '{"a":"/first-run"}');

// 6. the rig's release must carry proof (2026-11-21 run b: built without --prove, every harness contract_ok=false, 3.3 and 4.3 could never go green): the install's own lines say it.
// The refusal is the product's own empty-list condition: NO harness proven. A release built with --prove=fake (ci/acceptance/README.md) proves fake only and must pass. The lines are
// what cmd/ao/harness.go:64 and :78 print (harness: NAME VERSION installed, tree SHA12, contract_ok=B, then the proof words).
{ const none = ' (the release carries no proof of this harness; agents cannot use it until its contract test passes)';
  const L = (n, v, ok, words) => `deploy: harness: ${n} ${v} installed, tree 0123456789ab, contract_ok=${ok}${words}\n`;
  const proven = ' (proven by ci/harness-contract/run.sh of release 857f4cb, 2026-11-21T10:00:00Z)';
  const bare = L('claude', '2.1.311', false, none) + L('pi', '0.9.0', false, none) + L('fake', '1', false, none);
  expect('unprovenHarnesses: a release with no proof at all names every harness', R.unprovenHarnesses(bare), ['claude', 'pi', 'fake']);
  const fakeOnly = L('claude', '2.1.311', false, none) + L('pi', '0.9.0', false, none) + L('fake', '1', true, proven);
  expect('unprovenHarnesses: --prove=fake (fake proven, claude and pi not) is not refused', R.unprovenHarnesses(fakeOnly), []);
  const mismatch = L('claude', '2.1.311', false, ' (NOT proven: the release proved claude 2.1.311 with tree aaaaaaaaaaaa, this tree is bbbbbbbbbbbb; agents cannot use it)') + L('fake', '1', true, proven);
  expect('unprovenHarnesses: one proven harness among a tree mismatch is not refused', R.unprovenHarnesses(mismatch), []);
  expect('unprovenHarnesses: a tree mismatch of the only harness is refused', R.unprovenHarnesses(mismatch.split('\n')[0]), ['claude']);
  expect('unprovenHarnesses: no harness line (an old release) names none', R.unprovenHarnesses('RESULT healthz={"ok":true}'), []);
  expect('releaseRefusal: says --prove and where the procedure is', /--prove/.test(R.releaseRefusal(['fake'])) && /README/.test(R.releaseRefusal(['fake'])), true); }

// the rig's install output must not hold the vault keys' block (README step 4): run.js refuses INSTALL_OUTPUT that still has it, and ci/acceptance/drop-keys.sh takes it out of the stream before
// the file is written. The block is the real one (ops/install-keys.sh) with fake keys.
{ const cp = require('child_process'), path = require('path');
  const repo = path.join(__dirname, '../../../..');
  const block = cp.execFileSync('bash', [path.join(repo, 'ops/install-keys.sh')], { env: { rk: 'FAKE-RECOVERY-KEY-0000', sk: 'FAKE-SEAL-KEY-1111', BAO_ROOT: '/x', CRED: '/y', PATH: process.env.PATH }, encoding: 'utf8' });
  const out = 'install: [10:02:11 +0s] box\nRESULT healthz={"ok":true}\n' + block + 'RESULT keys=shown once (above)\nRESULT access_url=http://127.0.0.1:8310/first-run?token=abc\n';
  expect('keysBlock: the install output with the keys block is found', R.keysBlock(out), true);
  expect('keysBlock: output without the block is not', R.keysBlock('RESULT keys=shown at 2026-11-21 (not again)\n'), false);
  expect('keysBlock: the refusal says where the procedure is', /drop-keys/.test(R.keysRefusal()) && /README/.test(R.keysRefusal()), true);
  const dropped = cp.execFileSync(path.join(repo, 'ci/acceptance/drop-keys.sh'), { input: out, encoding: 'utf8' });
  expect('drop-keys.sh: no key and no banner is left', /FAKE-RECOVERY-KEY|FAKE-SEAL-KEY|VAULT KEYS/.test(dropped), false);
  expect('drop-keys.sh: every other line is kept (its own blank lines stay)', dropped, 'install: [10:02:11 +0s] box\nRESULT healthz={"ok":true}\n\n\nRESULT keys=shown once (above)\nRESULT access_url=http://127.0.0.1:8310/first-run?token=abc\n');
  expect('keysBlock: the filtered output is clean', R.keysBlock(dropped), false); }

console.log(bad ? `FAILED: ${bad} checks` : 'rules: ok');
process.exit(bad ? 1 : 0);
