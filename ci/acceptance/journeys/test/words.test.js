// test/words.test.js: a table of good and bad red answers for words.js judgeRed. node test/words.test.js (no browser); exit 1 on any row that judges differently.
'use strict';
const { judgeRed } = require('../words.js');

const TABLE = [
  // [ok?, sentence, why]
  [false, "The fetch failed: remote: Unauthorized; Authentication failed for 'http://127.0.0.1:3030/x.git'. See the log.", 'git jargon, a URL, a chain; "See the log" is no action on a thing'],
  [false, 'fatal: repository not found, use a valid one please', 'fatal: is git'],
  [false, 'Could not open connection to server; we set nothing.', 'no instruction: a report, "open" and "set" are not imperatives'],
  [true, 'Nobody answers at that address. Press Check again once the server is up.', 'plain, and an instruction with an object'],
  [true, 'The key was refused by OpenRouter. Paste a new key into the Key field and press Save.', 'plain, two instructions'],
  [true, 'The skill source has no repository at that address. Check the address and try Fetch now again.', 'plain: Check the address'],
  [true, 'We could not reach the server. Start the tool server, then press Check now.', 'plain: Start the tool server'],
  [false, 'dial tcp 127.0.0.1:9: connect: connection refused', 'Go error'],
  [false, 'Request failed with HTTP 401. Check the token.', 'a status code'],
  [false, 'The server answered 503 Service Unavailable. Try later please.', 'a status code'],
  [false, 'The command exited with exit status 128. Check the log.', 'an exit code'],
  [false, 'Check failed', 'too short, no action'],
  [false, 'Something went wrong while talking to the code host so nothing was saved.', 'no instruction'],
  [false, 'Please check', 'a bare verb is not an action'],
  [false, 'It did not work. Try again.', 'try again has no object'],
  [false, 'The address is wrong, see https://example.com/help for more.', 'a URL in an error'],
  [false, 'Error: context deadline exceeded: i/o timeout', 'Go chain'],
  [false, 'Connection failed: dial: refused: the address is not up. Check it.', 'a chain of three parts'],
  [true, 'The token has no rights to push. Open the code host, give the bot write access and press Check now.', 'plain, imperatives with objects'],
  [false, 'The reply was {"error":"bad"}. Check the token.', 'JSON'],
  [false, 'Failed to open the socket and we did not see the user. We changed nothing.', 'verbs in a report are no action'],
  // review round 2: the CLASSES of raw errors (bad even when an action follows) and plain words (good)
  [false, 'open /srv/ao/skills/x.yaml: no such file or directory. Check the file.', 'a Go prefix, an absolute path'],
  [false, 'ERROR: relation "runs" does not exist (SQLSTATE 42P01). Check the database.', 'SQL: ERROR:, SQLSTATE, relation does not exist'],
  [false, 'signal: killed. Start the run again.', 'a signal text'],
  [false, 'net/http: TLS handshake timeout. Retry the check later.', 'a pkg/word prefix, TLS handshake'],
  [false, 'unexpected end of JSON input. Check the address of the server.', 'a parser message'],
  [false, 'invalid character < looking for beginning of value. Check the address.', 'a parser message'],
  [true, 'Sign in to the code host, make a new token for the bot, then paste it here.', 'plain: make, paste it here'],
  [true, 'The code host refused the bot token. Make a new token on the code host and enter it under New bot token.', 'plain: Make, enter it under'],
  // a single leading "word:" or "pkg/word:" prefix
  [false, 'dial: nothing answered. Check the address and press Save.', 'a leading word: prefix'],
  [false, 'git/remote: the repository is gone. Check the address and press Save.', 'a leading pkg/word: prefix'],
  // absolute file paths
  [false, 'The skill file is missing at /var/lib/ao/skills/greet.yaml so nothing was loaded. Check the file name and press Fetch.', 'an absolute path'],
  [false, 'We could not read /etc/ao/secret.key. Give the service access and press Check.', 'an absolute path'],
  // SQLSTATE / ERROR: / relation does not exist
  [false, 'The save failed with SQLSTATE 23505 on the table. Check the name and press Save.', 'SQLSTATE'],
  [false, 'The page broke because relation "cards" does not exist. Start the update and press Retry.', 'relation does not exist'],
  // signal and exit texts
  [false, 'The checker stopped with signal: terminated. Start the check again.', 'a signal text'],
  [false, 'The tool was stopped by SIGKILL after a while. Start the tool and press Check.', 'a signal name'],
  // net/http and TLS
  [false, 'Got net/http: request canceled while waiting. Check the address and press Check.', 'net/http'],
  [false, 'The TLS handshake did not finish in time. Check the address and press Check.', 'TLS handshake'],
  // parser messages
  [false, 'unexpected EOF while reading the reply. Check the address and press Check.', 'a parser message'],
  [false, 'Could not parse the answer: cannot unmarshal string into Go value. Check the address.', 'a parser message'],
  // plain action verbs
  [true, 'The bot has no write access. Give the bot write access on the code host and press Check now.', 'plain: give'],
  [true, 'The key was refused. Make a new key on the provider page and type it into the Key field.', 'plain: make, type'],
  [true, 'There is no token yet. Enter it in the Token field and press Save.', 'plain: enter'],
  [true, 'The token is missing. Open the code host, copy the token and paste it into the Token field.', 'plain: paste'],
  // review round 3: good rows that a loose pattern flagged, and cheap raw classes (all case-sensitive)
  [true, 'The token is signed by another code host. Make a new token on this code host and paste it into the Token field.', 'plain: "signed" is no signal'],
  [true, 'The signature of the skill source does not match. Open the skill source and press Fetch now.', 'plain: "signature" is no signal'],
  [true, 'Refused: the key is wrong. Paste a new key into the Key field.', 'plain: a capitalised plain word before the colon'],
  [true, 'Note: this key has expired. Make a new key on the provider and paste it here.', 'plain: "Note:" is no Go prefix'],
  [true, 'The EXPORT did not finish because the disk is full. Free some space and press Export again.', 'plain: an ordinary all-caps word is no errno'],
  [false, 'Traceback (most recent call last): the helper stopped. Check the helper and press Start.', 'a Python traceback'],
  [false, 'The file was not found (ENOENT). Check the file name and press Save.', 'an errno name'],
  [false, 'Writing failed with EACCES. Give the service access and press Save.', 'an errno name'],
  [false, 'Could not resolve host for the code host. Check the address and press Save.', 'a resolver message'],
  [false, 'The tool server was OOMKilled. Start the tool server and press Check now.', 'a kernel kill'],
  [false, 'The helper hit a null pointer dereference. Start the helper again and press Check.', 'a crash text'],
  [false, 'SIGTERM reached the helper. Start the helper and press Check now.', 'a signal name'],
  [false, 'signal: killed. Start the run again.', 'a signal text'],
  [false, 'open: the file is gone. Check the file name and press Save.', 'a Go prefix'],
];

let bad = 0;
for (const [want, text, why] of TABLE) {
  const j = judgeRed(text);
  const row = j.ok === want;
  if (!row) bad++;
  console.log(`${row ? 'ok  ' : 'FAIL'} ${want ? 'good' : 'bad '} -> judged ${j.ok ? 'good' : 'bad '} (jargon: ${j.jargon.join(' | ') || '-'}; action: ${j.action}) "${text.slice(0, 80)}"${row ? '' : '  // ' + why}`);
}
console.log(bad ? `FAILED: ${bad} of ${TABLE.length} rows` : `words: ${TABLE.length} rows ok`);
process.exit(bad ? 1 : 0);
