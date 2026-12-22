// journeys/out.js: what the runner prints and writes. The first-run token (install.sh's access_url: <base>/first-run?token=<TOKEN>, ops/install.sh:400) is one-time and spent by
// the first-run page, but a log and results.json are kept and shared: every line printed and the whole of results.json pass through the one redaction here.
'use strict';
const R = require('./rules.js');
// maskOutput makes con's log, error and warn print redacted text (objects are left as they are: the runner prints strings)
function maskOutput(con) {
  for (const k of ['log', 'error', 'warn'].filter(k => typeof con[k] === 'function')) {
    const orig = con[k].bind(con);
    con[k] = (...a) => orig(...a.map(x => (typeof x === 'string' ? R.redactTokens(x) : x)));
  }
  return con;
}
// resultsText is results.json's text, redacted
const resultsText = results => R.redactTokens(JSON.stringify(results, null, 2)) + '\n';
module.exports = { maskOutput, resultsText };
