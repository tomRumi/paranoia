// journeys/words.js: the checklist's word rules a script can test: a red answer says what happened in plain words and what to do; no internal terms.
// Table-tested by test/words.test.js (node, no browser; ci/gates/journeys-selftest.sh).
// This is a HEURISTIC gate: patterns for the classes of raw text and for an instruction that starts with a verb and has an object. It is backed by the screenshot review
// (every red Check is photographed and a person reads it); it is not a proof that an answer is plain.
'use strict';

// JARGON: what an owner never chose to learn. Go and network errors, raw HTTP statuses and exit codes, JSON, stack words, table and column names, and what git and URLs
// print (remote:, fatal:, Authentication failed for, a URL, host:port).
const JARGON = new RegExp([
  'dial tcp', 'connect: ', 'errno', 'ECONN\\w*', '\\bEOF\\b', 'x509', 'i\\/o timeout', 'context deadline', 'no such host', 'connection refused', 'connection reset',
  'status code \\d{3}', '\\bHTTP\\s*\\d{3}\\b', '\\bstatus:? ?[1-5]\\d\\d\\b', '\\b(?:error|code) ?:? ?[1-5]\\d\\d\\b', '\\b[1-5]\\d\\d (?:Unauthorized|Forbidden|Not Found|Bad Gateway|Internal Server Error|Service Unavailable|Bad Request)\\b', '\\b(?:401|403|404|500|502|503|504)\\b',
  'exit status \\d+', 'exit code \\d+', 'exited with', '\\bexit \\d+\\b',
  '[{}]', 'panic', '\\bnil\\b', 'sql:', 'pgx', 'ao\\.[a-z_]+', '_id\\b',
  '\\bremote:', '\\bfatal:', 'Authentication failed for', '\\bpermission denied \\(publickey\\)',
  '\\b[a-z][a-z0-9+.-]*:\\/\\/\\S*', '\\bwww\\.\\S+', '\\blocalhost(?::\\d+)?', '\\b\\d{1,3}(?:\\.\\d{1,3}){3}(?::\\d+)?',
].join('|'), 'i');
// a Go-style chain: two or more "x: y" joints in one answer ("failed: remote: Unauthorized")
// RAW (review round 2): the CLASSES of raw errors that name no plain thing, each judged bad even when an instruction follows:
//   - a single leading "word:" or "pkg/word:" (Go error style, lowercase or a package path: "open x: ...", "net/http: ..."), the prefix standing alone at the start of the answer;
//   - an absolute file path (/srv/ao/x.yaml, ~/x);
//   - SQL (SQLSTATE, ERROR:, relation "x" does not exist, constraint and syntax errors);
//   - a signal or kill text (signal: killed, SIGKILL, core dumped);
//   - net/http, TLS and a handshake;
//   - a parser's message (unexpected end of JSON input, invalid character ... looking for, cannot unmarshal, unexpected EOF/token).
const RAW = [
  ['a leading "word:" prefix', /^\s*[a-z][\w./-]*:(?:\s|$)/],   // Go style: lowercase or package-path-like; "Refused:" and "Note:" are plain words
  ['a file path', /(?:^|[\s("'=])(?:~|\.{1,2})?\/(?:[\w.@+-]+\/)+[\w.@+-]*|(?:^|[\s("'=])\/[\w.@+-]*\.[A-Za-z]{1,5}\b/],
  ['SQL', /\bSQLSTATE\b|\bERROR:|\brelation\b[^.]{0,60}\bdoes not exist|\bviolates\b[^.]{0,40}\bconstraint|\bduplicate key value|\bsyntax error at\b|\bcolumn\b[^.]{0,40}\bdoes not exist/i],
  ['a signal or kill text', /\bsignal:|\bcore dumped\b|\bsegmentation fault\b|\bkilled by\b/i],
  ['a signal name', /\bSIG[A-Z]{3,}\b/],   // case-sensitive: "signed", "signature", "Signal" are plain words
  ['a stack or kernel text', /\bTraceback \(most recent call last\)|\bCould not resolve host\b|\bOOMKilled\b|\bnull pointer dereference\b/],
  ['an errno name', /\bE(?:NOENT|ACCES|PERM|EXIST|NOTDIR|ISDIR|NOTEMPTY|INVAL|IO|NOMEM|NOSPC|PIPE|BUSY|AGAIN|TIMEDOUT|ADDRINUSE|ADDRNOTAVAIL|HOSTUNREACH|NETUNREACH|MFILE|NFILE|ROFS|XDEV|NAMETOOLONG|LOOP)\b/],   // the known list, so words like EXPORT do not trip it
  ['net/http or TLS', /\bnet\/http\b|\bTLS\b|\bhandshake\b/i],
  ['a parser message', /\bunexpected (?:end of|EOF|token)\b|\binvalid character\b|\blooking for (?:beginning|end)\b|\bcannot unmarshal\b|\bJSON\b|\bYAML\b|\bunmarshal\b/i],
];
const CHAIN = /:\s[^:]*:\s/;

// ACTION: what tells the owner what to do next is a verb that starts an instruction (the start of a sentence or clause, or after please, you can, you should, then...) and is
// followed by its object. A bare verb ("check"), a verb in a report of what happened ("could not open connection", "we set nothing") and a verb with no object ("try again") are not.
const VERBS = 'press|click|retry|check|make|give|add|open|set|fill|sign in|log in|paste|enter|start|restart|try|fix|change|edit|pick|choose|install|update|rotate|use|turn on|switch|ask|go to|see|make sure|remove|create|select|save|type|upload|wait for|read|replace|connect|tick|untick';
const NOT_OBJECT = new Set(['again', 'now', 'later', 'first', 'nothing', 'anything', 'it', 'up', 'out', 'off', 'on', 'in', 'to', 'and', 'or', 'but', 'please', 'not', 'no', 'never']);
const LEAD = String.raw`(?:^|[.;:!?,]\s+|\b(?:please|then|first|and then|and|or|you can|you could|you should|you must|you need to|next|otherwise|now|once done)\s+)`;
const ACTION_RE = new RegExp(`${LEAD}(?:${VERBS})\\s+([A-Za-z0-9'"#/_-]+)`, 'gi');
// "enter it under New token", "paste it here", "type it into the Key field": the object is "it" and the place follows
const PLACE_RE = new RegExp(`${LEAD}(?:enter|paste|type|put)\\s+it\\s+(?:here|there|in|into|under|on|below|above|at)\\b`, 'i');
function hasAction(text) {
  for (const m of text.matchAll(ACTION_RE)) if (!NOT_OBJECT.has(m[1].toLowerCase())) return true;
  return PLACE_RE.test(text);
}

// judgeRed reads a failing Check's words: {said, jargon: [terms], action: bool, ok: bool}. ok: it says something, has no jargon and says what to do.
function judgeRed(text) {
  const said = (text || '').replace(/\s+/g, ' ').trim();
  const jargon = [...new Set((said.match(new RegExp(JARGON.source, 'gi')) || []).map(s => s.trim()))];
  for (const [label, re] of RAW) if (re.test(said)) jargon.push(label);
  if (CHAIN.test(said)) jargon.push('a chain of "x: y: z" error parts');
  const action = hasAction(said);
  return { said, jargon, action, ok: said.split(' ').length >= 5 && !jargon.length && action };
}
const redReason = (what, j) => !j.said ? `${what}: the failing Check says nothing` :
  `${what}: "${j.said.slice(0, 240)}"${j.jargon.length ? `; internal terms: ${j.jargon.join(', ')}` : ''}${j.action ? '' : '; it does not say what to do'}`;

module.exports = { judgeRed, redReason, hasAction, JARGON };
