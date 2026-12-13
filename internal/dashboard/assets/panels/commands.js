// commands panel script (Studio). Owned by panel_commands.go.
//
// The command palette: the live catalog (GET /panel/commands/catalog) on the
// left, a form generated from the selected command's param docs in the center,
// the last 25 runs on the right. RUN goes through Studio.call; the CLI line and
// JSON-RPC envelope come from POST /panel/commands/cli (Go, unit-tested).
//
// A command can be preselected from the page URL, for links and screenshots:
//   /?cmd=node.get&params={"node_path":"Label"}#commands
// It only fills the form; nothing runs until RUN is pressed.
(function () {
  "use strict";

  var HISTORY_KEY = "studio.commands.history";
  var HISTORY_MAX = 25;
  var BIG_LINES = 60;           // results longer than this start collapsed
  var PNG_B64 = "iVBORw0KGgo";  // base64 of the PNG signature

  var st = {
    root: null,
    catalog: null,       // {count, groups:[{name, commands}]}
    byMethod: {},
    loading: false,
    loadErr: null,
    connected: false,
    shown: false,
    query: "",
    collapsed: {},       // group -> true
    visible: [],         // methods in list order after filter/collapse
    active: -1,          // keyboard cursor into visible
    selected: null,      // method
    fields: [],          // [{param, read(), write(v), el}]
    running: false,
    cli: null,           // {cli, jsonrpc, notes}
    cliSeq: 0,
    result: null,        // {method, res}
    nodePaths: [],
    pending: null        // {method, params} waiting for the catalog (URL preselect)
  };

  function $(id) { return document.getElementById(id); }
  var esc = function (s) { return Studio.esc(s); };

  // --- Catalog -----------------------------------------------------------------

  function loadCatalog() {
    if (st.loading) return;
    st.loading = true;
    st.loadErr = null;
    if (!st.catalog) renderList();
    fetch("/panel/commands/catalog", { headers: { "Accept": "application/json" } })
      .then(function (r) { return r.json(); })
      .then(function (body) {
        st.loading = false;
        if (body.error) {
          st.loadErr = body.error;
          if (body.error.code === -1) setConnected(false);
        } else {
          var before = st.selected && st.byMethod[st.selected] ? JSON.stringify(st.byMethod[st.selected]) : null;
          st.catalog = body;
          st.byMethod = {};
          (body.groups || []).forEach(function (g) {
            g.commands.forEach(function (c) { st.byMethod[c.method] = c; });
          });
          setConnected(true);
          if (st.pending && st.byMethod[st.pending.method]) {
            var p = st.pending; st.pending = null;
            select(p.method, p.params);
          } else if (st.selected && st.byMethod[st.selected]) {
            // Keep the form the user was filling; rebuild it only when the
            // command's docs changed (an editor restart on a newer addon).
            if (JSON.stringify(st.byMethod[st.selected]) !== before) select(st.selected, collectParams().params);
          } else if (st.selected) {
            st.selected = null;
            renderDetail();
          }
        }
        renderList();
        renderCounts();
      })
      .catch(function (e) {
        st.loading = false;
        st.loadErr = { code: -1, message: "Studio server not reachable: " + e.message };
        renderList();
      });
  }

  function renderCounts() {
    var n = st.catalog ? st.catalog.count : null;
    var g = st.catalog ? (st.catalog.groups || []).length : null;
    $("cmd-count").textContent = n === null ? "—" : n + " · " + g + " groups";
    $("cmd-hint-count").textContent = n === null ? "—" : String(n);
  }

  // --- Left pane: search + grouped list -----------------------------------------

  function matches(c, terms) {
    if (!terms.length) return true;
    var hay = (c.method + " " + c.description).toLowerCase();
    for (var i = 0; i < terms.length; i++) if (hay.indexOf(terms[i]) < 0) return false;
    return true;
  }

  function renderList() {
    var list = $("cmd-list");
    if (!list) return;
    if (!st.catalog) {
      if (st.loading) { list.innerHTML = '<div class="sp-busy cmd-none">loading catalog…</div>'; return; }
      if (st.loadErr) {
        list.innerHTML = (st.loadErr.code === -1
          ? '<div class="sp-empty">The catalog comes from the editor, and none is reachable. Start one:<br><code>swallowtail launch</code></div>'
          : "") + Studio.errorHTML(st.loadErr);
        return;
      }
      list.innerHTML = '<div class="sp-empty">No catalog yet.</div>';
      return;
    }
    var terms = st.query.toLowerCase().split(/\s+/).filter(Boolean);
    var html = [];
    var visible = [];
    var total = 0;
    (st.catalog.groups || []).forEach(function (g) {
      var hits = g.commands.filter(function (c) { return matches(c, terms); });
      if (!hits.length) return;
      total += hits.length;
      var closed = !terms.length && st.collapsed[g.name];
      html.push('<div class="cmd-group" data-group="' + esc(g.name) + '"><span class="cmd-caret">' +
        (closed ? "+" : "−") + "</span>" + esc(g.name) + '<span class="cmd-gcount">' +
        (terms.length ? hits.length + "/" + g.commands.length : g.commands.length) + "</span></div>");
      if (closed) return;
      hits.forEach(function (c) {
        var i = visible.length;
        visible.push(c.method);
        html.push('<div class="sp-row clickable cmd-row' + (c.method === st.selected ? " selected" : "") +
          (i === st.active ? " active" : "") + '" role="option" data-method="' + esc(c.method) + '" data-i="' + i +
          '" title="' + esc(c.description) + '"><span class="cmd-name">' + esc(c.command) + "</span>" +
          (c.write ? '<span class="sp-chip cmd-write" title="' + esc(c.write) + '">write</span>' : "") + "</div>");
      });
    });
    st.visible = visible;
    if (st.active >= visible.length) st.active = visible.length - 1;
    if (!total) html.push('<div class="sp-empty">No command matches <code>' + esc(st.query) + "</code>.</div>");
    list.innerHTML = html.join("");
  }

  // bestHit is where the cursor lands as you type: the exact method, else the
  // first method that contains the query (spaces read as either . or _),
  // else the first row (a description-only match).
  function bestHit(q) {
    var v = st.visible, i;
    var alt = q.replace(/\s+/g, ".");
    for (i = 0; i < v.length; i++) if (v[i] === q || v[i] === alt) return i;
    var forms = [q, alt, q.replace(/\s+/g, "_")];
    for (i = 0; i < v.length; i++) {
      for (var k = 0; k < forms.length; k++) if (v[i].indexOf(forms[k]) >= 0) return i;
    }
    return 0;
  }

  function setActive(i, scroll) {
    if (!st.visible.length) return;
    st.active = Math.max(0, Math.min(st.visible.length - 1, i));
    var rows = $("cmd-list").querySelectorAll(".cmd-row");
    rows.forEach(function (r) { r.classList.toggle("active", +r.getAttribute("data-i") === st.active); });
    var row = $("cmd-list").querySelector('.cmd-row[data-i="' + st.active + '"]');
    if (row && scroll !== false) row.scrollIntoView({ block: "nearest" });
  }

  // --- Center pane: the selected command -----------------------------------------

  function select(method, params) {
    var c = st.byMethod[method];
    if (!c) return;
    st.selected = method;
    var i = st.visible.indexOf(method);
    if (i >= 0) st.active = i;
    st.result = st.result && st.result.method === method ? st.result : null;
    renderDetail();
    if (params) fillForm(params);
    onFormChange();
    renderList();
    var row = $("cmd-list").querySelector(".cmd-row.selected");
    if (row) row.scrollIntoView({ block: "nearest" });
    if (c.params.some(function (p) { return p.type === "NodePath"; })) loadNodePaths();
  }

  function typeLabel(p) {
    return p.schema ? p.type + " · schema" : p.type;
  }

  function renderDetail() {
    var hint = $("cmd-hint"), box = $("cmd-detail");
    if (!box) return;
    var c = st.selected && st.byMethod[st.selected];
    if (!c) { hint.hidden = false; box.hidden = true; box.innerHTML = ""; st.fields = []; return; }
    hint.hidden = true; box.hidden = false;
    var h = [];
    h.push('<div class="cmd-head"><span class="cmd-method">' + esc(c.method) + "</span>" +
      '<span class="sp-chip">' + esc(c.group) + "</span>" +
      (c.write ? '<span class="sp-chip cmd-write" title="' + esc(c.write) + '">write</span><span class="sp-dim cmd-why">' + esc(c.write) + "</span>" : "") +
      (c.confirm ? '<span class="sp-chip cmd-confirm" title="RUN asks first">confirm</span>' : "") + "</div>");
    h.push('<p class="cmd-desc">' + esc(c.description || "No description in this command's docs.") + "</p>");
    h.push('<div class="cmd-form" id="cmd-form">');
    if (!c.params.length) {
      h.push('<div class="sp-dim cmd-noparams" style="grid-column:1/-1">No params.</div>');
    }
    c.params.forEach(function (p, i) {
      h.push('<div class="k" data-k="' + i + '"><span class="cmd-pname">' + esc(p.name) + "</span>" +
        (p.required ? '<span class="cmd-req" title="required">*</span>' : "") +
        '<span class="cmd-ptype"><span class="sp-chip">' + esc(typeLabel(p)) + "</span></span></div>");
      h.push('<div class="v" data-v="' + i + '"><div class="cmd-widget"></div>' +
        '<div class="cmd-note" data-note="' + i + '"></div>' +
        (p.desc ? '<div class="cmd-pdesc">' + esc(p.desc) + "</div>" : "") + "</div>");
    });
    h.push("</div>");
    h.push('<div class="cmd-actions">' +
      '<button class="sp-btn primary" id="cmd-run" type="button">Run</button>' +
      '<button class="sp-btn" id="cmd-copy-cli" type="button">Copy CLI</button>' +
      '<button class="sp-btn" id="cmd-copy-rpc" type="button">Copy JSON-RPC</button>' +
      '<button class="sp-btn" id="cmd-reset" type="button">Reset</button>' +
      '<span class="sp-spacer"></span><span class="cmd-why" id="cmd-why"></span></div>');
    h.push('<pre class="sp-pre cmd-cli" id="cmd-cli">swallowtail …</pre><div class="cmd-cli-notes" id="cmd-cli-notes"></div>');
    h.push('<div class="cmd-result" id="cmd-result"></div>');
    box.innerHTML = h.join("");

    st.fields = c.params.map(function (p, i) {
      var holder = box.querySelector('[data-v="' + i + '"] .cmd-widget');
      var f = makeField(p);
      holder.appendChild(f.el);
      f.note = box.querySelector('[data-note="' + i + '"]');
      f.key = box.querySelector('[data-k="' + i + '"]');
      return f;
    });
    renderResult();
  }

  // --- Widgets ----------------------------------------------------------------------
  // Every field answers read() -> {set, value, ok, note}. An unset field is
  // never sent; a set but invalid field blocks RUN and says why.

  function el(tag, attrs) {
    var e = document.createElement(tag);
    for (var k in attrs) if (Object.prototype.hasOwnProperty.call(attrs, k)) e.setAttribute(k, attrs[k]);
    return e;
  }

  function makeField(p) {
    if (p.schema) return jsonField(p, "schema");
    switch (p.type) {
      case "bool": return boolField(p);
      case "int": case "float": return numField(p);
      case "Vector2": return vecField(p, ["x", "y"]);
      case "Vector3": return vecField(p, ["x", "y", "z"]);
      case "Color": return colorField(p);
      case "Array": return jsonField(p, "array");
      case "Dictionary": return jsonField(p, "object");
      case "JSON": return jsonField(p, "any");
      default: return textField(p);
    }
  }

  function boolField(p) {
    var s = el("select", { "class": "sp-select", "data-param": p.name });
    s.innerHTML = '<option value="">unset</option><option value="true">true</option><option value="false">false</option>';
    return {
      param: p, el: s,
      read: function () { return s.value === "" ? { set: false, ok: true } : { set: true, ok: true, value: s.value === "true" }; },
      write: function (v) { s.value = v === true ? "true" : v === false ? "false" : ""; }
    };
  }

  function numField(p) {
    var i = el("input", { "class": "sp-input", type: "number", step: p.type === "int" ? "1" : "any", "data-param": p.name, placeholder: p.type });
    return {
      param: p, el: i,
      read: function () {
        var raw = i.value.trim();
        if (raw === "") {
          if (i.validity && i.validity.badInput) return { set: true, ok: false, note: "not a number" };
          return { set: false, ok: true };
        }
        var n = Number(raw);
        if (!isFinite(n)) return { set: true, ok: false, note: "not a number" };
        if (p.type === "int" && Math.floor(n) !== n) return { set: true, ok: false, note: "int: no fraction" };
        return { set: true, ok: true, value: n };
      },
      write: function (v) { i.value = v === undefined || v === null ? "" : String(v); }
    };
  }

  // Strings that carry source or file text (editor.run_script --code,
  // script.create --content) get a textarea, so newlines survive.
  var MULTILINE = /^(code|content|source|expression|snippet|body|text|template)$/;

  function textField(p) {
    var multi = p.type !== "NodePath" && MULTILINE.test(p.name);
    var attrs = { "class": multi ? "sp-textarea cmd-json" : "sp-input", "data-param": p.name, spellcheck: "false", autocomplete: "off" };
    if (multi) attrs.rows = p.name === "text" ? "2" : "6";
    else attrs.type = "text";
    if (p.type === "NodePath") { attrs.list = "cmd-nodepaths"; attrs.placeholder = "path relative to the scene root, . for the root"; }
    var i = el(multi ? "textarea" : "input", attrs);
    return {
      param: p, el: i,
      read: function () { return i.value === "" ? { set: false, ok: true } : { set: true, ok: true, value: i.value }; },
      write: function (v) { i.value = v === undefined || v === null ? "" : typeof v === "string" ? v : JSON.stringify(v); }
    };
  }

  // Vectors go on the wire as a Godot literal string, "Vector2(1, 2)": the
  // shape the CLI sends and the addon's coercion reads (a {x, y} dict and an
  // [x, y] array also land; the literal is the one the docs teach).
  function vecField(p, comps) {
    var wrap = el("div", { "class": "cmd-vec", "data-param": p.name });
    var inputs = comps.map(function (c) {
      var l = el("label", {});
      l.appendChild(document.createTextNode(c));
      var i = el("input", { "class": "sp-input", type: "number", step: "any", "aria-label": p.name + "." + c });
      l.appendChild(i);
      wrap.appendChild(l);
      return i;
    });
    return {
      param: p, el: wrap,
      read: function () {
        var vals = inputs.map(function (i) { return i.value.trim(); });
        var filled = vals.filter(function (v) { return v !== ""; }).length;
        if (!filled) return { set: false, ok: true };
        if (filled < comps.length) return { set: true, ok: false, note: "fill " + comps.join(", ") };
        var nums = vals.map(Number);
        if (nums.some(function (n) { return !isFinite(n); })) return { set: true, ok: false, note: "not a number" };
        return { set: true, ok: true, value: p.type + "(" + nums.join(", ") + ")" };
      },
      write: function (v) {
        var nums = [];
        if (typeof v === "string") {
          var m = v.match(/\(([^)]*)\)/);
          nums = (m ? m[1] : v).split(",").map(function (s) { return s.trim(); });
        } else if (Array.isArray(v)) {
          nums = v;
        } else if (v && typeof v === "object") {
          nums = comps.map(function (c) { return v[c]; });
        }
        inputs.forEach(function (i, k) { i.value = nums[k] === undefined || nums[k] === null ? "" : String(nums[k]); });
      }
    };
  }

  // Colors: the text field is the value sent (a name, #hex, or Color(r,g,b,a),
  // all of which the addon reads); the picker and alpha write #rrggbb[aa] into it.
  function colorField(p) {
    var wrap = el("div", { "class": "cmd-color", "data-param": p.name });
    var text = el("input", { "class": "sp-input cmd-ctext", type: "text", placeholder: "#ff8000, red, or Color(1, 0.5, 0, 1)", spellcheck: "false" });
    var pick = el("input", { type: "color", value: "#ffffff", "aria-label": p.name + " picker" });
    var alpha = el("input", { "class": "sp-input cmd-alpha", type: "number", min: "0", max: "1", step: "0.05", value: "1", "aria-label": p.name + " alpha", title: "alpha 0..1" });
    wrap.appendChild(text); wrap.appendChild(pick); wrap.appendChild(alpha);
    function fromPicker() {
      var a = Math.max(0, Math.min(1, Number(alpha.value)));
      if (!isFinite(a)) a = 1;
      var hex = pick.value;
      if (a < 1) hex += ("0" + Math.round(a * 255).toString(16)).slice(-2);
      text.value = hex;
      text.dispatchEvent(new Event("input", { bubbles: true }));
    }
    pick.addEventListener("input", fromPicker);
    alpha.addEventListener("input", fromPicker);
    function syncPicker() {
      var m = /^#([0-9a-f]{6})([0-9a-f]{2})?$/i.exec(text.value.trim());
      if (!m) return;
      pick.value = "#" + m[1].toLowerCase();
      alpha.value = m[2] ? String(Math.round(parseInt(m[2], 16) / 255 * 100) / 100) : "1";
    }
    text.addEventListener("input", syncPicker);
    return {
      param: p, el: wrap,
      read: function () { var v = text.value.trim(); return v === "" ? { set: false, ok: true } : { set: true, ok: true, value: v }; },
      write: function (v) {
        if (v && typeof v === "object" && "r" in v) {
          text.value = "Color(" + [v.r, v.g, v.b, v.a === undefined ? 1 : v.a].join(", ") + ")";
        } else {
          text.value = v === undefined || v === null ? "" : String(v);
        }
        syncPicker();
      }
    };
  }

  function kindOf(v) {
    if (v === null) return "null";
    if (Array.isArray(v)) return "array[" + v.length + "]";
    if (typeof v === "object") return "object{" + Object.keys(v).length + "}";
    return typeof v;
  }

  // JSON textareas. "array"/"object" must parse to that shape; "any" (the JSON
  // type) parses when it can and otherwise goes as a plain string, which is how
  // the addon takes Godot literals; "schema" must parse and match the schema's
  // top-level shape, with the summary underneath.
  function jsonField(p, want) {
    var wrap = el("div", { "data-param": p.name });
    var ta = el("textarea", { "class": "sp-textarea cmd-json", spellcheck: "false", rows: want === "schema" ? "6" : "3" });
    if (want === "schema" && p.schema_example) ta.placeholder = p.schema_example;
    else if (want === "array") ta.placeholder = '["a", "b"]';
    else if (want === "object") ta.placeholder = '{"key": "value"}';
    else ta.placeholder = 'JSON, or a plain value: 5, "Vector2(1, 2)", #ff0000';
    wrap.appendChild(ta);
    if (want === "schema" && p.schema_summary) {
      var pre = el("pre", { "class": "sp-pre cmd-schema" });
      pre.textContent = p.schema_summary;
      wrap.appendChild(pre);
    }
    var schema = p.schema || null;
    return {
      param: p, el: wrap,
      read: function () {
        var raw = ta.value.trim();
        if (raw === "") return { set: false, ok: true };
        var v, parsed = true;
        try { v = JSON.parse(raw); } catch (e) { parsed = false; v = e.message; }
        if (want === "any") {
          return parsed ? { set: true, ok: true, value: v, note: "→ " + kindOf(v) }
            : { set: true, ok: true, value: ta.value, note: "→ string (not JSON)" };
        }
        if (!parsed) return { set: true, ok: false, note: "JSON: " + v };
        var isArr = Array.isArray(v), isObj = v !== null && typeof v === "object" && !isArr;
        if ((want === "array" || (schema && schema.type === "array")) && !isArr) return { set: true, ok: false, note: "needs a JSON array" };
        if (want === "object" && !isObj) return { set: true, ok: false, note: "needs a JSON object" };
        if (schema && schema.minItems && isArr && v.length < schema.minItems) return { set: true, ok: false, note: "needs at least " + schema.minItems };
        return { set: true, ok: true, value: v, note: "→ " + kindOf(v) };
      },
      write: function (v) {
        if (v === undefined) { ta.value = ""; return; }
        ta.value = want === "any" && typeof v === "string" ? v : JSON.stringify(v, null, 2);
      }
    };
  }

  // --- Form state -------------------------------------------------------------------

  function collectParams() {
    var params = {}, missing = [], bad = [];
    st.fields.forEach(function (f) {
      var r = f.read();
      f.note.textContent = r.note || "";
      f.note.classList.toggle("bad", !r.ok);
      var miss = f.param.required && !r.set;
      f.key.classList.toggle("cmd-missing", miss);
      if (miss) missing.push(f.param.name);
      if (!r.ok) bad.push(f.param.name);
      if (r.set && r.ok) params[f.param.name] = r.value;
    });
    return { params: params, missing: missing, bad: bad };
  }

  function fillForm(params) {
    st.fields.forEach(function (f) { f.write(params ? params[f.param.name] : undefined); });
  }

  function onFormChange() {
    var c = st.selected && st.byMethod[st.selected];
    if (!c) return;
    var form = collectParams();
    var why = "";
    if (!st.connected) why = "editor offline";
    else if (st.running) why = "running…";
    else if (form.missing.length) why = "required: " + form.missing.join(", ");
    else if (form.bad.length) why = "fix: " + form.bad.join(", ");
    var run = $("cmd-run");
    if (run) run.disabled = !!why;
    var w = $("cmd-why");
    if (w) w.textContent = why;
    refreshCLI(c, form.params);
  }

  var cliTimer = null;
  function refreshCLI(c, params) {
    clearTimeout(cliTimer);
    cliTimer = setTimeout(function () {
      var seq = ++st.cliSeq;
      fetch("/panel/commands/cli", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Studio-Token": Studio.token },
        body: JSON.stringify({ method: c.method, params: params, order: c.params.map(function (p) { return p.name; }) })
      }).then(function (r) { return r.json(); }).then(function (body) {
        if (seq !== st.cliSeq || st.selected !== c.method) return;
        st.cli = body.error ? null : body;
        var pre = $("cmd-cli"), notes = $("cmd-cli-notes");
        if (!pre) return;
        pre.textContent = body.error ? body.error.message : body.cli;
        notes.textContent = body.notes && body.notes.length ? body.notes.join(" · ") : "";
      }).catch(function () { /* the server is gone; the offline strip says so */ });
    }, 120);
  }

  // --- Run --------------------------------------------------------------------------

  function run() {
    var c = st.selected && st.byMethod[st.selected];
    if (!c || st.running || !st.connected) return;
    var form = collectParams();
    if (form.missing.length || form.bad.length) return;
    if (c.confirm && !window.confirm("Run " + c.method + "?\n\n" + (c.description || "") +
        "\n\nParams: " + JSON.stringify(form.params))) return;
    st.running = true;
    onFormChange();
    var started = Date.now();
    Studio.call(c.method, form.params).then(function (res) {
      finish(c, form.params, res);
    }).catch(function (e) {
      finish(c, form.params, { error: { code: -1, message: "Studio server not reachable: " + e.message }, ms: Date.now() - started });
    });
  }

  function finish(c, params, res) {
    st.running = false;
    st.result = { method: c.method, res: res, params: params };
    pushHistory({ method: c.method, params: params, ok: !res.error, code: res.error ? res.error.code : undefined, ms: res.ms, ts: Date.now() });
    if (res.error && res.error.code === -1) setConnected(false);
    if (st.selected === c.method) { renderResult(); onFormChange(); }
  }

  // Walk a result for base64 PNG strings: keep them for <img> previews and
  // swap them for a short placeholder in the JSON view.
  function stripImages(v, path, out) {
    if (typeof v === "string") {
      if (v.length > 64 && v.slice(0, PNG_B64.length) === PNG_B64) {
        out.push({ path: path, data: v });
        return "<png base64 · " + Math.round(v.length * 3 / 4 / 1024) + " KB · previewed above>";
      }
      return v;
    }
    if (Array.isArray(v)) return v.map(function (x, i) { return stripImages(x, path + "[" + i + "]", out); });
    if (v && typeof v === "object") {
      var o = {};
      Object.keys(v).forEach(function (k) { o[k] = stripImages(v[k], path ? path + "." + k : k, out); });
      return o;
    }
    return v;
  }

  function renderResult() {
    var box = $("cmd-result");
    if (!box) return;
    var r = st.result;
    if (st.running) { box.innerHTML = '<div class="cmd-result-head"><span class="sp-pane-title">Result</span><span class="sp-busy">running…</span></div>'; return; }
    if (!r || r.method !== st.selected) { box.innerHTML = ""; return; }
    var res = r.res, ms = res.ms === undefined ? null : res.ms;
    var msHTML = ms === null ? "" : '<span class="cmd-ms' + (ms >= 1000 ? " slow" : "") + '">' + esc(ms < 1000 ? ms + "ms" : (ms / 1000).toFixed(1) + "s") + "</span>";
    if (res.error) {
      var e = res.error, d = e.data || {};
      var extra = "";
      if (d.unknown_params && d.declared_params) {
        extra = '<div class="cmd-declared"><span class="sp-dim">declared:</span>' +
          d.declared_params.map(function (n) { return '<span class="sp-chip">' + esc(n) + "</span>"; }).join("") + "</div>";
      }
      var dataKeys = Object.keys(d).filter(function (k) { return k !== "suggestion" && k !== "unknown_params_hint" && k !== "declared_params" && k !== "unknown_params"; });
      var rest = dataKeys.length ? '<pre class="sp-pre cmd-errdata">' + esc(Studio.pretty(pick(d, dataKeys))) + "</pre>" : "";
      box.innerHTML = '<div class="cmd-result-head err"><span class="sp-pane-title">Error</span>' + msHTML +
        '<span class="sp-spacer"></span></div>' + Studio.errorHTML(e) + extra + rest;
      return;
    }
    var imgs = [];
    var shown = stripImages(res.result, "", imgs);
    var text = Studio.pretty(shown);
    var lines = text.split("\n");
    var big = lines.length > BIG_LINES;
    var h = '<div class="cmd-result-head"><span class="sp-pane-title">Result</span>' + msHTML +
      '<span class="sp-dim cmd-why">' + lines.length + " lines</span></div>";
    if (imgs.length) {
      h += '<div class="cmd-imgs">' + imgs.slice(0, 12).map(function (im) {
        return '<figure><img alt="' + esc(im.path) + '" src="data:image/png;base64,' + esc(im.data) + '"><figcaption>' + esc(im.path || "result") + "</figcaption></figure>";
      }).join("") + "</div>";
    }
    h += '<pre class="sp-pre" id="cmd-result-pre">' + esc(big ? lines.slice(0, BIG_LINES).join("\n") : text) + "</pre>";
    if (big) h += '<button class="sp-btn cmd-more" id="cmd-more" type="button">Show all · ' + lines.length + " lines</button>";
    box.innerHTML = h;
    if (big) {
      $("cmd-more").addEventListener("click", function () {
        var pre = $("cmd-result-pre"), btn = $("cmd-more");
        var open = btn.getAttribute("data-open") === "1";
        pre.textContent = open ? lines.slice(0, BIG_LINES).join("\n") : text;
        btn.setAttribute("data-open", open ? "0" : "1");
        btn.textContent = open ? "Show all · " + lines.length + " lines" : "Collapse";
      });
    }
  }

  function pick(o, keys) { var r = {}; keys.forEach(function (k) { r[k] = o[k]; }); return r; }

  // --- Copy -------------------------------------------------------------------------

  function copy(text, btn) {
    if (!text) return;
    var label = btn.textContent;
    function done(ok) {
      btn.textContent = ok ? "Copied" : "Copy failed";
      setTimeout(function () { btn.textContent = label; }, 1200);
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () { done(true); }, function () { done(fallbackCopy(text)); });
    } else {
      done(fallbackCopy(text));
    }
  }

  function fallbackCopy(text) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.style.position = "fixed"; ta.style.left = "-9999px";
    document.body.appendChild(ta);
    ta.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    document.body.removeChild(ta);
    return ok;
  }

  // --- History ------------------------------------------------------------------------

  function loadHistory() {
    try { var h = JSON.parse(localStorage.getItem(HISTORY_KEY) || "[]"); return Array.isArray(h) ? h : []; }
    catch (e) { return []; }
  }

  function saveHistory(h) {
    try { localStorage.setItem(HISTORY_KEY, JSON.stringify(h.slice(0, HISTORY_MAX))); } catch (e) { /* quota or private mode */ }
  }

  function pushHistory(entry) {
    var h = loadHistory();
    h.unshift(entry);
    saveHistory(h);
    renderHistory();
  }

  function clock(ts) {
    var d = new Date(ts);
    return [d.getHours(), d.getMinutes(), d.getSeconds()].map(function (n) { return ("0" + n).slice(-2); }).join(":");
  }

  function renderHistory() {
    var box = $("cmd-history");
    if (!box) return;
    var h = loadHistory();
    $("cmd-hist-count").textContent = String(h.length);
    if (!h.length) { box.innerHTML = '<div class="sp-empty">No runs yet. Pick a command and press RUN.</div>'; return; }
    box.innerHTML = h.map(function (e, i) {
      var p = e.params ? JSON.stringify(e.params) : "{}";
      return '<div class="cmd-hrow' + (e.ok ? "" : " err") + '" data-h="' + i + '" title="' + esc(p) + '">' +
        '<span class="cmd-hmethod">' + esc(e.method) + "</span>" +
        '<span class="cmd-hside">' + (e.ok ? '<span class="sp-chip ok">ok</span>' : '<span class="err-chip">ERR ' + esc(e.code === undefined ? "" : e.code) + "</span>") +
        '<button class="sp-btn cmd-rerun" type="button" data-rerun="' + i + '">Re-run</button></span>' +
        '<span class="cmd-hmeta">' + esc(clock(e.ts)) + " · " + esc(e.ms === undefined ? "—" : e.ms + "ms") + " · " + esc(p === "{}" ? "no params" : p) + "</span></div>";
    }).join("");
  }

  function useHistory(i, andRun) {
    var e = loadHistory()[i];
    if (!e) return;
    if (!st.byMethod[e.method]) {
      st.pending = { method: e.method, params: e.params };
      return;
    }
    select(e.method, e.params || {});
    if (andRun) run();
  }

  // --- NodePath datalist (the edited scene's paths) --------------------------------------

  var pathsAt = 0;
  function loadNodePaths(force) {
    if (!st.connected) return;
    if (!force && Date.now() - pathsAt < 3000) return;
    pathsAt = Date.now();
    Studio.call("scene.tree", {}).then(function (res) {
      var dl = $("cmd-nodepaths");
      if (!dl) return;
      if (res.error || !res.result || !res.result.tree) { dl.innerHTML = ""; return; }
      var out = [];
      (function walk(n) {
        if (!n || out.length > 2000) return;
        if (n.path !== undefined) out.push({ path: n.path, type: n.type });
        (n.children || []).forEach(walk);
      })(res.result.tree);
      dl.innerHTML = out.map(function (n) { return '<option value="' + esc(n.path) + '">' + esc(n.type || "") + "</option>"; }).join("");
    }).catch(function () { /* the server is gone; the offline strip says so */ });
  }

  // --- Connection ------------------------------------------------------------------------

  function setConnected(on) {
    st.connected = !!on;
    var strip = $("cmd-offline");
    if (strip) strip.hidden = st.connected;
    onFormChange();
  }

  // --- Wiring ----------------------------------------------------------------------------

  function bind(root) {
    var search = $("cmd-search");
    search.addEventListener("input", function () {
      st.query = search.value;
      st.active = -1;
      renderList();
      if (st.query.trim()) setActive(bestHit(st.query.trim().toLowerCase()));
    });
    search.addEventListener("keydown", function (e) {
      if (e.key === "ArrowDown") { e.preventDefault(); setActive(st.active + 1); }
      else if (e.key === "ArrowUp") { e.preventDefault(); setActive(st.active - 1); }
      else if (e.key === "Enter") {
        e.preventDefault();
        var m = st.visible[st.active < 0 ? 0 : st.active];
        if (m) select(m);
      } else if (e.key === "Escape") {
        search.value = ""; st.query = ""; renderList();
      }
    });

    $("cmd-list").addEventListener("click", function (e) {
      var g = e.target.closest(".cmd-group");
      if (g && !st.query) {
        var name = g.getAttribute("data-group");
        st.collapsed[name] = !st.collapsed[name];
        renderList();
        return;
      }
      var row = e.target.closest(".cmd-row");
      if (row) select(row.getAttribute("data-method"));
    });

    var center = $("cmd-center");
    center.addEventListener("input", function (e) { if (e.target.closest("#cmd-form")) onFormChange(); });
    center.addEventListener("change", function (e) { if (e.target.closest("#cmd-form")) onFormChange(); });
    center.addEventListener("keydown", function (e) {
      // Ctrl/Cmd+Enter runs from anywhere in the form.
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey) && e.target.closest("#cmd-form")) { e.preventDefault(); run(); }
    });
    center.addEventListener("click", function (e) {
      var t = e.target.closest("button");
      if (!t) return;
      if (t.id === "cmd-run") run();
      else if (t.id === "cmd-copy-cli") copy(st.cli && st.cli.cli, t);
      else if (t.id === "cmd-copy-rpc") copy(st.cli && st.cli.jsonrpc, t);
      else if (t.id === "cmd-reset") { fillForm(null); onFormChange(); }
    });

    $("cmd-history").addEventListener("click", function (e) {
      var rr = e.target.closest("[data-rerun]");
      if (rr) { useHistory(+rr.getAttribute("data-rerun"), true); return; }
      var row = e.target.closest(".cmd-hrow");
      if (row) useHistory(+row.getAttribute("data-h"), false);
    });
    $("cmd-hist-clear").addEventListener("click", function () { saveHistory([]); renderHistory(); });

    // List keyboard nav also works with focus outside the search box.
    root.addEventListener("keydown", function (e) {
      var tag = (e.target.tagName || "").toLowerCase();
      if (tag === "input" || tag === "textarea" || tag === "select") return;
      if (e.key === "ArrowDown") { e.preventDefault(); setActive(st.active + 1); }
      else if (e.key === "ArrowUp") { e.preventDefault(); setActive(st.active - 1); }
      else if (e.key === "Enter" && st.active >= 0 && e.target.tagName !== "BUTTON") { e.preventDefault(); select(st.visible[st.active]); }
    });
  }

  // "/" focuses the search box while the COMMANDS tab is showing.
  document.addEventListener("keydown", function (e) {
    if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey) return;
    var sec = $("panel-commands");
    if (!sec || sec.style.display === "none" || !$("cmd-search")) return;
    var tag = (e.target.tagName || "").toLowerCase();
    if (tag === "input" || tag === "textarea" || tag === "select" || e.target.isContentEditable) return;
    e.preventDefault();
    $("cmd-search").focus();
    $("cmd-search").select();
  });

  // A preselected command from the URL (fills the form; never runs).
  function readURLPreselect() {
    var q;
    try { q = new URLSearchParams(location.search); } catch (e) { return null; }
    var m = q.get("cmd");
    if (!m) return null;
    var params = null;
    if (q.get("params")) { try { params = JSON.parse(q.get("params")); } catch (e) { params = null; } }
    return { method: m, params: params };
  }

  Studio.onShow("commands", function () {
    var root = $("cmd-root");
    if (!root) return;
    if (st.root !== root) {
      st.root = root;
      st.connected = !!Studio.state.connected;
      bind(root);
      st.pending = readURLPreselect();
      renderHistory();
      renderCounts();
      renderDetail();
      setConnected(st.connected);
    }
    st.shown = true;
    loadCatalog();
    if (st.selected) loadNodePaths();
  });

  Studio.on("connection", function (d) {
    var was = st.connected;
    if (!st.root) { st.connected = !!d.connected; return; }
    setConnected(!!d.connected);
    // Reconnected: the editor may have restarted with other commands.
    if (d.connected && !was) {
      var sec = $("panel-commands");
      if (sec && sec.style.display !== "none") { loadCatalog(); loadNodePaths(true); }
    }
  });

  // The edited scene changed: refresh the NodePath suggestions while visible.
  var actTimer = null;
  Studio.on("activity", function (ev) {
    if (!st.root || !ev || (ev.type !== "scene_changed" && ev.type !== "edit" && ev.type !== "history")) return;
    var sec = $("panel-commands");
    if (!sec || sec.style.display === "none") return;
    clearTimeout(actTimer);
    actTimer = setTimeout(function () { loadNodePaths(true); }, 800);
  });
})();
