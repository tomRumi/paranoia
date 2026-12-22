// R3-1, the cause: the names of a server's tools exist before the first run. Adding a server on Integrations → Tool servers makes the broker ask the server once (the CI stand-in MCP
// server, bearer token from the vault) and the server's page lists its names for classing at once (the save answers 303, as every save, so a reload does not post again); "Check standin"
// does the same without a save and says the result in words; a server that refuses the credential: its save stands and its Check says so in words. Both servers are project demo's own
// (their tokens are demo's), and standin fills demo's slot probe from the Settings list.
// ci/features/tools/mcpcheck.sh starts the stand-in server (MCP_URL), the vault, the broker and the app. Needs BASE, LOGIN, PASSWORD, BROWSER, MCP_URL.
const L=require('./lib.js');const B=L.B;const URL=process.env.MCP_URL;
(async()=>{const b=await L.launch();
 const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
 await L.login(p);await L.left(p);
 const add=async(name,secret)=>{await p.goto(B+'/integrations/tools/new');
  const f=p.locator('#tool-form');
  await f.locator('#t-name').fill(name);await f.locator('#t-kind-http').check();await f.locator('#t-url').fill(URL);await f.locator('#t-scope').selectOption('demo');
  await f.locator('#t-signin').selectOption('fixed');await f.locator('#t-cred').selectOption(secret);
  await Promise.all([p.waitForNavigation(),f.locator('#t-save').click()])};
 await add('standin','projects/demo/mcpcheck/good');
 L.ok('the save is a redirect (a reload does not post again)',/\/integrations\/tools\/standin\?done=added/.test(p.url()),p.url());
 const names=await p.locator('#t-seen [data-seen] label').allTextContents();
 L.ok('the form lists the four names before any run',names.sort().join(',')==='ask,big,echo,png',names.join(','));
 L.ok('each starts as write (a tool nobody classed)',(await p.locator('#t-seen select').evaluateAll(s=>s.map(x=>x.value))).every(v=>v==='write'));
 await p.goto(B+'/projects/demo/container');await p.locator('#env-slots select[name="slot_probe"]').selectOption('standin');await p.fill('#note','t_mcpcheck: probe answered by standin');
 await Promise.all([p.waitForURL(/\?saved=\d+/),p.locator('#save').click()]);
 await p.goto(B+'/integrations/tools/standin');
 await p.locator('select[name="class.echo"]').selectOption('read');
 await Promise.all([p.waitForNavigation(),p.locator('#t-save').click()]);
 L.ok('saving the classes is a redirect too',/\?done=saved/.test(p.url()),p.url());
 L.ok('echo is read, the others stay write',await p.locator('select[name="class.echo"]').inputValue()==='read'&&await p.locator('select[name="class.png"]').inputValue()==='write');
 await Promise.all([p.waitForNavigation(),p.locator('#t-check').click()]);
 L.ok('"Check standin" answers without a save',/standin offers 4 tools/.test(await p.locator('#tool-check').textContent().catch(()=>'')));
 await add('badstandin','projects/demo/mcpcheck/bad');
 L.ok('a server that refuses the credential: the save stands',/\/integrations\/tools\/badstandin\?done=added/.test(p.url()),p.url());
 await Promise.all([p.waitForNavigation(),p.locator('#t-check').click()]);
 const bad=await p.locator('#tool-check').textContent().catch(()=>'none');
 L.ok('its Check says in words that the credential was refused',/did not accept the credential/.test(bad),bad.trim().slice(0,200));
 await p.screenshot({path:L.OUT+'/mcp-check-1440.png'});
 await ctx.close();await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
