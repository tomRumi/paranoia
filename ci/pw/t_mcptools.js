// R3-1 of acceptance run 3: the server's page on Integrations → Tool servers lists the tool names the gateway saw (ao.mcp_tools; ci/features/environments/envui.sh stands in for a run's
// tools/list with three rows), each with a class select; classing one read and saving keeps it. Needs the server 'sitepw' made by t_mcpform.js. Needs BASE, LOGIN, PASSWORD, BROWSER.
const L=require('./lib.js');const B=L.B;
(async()=>{const b=await L.launch();
 const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
 await L.login(p);await L.left(p);
 await p.goto(B+'/integrations/tools/sitepw');
 const names=await p.locator('#t-seen [data-seen] label').allTextContents();
 L.ok('the form lists the three names the server offered',names.sort().join(',')==='brand_new_tool,get_page,update_page',names.join(','));
 L.ok('each starts as write (a tool nobody classed)',(await p.locator('#t-seen select').evaluateAll(s=>s.map(x=>x.value))).join()==='write,write,write');
 await p.locator('select[name="class.get_page"]').selectOption('read');
 await Promise.all([p.waitForNavigation(),p.locator('#t-save').click()]);
 await p.goto(B+'/integrations/tools/sitepw');
 L.ok('after the save get_page is read and the others stay write',await p.locator('select[name="class.get_page"]').inputValue()==='read'&&await p.locator('select[name="class.update_page"]').inputValue()==='write');
 await p.screenshot({path:L.OUT+'/mcp-tools-1440.png'});
 await ctx.close();await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
