// The Remove dialog of Integrations (design v3, "One lifecycle: Remove releases, then deletes"): the Remove button of a tool server opens a Bootstrap modal that says what holds it, each
// holder with its page; the project's slot that names it needs another server, so "Release all and remove" stays off until one is picked; then the slot answers the other server, the
// server is gone from the list, and the Container tab shows it. Needs the server 'standin' answering demo's slot probe (t_mcpcheck.js leaves it so) and MCP_URL.
// A code host a project is on: Remove names the project, the pick of another host turns "Release all and remove" on, and one press moves the project and removes the host (the stand-in
// Forgejo of ci/fake/fakeforgejo.py answers the registration and the pick).
// Needs BASE, LOGIN, PASSWORD, BROWSER, MCP_URL (the stand-in Forgejo is on the port above it).
const L=require('./lib.js');const B=L.B;const URL=process.env.MCP_URL;const FJ=new (require('url').URL)(URL);FJ.port=String(+FJ.port+1);FJ.pathname='';
(async()=>{const b=await L.launch();
 const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
 await L.login(p);await L.left(p);
 await p.goto(B+'/integrations/tools/new');
 const f=p.locator('#tool-form');
 await f.locator('#t-name').fill('spare');await f.locator('#t-kind-http').check();await f.locator('#t-url').fill(URL);await f.locator('#t-scope').selectOption('demo');
 await f.locator('#t-signin').selectOption('fixed');await f.locator('#t-cred').selectOption('projects/demo/mcpcheck/good');
 await Promise.all([p.waitForNavigation(),f.locator('#t-save').click()]);
 await p.goto(B+'/integrations/tools/standin');
 L.ok('the Remove button is on the page and enabled although a slot names the server',await p.locator('#t-remove').isEnabled());
 await p.locator('#t-remove').click();
 await p.locator('#remove-modal.show #remove-form').waitFor();
 L.ok('the dialog is a Bootstrap modal',await p.locator('#remove-modal.modal.show .modal-content').count()===1);
 const holders=await p.locator('#remove-holders li').allTextContents();
 L.ok('it names the slot of the project that holds the server',holders.length>=1&&holders.some(h=>/slot probe of demo/.test(h)&&/needs a replacement/.test(h)),holders.join(' | '));
 L.ok('each holder is a link to its page',await p.locator('#remove-holders li a[href^="/projects/demo/container"]').count()>=1);
 L.ok('Release all and remove is off until a replacement is picked',await p.locator('#remove-go').isDisabled());
 await p.locator('#replace-tool_server').selectOption('spare');
 L.ok('picking one turns it on',await p.locator('#remove-go').isEnabled());
 await Promise.all([p.waitForURL(/\/integrations\/tools\?done=removed/),p.locator('#remove-go').click()]);
 L.ok('the server is off the list',(await p.locator('body').textContent()).indexOf('standin')<0||await p.locator('a[href="/integrations/tools/standin"]').count()===0);
 await p.goto(B+'/projects/demo/container');
 L.ok('the slot now answers the server picked',await p.locator('#env-slots [data-slot="probe"] select').inputValue()==='spare');
 // a code host that a project is on
 const hA='ha-'+L.NAME,hB='hb-'+L.NAME;
 for(const h of [hA,hB]){await p.goto(B+'/integrations/code-hosts');await p.locator('#host-url').fill(FJ.origin);await p.locator('#host-name').fill(h);await p.locator('#host-token').fill('fj-'+h);
  await Promise.all([p.waitForNavigation(),p.locator('#host-save').click()])}
 await p.goto(B+'/projects/demo/code-host?host='+hA);await p.locator('#pick-repo-typed').fill('acme/app');
 await Promise.all([p.waitForNavigation(),p.locator('#pick-save').click()]);
 await p.goto(B+'/integrations/code-hosts');
 await p.locator('#host-remove-'+hA).click();
 await p.locator('#remove-modal.show #remove-form').waitFor();
 const hh=await p.locator('#remove-holders li').allTextContents();
 L.ok('the dialog names the project on the host and asks for a replacement',hh.some(h=>/project demo/.test(h)&&/needs a replacement/.test(h)),hh.join(' | '));
 L.ok('Release all and remove is off until a host is picked',await p.locator('#remove-go').isDisabled());
 await p.locator('#replace-code_host').selectOption(hB);
 L.ok('picking one turns it on',await p.locator('#remove-go').isEnabled());
 await p.locator('#remove-go').click();
 await Promise.race([p.waitForURL(/\/integrations\/code-hosts\?done=removed/),p.locator('#remove-refusal').waitFor()]);
 L.ok('Release all and remove finishes in one press, with no refusal',/done=removed/.test(p.url()),await p.locator('#remove-refusal').count()?await p.locator('#remove-refusal').textContent():'');
 L.ok('the host is gone in that one Remove',await p.locator('#host-remove-'+hA).count()===0&&await p.locator('#host-remove-'+hB).count()===1);
 await p.goto(B+'/projects/demo/code-host');
 L.ok('the project is on the host picked',(await p.locator('#pick-host-list').inputValue())===hB);
 await ctx.close();await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
