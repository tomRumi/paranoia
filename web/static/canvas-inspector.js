// The workflow canvas's inspector (web/screens/workflows; canvas.js calls it): the settings of the selected node, with the
// real Cfg fields of pkg/graph per type, or of the selected connection; a change goes through the canvas's change(), so it
// is one undo step and a redraw. Plain DOM, no inline handler (CSP script-src 'self').
window.aoInspector = function (C) {
  var h = C.h, icon = C.icon, node = C.node, hasIn = C.hasIn, findingsOf = C.findingsOf, typeOf = C.typeOf;
  var change = C.change, S = C.S, M = C.M, canEdit = C.canEdit, insp = C.el;
  // The fields a gate has on top of its name and publish, per kind (pkg/graph Cfg). Changing the kind removes the fields
  // the new kind does not have: hidden in the inspector, they would still be saved and checked.
  var GATE_FIELDS = {
    none: [],
    owner: ['evidence', 'goes_with_step'],
    agent: ['evidence', 'approver', 'consumes', 'mcp']
  };
  function field(label, input, help) {
    return h('label', { 'class': 'field' }, [
      h('span', { 'class': 'lbl' }, [label]), input, help ? h('div', { 'class': 'xs mu' }, [help]) : null
    ]);
  }
  function inp(n, k, label, opt) {
    opt = opt || {};
    var v = n.cfg[k];
    if (opt.list) v = (v || []).join(', ');
    var el = h(opt.area ? 'textarea' : 'input', {
      'class': opt.area ? 'ta' : 'inp', 'data-k': k, 'data-t': opt.num ? 'num' : opt.list ? 'list' : 'str',
      type: opt.num ? 'number' : null, list: opt.dl || null, rows: opt.area ? '2' : null, disabled: !canEdit
    });
    el.value = v === undefined || v === null ? '' : v;
    return field(label, el, opt.help);
  }
  function sel(n, k, label, options, help, names) {
    var cur = n.cfg[k] || '', s = h('select', { 'class': 'sel', 'data-k': k, 'data-t': 'str', disabled: !canEdit });
    var seen = {};
    [''].concat(options).forEach(function (o) {
      if (seen[o]) return;
      seen[o] = 1;
      var op = h('option', { value: o }, [(names || {})[o] || o || '(none)']);
      if (o === cur) op.selected = true;
      s.appendChild(op);
    });
    if (!seen[cur]) {
      var op = h('option', { value: cur }, [cur + ' (not known)']);
      op.selected = true;
      s.appendChild(op);
    }
    return field(label, s, help);
  }
  function chk(n, k, label) {
    var c = h('input', { type: 'checkbox', 'data-k': k, 'data-t': 'bool', disabled: !canEdit });
    c.checked = !!n.cfg[k];
    return h('label', { 'class': 'row sm' }, [c, label]);
  }
  // a list of names as checkboxes; names the list holds that are not offered stay, shown
  function many(n, k, label, options) {
    var cur = n.cfg[k] || [], all = options.concat(cur.filter(function (x) { return options.indexOf(x) < 0; }));
    return field(label, h('div', { 'class': 'col gap4' }, all.map(function (o) {
      var c = h('input', { type: 'checkbox', 'data-k': k, 'data-t': 'many', value: o, disabled: !canEdit });
      c.checked = cur.indexOf(o) >= 0;
      return h('label', { 'class': 'row sm' }, [c, o]);
    })));
  }
  function agentSteps() { return C.graph().nodes.filter(function (x) { return x.type === 'agent'; }); }
  function perCard() { return agentSteps().some(function (x) { return x.cfg.runs === 'per_card'; }); }
  function checksOf(n) {
    return C.graph().edges.filter(function (e) { return e.from === n.id && e.kind === 'policy'; })
      .map(function (e) { return node(e.to); }).filter(Boolean);
  }
  function madeBy(ev, i, steps) {
    var s = h('select', { 'class': 'sel', 'data-ev': i, 'data-f': 'made_by', 'aria-label': 'Made by', disabled: !canEdit });
    var any = steps === null ? 'Made by which check?' : 'Made by any step';
    steps = steps || checksOf(node(S.sel));
    var known = !ev.made_by || steps.some(function (x) { return x.id === ev.made_by; });
    [{ id: '', cfg: { name: any } }].concat(steps, known ? [] : [{ id: ev.made_by, cfg: { name: ev.made_by + ' (not known)' } }]).forEach(function (x) {
      var op = h('option', { value: x.id }, [x.id ? 'Made by ' + (x.cfg.name || x.id) : x.cfg.name]);
      if (x.id === (ev.made_by || '')) op.selected = true;
      s.appendChild(op);
    });
    return s;
  }
  function evidenceEditor(n) { // at a Checks step every entry names which of its checks makes it
    var list = n.cfg.evidence || [], box = h('div', { 'class': 'col gap4' }), kinds = M.evidenceKinds || [];
    if (!Array.isArray(list)) list = [];
    list.forEach(function (ev, i) {
      var k = h('select', { 'class': 'sel', 'data-ev': i, 'data-f': 'kind', disabled: !canEdit });
      kinds.concat(kinds.indexOf(ev.kind) < 0 ? [ev.kind] : []).forEach(function (o) {
        var op = h('option', { value: o }, [o]);
        if (o === ev.kind) op.selected = true;
        k.appendChild(op);
      });
      var l = h('input', { 'class': 'inp', 'data-ev': i, 'data-f': 'label', disabled: !canEdit });
      l.value = ev.label || '';
      var r = h('input', { type: 'checkbox', 'data-ev': i, 'data-f': 'required', disabled: !canEdit });
      r.checked = !!ev.required;
      box.appendChild(h('div', { 'class': 'workflows-ev' }, [
        k, l, h('label', { 'class': 'row xs' }, [r, 'required']),
        n.type === 'checks' || perCard() || ev.made_by ? madeBy(ev, i, n.type === 'checks' ? null : agentSteps()) : null,
        ev.check ? h('span', { 'class': 'xs mu', title: JSON.stringify(ev.check) }, ['has a check']) : null,
        canEdit ? h('button', {
          type: 'button', 'class': 'ic', 'data-w': 'evdel', 'data-i': i, 'aria-label': 'Remove evidence'
        }, [icon('x')]) : null
      ]));
    });
    if (canEdit) {
      box.appendChild(h('button', { type: 'button', 'class': 'btn s o', 'data-w': 'evadd' }, [icon('plus'), 'Add evidence']));
    }
    return field('Evidence', box);
  }
  function gateFields(n, agents, servers) {
    var b = [inp(n, 'name', 'Gate name'), sel(n, 'gate', 'Who passes it', ['none', 'agent', 'owner'])];
    if (n.cfg.gate === 'agent') {
      var steps = C.graph().nodes.filter(function (x) { return x.type === 'agent'; }).map(function (x) { return x.id; });
      b.push(
        sel(n, 'approver', 'Approver agent', agents),
        sel(n, 'consumes', 'Judges the verdict of', steps, 'Or leave it empty to give the gate its own run. It runs in the project\'s environment.'),
        many(n, 'mcp', 'Own run: MCP server slots', servers));
    }
    if (n.cfg.gate !== 'none') b.push(evidenceEditor(n));
    var afterPerCard = C.graph().edges.some(function (e) {
      return e.to === n.id && e.kind === 'next' && ((node(e.from) || {}).cfg || {}).runs === 'per_card';
    });
    if (n.cfg.gate === 'owner' && (afterPerCard || n.cfg.goes_with_step)) {
      b.push(chk(n, 'goes_with_step', 'Goes with its step (not asked when the step before it is left out)'));
    }
    b.push(chk(n, 'publish', 'Publish gate (leads to the connector)'));
    b.push(sendBack(n));
    return b;
  }
  function sendBack(n) {
    var bk = C.graph().edges.filter(function (e) { return e.from === n.id && e.kind === 'back'; })[0];
    var back = bk ? ((node(bk.to) || {}).cfg || {}).name || bk.to : 'Not connected: drag from the bottom port';
    return field('Send back to', h('div', { 'class': 'sm' }, [back]));
  }
  function checksFields(n) {
    var list = checksOf(n).map(function (x) {
      return h('div', { 'class': 'sm' }, [(x.cfg.name || x.id) + ' · ' + (x.cfg.agent || 'no agent')]);
    });
    if (!list.length) list = [h('div', { 'class': 'sm mu' }, ['None: drag from the bottom port to an agent step.'])];
    return [
      inp(n, 'name', 'Name'),
      field('Checks', h('div', { 'class': 'col gap4' }, list),
        'They look at the same commit at once. The card moves on only when all passed; faults go back together.'),
      evidenceEditor(n), sendBack(n)];
  }
  function fieldsOf(n) {
    var agents = M.agents || [], roles = M.roles || [], servers = M.servers || [];
    switch (n.type) {
      case 'trigger': return [inp(n, 'name', 'Name'), sel(n, 'kind', 'Starts when', ['owner_places', 'schedule'],
        'owner_places: the owner places a card from the Backlog; schedule: a schedule places it.')];
      case 'stage': return [
        inp(n, 'name', 'Stage name'), inp(n, 'key', 'Key', { help: 'The board column and the moves table use it.' }),
        inp(n, 'icon', 'Icon'), sel(n, 'kind', 'Kind', ['work', 'done']), many(n, 'owners', 'Owners', roles),
        chk(n, 'wip', 'WIP stage (only the gate\'s approver moves on)'), chk(n, 'waits_children', 'Waits for its subtasks')];
      case 'agent': return [
        inp(n, 'name', 'Step name'), sel(n, 'agent', 'Agent', agents),
        sel(n, 'runs', 'Runs', ['per_card'], perCard() ? 'Per card: you choose it on the card while it is in the Backlog.' :
          'No step is decided per card: every card runs every step.', { '': 'Always', per_card: 'Decided per card' }),
        n.cfg.runs === 'per_card' ? inp(n, 'needed_when', 'Needed when', { area: true,
          help: 'Leaving the step out asks for an answer to this.' }) : null,
        sel(n, 'mode', 'Mode', ['ro', 'rw']), many(n, 'mcp', 'MCP server slots', servers),
        inp(n, 'retries', 'Retries', { num: true }),
        chk(n, 'restore_point', 'Take a restore point first'),
        chk(n, 'only_with_site', 'Only when the project has a site')];
      case 'gate': return gateFields(n, agents, servers);
      case 'checks': return checksFields(n);
      case 'condition': return [
        inp(n, 'name', 'Name'), inp(n, 'on', 'Reads', { help: 'verdict: the result the step before it gave.' }),
        inp(n, 'values', 'Values', { list: true, help: 'One outgoing connection per value.' })];
      case 'connector': return [inp(n, 'name', 'Name'),
        sel(n, 'action', 'Action', ['publish', 'checks'], 'The project\'s connector runs it. publish: only after a publish gate. checks: waits for the code host\'s CI of the card\'s branch; a red one takes the back edge.')];
      case 'consult': return [
        inp(n, 'name', 'Policy name'), sel(n, 'to', 'Who answers', agents),
        inp(n, 'topics', 'Must ask about', { area: true }),
        h('div', { 'class': 'xs mu' }, ['Attach it to the agent step that may ask: drag from its bottom port.'])];
      case 'notify': return [
        inp(n, 'name', 'Name'), sel(n, 'channel', 'Channel', ['ntfy']), sel(n, 'when', 'When', ['gate_waits_or_failure'])];
    }
    return [];
  }
  function drawInspector() {
    insp.textContent = '';
    if (S.selE !== null && C.graph().edges[S.selE]) return edgeInspector(C.graph().edges[S.selE]);
    var n = node(S.sel);
    if (!n) {
      insp.appendChild(h('div', { 'class': 'center-empty', style: 'padding:32px 8px' }, [
        icon('flow'), h('div', { 'class': 'sm' }, ['Select a node to see its settings.'])
      ]));
      return;
    }
    n.cfg = n.cfg || {};
    var fs = findingsOf(n.id).map(function (f) {
      return h('div', { 'class': 'refuse', style: 'margin:0' }, [h('div', { 'class': 'm' }, [f.text])]);
    });
    insp.appendChild(h('div', { 'class': 'h' }, [
      icon(typeOf(n).i), typeOf(n).l, h('span', { 'class': 'xs mu mono' }, [n.id]), h('span', { 'class': 'grow' }),
      canEdit ? h('button', {
        type: 'button', 'class': 'ic', 'data-w': 'delnode', 'aria-label': 'Delete node', title: 'Delete node'
      }, [icon('trash')]) : null
    ]));
    fs.concat(fieldsOf(n)).forEach(function (x) { if (x) insp.appendChild(x); });
    var plan = planLink(n);
    if (plan) insp.appendChild(plan);
  }
  // planLink: for a step that starts a run (agent, gate) of a project's own workflow, the project's page of what each run gets, at this step's block (as saved).
  function planLink(n) {
    var root = document.getElementById('wf'), project = root && root.getAttribute('data-project');
    if (!project || (n.type !== 'agent' && n.type !== 'gate')) return null;
    return h('div', { 'class': 'xs' }, [h('a', {
      'class': 'link', 'data-plan-link': n.id,
      href: '/projects/' + encodeURIComponent(project) + '/environment/plan#node-' + encodeURIComponent(n.id)
    }, ['What a run of this step gets']), ' (as saved)']);
  }
  function edgeInspector(e) {
    var a = node(e.from);
    var targets = C.graph().nodes.filter(function (x) { return hasIn(x.type) || e.kind === 'policy'; })
      .map(function (x) { return x.id; }).concat(['@blocked', '@backlog']);
    var to = h('select', { 'class': 'sel', 'data-e': 'to', disabled: !canEdit });
    targets.forEach(function (t) {
      var n = node(t);
      var label = n ? t + ' ' + ((n.cfg || {}).name || '') : t === '@blocked' ? 'Blocked' : 'Backlog';
      var op = h('option', { value: t }, [label]);
      if (t === e.to) op.selected = true;
      to.appendChild(op);
    });
    var loop = h('input', { type: 'checkbox', 'data-e': 'loop', disabled: !canEdit || e.kind === 'back' });
    loop.checked = !!e.loop;
    var dec = h('input', { 'class': 'inp', 'data-e': 'decision', disabled: !canEdit });
    dec.value = e.decision || '';
    [
      h('div', { 'class': 'h' }, [
        icon('flow'), 'Connection', h('span', { 'class': 'grow' }),
        canEdit ? h('button', { type: 'button', 'class': 'ic', 'data-w': 'deledge', 'aria-label': 'Remove connection' },
          [icon('trash')]) : null
      ]),
      h('div', { 'class': 'sm mu' }, [((a && a.cfg && a.cfg.name) || e.from) + ', kind ' + e.kind +
        (e.route ? ', with a saved route' : '')]),
      field('Goes to', to),
      h('label', { 'class': 'row sm' }, [loop, 'Counts a round (loop)']),
      field('Decision on arrival', dec, 'For an edge to Blocked: restore lets the owner restore.')
    ].forEach(function (x) { insp.appendChild(x); });
  }
  function setCfg(n, k, t, el) {
    if (t === 'many') {
      var l = (n.cfg[k] || []).filter(function (x) { return x !== el.value; });
      if (el.checked) l.push(el.value);
      if (l.length) n.cfg[k] = l; else delete n.cfg[k];
      return;
    }
    var v = t === 'bool' ? el.checked : t === 'num' ? parseInt(el.value, 10) :
      t === 'list' ? el.value.split(',').map(function (x) { return x.trim(); }).filter(Boolean) : el.value;
    // empty is absent: the server's omitempty form
    if (v === '' || v === false || (t === 'num' && !v) || (t === 'list' && !v.length)) delete n.cfg[k]; else n.cfg[k] = v;
    if (n.type === 'gate' && k === 'gate') { // a field the new kind does not have goes: hidden, it would still be saved
      var keep = GATE_FIELDS[n.cfg.gate] || [];
      GATE_FIELDS.agent.concat(GATE_FIELDS.owner).forEach(function (f) { if (keep.indexOf(f) < 0) delete n.cfg[f]; });
    }
    if (n.type === 'agent' && k === 'runs' && !v) { // the mark takes its words with it, and the gate that went with the step
      delete n.cfg.needed_when;
      C.graph().edges.forEach(function (e) {
        var to = e.from === n.id && e.kind === 'next' && node(e.to);
        if (to && to.cfg) delete to.cfg.goes_with_step;
      });
    }
  }
  insp.addEventListener('change', function (ev) {
    var el = ev.target, n = node(S.sel);
    if (el.hasAttribute('data-e') && S.selE !== null) {
      var e = C.graph().edges[S.selE], k = el.getAttribute('data-e');
      return change(function () {
        if (k === 'loop') { if (el.checked) e.loop = true; else delete e.loop; }
        else if (k === 'decision') { if (el.value) e.decision = el.value; else delete e.decision; }
        else e.to = el.value;
      });
    }
    if (!n) return;
    if (el.hasAttribute('data-ev')) {
      return change(function () {
        var x = n.cfg.evidence[+el.getAttribute('data-ev')], f = el.getAttribute('data-f');
        x[f] = f === 'required' ? el.checked : el.value;
        if (f === 'made_by' && !el.value) delete x.made_by;
      });
    }
    if (el.hasAttribute('data-k')) {
      change(function () { setCfg(n, el.getAttribute('data-k'), el.getAttribute('data-t'), el); });
    }
  });
  return drawInspector;
};
