// CONTROL FOR THE SETTLE CHECK. This is web/static/app.js as it was before 3c1efb5: the script that froze the owner's real Chrome. Never served by the app.
// ci/pw/t_settle.js serves it in place of the real script (SCRIPT=old) to show that the check can fail.
// The little script of the app (no framework): the phone menu, dialogs, card clicks, auto-submitting selects, and the board's drag and drop.
// The server holds every rule: a drag only asks (POST /board/<slug>/move); the answer is the whole board, so a refused card is back where it was.
(function () {
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };
  var uuid = function () { return (crypto.randomUUID ? crypto.randomUUID() : String(Date.now()) + Math.random().toString(16).slice(2)); };
  var closeOv = function () { var o = $('#ov-root'); if (o) o.innerHTML = ''; };
  var dragging = false, suppress = false;

  document.addEventListener('click', function (e) {
    if (suppress) { suppress = false; e.preventDefault(); e.stopPropagation(); return; }
    var a = e.target.closest('[data-a]');
    if (a) {
      var k = a.getAttribute('data-a');
      if (k === 'sheet') { document.body.classList.toggle('sheet'); e.preventDefault(); return; }
      if (k === 'closeov') { closeOv(); return; }
    }
    if (e.target.classList && e.target.classList.contains('ov')) { closeOv(); return; }
    var m = $('#menu'); if (m && !e.target.closest('#menu') && !e.target.closest('#proj-pick')) closeOv();
    var g = e.target.closest('[data-go]');
    if (g && !e.target.closest('a,button,input,select,textarea,label')) location.href = g.getAttribute('data-go');
  });
  document.addEventListener('keydown', function (e) {
    var t = e.target, typing = t.matches && t.matches('input,textarea,select,[contenteditable]');
    if (e.key === 'Escape') { closeOv(); document.body.classList.remove('sheet'); return; }
    if (!typing && !$('#ov') && !e.ctrlKey && !e.metaKey && !e.altKey && e.key.toLowerCase() === 'c') { var n = $('#nav-new'); if (n) { e.preventDefault(); n.click(); } return; }
    if (e.key === 'Enter' && !e.shiftKey && t.matches && t.matches('textarea#comp-text') && t.value.trim()) { e.preventDefault(); t.form.requestSubmit(); }
    if (e.key === 'Enter' && t.matches && t.matches('.cd') ) { var g = t.getAttribute('data-go'); if (g) location.href = g; }
  });
  document.addEventListener('change', function (e) {
    var t = e.target;
    if (t.matches && (t.matches('select[data-autosubmit]') || t.matches('input[data-autosubmit-attach]'))) t.form.requestSubmit();
  });

  // ---- board ----
  function initBoard() {
    if (typeof Sortable === 'undefined') return;
    $$('.zone').forEach(function (el) {
      if (el._s) return;
      el._s = Sortable.create(el, {
        group: 'b', animation: 100, delay: 150, delayOnTouchOnly: true, touchStartThreshold: 4, draggable: '.cd', filter: '.empty', preventOnFilter: false,
        onStart: function () { dragging = true; document.body.classList.add('dragging'); },
        onEnd: function (ev) {
          dragging = false; document.body.classList.remove('dragging');
          if (ev.from === ev.to) return;
          suppress = true; setTimeout(function () { suppress = false; }, 80);
          var area = $('#board-area'); if (!area) return;
          var slug = area.getAttribute('data-project');
          var to = ev.to.getAttribute('data-stage'), from = ev.from.getAttribute('data-stage'), list = ev.to.getAttribute('data-list') || '';
          var vals = { card: ev.item.getAttribute('data-card'), to: to, list: list, scope: (new URLSearchParams(location.search)).get('scope') || 'all', cmd: uuid() };
          if (from === to && list) vals.to = ''; // inside the backlog: only the list changes
          htmx.ajax('POST', '/board/' + slug + '/move', { values: vals, target: '#board-area', swap: 'outerHTML' });
        }
      });
    });
    cue();
  }
  function cue() {
    var b = $('#board'), w = $('.boardw'); if (!b || !w) return;
    var c = $('#scroll-cue');
    if (!c) { c = document.createElement('button'); c.id = 'scroll-cue'; c.className = 'cue'; c.hidden = true; c.type = 'button'; c.innerHTML = '<span class="tx"></span>'; w.appendChild(c); c.addEventListener('click', function () { b.scrollBy({ left: b.clientWidth * .7, behavior: 'smooth' }); }); }
    var up = function () {
      var rem = b.scrollWidth - b.clientWidth - b.scrollLeft;
      var hidden = $$('.bcol', b).filter(function (k) { return k.offsetParent !== null && k.getBoundingClientRect().right > b.getBoundingClientRect().right + 4; }).length;
      c.hidden = rem <= 4 || !hidden; $('.tx', c).textContent = hidden + ' more column' + (hidden === 1 ? '' : 's');
    };
    up(); if (!b._cue) { b._cue = 1; b.addEventListener('scroll', up); window.addEventListener('resize', up); }
  }
  var mo = new MutationObserver(function () { initBoard(); });
  function start() {
    var v = $('#view'); if (v) mo.observe(v, { childList: true, subtree: true });
    initBoard();
    var a = $('#card-scroll'); if (a) a.scrollTop = 0;
  }
  document.body.addEventListener('htmx:sse:before:message', function (e) { if (dragging && e.preventDefault) e.preventDefault(); });
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start); else start();
})();
