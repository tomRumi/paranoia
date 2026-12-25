// The line under an agent on the Chat page (PAR-104): a long message in plain words, cut by the page with "…", and no sideways scroll, at 1440 and 390 px.
// Needs BASE, LOGIN, PASSWORD, PW_CORE, CHROMIUM and the example data (ci/ui/example.sql): testdb ci/ui/run.sh test t_chatline.js
'use strict';
const L = require('./lib.js');
(async () => {
  const b = await L.launch();
  for (const width of [1440, 390]) {
    const p = await b.newPage({ viewport: { width, height: 844 } });
    await L.login(p);
    await L.left(p);
    await p.goto(L.B + '/chat');
    const line = await p.$eval('#agent-grid [data-agent="engineer"] .text-truncate', e => ({ text: e.textContent, over: e.scrollWidth > e.clientWidth, end: getComputedStyle(e).textOverflow, page: document.documentElement.scrollWidth }));
    L.ok(`${width}: the message is in plain words`, line.text.startsWith('Each reply starts a new run, but not a new conversation. '), line.text.slice(0, 70));
    L.ok(`${width}: the long line ends with "…"`, line.over && line.end === 'ellipsis', `over ${line.over}, ${line.end}`);
    L.ok(`${width}: the page does not scroll sideways`, line.page <= width, String(line.page));
    await p.screenshot({ path: `${L.OUT}/chatline-${width}.png` });
    await p.close();
  }
  await L.done(b);
})();
