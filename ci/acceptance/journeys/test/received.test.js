// test/received.test.js: step 16's rule on what the harness received (m4.judgeReceived), no browser. node test/received.test.js
// The run's recorded plan is the plan block `got` (skills as the plan holds them: source/skill; tools by server name; secret files by file name); the received block names
// skills by folder, tools by server name and files by file name. Received must equal the plan for each kind (nothing undisclosed), and `want` must be among what was received.
'use strict';
const m4 = require('../../m4.js');
let bad = 0;
const t = (name, got, want) => { const ok = JSON.stringify(got) === JSON.stringify(want); if (!ok) bad++; console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok ? '' : ': got ' + JSON.stringify(got) + ', want ' + JSON.stringify(want)}`); };
const judge = typeof m4.judgeReceived === 'function' ? m4.judgeReceived : () => ['(m4.judgeReceived is not there)'];
const plan = { skills: ['acc-skills-jr1/acc-greet', 'paranoia/sw-dev'], tools: ['project_memory', 'agent_memory', 'testmcp'], files: ['secret.txt'] };
const recv = { skills: ['acc-greet', 'sw-dev'], tools: ['factory', 'project_memory', 'agent_memory', 'testmcp'], files: ['secret.txt'] };
const want = { skills: ['acc-greet'], tools: ['testmcp'], files: ['secret.txt'] };
t('received == plan, with extras beyond want: passes', judge(plan, recv, want), []);
t('a skill received and not in the plan fails', judge(plan, { ...recv, skills: [...recv.skills, 'sneaky'] }, want).length, 1);
t('a tool received and not in the plan fails', judge(plan, { ...recv, tools: [...recv.tools, 'rogue'] }, want).length, 1);
t('a secret file received and not in the plan fails', judge(plan, { ...recv, files: ['secret.txt', 'other.key'] }, want).length, 1);
t('want missing from received fails', judge(plan, { ...recv, skills: ['sw-dev'] }, want).length >= 1, true);
t('planned and not received fails', judge(plan, { ...recv, tools: ['factory', 'testmcp'] }, { ...want }).length, 1);
t('a plan skill the harness leaves unlisted (hidden) is no gap', judge(plan, { ...recv, skills: ['acc-greet'] }, want, ['sw-dev']), []);
if (bad) process.exit(1);
