// The side pane beside a page (core.AddPane): a Bootstrap offcanvas. The server draws it; here is only what a full page load would lose: whether it is open, the text typed
// and not sent, the thread's scroll position, and a page the owner took off the next message.
(function () {
  var get = function (k) { try { return sessionStorage.getItem(k); } catch (x) { return null; } };
  var put = function (k, v) { try { if (v === null || v === '') sessionStorage.removeItem(k); else sessionStorage.setItem(k, v); } catch (x) { /* private window */ } };
  var openCookie = function (on) { document.cookie = 'ao_pane=' + (on ? '1' : '; max-age=0') + '; path=/; samesite=lax' + (location.protocol === 'https:' ? '; secure' : ''); };

  // nothing typed stays behind after sign out
  document.addEventListener('submit', function (e) {
    if (!e.target.matches || !e.target.matches('form[action="/logout"]')) return;
    try { Object.keys(sessionStorage).forEach(function (k) { if (k.indexOf('ao.pane.') === 0) sessionStorage.removeItem(k); }); } catch (x) { /* ignore */ }
  });
  // a link out of the app in a chat answer opens a new tab
  document.addEventListener('click', function (e) {
    var a = e.target.closest && e.target.closest('.msgs .rich a[href]');
    if (a && a.origin !== location.origin) { a.target = '_blank'; a.rel = 'noopener noreferrer'; }
  }, true);

  var pane = document.getElementById('pane');
  if (!pane) return;
  var body = document.getElementById('pane-body'), button = document.getElementById('pane-btn');
  var at = function (n) { var i = pane.querySelector('#pane-at [name="' + n + '"]'); return i ? i.value : ''; };
  var el = function (id) { return document.getElementById(id); };
  var key = function (what) { var f = el('pane-chat-form'); return f ? 'ao.pane.' + what + '.' + f.getAttribute('hx-post') : null; };
  var wantFocus = false;

  function focus() { var i = el('pane-chat-input'); if (i && wantFocus && !i.form.classList.contains('d-none')) { wantFocus = false; i.focus(); } }
  function scroll() {
    var m = el('pane-msgs'), k = key('scroll'); if (!m || !k) return;
    var v = get(k); m.scrollTop = v === null ? m.scrollHeight : +v;
  }
  function withPage(on) {
    var line = el('pane-ctx'); if (!line) return;
    line.classList.toggle('off', !on);
    line.querySelector('input[name="with_page"]').value = on ? '1' : '';
    line.querySelector('button').textContent = on ? 'Remove' : 'Put back';
  }
  function init() {
    var f = el('pane-chat-form'), i = el('pane-chat-input'); if (!f || !i) return;
    if (!f._pane) { // a new form: the first draw, another session, or the answer to a send
      f._pane = 1;
      if (f.hasAttribute('data-sent')) {
        put(key('draft'), null); put(key('scroll'), null);
        if (f.getAttribute('data-sent') === 'new') put(key('draft').replace(/\d+$/, 'new'), null); // typed before the session had its id
      }
      else if (!i.value) i.value = get(key('draft')) || '';
      if (get('ao.pane.nopage') === at('page')) withPage(false); else put('ao.pane.nopage', null);
      focus();
    }
    scroll();
  }
  new MutationObserver(init).observe(body, { childList: true, subtree: true });
  body.addEventListener('input', function (e) { if (e.target.id === 'pane-chat-input') put(key('draft'), e.target.value); });
  body.addEventListener('scroll', function (e) {
    var m = e.target; if (m.id !== 'pane-msgs' || !key('scroll')) return;
    put(key('scroll'), m.scrollHeight - m.scrollTop - m.clientHeight < 8 ? null : String(Math.round(m.scrollTop)));
  }, true);
  body.addEventListener('click', function (e) {
    var line = e.target.closest('#pane-ctx button');
    if (line) { var on = !!el('pane-ctx').classList.contains('off'); withPage(on); put('ao.pane.nopage', on ? null : at('page')); return; }
    // below 1200px the pane lies over the page: a link to a page of the app closes it on the way there (the text typed is kept)
    var a = e.target.closest('a[href]');
    if (a && !a.target && a.origin === location.origin && !e.ctrlKey && !e.metaKey && !e.shiftKey && window.innerWidth < 1200 && a.pathname.indexOf('/chat/deputy-owner') !== 0) openCookie(false);
  });

  function load() {
    var q = new URLSearchParams({ page: at('page'), title: at('title') });
    htmx.ajax('GET', '/chat-pane?' + q.toString(), { target: '#pane-body', swap: 'innerHTML' });
  }
  pane.addEventListener('show.bs.offcanvas', function (e) {
    openCookie(true);
    wantFocus = !!e.relatedTarget; // pressed open, not drawn open with the page
    if (button) button.setAttribute('aria-expanded', 'true');
    var f = el('pane-chat-form');
    if (!f || (e.relatedTarget && f.classList.contains('d-none'))) load();
  });
  pane.addEventListener('shown.bs.offcanvas', function () {
    pane.removeAttribute('aria-modal'); // the page beside it stays usable
    init(); focus();
  });
  pane.addEventListener('hide.bs.offcanvas', function () {
    openCookie(false);
    if (button) button.setAttribute('aria-expanded', 'false');
    if (button && (pane.contains(document.activeElement) || document.activeElement === document.body)) setTimeout(function () { button.focus(); }, 400);
  });
  init();
})();
