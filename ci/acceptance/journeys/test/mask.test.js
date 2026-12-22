// test/mask.test.js: the first-run token never reaches what the runner prints or writes (out.js), no browser. node test/mask.test.js
'use strict';
const fs = require('fs'), path = require('path');
let bad = 0;
const t = (name, ok, more = '') => { if (!ok) bad++; console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok ? '' : ' ' + more}`); };
const TOK = 'Zk3_tOkEn-9Xy12345';
let O = {};
try { O = require('../out.js'); } catch (e) { t('journeys/out.js is there', false, e.message); }
const printed = [];
const fake = { log: (...a) => printed.push(a.join(' ')), error: (...a) => printed.push(a.join(' ')) };
if (O.maskOutput) O.maskOutput(fake);
fake.log(`PASS    1 1.1 install  [/] https://h:8443/first-run?token=${TOK} (open it once)`);
fake.error(`journeys: error at https://h:8443/first-run?x=1&token=${TOK}#top`);
fake.log(`fragment https://h:8443/first-run#token=${TOK}`);
t('printed lines carry no token', !!O.maskOutput && printed.length === 3 && printed.every(l => !l.includes(TOK)), JSON.stringify(printed));
t('printed lines keep the rest', printed[0] && printed[0].includes('first-run?token=REDACTED') && printed[0].includes('(open it once)'), JSON.stringify(printed));
const res = { access_url: `https://h:8443/first-run?token=${TOK}`, journeys: [{ steps: [{ reason: `opened /first-run?token=${TOK}&x=1`, typed_urls: [`/first-run?token=${TOK}`] }] }], pages: [{ path: `/first-run?token=${TOK}` }] };
const text = O.resultsText ? O.resultsText(res) : '';
t('results.json carries no token', text !== '' && !text.includes(TOK) && JSON.parse(text).access_url.endsWith('token=REDACTED'), text);
// the runner itself prints and writes only through out.js
const src = fs.readFileSync(path.join(__dirname, '..', 'run.js'), 'utf8');
t('run.js masks its output and writes results.json through out.js', /maskOutput\(console\)/.test(src) && /resultsText\(/.test(src) && !/R\.redactTokens\(JSON/.test(src));
if (bad) process.exit(1);
