// R2-1 of acceptance run 2: a site tool server behind basic auth is added on Integrations → Tool servers (design v3 M3 §7.4) with a user name and a password of the project's own,
// picked from the sign-in lists (a Secrets tab declares one ref per field: projects/<slug>/site-login/username and .../password), and the project's slot is filled with it from
// the server list on its Settings; the row holds both. The refs are made by ci/features/environments/envui.sh. Needs BASE, LOGIN, PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
 await L.login(p);await L.left(p);
 await p.goto(B+'/integrations/tools/new');
 const f=p.locator('#tool-form');
 await f.locator('#t-name').fill('sitepw');
 await f.locator('#t-kind-http').check();
 await f.locator('#t-url').fill('http://127.0.0.1:8321/mcp');
 await f.locator('#t-scope').selectOption('demo');
 await f.locator('#t-signin').selectOption('basic');
 await f.locator('#t-cred').selectOption('projects/demo/site-login/password');
 await f.locator('#t-user').selectOption('projects/demo/site-login/username');
 await Promise.all([p.waitForNavigation(),f.locator('#t-save').click()]);
 await p.goto(B+'/projects/demo/container'); // the slot is answered on the Container tab, a select of the registered servers
 await p.locator('#env-slots select[name="slot_probe"]').selectOption('sitepw');
 await p.fill('#note','t_mcpform: probe answered by sitepw');
 await Promise.all([p.waitForURL(/\?saved=\d+/),p.locator('#save').click()]);
 L.ok('the environment lists the slot answered with the server',(await p.locator('#env-slots [data-slot="probe"] select').inputValue().catch(()=>''))==='sitepw');
 await p.goto(B+'/integrations/tools/sitepw');
 L.ok('the saved server shows its credential by name',await p.locator('#t-cred').inputValue()==='projects/demo/site-login/password');
 L.ok('the saved server shows basic and its user secret by name',await p.locator('#t-signin').inputValue()==='basic'&&await p.locator('#t-user').inputValue()==='projects/demo/site-login/username');
 await ctx.close();await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
