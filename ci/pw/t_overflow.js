// The overflow guard (ui-pass 2026-11-20): no screen is wider than the window, no text is crushed, no control is hidden in a strip. Every screen of the sidebar, the pages its main pane links to and the pages
// those link to (one per kind of link: detail, new and edit pages, a project's tabs, a card) and the pages of EXTRA (comma list: the fixture's detail pages, say /runs/1) are opened at 1440 px and at 390 px (phone). A page FAILS, naming the page
// and the element, when
//   - the document scrolls sideways (documentElement.scrollWidth > innerWidth), or the main pane #view does (its content is wider than it), or
//   - an element whose overflow is visible holds content wider than its own box (scrollWidth > clientWidth): text or a control that runs past its box and over its neighbours, or
//   (an element is named by what it shows: innerText, value or aria-label, whichever is text: a form whose control is named "value" does not break the measure)
//   - text is crushed (review round 1): a word (a run of two or more letters) is wider than the box its text wraps in, so the line breaks inside it ("deput/y_tool/s"), or a text of
//     ordinary (not monospace) letters is wrapped onto 3 or more lines with fewer than 1.5 words (runs of letters) a line (a label squeezed into one word per line, or one letter per line), or
//   - a control (a link, a button, a field) sits in a strip that scrolls sideways and is not wholly in view at rest (a Save button half under the edge of a hidden-scrollbar strip).
// Allowed by design: a box that scrolls sideways on purpose (overflow-x auto or scroll: a log, a code block) other than #view; the strips that are sideways lists (the project tabs wrap on a phone and are no strip), whose
// items are reached by scrolling (STRIPS: the board's columns .board, the workflow canvas palette .pal, the From x To grid of a workflow's moves table.mx); form controls (an input's own text scrolls); text that
// does not wrap (white-space nowrap or pre: it truncates or scrolls, the overflow rules above judge it); the workflow canvas (.cv: nodes sit at coordinates and their port handles stick
// out of them on purpose). A linked page that does not answer 200 FAILS too (a dead link).
// Needs BASE, LOGIN, PASSWORD, BROWSER; EXTRA optional; OUT gets overflow-<page>-<width>.png of each failing page. ci/features/cards/overflow.sh runs it on a seeded instance.
// The measure is shared: ci/acceptance/lib/ux.js (the journey gate's UX audit) imports it, so there is one set of rules and exemptions. This file loads lib.js (and so playwright-core from the image) only when it runs as a script, never on import.
const SKIP=/\/logout|\/download|\/export|\/raw|\/static\/|\.tar|\.json$/;
const shape=h=>h.replace(/[?#].*/,'').replace(/\/[^/]*\d[^/]*(?=\/|$)/g,'/N');   // /runs/12 and /runs/13 are one kind of page
// measure runs in the page and returns structured findings [{el, px, kind, text}]: el names the element, px how far it runs out (0: not a distance), kind says what is wrong, text is what it shows. fmt turns one into the line this script prints.
const measure=()=>{const out=[],vw=innerWidth,de=document.documentElement,v=document.getElementById('view');
 const STRIPS='.board,.pal,.tw:has(>table.mx),.table-responsive:has(>table.mx)'; // the moves matrix scrolls sideways by design: in the old wrapper (.tw) or Bootstrap's
 const name=e=>e.tagName.toLowerCase()+(e.id?'#'+e.id:'')+(typeof e.className==='string'&&e.className.trim()?'.'+e.className.trim().split(/\s+/).join('.'):'');
 // what an element shows. A form or fieldset whose controls are named "value" or "innerText" has that control as its .value/.innerText (named access), which is not text: only a string counts
 const str=v=>typeof v==='string'?v:'';
 const said=e=>`"${(str(e.innerText)||str(e.value)||str(Element.prototype.getAttribute.call(e,'aria-label'))||'').replace(/\s+/g,' ').trim().slice(0,60)}"`;
 if(de.scrollWidth>vw+1)out.push({el:'document',px:de.scrollWidth-vw,kind:`the document scrolls sideways (${de.scrollWidth} px wide in a ${vw} px window)`,text:''});
 if(v&&v.scrollWidth>v.clientWidth+1)out.push({el:'#view',px:v.scrollWidth-v.clientWidth,kind:`the main pane scrolls sideways (${v.scrollWidth} px of content in ${v.clientWidth} px)`,text:''});
 for(const e of document.querySelectorAll('body *')){
  if(e.closest('.cv')||/^(INPUT|TEXTAREA|SELECT|OPTION|svg|path)$/i.test(e.tagName))continue;
  const cs=getComputedStyle(e);if(cs.display==='none'||cs.display==='inline'||cs.display==='contents'||!e.clientWidth)continue;
  if(cs.overflowX==='visible'){if(e.scrollWidth>e.clientWidth+1)out.push({el:name(e),px:e.scrollWidth-e.clientWidth,kind:`its content overflows its box (${e.scrollWidth} px in a ${e.clientWidth} px box)`,text:said(e)});continue}
  // a strip that scrolls sideways: every control in it is wholly in view at rest, unless the strip is one of the sideways lists
  if(!/auto|scroll/.test(cs.overflowX)||e.scrollWidth<=e.clientWidth+1||e===v||e.matches(STRIPS))continue;
  const r0=e.getBoundingClientRect(),lo=r0.left+e.clientLeft,hi=lo+e.clientWidth;
  for(const c of e.querySelectorAll('a[href],button,input,select,textarea,summary,[role=button]')){const r=c.getBoundingClientRect();if(!r.width||getComputedStyle(c).visibility==='hidden')continue;
   if(r.left<lo-1||r.right>hi+1)out.push({el:name(c),px:Math.round(Math.max(lo-r.left,r.right-hi)),kind:`it is not wholly in view in the sideways strip ${name(e)} (it spans ${Math.round(r.left)} to ${Math.round(r.right)} px, the strip shows ${Math.round(lo)} to ${Math.round(hi)})`,text:said(c)})}}
 const TOK_MAX=340; // crushed text: each text node is measured where it wraps (its nearest box that is not inline)
 const ctx=document.createElement('canvas').getContext('2d'),rg=document.createRange(),seen=new Set();
 const w=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT);
 for(let t=w.nextNode();t;t=w.nextNode()){const tx=t.data.replace(/\s+/g,' ').trim();if(!tx)continue;const el=t.parentElement;
  if(!el||el.closest('.cv,script,style,svg,textarea,select,option,noscript,template'))continue;
  const cs=getComputedStyle(el);if(/^(nowrap|pre)$/.test(cs.whiteSpace)||cs.visibility==='hidden')continue;
  let bx=el;while(bx&&/^(inline|contents)$/.test(getComputedStyle(bx).display))bx=bx.parentElement;if(!bx)continue;
  const bs=getComputedStyle(bx),cw=bx.clientWidth-parseFloat(bs.paddingLeft)-parseFloat(bs.paddingRight);
  rg.selectNodeContents(t);const tops=new Set();for(const q of rg.getClientRects())if(q.width>=1)tops.add(Math.round(q.top));const lines=tops.size;if(!lines)continue;
  ctx.font=cs.font||`${cs.fontWeight} ${cs.fontSize} ${cs.fontFamily}`;let lw='',ww=0;for(const m of tx.match(/\p{L}{2,}/gu)||[]){const x=ctx.measureText(m).width;if(x>ww){ww=x;lw=m}}
  // a name that is one token (edit_criterion, a path, a flag) is a word too: it fits a phone line (up to TOK_MAX px), so a box that breaks it inside is too narrow for it; a token longer than a line (a hash) can break nowhere else
  // a URL is a code-like value, not a name: the app wraps it anywhere by design (app.css .clamp: "a long code-like value (a command, a URL) wraps anywhere"), so it is not measured as one
  let tk='',tw=0;for(const m of tx.split(/[\s,;]+/)){if((m.match(/\p{L}/gu)||[]).length<2||/^[a-z][a-z0-9+.-]*:\/\//i.test(m))continue;const x=ctx.measureText(m).width;if(x>tw){tw=x;tk=m}}
  const words=(tx.match(/\p{L}{2,}/gu)||[]).length,mono=/mono|courier/i.test(cs.fontFamily);let why='';
  if(lines>1&&ww>cw+2)why=`the word "${lw}" is ${Math.round(ww)} px wide in a ${Math.round(cw)} px box, so it breaks inside`;
  else if(lines>1&&tw>cw+2&&tw<=TOK_MAX)why=`the name "${tk}" is ${Math.round(tw)} px wide in a ${Math.round(cw)} px box, so it breaks inside`;
  else if(!mono&&lines>=3&&words/lines<1.5)why=`${words} words wrapped onto ${lines} lines in a ${Math.round(cw)} px box`;
  if(why&&!seen.has(el)){seen.add(el);out.push({el:name(el),px:lines>1&&Math.max(ww,tw<=TOK_MAX?tw:0)>cw+2?Math.round(Math.max(ww,tw<=TOK_MAX?tw:0)-cw):0,kind:`crushed text${bx!==el?' (wraps in '+name(bx)+')':''}: ${why}`,text:tx.slice(0,60)})}}
 return out};
const fmt=f=>`${f.el} ${f.kind}${f.px?` by ${f.px} px`:''}${f.text?` (${f.text})`:''}`;
exports.measure=measure;exports.fmt=fmt;
if(require.main===module)(async()=>{const L=require('./lib.js'),B=L.B;const b=await L.launch();
 const ctx=await b.newContext({viewport:{width:1440,height:900}});const p=await ctx.newPage();
 await L.login(p);await p.waitForURL(u=>!u.pathname.startsWith('/login'));
 const side=await p.$$eval('#side a[href^="/"]',a=>[...new Set(a.map(x=>x.getAttribute('href')))]);
 L.ok('the sidebar lists screens',side.length>=10,side.join(' '));
 const pages=new Map();const add=(h,from)=>{h=h.replace(/#.*/,'');if(SKIP.test(h))return;const k=shape(h);if(!pages.has(k))pages.set(k,{h,from})};
 for(const s of side)add(s,'sidebar');
 // two levels: the sidebar's screens and what they link to (a project's tabs, a card, a run); one page per kind of link
 for(const lvl of [0,1])for(const {h:s} of [...pages.values()].filter(x=>lvl?x.from!=='sidebar':x.from==='sidebar')){
  const r=await p.goto(B+s).catch(()=>null);if(!r||r.status()!==200)continue;
  for(const h of await p.$$eval('#view a[href^="/"], #section-tabs a[href^="/"]',a=>a.map(x=>x.getAttribute('href'))))add(h,s)}
 for(const h of (process.env.EXTRA||'').split(',').filter(Boolean))add(h,'fixture');
 const state=await ctx.storageState();await ctx.close();
 console.log(`${pages.size} pages: ${[...pages.values()].map(x=>x.h).join(' ')}`);
 for(const w of [1440,390]){
  const c=await b.newContext({viewport:{width:w,height:w>800?900:844},storageState:state,...(w<800&&L.NAME!=='firefox'?{isMobile:true,hasTouch:true}:{})});const q=await c.newPage();
  for(const {h,from} of pages.values()){
   let st=0;try{st=(await q.goto(B+h,{waitUntil:'load'})).status()}catch(e){st=String(e.message).split('\n')[0]}
   if(st!==200){L.ok(`${w}px ${h} answers 200 (linked from ${from})`,false,`status ${st}`);continue}
   await q.waitForTimeout(150);const m=(await q.evaluate(measure)).map(fmt);
   L.ok(`${w}px ${h}: nothing wider than its box, no crushed text, no control cut off in a strip`,!m.length,m.slice(0,8).join('; '));
   if(w===390&&h==='/runs'){const bad=await q.evaluate(()=>{const t=document.querySelector('table td .tag');if(!t)return null;const td=t.closest('td'),r=t.getBoundingClientRect(),c=td.getBoundingClientRect();return r.top-c.top>10?Math.round(r.top-c.top):0});
    if(bad!==null)L.ok(`${w}px ${h}: the Status badge is on the line of its label, like the other stacked fields`,bad===0,`the badge is ${bad} px below its cell's top`)}
   if(m.length)await q.screenshot({path:`${L.OUT}/overflow-${h.replace(/[^a-z0-9]+/gi,'_')}-${w}.png`}).catch(()=>{})}
  await c.close()}
 await L.done(b)})().catch(e=>{console.log('SCRIPT ERROR',e.message);process.exit(1)});
