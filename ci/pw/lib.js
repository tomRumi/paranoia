// Playwright helpers. Run inside the pinned playwright image (ci/pw/run.sh). Reads BASE, LOGIN, PASSWORD, OUT, BROWSER from the environment; never prints PASSWORD.
// BROWSER is chromium (the full Chromium in its new headless mode, the engine of Chrome), firefox or webkit. Every GUI suite runs on all three.
// PW_CORE, CHROMIUM: a run outside the pinned image (a workstation) names its own playwright-core and Chromium.
const pw=require(process.env.PW_CORE||'/w/node_modules/playwright-core');const fs=require('fs');
const NAME=process.env.BROWSER||'chromium';exports.NAME=NAME;
// Against the live instance (AO_LIVE=1, set by ci/pw/run.sh) every context refuses a write that is not a work route of ci/live-writes.txt: the same rule as ci/liveguard.sh, read from the same file.
const liveGuard=b=>{const ok=fs.readFileSync('/live-writes.txt','utf8').split('\n').map(l=>l.replace(/#.*/,'').trim()).filter(l=>l&&!l.startsWith('vault:')).map(r=>new RegExp('^'+r+'$'));const nc=b.newContext.bind(b);
b.newContext=async(...a)=>{const c=await nc(...a);await c.route('**/*',r=>{const q=r.request();if(['GET','HEAD','OPTIONS'].includes(q.method())||ok.some(x=>x.test(new URL(q.url()).pathname)))return r.fallback();console.log(`REFUSED (ci/liveguard.sh): ${q.method()} ${new URL(q.url()).pathname} is a config route of the live instance`);return r.abort('blockedbyclient')});return c};
b.newPage=async(...a)=>(await b.newContext(...a)).newPage()};
exports.launch=async()=>{const b=await (NAME==='chromium'?pw.chromium.launch(process.env.CHROMIUM?{executablePath:process.env.CHROMIUM}:{channel:'chromium',args:['--no-sandbox']}):pw[NAME].launch({}));console.log(`BROWSER ${NAME} ${b.version()}`);if(process.env.AO_LIVE==='1')liveGuard(b);return b};
// a phone-sized context: Firefox has no isMobile, only a small viewport; touch exists in Chromium and WebKit
exports.phone=b=>b.newContext(NAME==='firefox'?{viewport:{width:375,height:812}}:{viewport:{width:375,height:812},hasTouch:true,isMobile:true});
exports.B=process.env.BASE;exports.LOGIN=process.env.LOGIN||'owner';exports.PW=process.env.PASSWORD||'';exports.OUT=process.env.OUT||'/o';
let fails=0;exports.ok=(n,v,x='')=>{console.log(`${v?'PASS':'FAIL'}  ${n}${x?'  ['+x+']':''}`);if(!v)fails++};
exports.done=async b=>{await Promise.race([b.close(),new Promise(r=>setTimeout(r,4000))]);console.log(fails?`ITEM RESULT: ${fails} FAILED`:'ITEM RESULT: ALL PASS');process.exit(fails?1:0)};
exports.login=async(p,pw=exports.PW,user=exports.LOGIN)=>{await p.goto(exports.B+'/login');await p.fill('#l',user);await p.fill('#p',pw);return Promise.all([p.waitForResponse(r=>r.url().endsWith('/login')&&r.request().method()==='POST'),p.click('#go')]).then(x=>x[0])};
// a member of its own, never the owner by default: exports.login falls back to the owner when a variable is missing
exports.member=()=>{const {MEMBER_LOGIN:u,MEMBER_PASSWORD:p}=process.env;if(!u||!p){console.log('FAIL  the member login is missing (MEMBER_LOGIN, MEMBER_PASSWORD)');process.exit(1)}return [p,u]};
// after a sign-in: the page the owner lands on depends on the state of setup (a board, or the Set up Paranoia list), so a script waits only to be off /login and then goes to the page it tests
exports.left=p=>p.waitForURL(u=>u.pathname!=='/login');
exports.sleep=ms=>new Promise(r=>setTimeout(r,ms));
exports.sse=(path,cookie)=>new Promise(res=>{const req=require('http').get(exports.B+path,{headers:cookie?{Cookie:cookie}:{}},r=>{const o={status:r.statusCode,type:r.headers['content-type']||'',csp:r.headers['content-security-policy']||'',nosniff:r.headers['x-content-type-options']};r.destroy();req.destroy();res(o)});req.on('error',()=>res({status:0}));setTimeout(()=>res({status:-1}),4000)});
