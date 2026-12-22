// Test 12 basics (S6 t_auth.js, extended): login, sessions, CSP, origin check, SSE 401, rate limit, logout at once, htmx 4.0.1, 1440 and 375.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();const ctx=await b.newContext();const p=await ctx.newPage();
const errs=[];p.on('console',m=>{if(m.type()==='error')errs.push(m.text()+' @ '+m.location().url)});p.on('pageerror',e=>errs.push(e.message));
let r=await ctx.request.get(B+'/board',{maxRedirects:0});L.ok('no cookie: /board redirects to login',r.status()===303&&r.headers().location==='/login','status '+r.status());
let e0=await L.sse('/events');L.ok('no cookie: SSE /events refused with 401',e0.status===401,'status '+e0.status);
r=await ctx.request.get(B+'/healthz');const hj=await r.json();L.ok('/healthz answers without a login',r.status()===200&&hj.ok===true&&hj.db===true,JSON.stringify(hj));
// wrong password
let resp=await L.login(p,'definitely-not-the-password-1');
L.ok('wrong password: 401 and no cookie',resp.status()===401&&(await ctx.cookies()).length===0,'status '+resp.status()+', cookies='+(await ctx.cookies()).length);
// rate limit: a login of its own for THIS run, so the owner login is not locked and nothing a run before it left in the limiter (5 failures per login in 10 minutes, in memory, kept across runs on an instance
// that is not restarted) can trip it: the check stays as strict, 5 x 401 and then 429
const victim='victim-'+Date.now().toString(36)+Math.random().toString(36).slice(2,8);
const rl=[];for(let i=0;i<7;i++){const x=await ctx.request.post(B+'/login',{form:{login:victim,password:'x'+i},headers:{Origin:B},maxRedirects:0});rl.push(x.status())}
L.ok('rate limit trips after 5 failures for one login (401 x5, then 429)',rl.slice(0,5).every(s=>s===401)&&rl[5]===429&&rl[6]===429,rl.join(','));
// right password
resp=await L.login(p);await L.left(p);
const ck=(await ctx.cookies())[0];
await p.goto(B+'/board/demo');
L.ok('right password: signed in, off /login, and a project board opens',(await p.locator('#board').count())===1,p.url());
L.ok('cookie is HttpOnly, SameSite=Lax, not readable from JS',ck.httpOnly&&ck.sameSite==='Lax'&&(await p.evaluate(()=>document.cookie))==='', `httpOnly=${ck.httpOnly} sameSite=${ck.sameSite} document.cookie="${await p.evaluate(()=>document.cookie)}"`);
const ver=await p.evaluate(()=>window.htmx&&htmx.version);L.ok('htmx 4.0.1 is loaded under the CSP',ver==='4.0.1',String(ver));
const liveOK=await L.sse('/events?inbox=1',ck.name+'='+ck.value);L.ok('live channel (hx-sse) is open, authenticated, text/event-stream',liveOK.status===200&&/text\/event-stream/.test(liveOK.type),JSON.stringify(liveOK));
// CSP everywhere
const csp=[];for(const u of ['/login','/board/demo','/healthz','/static/app.css','/static/htmx.min.js','/nope']){const x=await ctx.request.get(B+u,{maxRedirects:0});csp.push([u,x.status(),/default-src 'self'/.test(x.headers()['content-security-policy']||'')&&x.headers()['x-content-type-options']==='nosniff'])}
L.ok('CSP and nosniff header on every response (pages, static, 404, stream)',csp.every(c=>c[2])&&e0.csp.includes("default-src 'self'"),csp.map(c=>c[0]+':'+c[1]+(c[2]?'+':'-')).join(' '));
// tampered and forged
const good=ck.value;const bad=good.slice(0,-3)+(good.endsWith('AAA')?'BBB':'AAA');
const probe=async(val)=>{const c2=await b.newContext();const x=await c2.request.get(B+'/board',{maxRedirects:0,headers:{Cookie:'aosid='+val}});const y=await L.sse('/events?inbox=1','aosid='+val);await c2.close();return [x.status(),y.status]};
let s=await probe(bad);L.ok('tampered token refused (page 303, stream 401)',s[0]===303&&s[1]===401,s.join(','));
s=await probe('owner|9999999999.AAAAAAAAAAAAAAAAAAAAAAAA');L.ok('forged token refused',s[0]===303&&s[1]===401,s.join(','));
s=await probe(good);L.ok('control: the real token is accepted by the same probe',s[0]===200&&s[1]===200,s.join(',')+' (200 is /board answering the owner: the setup list while setup is incomplete; a refused token is 303 to /login)');
const e1=await L.sse('/events?inbox=1','aosid='+good);L.ok('authenticated SSE is text/event-stream',e1.status===200&&/text\/event-stream/.test(e1.type)&&e1.csp.includes("default-src 'self'"),e1.type);
// origin
r=await ctx.request.post(B+'/logout',{headers:{Origin:'http://evil.example'},maxRedirects:0});L.ok('POST with a foreign Origin is refused 403',r.status()===403,'status '+r.status());
r=await ctx.request.post(B+'/logout',{headers:{'Sec-Fetch-Site':'cross-site'},maxRedirects:0});L.ok('POST marked cross-site is refused 403',r.status()===403,'status '+r.status());
r=await ctx.request.get(B+'/board/demo',{maxRedirects:0});L.ok('session still alive after the refused logouts',r.status()===200,'status '+r.status());
// screenshots, both widths, signed in
await p.setViewportSize({width:1440,height:900});await p.goto(B+'/board');await p.screenshot({path:L.OUT+'/auth-board-1440.png'});
await p.setViewportSize({width:375,height:812});await p.goto(B+'/board');await p.screenshot({path:L.OUT+'/auth-board-375.png'});
const ov=await p.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth);L.ok('375 px: no horizontal overflow on the board page',ov);
// logout at once
await p.setViewportSize({width:1440,height:900});await p.goto(B+'/board');await Promise.all([p.waitForURL('**/login'),p.click('#logout')]);
L.ok('logout button leads to the login page',p.url().endsWith('/login'));
s=await probe(good);L.ok('logout at once: the old token no longer works (page 303, stream 401)',s[0]===303&&s[1]===401,s.join(','));
// login page widths
for(const w of [1440,375]){await p.setViewportSize({width:w,height:812});await p.goto(B+'/login');await p.screenshot({path:L.OUT+`/login-${w}.png`});L.ok(`${w} px: login page has no horizontal overflow`,await p.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth))}
const unexpected=errs.filter(e=>!/status of 401 \(Unauthorized\) @ \S+\/login$/.test(e)&&!/htmx:sse:error|NetworkError when attempting to fetch|Error in input stream|Load failed/.test(e)); // a stream cut by a page change is logged by Firefox and WebKit; the 401 is the deliberate wrong password // the one deliberate wrong-password POST
L.ok('no console errors or CSP violations in the whole run (the deliberate wrong-password 401 excepted)',unexpected.length===0,unexpected.join(' | ').slice(0,600));
await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
