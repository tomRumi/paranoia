// ci/pw/readable.js : can the text of a page be read? One measure for every GUI check, as ci/pw/t_overflow.js is for width.
// look(page) judges a page once its fades are over (a button half way between two colours is not too faint) and is what every check calls; fades still running after WAIT ms are
// said, and no colour is judged. measure(rules) runs in the page and returns [{el, kind, text}], one entry per kind of element and fault:
//   size      text smaller than rules.min px (0.8125rem of a 16 px root)
//   contrast  text whose colour is too close to what is behind it: WCAG 2.2 AA, 4.5 to 1, or 3 to 1 for large text (24 px, or bold from 18.66 px)
// Not judged: text that is not shown, that is switched off (a disabled control), or that lies on a picture or a gradient (its background cannot be told from the styles).
const RULES = { min: 13, ratio: 4.5, large: 3 };
const measure = rules => {
  const out = [], seen = new Set(), cv = document.createElement('canvas').getContext('2d', { willReadFrequently: true });
  const rgba = c => { cv.clearRect(0, 0, 1, 1); cv.fillStyle = '#000'; cv.fillStyle = c; cv.fillRect(0, 0, 1, 1); const d = cv.getImageData(0, 0, 1, 1).data; return [d[0], d[1], d[2], d[3] / 255]; };
  const over = (a, b) => [0, 1, 2].map(i => a[i] * a[3] + b[i] * (1 - a[3])).concat(1);
  const lum = c => { const f = v => { v /= 255; return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }; return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]); };
  const behind = e => { const layers = []; for (let x = e; x; x = x.parentElement) { const s = getComputedStyle(x); if (s.backgroundImage !== 'none') return null; const c = rgba(s.backgroundColor); if (c[3] > 0) { layers.push(c); if (c[3] === 1) break; } }
    let b = matchMedia('(prefers-color-scheme: dark)').matches && getComputedStyle(document.documentElement).colorScheme.includes('dark') ? [18, 18, 18, 1] : [255, 255, 255, 1]; for (const c of layers.reverse()) b = over(c, b); return b; };
  const name = e => e.tagName.toLowerCase() + (typeof e.className === 'string' && e.className.trim() ? '.' + e.className.trim().split(/\s+/).slice(0, 4).join('.') : '');
  const w = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  const texts = []; for (let t = w.nextNode(); t; t = w.nextNode()) if (/[\p{L}\p{N}]/u.test(t.data) && t.parentElement) texts.push([t.parentElement, t.data]);
  for (const f of document.querySelectorAll('input:not([type=hidden]):not([type=checkbox]):not([type=radio]):not([type=file]),textarea,select')) texts.push([f, f.value || f.placeholder || '']);
  for (const [e, data] of texts) {
    if (e.closest('script,style,noscript,template,option,svg') || !e.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue;
    const r = e.getBoundingClientRect(); if (r.width < 2 || r.height < 2) continue; // read out only (visually hidden)
    const s = getComputedStyle(e), px = parseFloat(s.fontSize), text = data.replace(/\s+/g, ' ').trim().slice(0, 50), say = (kind, k) => { if (!seen.has(k)) { seen.add(k); out.push({ el: name(e), kind, text }); } };
    if (px < rules.min - 0.01) say(`text of ${Math.round(px * 100) / 100} px, under ${rules.min} px`, 'size ' + name(e) + px);
    if (e.closest('[disabled],[aria-disabled=true],fieldset:disabled')) continue;
    const bg = behind(e); if (!bg) continue;
    let alpha = 1; for (let x = e; x; x = x.parentElement) alpha *= parseFloat(getComputedStyle(x).opacity);
    const c = rgba(s.color); c[3] *= alpha; const a = lum(over(c, bg)), d = lum(bg), ratio = (Math.max(a, d) + 0.05) / (Math.min(a, d) + 0.05);
    const need = px >= 24 || (px >= 18.66 && parseInt(s.fontWeight, 10) >= 700) ? rules.large : rules.ratio;
    if (ratio < need - 0.005) say(`contrast ${ratio.toFixed(2)} to 1, under ${need}`, 'contrast ' + name(e) + ratio.toFixed(1));
  }
  return out;
};
// runs in the page: true once no animation or transition that has an end is running, false after ms
const WAIT = 5000;
const faded = ms => new Promise(done => {
  let late = false;
  const timer = setTimeout(() => { late = true; done(false); }, ms);
  const frames = () => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
  (async () => {
    while (!late) {
      await frames(); // a change just made has its transition only after a style pass
      const going = document.getAnimations().filter(a => (a.playState === 'running' || a.pending) && a.effect && a.effect.getComputedTiming().endTime !== Infinity);
      if (!going.length) { clearTimeout(timer); return done(true); }
      await Promise.allSettled(going.map(a => a.finished));
    }
  })();
});
const look = async (page, rules = RULES, wait = WAIT) => {
  const ended = await page.evaluate(faded, wait), found = await page.evaluate(measure, rules);
  if (ended) return found;
  return [{ el: 'page', kind: `the fades did not end within ${wait / 1000} s, colours not judged (a busy server can cause this)`, text: '' }, ...found.filter(f => !f.kind.startsWith('contrast'))];
};
const fmt = f => `${f.el}: ${f.kind} ("${f.text}")`;
module.exports = { measure, look, faded, fmt, RULES, WAIT };
