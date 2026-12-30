// The workflow designer's canvas (web/screens/workflows): plain SVG and DOM, no library, no inline handler
// (CSP script-src 'self').
// The graph is the server's JSON as it came (pkg/graph): the canvas edits fields in place and never rebuilds a node or
// an edge, so what it does not know (route, check, decision...) goes back as it was. The server holds every rule:
// Validate asks POST validate, Save asks POST save with the version the page was drawn on; the findings come back
// placed on their nodes.
// Transform math, edge routing and wire drag are the mockup's (factory-app-mockups/index.html, workflow designer);
// pinch zoom, touch wiring, undo and redo are added.
(function () {
  var root = document.getElementById('wf');
  if (!root) return;
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var readJSON = function (id) {
    var el = document.getElementById(id);
    return el ? JSON.parse(el.textContent) : null;
  };
  var G = readJSON('wf-graph'), M = readJSON('wf-meta') || {};
  var slug = root.getAttribute('data-slug'), canEdit = root.getAttribute('data-can-edit') === '1';
  var base = +root.getAttribute('data-base') || 0; // the version id this page was drawn on: a save names it
  var NW = 160, NH = 56;
  var NT = {
    trigger: { l: 'Trigger', i: 'trigger' }, stage: { l: 'Stage', i: 'stage' },
    agent: { l: 'Agent step', i: 'bot' }, gate: { l: 'Gate', i: 'shield' },
    condition: { l: 'Condition', i: 'branch' }, connector: { l: 'Connector', i: 'plug' },
    consult: { l: 'Consult policy', i: 'consult' }, notify: { l: 'Notify', i: 'bell' },
    checks: { l: 'Checks', i: 'check' }
  };
  var ICON = M.icons || {};
  var S = {
    sel: null, selE: null, pan: { x: 0, y: 0 }, zoom: 1, findings: M.findings || [],
    dirty: false, undo: [], redo: []
  };
  var cv = $('#cv'), layer = $('#layer'), insp = $('#inspector');

  // ---- small DOM builder: text goes in as text, never as HTML
  function h(tag, attrs, kids) {
    var svg = /^(svg|path|text|g|rect)$/.test(tag);
    var el = svg ? document.createElementNS('http://www.w3.org/2000/svg', tag) : document.createElement(tag);
    for (var k in attrs || {}) {
      var v = attrs[k];
      if (v !== null && v !== undefined && v !== false) el.setAttribute(k, v === true ? '' : v);
    }
    (kids || []).forEach(function (c) {
      if (c !== null && c !== undefined) el.appendChild(typeof c === 'string' ? document.createTextNode(c) : c);
    });
    return el;
  }
  function icon(name) { // icon paths are the server's own constants
    var s = h('svg', { 'class': 'i', viewBox: '0 0 24 24', 'aria-hidden': 'true' });
    s.innerHTML = ICON[name] || '';
    return s;
  }

  // ---- model helpers
  var node = function (id) {
    for (var i = 0; i < G.nodes.length; i++) if (G.nodes[i].id === id) return G.nodes[i];
    return null;
  };
  var hasNext = function (t) { return t !== 'consult' && t !== 'notify' && t !== 'condition'; };
  var hasIn = function (t) { return t !== 'trigger' && t !== 'consult' && t !== 'notify'; };
  function outPorts(n) { // [kind, x offset, y offset] of each port a wire starts from
    var p = [];
    if (n.type === 'condition') {
      var v = n.cfg.values || [];
      v.forEach(function (k, i) { p.push([k, NW, Math.round(NH * (i + 1) / (v.length + 1))]); });
    } else if (hasNext(n.type) && !(n.type === 'stage' && n.cfg.kind === 'done')) {
      p.push(['next', NW, NH / 2]);
    }
    if (n.type === 'gate') p.push(['back', NW / 2, NH]);
    if (n.type === 'consult' || n.type === 'notify') p.push(['policy', NW / 2, NH]);
    if (n.type === 'checks') p.push(['back', NW / 4, NH], ['policy', NW / 2, NH]); // policy ties one check
    return p;
  }
  function portXY(n, kind) {
    var p = outPorts(n);
    for (var i = 0; i < p.length; i++) if (p[i][0] === kind) return { x: n.x + p[i][1], y: n.y + p[i][2] };
    return { x: n.x + NW, y: n.y + NH / 2 };
  }
  function snapshot() { return JSON.stringify(G); }
  function change(fn) { // every edit: one undo step, then redraw
    S.undo.push(snapshot());
    if (S.undo.length > 200) S.undo.shift();
    S.redo = [];
    fn();
    S.dirty = true; S.findings = [];
    draw();
  }
  function restore(from, to) {
    if (!from.length) return;
    to.push(snapshot());
    G = JSON.parse(from.pop());
    S.dirty = true; S.findings = [];
    if (S.sel && !node(S.sel)) S.sel = null;
    if (S.selE !== null && !G.edges[S.selE]) S.selE = null;
    draw();
  }

  // ---- edge routing (the mockup's edgeD and ptOf, on real edge kinds)
  function route(e) {
    var a = node(e.from), b = node(e.to);
    if (!a) return null;
    var p1 = portXY(a, e.kind);
    if (!b) return { stub: true, x1: p1.x, y1: p1.y, x2: p1.x + 56, y2: p1.y + (e.kind === 'next' ? 0 : 28) };
    if (e.kind === 'policy') { // attaches up or down, whichever side faces
      var down = b.y > a.y;
      return { pol: true, x1: a.x + NW / 2, y1: a.y + (down ? NH : 0), x2: b.x + NW / 2, y2: b.y + (down ? 0 : NH) };
    }
    if (e.kind === 'back' || e.loop) {
      if (Math.abs(a.y - b.y) < 30) return { arc: true, x1: p1.x, y1: p1.y, x2: b.x + NW / 2, y2: b.y + NH };
      return { up: true, x1: p1.x, y1: p1.y, x2: b.x, y2: b.y + NH / 2 };
    }
    return { x1: p1.x, y1: p1.y, x2: b.x, y2: b.y + NH / 2 };
  }
  function curve(x1, y1, cx1, cy1, cx2, cy2, x2, y2) {
    return 'M' + x1 + ' ' + y1 + ' C' + cx1 + ' ' + cy1 + ', ' + cx2 + ' ' + cy2 + ', ' + x2 + ' ' + y2;
  }
  function edgeD(p) {
    if (p.stub) return curve(p.x1, p.y1, p.x1 + 30, p.y1, p.x2 - 10, p.y2, p.x2, p.y2);
    if (p.pol) {
      var d = Math.max(12, Math.abs(p.y1 - p.y2) / 2), s = p.y2 < p.y1 ? -1 : 1;
      return curve(p.x1, p.y1, p.x1, p.y1 + s * d, p.x2, p.y2 - s * d, p.x2, p.y2);
    }
    if (p.arc) return curve(p.x1, p.y1, p.x1, p.y1 + 40, p.x2, p.y2 + 40, p.x2, p.y2);
    if (p.up) return curve(p.x1, p.y1, p.x1 + 20, p.y1 + 70, p.x2 - 60, p.y2 + 10, p.x2, p.y2);
    if (p.x2 >= p.x1 + 24) {
      var dx = Math.max(24, (p.x2 - p.x1) / 2);
      return curve(p.x1, p.y1, p.x1 + dx, p.y1, p.x2 - dx, p.y2, p.x2, p.y2);
    }
    var m = p.y2 > p.y1 ? p.y2 - 56 : (p.y1 + p.y2) / 2, o = 22;
    return curve(p.x1, p.y1, p.x1 + o, p.y1, p.x1 + o, m, p.x1, m) + ' L' + p.x2 + ' ' + m +
      ' C' + (p.x2 - o) + ' ' + m + ', ' + (p.x2 - o) + ' ' + p.y2 + ', ' + p.x2 + ' ' + p.y2;
  }
  function edgeLabel(e) {
    var kind = e.kind !== 'next' ? e.kind + ': ' : '';
    if (e.to === '@blocked') return kind + 'to Blocked' + (e.decision ? ' (' + e.decision + ')' : '');
    if (e.to === '@backlog') return kind + 'to Backlog';
    if (e.kind === 'back') return 'send back';
    return e.loop ? e.kind + ' (loop)' : ''; // a condition's plain value is written on its port
  }

  // ---- drawing
  function sub(n) {
    var c = n.cfg || {};
    switch (n.type) {
      case 'trigger': return c.kind || '';
      case 'stage':
        if (c.kind === 'done') return 'End' + (c.wip ? ', WIP' : '');
        return (c.owners && c.owners.length ? 'Owners: ' + c.owners.join(', ') : 'No owner') + (c.wip ? ', WIP' : '');
      case 'agent': return (c.agent || '?') + ', ' + (c.mode || '?');
      case 'gate':
        if (c.gate === 'owner') return 'Owner approves';
        return c.gate === 'agent' ? (c.approver || '?') + ' passes' : 'No gate';
      case 'condition': return (c.on || '?') + ': ' + (c.values || []).join(' / ');
      case 'connector': return c.action || '';
      case 'consult': return 'may ask ' + (c.to || '?');
      case 'checks':
        var k = G.edges.filter(function (e) { return e.from === n.id && e.kind === 'policy'; }).length;
        return k + (k === 1 ? ' check' : ' checks at once');
      case 'notify': return c.channel || '';
    }
    return '';
  }
  function findingsOf(id) { return S.findings.filter(function (f) { return f.node === id; }); }
  function typeOf(n) { return NT[n.type] || { l: n.type }; }
  function drawNode(n) {
    var bad = findingsOf(n.id), name = (n.cfg && n.cfg.name) || n.id;
    var cls = 'nd' + (n.type === 'gate' || n.type === 'checks' ? ' gate' : '') + (n.type === 'consult' || n.type === 'notify' ? ' cons2' : '') +
      (S.sel === n.id ? ' on' : '') + (bad.length ? ' bad' : '');
    var el = h('div', {
      'class': cls, 'data-nid': n.id, style: 'left:' + n.x + 'px;top:' + n.y + 'px', tabindex: '0',
      title: bad.map(function (f) { return f.text; }).join('\n') || null,
      'aria-label': typeOf(n).l + ' ' + name
    }, [
      h('span', { 'class': 'ni2' }, [icon(typeOf(n).i)]),
      h('div', { style: 'min-width:0;flex:1' }, [h('div', { 'class': 't1' }, [name]), h('div', { 'class': 't2' }, [sub(n)])])
    ]);
    if (bad.length) el.appendChild(h('span', { 'class': 'workflows-nbad', 'aria-hidden': 'true' }, [String(bad.length)]));
    if (hasIn(n.type)) el.appendChild(h('span', { 'class': 'pt in', 'data-port': 'in', 'data-n': n.id }));
    outPorts(n).forEach(function (p) {
      var pc = p[0] === 'back' || p[0] === 'policy' ? 'pt workflows-pb' : 'pt';
      el.appendChild(h('span', {
        'class': pc, 'data-port': 'out', 'data-kind': p[0], 'data-n': n.id, title: p[0],
        style: 'left:' + (p[1] - 6) + 'px;top:' + (p[2] - 6) + 'px'
      }));
      if (n.type === 'condition') el.appendChild(h('span', { 'class': 'pl', style: 'top:' + (p[2] - 5) + 'px' }, [p[0]]));
    });
    return el;
  }
  function draw() {
    layer.textContent = '';
    var svg = h('svg', { 'class': 'edges', id: 'edges' });
    G.edges.forEach(function (e, i) {
      var p = route(e);
      if (!p) return;
      var d = edgeD(p), k = e.kind;
      var cls = 'edge' + (k === 'policy' ? ' pol' : '') + (k === 'back' || e.loop ? ' workflows-counted' : '') +
        (S.selE === i ? ' sel' : '');
      svg.appendChild(h('path', { 'class': cls, 'data-e': i, d: d }));
      svg.appendChild(h('path', { 'class': 'ehit', 'data-eh': i, d: d }));
      var l = edgeLabel(e);
      if (l) svg.appendChild(h('text', { 'class': 'elbl', 'data-l': i, 'text-anchor': 'middle' }, [l]));
    });
    svg.appendChild(h('path', { id: 'temp-edge', 'class': 'edge sel', d: '' }));
    layer.appendChild(svg);
    G.nodes.forEach(function (n) { layer.appendChild(drawNode(n)); });
    placeLabels(); applyTx(); drawInspector(); drawFindings(); paintButtons();
  }
  function placeLabels() {
    Array.prototype.forEach.call(layer.querySelectorAll('.elbl'), function (t) {
      var a = layer.querySelector('.edge[data-e="' + t.getAttribute('data-l') + '"]');
      if (!a) return;
      var q = a.getPointAtLength(a.getTotalLength() / 2);
      t.setAttribute('x', q.x); t.setAttribute('y', q.y - 3);
    });
  }
  function updateEdges() {
    G.edges.forEach(function (e, i) {
      var p = route(e);
      if (!p) return;
      var d = edgeD(p);
      var a = layer.querySelector('.edge[data-e="' + i + '"]'), b = layer.querySelector('.ehit[data-eh="' + i + '"]');
      if (a) a.setAttribute('d', d);
      if (b) b.setAttribute('d', d);
    });
    placeLabels();
  }
  function applyTx() {
    layer.style.transform = 'translate(' + S.pan.x + 'px,' + S.pan.y + 'px) scale(' + S.zoom + ')';
  }
  function fit() {
    var r = cv.getBoundingClientRect();
    if (!G.nodes.length || !r.width) return;
    var xs = G.nodes.map(function (n) { return n.x; }), ys = G.nodes.map(function (n) { return n.y; });
    var minx = Math.min.apply(null, xs), miny = Math.min.apply(null, ys);
    var maxx = Math.max.apply(null, xs) + NW + 60, maxy = Math.max.apply(null, ys) + NH + 40;
    S.zoom = Math.max(0.35, Math.min(1.1, (r.width - 48) / (maxx - minx), (r.height - 64) / (maxy - miny)));
    S.pan = {
      x: (r.width - (maxx - minx) * S.zoom) / 2 - minx * S.zoom,
      y: (r.height - (maxy - miny) * S.zoom) / 2 - miny * S.zoom
    };
    applyTx();
  }
  function zoomAt(k, cx, cy) { // keeps the canvas point under (cx, cy) in place
    var r = cv.getBoundingClientRect();
    if (cx === undefined) { cx = r.width / 2; cy = r.height / 2; }
    var z = Math.min(1.6, Math.max(0.35, S.zoom * k)), px = (cx - S.pan.x) / S.zoom, py = (cy - S.pan.y) / S.zoom;
    S.zoom = z; S.pan.x = cx - px * z; S.pan.y = cy - py * z;
    applyTx();
  }
  function drawFindings() {
    var box = $('#vres');
    if (!box) return;
    box.textContent = '';
    box.hidden = !S.vshow;
    if (!S.vshow) return;
    if (S.vhead) box.appendChild(h('div', { 'class': 'vr2 b' }, [S.vhead]));
    var list = S.findings.length ? S.findings : [{ ok: true, text: S.vtext || 'Valid: every rule of the workflow holds.' }];
    list.forEach(function (f) {
      box.appendChild(h('button', { type: 'button', 'class': 'vr2 workflows-vrow', 'data-goto': f.node || null }, [
        h('span', { 'class': f.ok ? 'tiny-ok' : 'workflows-dot' }, [f.ok ? '✓' : '!']),
        h('span', { 'class': 'grow' }, [f.text])
      ]));
    });
    box.appendChild(h('div', { 'class': 'vr2', style: 'justify-content:flex-end;padding:4px' }, [
      h('button', { type: 'button', 'class': 'btn s g', 'data-w': 'closev' }, ['Close'])
    ]));
  }
  function paintButtons() {
    var s = $('#wf-save'), u = $('#wf-undo'), r = $('#wf-redo'), c = $('#wf-dirty');
    if (s) s.disabled = !S.dirty;
    if (u) u.disabled = !S.undo.length;
    if (r) r.disabled = !S.redo.length;
    if (c) c.hidden = !S.dirty;
  }

  // ---- inspector: canvas-inspector.js (loaded first) draws a node's or a connection's settings and edits them
  var drawInspector = window.aoInspector({
    graph: function () { return G; }, node: node, h: h, icon: icon, change: change, hasIn: hasIn,
    findingsOf: findingsOf, typeOf: typeOf, S: S, M: M, canEdit: canEdit, el: insp
  });

  // ---- actions
  var DEFAULTS = {
    trigger: function () { return { name: 'Card placed', kind: 'owner_places' }; },
    stage: function (i) { return { name: 'New stage', key: 'stage' + i, kind: 'work' }; },
    agent: function () { return { name: 'New step', mode: 'ro', retries: 1 }; },
    gate: function () {
      return { name: 'New gate', gate: 'owner', evidence: [{ kind: 'report', label: 'Report', required: true }] };
    },
    condition: function () { return { name: 'New condition', on: 'verdict', values: ['pass', 'fail'] }; },
    connector: function () { return { name: 'Publish', action: 'publish' }; },
    consult: function () { return { name: 'New consult' }; },
    notify: function () { return { name: 'Tell owner', channel: 'ntfy', when: 'gate_waits_or_failure' }; },
    checks: function () { return { name: 'Checks', evidence: [{ kind: 'report', label: 'Report', required: true }] }; }
  };
  function addNode(type, pos) {
    var max = 0;
    G.nodes.forEach(function (n) { var m = /^n(\d+)$/.exec(n.id); if (m) max = Math.max(max, +m[1]); });
    var id = 'n' + (max + 1);
    change(function () {
      G.nodes.push({ id: id, type: type, x: Math.round(pos.x), y: Math.round(pos.y), cfg: DEFAULTS[type](max + 1) });
      S.sel = id; S.selE = null;
    });
  }
  function canvasPt(x, y) {
    var r = cv.getBoundingClientRect();
    return { x: (x - r.left - S.pan.x) / S.zoom, y: (y - r.top - S.pan.y) / S.zoom };
  }
  function post(path, body) {
    return fetch('/workflows/' + encodeURIComponent(slug) + '/' + path, {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), credentials: 'same-origin'
    }).then(function (r) {
      return r.json().then(function (j) { j.status = r.status; return j; }, function () {
        return { status: r.status, error: 'The server did not answer with JSON (' + r.status + ').' };
      });
    });
  }
  function showAnswer(j, okText) {
    S.findings = j.findings || [];
    if (j.error && !S.findings.length) S.findings = [{ text: j.error }];
    S.vshow = true; S.vtext = okText; S.vhead = j.error && S.findings.length > 1 ? j.error : '';
    draw();
  }
  function validate() {
    post('validate', { graph: G }).then(function (j) {
      var ok = 'Valid: every rule holds' + (j.bound && j.bound.length ? ', and every project bound to it can run it.' : '.');
      showAnswer(j, j.findings && j.findings.length ? '' : ok);
    });
  }
  function save() {
    var note = $('#wf-note');
    post('save', { graph: G, base: base, note: note ? note.value : '' }).then(function (j) {
      if (j.status === 200 && j.version) {
        S.dirty = false;
        location.href = '/workflows/' + encodeURIComponent(slug) + '?saved=' + j.version;
        return;
      }
      showAnswer(j, '');
    });
  }
  var ACTIONS = {
    fit: fit,
    zin: function () { zoomAt(1.15); },
    zout: function () { zoomAt(0.87); },
    undo: function () { restore(S.undo, S.redo); },
    redo: function () { restore(S.redo, S.undo); },
    validate: validate,
    save: save,
    closev: function () { S.vshow = false; drawFindings(); },
    delnode: function (n) {
      if (n) change(function () {
        G.nodes = G.nodes.filter(function (x) { return x !== n; });
        G.edges = G.edges.filter(function (e) { return e.from !== n.id && e.to !== n.id; });
        S.sel = null;
      });
    },
    deledge: function () {
      if (S.selE !== null) change(function () { G.edges.splice(S.selE, 1); S.selE = null; });
    },
    evadd: function (n) {
      if (n) change(function () {
        if (!Array.isArray(n.cfg.evidence)) n.cfg.evidence = [];
        n.cfg.evidence.push({ kind: (M.evidenceKinds || ['report'])[0], label: '', required: true });
      });
    },
    evdel: function (n, b) {
      if (n) change(function () {
        n.cfg.evidence.splice(+b.getAttribute('data-i'), 1);
        if (!n.cfg.evidence.length) delete n.cfg.evidence;
      });
    }
  };
  document.addEventListener('click', function (ev) {
    var b = ev.target.closest('[data-w]'), g = ev.target.closest('[data-goto]');
    if (g && g.getAttribute('data-goto')) { S.sel = g.getAttribute('data-goto'); S.selE = null; draw(); return; }
    var f = b && ACTIONS[b.getAttribute('data-w')];
    if (f) f(node(S.sel), b);
  });
  document.addEventListener('keydown', function (ev) {
    var typing = ev.target.matches && ev.target.matches('input,textarea,select');
    if (typing || !canEdit) return;
    var mod = ev.ctrlKey || ev.metaKey, key = ev.key.toLowerCase();
    if (mod && key === 'z') {
      ev.preventDefault();
      if (ev.shiftKey) restore(S.redo, S.undo); else restore(S.undo, S.redo);
    } else if (mod && key === 'y') {
      ev.preventDefault();
      restore(S.redo, S.undo);
    } else if ((ev.key === 'Delete' || ev.key === 'Backspace') && (S.sel || S.selE !== null)) {
      ev.preventDefault();
      var d = document.querySelector('[data-w="' + (S.sel ? 'delnode' : 'deledge') + '"]');
      if (d) d.click();
    }
  });
  window.addEventListener('beforeunload', function (ev) { if (S.dirty) { ev.preventDefault(); ev.returnValue = ''; } });

  // ---- pointers: pan, node drag, wire, and two fingers pinch (zoom about their midpoint)
  var m = null, pts = {};
  function pinch() {
    var k = Object.keys(pts);
    if (k.length < 2) return null;
    var a = pts[k[0]], b = pts[k[1]];
    return { d: Math.hypot(a.x - b.x, a.y - b.y), x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 };
  }
  cv.addEventListener('pointerdown', function (x) {
    if (x.button) return;
    pts[x.pointerId] = { x: x.clientX, y: x.clientY };
    var pz = pinch();
    if (pz) { m = { t: 'pinch', d: pz.d, z: S.zoom }; return; }
    if (x.target.closest('.cv-ctl,.vres')) return;
    var p = x.target.closest('.pt');
    if (p && p.getAttribute('data-port') === 'out' && canEdit) {
      x.preventDefault();
      var n = node(p.getAttribute('data-n')), k = p.getAttribute('data-kind'), s = portXY(n, k);
      m = { t: 'wire', from: n.id, kind: k, x1: s.x, y1: s.y };
      return;
    }
    var nd = x.target.closest('.nd');
    if (nd) {
      var nn = node(nd.getAttribute('data-nid'));
      if (S.sel !== nn.id || S.selE !== null) {
        S.sel = nn.id; S.selE = null;
        draw();
        nd = layer.querySelector('[data-nid="' + nn.id + '"]');
      }
      m = { t: 'node', n: nn, el: nd, x: x.clientX, y: x.clientY, ox: nn.x, oy: nn.y, before: snapshot() };
      return;
    }
    var eh = x.target.closest('.ehit');
    if (eh) { S.selE = +eh.getAttribute('data-eh'); S.sel = null; draw(); return; }
    m = { t: 'pan', x: x.clientX, y: x.clientY, px: S.pan.x, py: S.pan.y };
    cv.classList.add('panning');
  });
  window.addEventListener('pointermove', function (x) {
    if (pts[x.pointerId]) pts[x.pointerId] = { x: x.clientX, y: x.clientY };
    if (!m) return;
    if (m.t === 'pinch') {
      var pz = pinch();
      if (!pz) return;
      var r = cv.getBoundingClientRect();
      zoomAt(m.z * pz.d / m.d / S.zoom, pz.x - r.left, pz.y - r.top);
    } else if (m.t === 'pan') {
      S.pan.x = m.px + x.clientX - m.x; S.pan.y = m.py + x.clientY - m.y;
      applyTx();
    } else if (m.t === 'node' && canEdit) {
      var dx = (x.clientX - m.x) / S.zoom, dy = (x.clientY - m.y) / S.zoom;
      if (Math.abs(dx) + Math.abs(dy) > 2) m.moved = true;
      m.n.x = Math.round(m.ox + dx); m.n.y = Math.round(m.oy + dy);
      m.el.style.left = m.n.x + 'px'; m.el.style.top = m.n.y + 'px';
      updateEdges();
    } else if (m.t === 'wire') {
      var q = canvasPt(x.clientX, x.clientY);
      $('#temp-edge').setAttribute('d', edgeD({ x1: m.x1, y1: m.y1, x2: q.x, y2: q.y }));
    }
  });
  function up(x) {
    delete pts[x.pointerId];
    if (!m) return;
    var cur = m;
    m = null;
    cv.classList.remove('panning');
    if (cur.t === 'node' && cur.moved) { S.undo.push(cur.before); S.redo = []; S.dirty = true; paintButtons(); }
    if (cur.t !== 'wire') return;
    $('#temp-edge').setAttribute('d', '');
    // a finger lands on the node body as well as on its port
    var t = document.elementFromPoint(x.clientX, x.clientY), nd = t && t.closest && t.closest('.nd');
    var to = nd && nd.getAttribute('data-nid'), tn = node(to);
    if (!tn || to === cur.from) return;
    if (cur.kind !== 'policy' && !hasIn(tn.type)) return;
    var many = cur.kind === 'policy' && node(cur.from).type === 'checks'; // one such connection per check
    change(function () { // a port holds one connection: a new wire replaces it
      G.edges = G.edges.filter(function (e) { return !(e.from === cur.from && e.kind === cur.kind && (!many || e.to === to)); });
      G.edges.push({ from: cur.from, to: to, kind: cur.kind });
      S.selE = G.edges.length - 1; S.sel = null;
    });
  }
  window.addEventListener('pointerup', up);
  window.addEventListener('pointercancel', up);
  cv.addEventListener('wheel', function (x) {
    x.preventDefault();
    if (x.ctrlKey || x.metaKey) {
      var r = cv.getBoundingClientRect();
      zoomAt(x.deltaY < 0 ? 1.1 : 0.9, x.clientX - r.left, x.clientY - r.top);
    } else {
      S.pan.x -= x.deltaX; S.pan.y -= x.deltaY;
      applyTx();
    }
  }, { passive: false });

  // ---- palette: a click adds at the centre, a drag places
  Array.prototype.forEach.call(document.querySelectorAll('.pal .it'), function (it) {
    it.addEventListener('pointerdown', function (x) {
      if (x.button || !canEdit) return;
      x.preventDefault();
      var sx = x.clientX, sy = x.clientY, moved = false, gh = null, type = it.getAttribute('data-type');
      function mm(q) {
        if (!moved && Math.hypot(q.clientX - sx, q.clientY - sy) > 6) {
          moved = true;
          gh = h('div', { 'class': 'chip o', style: 'position:fixed;z-index:90;pointer-events:none' }, [NT[type].l]);
          document.body.appendChild(gh);
        }
        if (gh) { gh.style.left = q.clientX + 8 + 'px'; gh.style.top = q.clientY + 8 + 'px'; }
      }
      function uu(q) {
        window.removeEventListener('pointermove', mm);
        window.removeEventListener('pointerup', uu);
        if (gh) gh.remove();
        var r = cv.getBoundingClientRect(), pos = null, off = (G.nodes.length % 5) * 12;
        var inside = q.clientX >= r.left && q.clientX <= r.right && q.clientY >= r.top && q.clientY <= r.bottom;
        if (moved && inside) {
          var p = canvasPt(q.clientX, q.clientY);
          pos = { x: p.x - NW / 2, y: p.y - NH / 2 };
        } else if (!moved) {
          pos = { x: (r.width / 2 - S.pan.x) / S.zoom - NW / 2 + off, y: (r.height / 2 - S.pan.y) / S.zoom - NH / 2 + off };
        }
        if (pos) addNode(type, pos);
      }
      window.addEventListener('pointermove', mm);
      window.addEventListener('pointerup', uu);
    });
  });

  draw(); fit();
  if (S.findings.length) { S.vshow = true; drawFindings(); }
  // read by a person's console (the Go tests drive the server's handlers, not this file)
  window.aoCanvas = { graph: function () { return G; }, state: S };
})();
