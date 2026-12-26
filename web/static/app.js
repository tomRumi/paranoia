// The little script of the app (no framework): the phone menu, dialogs, card clicks, auto-submitting selects, and the board's drag and drop.
// The server holds every rule: a drag only asks (POST /board/<slug>/move); the answer is the whole board, so a refused card is back where it was.
(function () {
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };
  var uuid = function () { return (crypto.randomUUID ? crypto.randomUUID() : String(Date.now()) + Math.random().toString(16).slice(2)); };
  var closeOv = function () { var o = $('#ov-root'); if (o) o.innerHTML = ''; var d = $('#ov'); if (d) d.remove(); };
  var dragging = false, suppress = false;

  document.addEventListener('click', function (e) {
    if (suppress) { suppress = false; e.preventDefault(); e.stopPropagation(); return; }
    // an overlay (New card, a menu) opened from the phone drawer: the drawer closes, or it stays above the overlay (z-index) and takes its clicks
    var side = $('#side');
    if (side && window.bootstrap && e.target.closest('#side [hx-target="#ov-root"]')) { var oc = bootstrap.Offcanvas.getInstance(side); if (oc) oc.hide(); }
    var a = e.target.closest('[data-a]');
    if (a) {
      var k = a.getAttribute('data-a');
      if (k === 'closeov') { closeOv(); return; }
      if (k === 'untag') { var box = a.closest('.tagbox'); a.parentNode.remove(); if (box) $('#f-tags', box).focus(); return; }
      if (k === 'doneT') { setDone(!document.body.classList.contains('done-open')); e.preventDefault(); return; }
    }
    if (e.target.classList && e.target.classList.contains('ov')) { closeOv(); return; }
    var m = $('#menu'); if (m && !e.target.closest('#menu') && !e.target.closest('#proj-pick')) closeOv();
    openRow(e);
  });
  // A row or card with data-go opens its page on a click that is not on a control or fold of its own and does not end a text selection; Ctrl, Cmd and the middle button open a new tab.
  function goRow(t) {
    var g = t.closest('[data-go]'), own = t.closest('a,button,input,select,textarea,label,details');
    return g && !(own && g.contains(own)) ? g : null;
  }
  function openRow(e) {
    var g = goRow(e.target), s = getSelection();
    if (!g || (!s.isCollapsed && g.contains(s.anchorNode))) return;
    if (e.ctrlKey || e.metaKey || e.button === 1) window.open(g.getAttribute('data-go'), '_blank', 'noopener');
    else location.href = g.getAttribute('data-go');
  }
  document.addEventListener('auxclick', function (e) { if (e.button === 1) openRow(e); });
  // the middle button on a row would start the browser's autoscroll instead
  document.addEventListener('mousedown', function (e) { if (e.button === 1 && goRow(e.target)) e.preventDefault(); });
  // ---- Remove dialog (Integrations): a Remove button with data-remove-dialog opens a Bootstrap modal that shows what holds the object and offers "Release all and remove". The
  // body is the server's (GET /integrations/remove); the form posts back to it, and a redirect answer is the page it goes back to. The server holds every rule. ----
  var rmModal = function () {
    var el = $('#remove-modal');
    if (!el) {
      el = document.createElement('div'); el.id = 'remove-modal'; el.className = 'modal fade'; el.tabIndex = -1;
      el.innerHTML = '<div class="modal-dialog modal-lg"><div class="modal-content"><div class="modal-header"><h1 class="modal-title fs-5">Remove</h1><button type="button" class="btn-close" data-bs-dismiss="modal" aria-label="Close"></button></div><div class="modal-body" id="remove-body"></div></div></div>';
      document.body.appendChild(el);
    }
    return el;
  };
  var rmSync = function (form) { // Remove stays off while a holder needs a replacement that is not picked, or cannot be released at all
    var go = $('#remove-go', form); if (!go) return;
    $$('select[data-need]', form).forEach(function (s) { // the badges of the holders that wait for this pick say where they move
      $$('[data-need-kind="' + s.getAttribute('data-need') + '"]', form).forEach(function (b) { b.textContent = s.value ? 'moves to ' + s.value : 'needs a replacement'; b.className = 'badge ' + (s.value ? 'text-bg-secondary' : 'text-bg-warning'); });
    });
    var open = $$('select[data-need]', form).some(function (s) { return !s.value; });
    go.disabled = open || go.hasAttribute('data-blocked');
  };
  var rmShow = function (html) { var b = $('#remove-body'); b.innerHTML = html; var f = $('#remove-form', b); if (f) rmSync(f); };
  document.addEventListener('click', function (e) {
    var b = e.target.closest && e.target.closest('[data-remove-dialog]');
    if (!b) return;
    e.preventDefault();
    var el = rmModal(); $('#remove-body', el).textContent = 'Reading what holds it…';
    bootstrap.Modal.getOrCreateInstance(el).show();
    fetch(b.getAttribute('data-remove-dialog'), { credentials: 'same-origin' }).then(function (r) { return r.text(); }).then(rmShow);
  });
  document.addEventListener('change', function (e) { var f = e.target.closest && e.target.closest('#remove-form'); if (f) rmSync(f); });
  document.addEventListener('submit', function (e) {
    var f = e.target.closest && e.target.closest('form[data-remove-form]');
    if (!f) return;
    e.preventDefault();
    fetch(f.action, { method: 'POST', credentials: 'same-origin', body: new URLSearchParams(new FormData(f)) }).then(function (r) {
      if (r.redirected) { location.href = r.url; return; }
      return r.text().then(rmShow);
    });
  });
  // a form with data-confirm asks first (Remove on the Credentials page): the sentence is the form's own, the server still holds every rule
  document.addEventListener('submit', function (e) {
    var f = e.target.closest && e.target.closest('form[data-confirm]');
    if (f && !window.confirm(f.getAttribute('data-confirm'))) e.preventDefault();
  }, true);
  // Chat sessions: Escape leaves a rename; the delete question closes the phone's session panel, and gives the focus back to the row it was asked from
  document.addEventListener('keydown', function (e) {
    var f = e.key === 'Escape' && e.target.closest && e.target.closest('.cs-ren');
    if (f) { e.preventDefault(); e.stopPropagation(); $('[data-cancel]', f).click(); }
  }, true);
  var asked = null;
  document.addEventListener('show.bs.modal', function (e) {
    if (e.target.id !== 'session-modal') return;
    var row = e.relatedTarget && e.relatedTarget.closest('.cs-row'), side = $('#chat-side');
    asked = row && $('.cs-m', row);
    var oc = side && bootstrap.Offcanvas.getInstance(side); if (oc) oc.hide();
    $('#session-modal-content').innerHTML = '';
  });
  document.addEventListener('hidden.bs.modal', function (e) { if (e.target.id !== 'session-modal' || !asked) return; asked.focus(); if (document.activeElement !== asked && $('#sessions-open')) $('#sessions-open').focus(); });
  document.addEventListener('keydown', function (e) {
    var t = e.target, typing = t.matches && t.matches('input,textarea,select,[contenteditable]');
    if (e.key === 'Escape') { closeOv(); return; }
    if (!typing && !$('#ov') && !e.ctrlKey && !e.metaKey && !e.altKey && e.key.toLowerCase() === 'c') { var n = $('#nav-new'); if (n) { e.preventDefault(); n.click(); } return; }
    // on a touch screen there is no Shift+Enter: Enter in a chat field is a new line there, and Send sends
    var newline = t.matches && t.matches('textarea[data-enter]') && window.matchMedia('(pointer: coarse)').matches;
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && !newline && t.matches && t.matches('textarea#comp-text, textarea[data-enter]')) {
      var files = $('input[type=file]', t.form);
      if (t.value.trim() || (files && files.files.length)) { e.preventDefault(); t.form.requestSubmit(); }
    }
    if (e.key === 'Enter' && t.matches && t.matches('.cd') ) { var g = t.getAttribute('data-go'); if (g) location.href = g; }
  });
  document.addEventListener('change', function (e) {
    var t = e.target;
    if (t.matches && (t.matches('select[data-autosubmit]') || t.matches('input[data-autosubmit-attach]'))) t.form.requestSubmit();
    if (t.matches && t.matches('input[data-pick]')) showPicked(t);
  });

  // ---- tags in the New card dialog: a chip per name, each posted as a "tag" field. Text left in the field is posted too, so nothing typed is lost. ----
  function addTag(inp) {
    inp.value.split(',').forEach(function (n) {
      n = n.trim().replace(/\s+/g, ' ');
      if (!n || $$('input[type=hidden][name=tag]', inp.parentNode).some(function (h) { return h.value.toLowerCase() === n.toLowerCase(); })) return;
      var chip = document.createElement('span'); chip.className = 'ctag'; chip.textContent = n;
      var h = document.createElement('input'); h.type = 'hidden'; h.name = 'tag'; h.value = n;
      var x = document.createElement('button'); x.type = 'button'; x.className = 'untag'; x.setAttribute('data-a', 'untag'); x.setAttribute('aria-label', 'Remove the tag ' + n); x.textContent = '×';
      chip.appendChild(h); chip.appendChild(x); inp.parentNode.insertBefore(chip, inp);
    });
    inp.value = '';
  }
  document.addEventListener('keydown', function (e) {
    if (e.target.id !== 'f-tags' || e.isComposing || (e.key !== 'Enter' && e.key !== ',') || (e.key === 'Enter' && !e.target.value.trim())) return;
    e.preventDefault(); addTag(e.target);
  });
  document.addEventListener('input', function (e) { // a name picked from the list arrives whole, not key by key
    if (e.target.id === 'f-tags' && (!e.inputType || e.inputType === 'insertReplacementText')) addTag(e.target);
  });
  document.addEventListener('change', function (e) { var t = $('#f-tags'); if (t && e.target.id === 'f-project') t.setAttribute('list', 'tags-' + e.target.value); });

  // ---- Done column: open or closed is the page's own state (a rail or the full column; the server sends both) ----
  function setDone(open) {
    document.body.classList.toggle('done-open', open);
    try { localStorage.setItem('ao.done', open ? '1' : '0'); } catch (x) { /* private window: the state lasts until the page closes */ }
  }
  try { if (localStorage.getItem('ao.done') === '1') document.body.classList.add('done-open'); } catch (x) { /* ignore */ }

  // ---- attachments: Cmd+V pastes a screenshot, a drop adds files. New card: they join the dialog's file list. Card page: they attach at once. ----
  function fileList(files) { return Array.prototype.slice.call(files || []); }
  function named(f, i) {
    if (f.name && f.name !== 'image.png') return f;
    var ext = (f.type.split('/')[1] || 'png').replace('jpeg', 'jpg');
    var n = 'screenshot-' + new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19) + (i ? '-' + i : '') + '.' + ext;
    try { return new File([f], n, { type: f.type }); } catch (x) { return f; }
  }
  // the chat's file input takes pictures only (its accept says so); the server holds the rule by the bytes, this keeps a pasted or dropped file of another kind out of the way
  function pickable(input, files) {
    return input.accept.indexOf('image/') === 0 ? files.filter(function (f) { return f.type.indexOf('image/') === 0; }) : files;
  }
  function addToInput(input, files) {
    var dt = new DataTransfer();
    fileList(input.files).concat(files).forEach(function (f) { dt.items.add(f); });
    input.files = dt.files;
    if (input.id === 'f-file' || input.hasAttribute('data-pick')) showPicked(input);
    else if (input.form) input.form.requestSubmit();
  }
  // the chat composer holds what is picked until Send: a thumbnail each, with a button that takes it out again
  function showThumbs(input, box) {
    fileList(input.files).forEach(function (f) {
      var t = document.createElement('span'); t.className = 'pk-t';
      var img = document.createElement('img'), rd = new FileReader(); img.alt = f.name; // a data: address: the CSP allows no blob: image
      rd.onload = function () { img.src = rd.result; }; rd.readAsDataURL(f);
      var x = document.createElement('button'); x.type = 'button'; x.textContent = '\u00d7'; x.setAttribute('aria-label', 'Remove ' + f.name);
      x.addEventListener('click', function () {
        var dt = new DataTransfer();
        fileList(input.files).forEach(function (g) { if (g !== f) dt.items.add(g); });
        input.files = dt.files; showPicked(input);
      });
      t.appendChild(img); t.appendChild(x); box.appendChild(t);
    });
  }
  function showPicked(input) {
    var box = $(input.getAttribute('data-pick') || '#picked'); if (!box) return;
    box.textContent = '';
    if (input.hasAttribute('data-pick')) return showThumbs(input, box);
    fileList(input.files).forEach(function (f) {
      var row = document.createElement('div'); row.className = 'pk xs';
      row.textContent = f.name + ' (' + Math.max(1, Math.round(f.size / 1024)) + ' KB)';
      box.appendChild(row);
    });
  }
  // ---- chat composer: what was typed or picked stays until it is sent, and a request that failed says why beside the field ----
  // The thread's own requests carry hx-status:4xx / 5xx = swap:none, so a refused one leaves the page as it is.
  var keeps = function (el) { return el && el.hasAttribute && el.hasAttribute('hx-status:4xx') && el.closest('.thread'); };
  function chatError(el, status, said) {
    var form = $('form.comp', keeps(el)); if (!form) return;
    var from = el.classList.contains('msgl') ? 'poll' : 'act', line = $('.chat-err', form);
    if (status && status < 400) { if (line && (from === 'act' || line.getAttribute('data-from') === 'poll')) line.remove(); return; }
    if (line && from === 'poll' && line.getAttribute('data-from') === 'act') return;
    var text = status === 401 ? 'You are signed out. Your text is still here. Sign in, then send again. '
      : !status || status === 502 || status === 503 || status === 504 ? 'The server did not answer. Your text is still here. Try again in a moment.'
      : said && said.length < 300 && said.charAt(0) !== '<' ? said.trim() : 'The request failed (error ' + status + '). Your text is still here.';
    if (!line) { line = document.createElement('div'); line.className = 'sm tiny-bad chat-err'; line.setAttribute('role', 'alert'); form.insertBefore(line, $('textarea', form)); }
    line.setAttribute('data-from', from);
    if (line.getAttribute('data-said') === text) return; // the same words are not announced again at every poll
    line.setAttribute('data-said', text);
    line.textContent = text;
    if (status === 401) { var a = document.createElement('a'); a.href = '/login'; a.target = '_blank'; a.rel = 'noopener'; a.textContent = 'Sign in'; line.appendChild(a); }
  }
  document.addEventListener('htmx:before:request', function (e) {
    var ctx = e.detail.ctx, el = ctx.sourceElement, form = keeps(el) && $('form.comp', keeps(el));
    if (form) ctx.aoSent = { text: $('textarea', form).value, files: fileList($('input[type=file]', form).files) };
  });
  document.addEventListener('htmx:after:request', function (e) {
    var ctx = e.detail.ctx;
    if (keeps(ctx.sourceElement)) chatError(ctx.sourceElement, ctx.response.status, ctx.text);
  });
  document.addEventListener('htmx:error', function (e) {
    var ctx = e.detail.ctx;
    if (ctx && !ctx.response && keeps(ctx.sourceElement)) chatError(ctx.sourceElement, 0);
  });
  // a note or proposal the reader folded away stays folded when the thread is drawn again
  var folded = [];
  document.addEventListener('htmx:before:swap', function (e) {
    var t = e.detail.ctx.target, shut = t && t.querySelectorAll ? t.querySelectorAll('.chat-proposal > details:not([open])') : [];
    folded = [].map.call(shut, function (d) { return d.parentNode.id; });
  });
  document.addEventListener('htmx:after:swap', function () {
    folded.forEach(function (id) { var d = document.querySelector('#' + CSS.escape(id) + ' > details'); if (d) d.open = false; });
  });
  // a new thread brings an empty composer: what was in the old one and was not sent goes into it
  var carried = null;
  document.addEventListener('htmx:before:swap', function (e) {
    var ctx = e.detail.ctx, old = ctx.target && ctx.target.classList && ctx.target.classList.contains('thread') && $('form.comp', ctx.target);
    if (old && ctx.swap !== 'none') carried = { id: ctx.target.id, text: $('textarea', old).value, files: fileList($('input[type=file]', old).files), sent: ctx.aoSent };
  });
  document.addEventListener('htmx:after:process', function (e) {
    var c = carried, thread = c && document.getElementById(c.id);
    if (!thread || !thread.contains(e.target) && !e.target.contains(thread)) return;
    carried = null;
    var form = $('form.comp', thread), field = $('textarea', form), input = $('input[type=file]', form), files = c.files, text = c.text;
    if (form.hasAttribute('data-sent') && c.sent) {
      var id = function (f) { return [f.name, f.size, f.lastModified].join('/'); }, gone = c.sent.files.map(id);
      files = files.filter(function (f) { return gone.indexOf(id(f)) < 0; });
      if (text.trim() === c.sent.text.trim()) text = '';
    }
    if (text) field.value = text;
    if (files.length) { input.value = ''; addToInput(input, files); }
    if (field.value) { field.setSelectionRange(field.value.length, field.value.length); field.dispatchEvent(new Event('input', { bubbles: true })); }
  });
  // the form under the pointer or with the focus takes the files: the pane's own, else the page's, else the open pane's
  function attachTarget(at) {
    var pane = $('#pane.show'), mine = pane && $('#pane-attach-file');
    if (mine && at && pane.contains(at)) return mine;
    return $('#dlgf #f-file') || $('#attach-file') || mine;
  }
  document.addEventListener('paste', function (e) {
    var files = fileList(e.clipboardData && e.clipboardData.files).filter(function (f) { return f.size > 0; });
    var input = attachTarget(e.target);
    if (input) files = pickable(input, files);
    if (!files.length || !input) return; // text pastes are left alone
    e.preventDefault();
    addToInput(input, files.map(named));
  });
  ['dragenter', 'dragover'].forEach(function (t) {
    document.addEventListener(t, function (e) {
      if (!attachTarget(e.target) || !e.dataTransfer || Array.prototype.indexOf.call(e.dataTransfer.types || [], 'Files') < 0) return;
      e.preventDefault(); document.body.classList.add('dropping');
    });
  });
  ['dragleave', 'drop'].forEach(function (t) {
    document.addEventListener(t, function (e) { if (t === 'drop' || !e.relatedTarget) document.body.classList.remove('dropping'); });
  });
  document.addEventListener('drop', function (e) {
    var input = attachTarget(e.target);
    if (!input || !e.dataTransfer || !e.dataTransfer.files.length) return;
    e.preventDefault();
    addToInput(input, pickable(input, fileList(e.dataTransfer.files)));
  });
  // the new card form: a missing title is answered on the spot, so pasted files are not lost to a round trip
  document.addEventListener('submit', function (e) {
    var f = e.target;
    if (!f || f.id !== 'dlgf' || !f.querySelector('#f-title')) return;
    if (!f.querySelector('#f-title').value.trim()) {
      e.preventDefault(); e.stopImmediatePropagation();
      var m = $('#dlg-err');
      if (!m) { m = document.createElement('div'); m.id = 'dlg-err'; m.className = 'sm tiny-bad'; m.setAttribute('role', 'alert'); $('.dlg-b', f).appendChild(m); }
      m.textContent = 'Add a title first.';
      f.querySelector('#f-title').focus();
    }
  }, true);
  document.addEventListener('change', function (e) { if (e.target && e.target.id === 'f-file') showPicked(e.target); });
  // the add-card dialog asks for the criterion up front; a card kept for later may wait for it
  document.addEventListener('change', function (e) { var c = e.target && e.target.id === 'f-list' && $('#f-criteria'); if (c) c.required = e.target.value !== 'later'; });

  // ---- lists (web/core/templates/table.html): a click on a sortable header sorts, a header dragged sideways moves its column. Each viewer's column order and last sort are kept
  // in this browser per list key; without storage the page is the server's order. The server's rows stay the truth: a redraw (an SSE update) is sorted again here, never refetched.
  function tget(k) { try { return JSON.parse(localStorage.getItem('ao.table.' + k)) || {}; } catch (x) { return {}; } }
  function tput(k, v) { try { localStorage.setItem('ao.table.' + k, JSON.stringify(v)); } catch (x) { /* private window: lasts until the page closes */ } }
  function tcols(t) { return $$('thead th', t).map(function (th) { return th.getAttribute('data-col'); }); }
  function arrange(t, order) { // saved keys first in their order; a column the saved order does not know keeps its own place
    var cur = tcols(t), want = order.filter(function (k) { return cur.indexOf(k) >= 0; });
    cur.forEach(function (k, i) { if (want.indexOf(k) < 0) want.splice(Math.min(i, want.length), 0, k); });
    $$('tr', t).forEach(function (tr) {
      if (tr.cells.length !== cur.length) return; // the "none yet" row spans every column
      var by = {}; Array.prototype.forEach.call(tr.cells, function (c) { by[c.getAttribute('data-col')] = c; });
      want.forEach(function (k) { tr.appendChild(by[k]); });
    });
  }
  function tsort(t, key, dir) {
    var th = $('th[data-sort][data-col="' + key + '"]', t), tb = t.tBodies[0]; if (!th || !tb) return;
    var val = function (r) { var c = $('td[data-col="' + key + '"]', r); return c ? (c.getAttribute('data-v') || c.textContent.trim()) : ''; };
    $$('tr:not(.e)', tb).sort(function (a, b) { var d = val(a).localeCompare(val(b), undefined, { numeric: true, sensitivity: 'base' }); return dir === 'desc' ? -d : d; })
      .forEach(function (r) { tb.appendChild(r); });
    $$('th[data-sort]', t).forEach(function (h) { h.setAttribute('aria-sort', h === th ? (dir === 'desc' ? 'descending' : 'ascending') : 'none'); });
  }
  function initTables() {
    $$('table[data-table]').forEach(function (t) {
      if (t._t) return; t._t = 1;
      var k = t.getAttribute('data-table'), s = tget(k);
      if (s.order) arrange(t, s.order);
      if (s.sort) tsort(t, s.sort.key, s.sort.dir);
      var pick = function (e) {
        var th = e.target.closest('th[data-sort]'); if (!th || (e.type === 'keydown' && e.key !== 'Enter' && e.key !== ' ')) return;
        e.preventDefault();
        var key = th.getAttribute('data-col'), dir = th.getAttribute('aria-sort') === 'ascending' ? 'desc' : 'asc', v = tget(k);
        tsort(t, key, dir); v.sort = { key: key, dir: dir }; tput(k, v);
      };
      t.tHead.addEventListener('click', pick); t.tHead.addEventListener('keydown', pick);
      if (typeof Sortable !== 'undefined') Sortable.create(t.tHead.rows[0], { draggable: 'th', animation: 100, direction: 'horizontal',
        onEnd: function (ev) { if (ev.oldIndex === ev.newIndex) return; var o = tcols(t), v = tget(k); arrange(t, o); v.order = o; tput(k, v); } });
    });
  }

  // ---- board ----
  function initBoard() {
    if (typeof Sortable === 'undefined') return;
    $$('.zone').forEach(function (el) {
      if (el._s) return;
      el._s = Sortable.create(el, {
        group: 'b', animation: 100, delay: 150, delayOnTouchOnly: true, touchStartThreshold: 4, draggable: '.cd', filter: '.empty', preventOnFilter: false,
        // the board is not refreshed from the first touch of a card to the end of the gesture, including the hold before a touch drag starts (delay): a refresh in that gap replaced the zones under the finger and left a second copy of the card on the board (M1.3, 13 Nov: a run started in the card's step)
        onChoose: function () { dragging = true; }, onUnchoose: function () { dragging = false; },
        onStart: function () { dragging = true; document.body.classList.add('dragging'); },
        onEnd: function (ev) {
          dragging = false; document.body.classList.remove('dragging');
          if (ev.from === ev.to) return;
          suppress = true; setTimeout(function () { suppress = false; }, 80);
          var area = $('#board-area'); if (!area) return;
          var slug = area.getAttribute('data-project');
          var to = ev.to.getAttribute('data-stage'), from = ev.from.getAttribute('data-stage'), list = ev.to.getAttribute('data-list') || '';
          var vals = { card: ev.item.getAttribute('data-card'), to: to, list: list, scope: (new URLSearchParams(location.search)).get('scope') || 'all', tag: (new URLSearchParams(location.search)).get('tag') || '', cmd: uuid() };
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
      c.hidden = rem <= 4 || !hidden;
      // Write only on change: this runs from the MutationObserver below, and rewriting the text is itself a mutation, so an unconditional write loops forever and freezes the page.
      var tx = $('.tx', c), label = hidden + ' more column' + (hidden === 1 ? '' : 's');
      if (tx.textContent !== label) tx.textContent = label;
    };
    up(); if (!b._cue) { b._cue = 1; b.addEventListener('scroll', up); window.addEventListener('resize', up); }
  }
  // The observer's only job: set Sortable up on zones that have none yet (the server replaces the board by a refresh or an answer).
  // It must never react to its own work: the scroll cue's text is rewritten by cue(), and a text rewrite is a mutation (the freeze of 3c1efb5~1).
  // So it looks only at nodes that were ADDED, ignores everything inside the cue, and does nothing unless a zone is uninitialised.
  // The live board replaces the tag row: an open "more" list stays open.
  var moreOpen = false;
  document.addEventListener('toggle', function (e) { if (e.target.matches && e.target.matches('.tagmore') && e.target.isConnected) moreOpen = e.target.open; }, true);
  document.addEventListener('click', function (e) { if (e.target.closest && e.target.closest('.tagmore a')) moreOpen = false; }, true);
  // The board's tag row is one line: the chips it has no room for, last first, are shown behind "more" instead. The chosen one stays.
  function fitTags() {
    var nav = $('#tagrow'), more = nav && $('.tagmore', nav); if (!more) return;
    var chips = $$(':scope > a.ctag', nav), copies = $$('.tags > a.ctag', more), n = copies.length - chips.length;
    var put = function (i, inRow) { chips[i].classList.toggle('d-none', !inRow); copies[i].classList.toggle('d-none', inRow); };
    chips.forEach(function (c, i) { put(i, true); });
    var oneLine = function () { var h = $('summary', more).offsetHeight; return nav.offsetHeight < 2 * h; };
    more.classList.toggle('d-none', !n);
    for (var i = chips.length - 1; i >= 0 && !oneLine(); i--) {
      if (chips[i].classList.contains('on')) continue;
      put(i, false); more.classList.remove('d-none'); $('.tagn', more).textContent = ++n;
    }
    $('.tagn', more).textContent = n;
  }
  window.addEventListener('resize', fitTags);
  var mo = new MutationObserver(function (muts) {
    if (muts.some(function (m) { return Array.prototype.some.call(m.addedNodes, function (x) { return x.nodeType === 1 && (x.id === 'tagrow' || x.querySelector('#tagrow')); }); })) fitTags();
    var more = moreOpen && $('.tagmore'); if (more && !more.open) more.open = true;
    var added = muts.some(function (m) { return m.addedNodes.length && !(m.target.closest && m.target.closest('#scroll-cue')); });
    if (added && $$('.zone').some(function (el) { return !el._s; })) initBoard();
    if (added && $$('table[data-table]').some(function (t) { return !t._t; })) initTables();
  });
  function start() {
    var v = $('#view'); if (v) mo.observe(v, { childList: true, subtree: true });
    initBoard(); initTables(); fitTags(); if (document.fonts) document.fonts.ready.then(fitTags);
    if (window.bootstrap) $$('[data-bs-toggle="popover"]').forEach(function (el) { bootstrap.Popover.getOrCreateInstance(el); }); // the help popovers of the pages
    var a = $('#card-scroll'); if (a) a.scrollTop = 0;
  }
  document.body.addEventListener('htmx:sse:before:message', function (e) { if (dragging && e.preventDefault) e.preventDefault(); });
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start); else start();
})();
