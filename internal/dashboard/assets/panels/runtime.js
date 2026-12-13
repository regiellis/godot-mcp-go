// runtime panel script (Studio). Owned by panel_runtime.go.
//
// The running game's workspace. One sequential refresh loop (tick) drives every
// poll, so no two polls are ever in flight from the loop at once: each tick runs
// its jobs one after another (errors, playtest counters, then, with AUTO-REFRESH
// on, the viewport, the selected node and, every fifth tick, the tree) and only
// then schedules the next. The loop runs only while the tab is displayed, the
// browser tab is visible, the editor is online and the game is playing. Manual
// refreshes share the loop's in-flight guard per resource (single()).
(function () {
  "use strict";

  var S = window.Studio;
  var HISTORY_KEY = "studio.runtime.evalHistory";
  var HISTORY_MAX = 12;
  var ERRORS_MAX = 200;

  var st = {
    bound: false,
    online: false,
    playing: false,
    // tree and inspector
    tree: null, treeErr: null, treeCount: 0,
    fold: {},               // path -> collapsed (overrides the depth default)
    selected: null,         // node path in the running scene
    props: null, propsErr: null, propType: "",
    propNote: null,         // {prop, err} refusal shown under its row, or {prop, ok}
    editing: false,         // a property input has focus: auto-refresh leaves it alone
    // viewport
    shotUrl: null, shotErr: null, shotMeta: "",
    // input
    actions: null, actionsErr: null,
    // errors
    errors: [], errSeq: null, errErr: null,
    // playtest
    recording: false, ptStatus: null, ptChecked: false,
    // loop
    timer: null, ticking: false, tickN: 0, lastTick: 0,
    scenesLoaded: false,
    history: loadHistory()
  };

  function $(id) { return document.getElementById(id); }
  function esc(s) { return S.esc(s); }
  function section() { return $("panel-runtime"); }
  function auto() { var el = $("rt-auto"); return !!(el && el.checked); }
  function interval() { var el = $("rt-interval"); return el ? (+el.value || 2000) : 2000; }
  function clock(d) { return (d || new Date()).toTimeString().slice(0, 8); }
  function json(v) { try { return JSON.stringify(v); } catch (e) { return String(v); } }

  function loadHistory() {
    try { var h = JSON.parse(localStorage.getItem(HISTORY_KEY) || "[]"); return Array.isArray(h) ? h : []; }
    catch (e) { return []; }
  }
  function saveHistory() {
    try { localStorage.setItem(HISTORY_KEY, JSON.stringify(st.history)); } catch (e) { /* storage off */ }
  }

  var EMPTY_PLAY = '<div class="sp-empty">Start the game: PLAY above, or <code>swallowtail scene play</code>.</div>';

  // --- Calls ------------------------------------------------------------------

  // call wraps Studio.call: a Studio server that cannot be reached becomes a
  // code -1 error like an unreachable editor, and a debugger break anywhere
  // raises the RESUME strip.
  function call(method, params) {
    return S.call(method, params).catch(function () {
      return { error: { code: -1, message: "Studio server not reachable" } };
    }).then(function (res) {
      noteBreak(res && res.error);
      return res || { error: { code: -1, message: "empty answer" } };
    });
  }

  function noteBreak(err) {
    if (!err || !err.data || !err.data.debugger_breaked) return;
    $("rt-break-reason").textContent = err.data.break_reason || "";
    $("rt-break").hidden = false;
  }

  var inflight = {};
  // single(key, fn): one in-flight run per resource; a second caller shares it.
  function single(key, fn) {
    if (inflight[key]) return inflight[key];
    var p = Promise.resolve().then(fn).catch(function (e) { console.error("runtime", key, e); })
      .then(function (v) { delete inflight[key]; return v; });
    inflight[key] = p;
    return p;
  }

  function delay(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }

  // --- Visibility and the loop -------------------------------------------------

  function shown() {
    var sec = section();
    return !!(sec && st.bound && sec.style.display !== "none" && document.visibilityState !== "hidden");
  }
  function live() { return shown() && st.online && st.playing; }

  function schedule(ms) {
    clearTimeout(st.timer);
    st.timer = null;
    if (!live()) { renderTick(); return; }
    st.timer = setTimeout(tick, ms);
  }

  function tick() {
    st.timer = null;
    if (!live() || st.ticking) return;
    st.ticking = true;
    var jobs = [pollErrors];
    if (st.recording || !st.ptChecked) jobs.push(pollPlaytest);
    if (auto()) {
      jobs.push(refreshShot);
      if (st.selected && !st.editing) jobs.push(function () { return loadProps(); });
      if (st.tickN % 5 === 0 || !st.tree) jobs.push(loadTree);
    }
    st.tickN++;
    jobs.reduce(function (p, job) {
      return p.then(function () { return live() ? job() : null; });
    }, Promise.resolve()).catch(function (e) { console.error("runtime tick", e); }).then(function () {
      st.ticking = false;
      st.lastTick = Date.now();
      schedule(interval());
    });
  }

  function restartLoop() { schedule(0); }

  // --- State transitions --------------------------------------------------------

  function setOnline(on) {
    if (st.online === on) return;
    st.online = on;
    if (on && !st.actions) loadActions();
    if (on && !st.scenesLoaded) loadScenes();
    renderAll();
    restartLoop();
  }

  function setPlaying(on) {
    if (st.playing === on) return;
    st.playing = on;
    if (on) {
      // A fresh run: its error sequence starts over, and so does its tree.
      st.errors = []; st.errSeq = null; st.errErr = null;
      st.tree = null; st.treeErr = null; st.props = null; st.propsErr = null; st.propNote = null;
      st.ptChecked = false; st.recording = false; st.ptStatus = null;
      st.tickN = 0;
    } else {
      st.recording = false;
      $("rt-break").hidden = true;
      dropShot();
    }
    renderAll();
    // Give a just-started game a moment to boot its IPC before the first hop.
    schedule(on ? 800 : 0);
  }

  function seed() {
    return fetch("/api/state", { cache: "no-store" }).then(function (r) { return r.json(); }).then(function (s) {
      st.online = !!s.connected;
      st.playing = !!(s.connected && s.playing);
    }).catch(function () { st.online = false; });
  }

  // --- Tree ------------------------------------------------------------------------

  function loadTree() {
    return single("tree", function () {
      return call("runtime.tree", {}).then(function (res) {
        if (res.error) { st.treeErr = res.error; }
        else { st.treeErr = null; st.tree = (res.result && res.result.tree) || null; }
        renderTree();
      });
    });
  }

  function collapsed(path, depth) {
    return Object.prototype.hasOwnProperty.call(st.fold, path) ? st.fold[path] : depth >= 3;
  }

  function renderTree() {
    var el = $("rt-tree");
    var sub = $("rt-tree-sub");
    sub.textContent = "";
    if (!st.online) { el.innerHTML = '<div class="sp-empty">&#8212;</div>'; return; }
    if (!st.playing) { el.innerHTML = EMPTY_PLAY; return; }
    if (st.treeErr) { el.innerHTML = S.errorHTML(st.treeErr); return; }
    if (!st.tree) { el.innerHTML = '<div class="sp-busy rt-pad">reading runtime.tree&hellip;</div>'; return; }
    var rows = [];
    var count = 0;
    (function walk(n, depth) {
      count++;
      var kids = n.children || [];
      var path = n.path || ".";
      var fold = kids.length ? collapsed(path, depth) : false;
      rows.push('<div class="sp-row clickable rt-node' + (path === st.selected ? " selected" : "") +
        '" data-path="' + esc(path) + '" style="padding-left:' + (6 + depth * 14) + 'px" title="' + esc(path) + '">' +
        '<span class="rt-twist"' + (kids.length ? ' data-twist="1"' : "") + ">" +
        (kids.length ? (fold ? "&#9656;" : "&#9662;") : "") + "</span>" +
        '<span class="rt-name">' + esc(n.name) + '</span><span class="sp-dim rt-type">' + esc(n.type) + "</span></div>");
      if (!fold) kids.forEach(function (k) { walk(k, depth + 1); });
      else (function countAll(c) { c.forEach(function (k) { count++; countAll(k.children || []); }); })(kids);
    })(st.tree, 0);
    st.treeCount = count;
    sub.textContent = count + (count === 1 ? " node" : " nodes");
    el.innerHTML = rows.join("");
  }

  // --- Inspector ----------------------------------------------------------------------

  function select(path) {
    if (st.selected !== path) { st.props = null; st.propsErr = null; st.propNote = null; }
    st.selected = path;
    $("rt-call-node").value = path;
    renderTree();
    renderProps();
    loadProps();
  }

  function loadProps() {
    var path = st.selected;
    if (!path) return Promise.resolve();
    return single("props", function () {
      return call("runtime.get", { node_path: path }).then(function (res) {
        if (st.selected !== path) return; // the selection moved on while this was in flight
        if (res.error) { st.propsErr = res.error; }
        else { st.propsErr = null; st.props = (res.result && res.result.properties) || {}; st.propType = (res.result && res.result.type) || ""; }
        if (!st.editing) renderProps();
      });
    });
  }

  function renderProps() {
    var el = $("rt-props");
    var sub = $("rt-insp-sub");
    sub.textContent = st.selected ? st.selected + (st.propType ? " · " + st.propType : "") : "";
    if (!st.online) { el.innerHTML = ""; return; }
    if (!st.playing) { el.innerHTML = ""; return; }
    if (!st.selected) { el.innerHTML = '<div class="sp-empty">Click a node in the game tree to read its live properties.</div>'; return; }
    if (st.propsErr && !st.props) { el.innerHTML = S.errorHTML(st.propsErr); return; }
    if (!st.props) { el.innerHTML = '<div class="sp-busy rt-pad">reading runtime.get&hellip;</div>'; return; }
    var filter = ($("rt-prop-filter").value || "").toLowerCase();
    var keys = Object.keys(st.props).sort();
    var html = [];
    var shownN = 0;
    if (st.propsErr) html.push('<div class="rt-span">' + S.errorHTML(st.propsErr) + "</div>");
    keys.forEach(function (k) {
      if (filter && k.toLowerCase().indexOf(filter) < 0) return;
      shownN++;
      var v = json(st.props[k]);
      html.push('<div class="k" title="' + esc(k) + '">' + esc(k) + "</div>" +
        '<div class="v"><input class="sp-input rt-val rt-ctl rt-play-only" data-prop="' + esc(k) + '" value="' + esc(v) +
        '" data-orig="' + esc(v) + '" spellcheck="false" autocomplete="off"></div>');
      if (st.propNote && st.propNote.prop === k) {
        html.push('<div class="rt-span">' + (st.propNote.err ? S.errorHTML(st.propNote.err)
          : '<div class="rt-ok">' + esc(st.propNote.ok) + "</div>") + "</div>");
      }
    });
    if (!shownN) html.push('<div class="rt-span sp-empty">No property matches "' + esc(filter) + '".</div>');
    el.innerHTML = '<div class="sp-kv rt-kv">' + html.join("") + "</div>";
    applyDisabled();
  }

  // parseValue reads an edited value as JSON, and anything that is not JSON as
  // a plain string (so Vector2(1, 2) or #ff0000 go to the addon's own parser).
  function parseValue(text) {
    try { return JSON.parse(text); } catch (e) { return text; }
  }

  function setProp(input) {
    var prop = input.getAttribute("data-prop");
    var path = st.selected;
    var text = input.value;
    if (text === input.getAttribute("data-orig")) return;
    input.disabled = true;
    call("runtime.set", { node_path: path, property: prop, value: parseValue(text) }).then(function (res) {
      if (st.selected !== path) return;
      st.propNote = res.error ? { prop: prop, err: res.error }
        : { prop: prop, ok: "set " + json(res.result && res.result.old_value) + " → " + json(res.result && res.result.new_value) + "  " + res.ms + "ms" };
      st.editing = false;
      return loadProps(); // re-read after every write, refused or not
    }).then(function () { renderProps(); });
  }

  // --- Call method --------------------------------------------------------------------

  function callMethod(ev) {
    ev.preventDefault();
    var out = $("rt-call-out");
    var node = $("rt-call-node").value.trim();
    var method = $("rt-call-method").value.trim();
    var argsText = $("rt-call-args").value.trim();
    if (!node || !method) { out.innerHTML = '<div class="sp-error">Give a node path and a method name.</div>'; return; }
    var params = { node_path: node, method: method };
    if (argsText) {
      var args;
      try { args = JSON.parse(argsText); } catch (e) { args = null; }
      if (!Array.isArray(args)) { out.innerHTML = '<div class="sp-error">args must be a JSON array, e.g. ["hello", 2]</div>'; return; }
      params.args = args;
    }
    out.innerHTML = '<div class="sp-busy rt-pad">calling ' + esc(method) + "&hellip;</div>";
    call("runtime.call", params).then(function (res) {
      if (res.error) { out.innerHTML = S.errorHTML(res.error); return; }
      out.innerHTML = '<div class="rt-meta">' + esc(node) + "." + esc(method) + "() &rarr; " + res.ms + "ms</div>" +
        '<pre class="sp-pre">' + esc(S.pretty(res.result && res.result.result)) + "</pre>";
      if (node === st.selected) loadProps();
    });
  }

  // --- Viewport -------------------------------------------------------------------------

  function dropShot() {
    if (st.shotUrl) URL.revokeObjectURL(st.shotUrl);
    st.shotUrl = null; st.shotErr = null; st.shotMeta = "";
  }

  function refreshShot() {
    return single("shot", function () {
      var half = $("rt-half").checked ? 1 : 0;
      return fetch("/panel/runtime/screenshot?half=" + half, {
        method: "POST", headers: { "X-Studio-Token": S.token }, cache: "no-store"
      }).then(function (r) {
        var ct = r.headers.get("Content-Type") || "";
        if (ct.indexOf("image/png") === 0) {
          var w = r.headers.get("X-Runtime-Width"), h = r.headers.get("X-Runtime-Height");
          var black = r.headers.get("X-Runtime-Black-Frame") === "true";
          var ms = r.headers.get("X-Runtime-Ms");
          return r.blob().then(function (b) {
            if (!st.playing) return;
            var old = st.shotUrl;
            st.shotUrl = URL.createObjectURL(b);
            st.shotErr = null;
            st.shotMeta = w + "×" + h + (half ? " half" : "") + " · " + ms + "ms · " + clock() + (black ? "  BLACK FRAME" : "");
            renderShot();
            if (old) setTimeout(function () { URL.revokeObjectURL(old); }, 1000);
          });
        }
        return r.json().then(function (j) { st.shotErr = j.error || { code: r.status, message: "unexpected answer" }; noteBreak(st.shotErr); renderShot(); });
      }).catch(function () { st.shotErr = { code: -1, message: "Studio server not reachable" }; renderShot(); });
    });
  }

  function renderShot() {
    var img = $("rt-shot"), msg = $("rt-shot-msg"), sub = $("rt-shot-sub");
    var black = st.shotMeta.indexOf("BLACK FRAME") >= 0;
    sub.innerHTML = esc(st.shotMeta.replace("  BLACK FRAME", "")) + (black ? ' <span class="rt-warn">BLACK FRAME</span>' : "");
    if (!st.online || !st.playing) {
      img.hidden = true; img.removeAttribute("src");
      msg.innerHTML = st.online ? EMPTY_PLAY : '<div class="sp-empty">&#8212;</div>';
      return;
    }
    if (st.shotUrl) { if (img.getAttribute("src") !== st.shotUrl) img.src = st.shotUrl; img.hidden = false; }
    else img.hidden = true;
    if (st.shotErr) msg.innerHTML = S.errorHTML(st.shotErr);
    else if (!st.shotUrl) msg.innerHTML = '<div class="sp-busy rt-pad">capturing runtime.screenshot&hellip;</div>';
    else msg.innerHTML = "";
  }

  // --- Input ----------------------------------------------------------------------------

  function loadActions() {
    return fetch("/panel/runtime/actions", { cache: "no-store" }).then(function (r) { return r.json(); }).then(function (j) {
      if (j.error) { st.actionsErr = j.error; st.actions = null; }
      else { st.actionsErr = null; st.actions = j.actions || []; }
      renderInput();
    }).catch(function () { st.actionsErr = { code: -1, message: "Studio server not reachable" }; renderInput(); });
  }

  // Input goes through one queue so a release never overtakes its press. The
  // game holds one input payload at a time and refuses a second it has not read
  // yet; that refusal is backpressure, so it is retried briefly.
  var inputQ = Promise.resolve();
  function sendInput(method, params) {
    var run = function () {
      var attempt = function (n) {
        return call(method, params).then(function (res) {
          var busy = res.error && /has not read the previous input payload/.test(res.error.message || "");
          if (busy && n < 4 && $("rt-break").hidden) return delay(60).then(function () { return attempt(n + 1); });
          return res;
        });
      };
      return attempt(0).then(function (res) {
        var out = $("rt-input-out");
        if (res.error) {
          var hint = "";
          var d = res.error.data || {};
          if (d.field === "keycode" && d.suggestion) {
            hint = '<button class="rt-link" type="button" data-usekey="' + esc(d.suggestion) + '">USE ' + esc(d.suggestion) + "</button>";
          }
          out.innerHTML = S.errorHTML(res.error) + hint;
        } else {
          out.innerHTML = '<div class="rt-meta">' + esc(method) + " " + esc(describeInput(params)) + "  " + res.ms + "ms</div>";
        }
        return res;
      });
    };
    inputQ = inputQ.then(run, run);
    return inputQ;
  }

  function describeInput(p) {
    if (p.action !== undefined) return p.action + (p.pressed === false ? " release" : " press");
    return p.keycode || "";
  }

  function renderInput() {
    var el = $("rt-actions");
    if (!st.online) { el.innerHTML = '<div class="sp-empty">&#8212;</div>'; return; }
    if (!st.playing) { el.innerHTML = EMPTY_PLAY; return; }
    if (st.actionsErr) { el.innerHTML = S.errorHTML(st.actionsErr); return; }
    if (!st.actions) { el.innerHTML = '<div class="sp-busy rt-pad">reading input_map.get_actions&hellip;</div>'; return; }
    if (!st.actions.length) {
      el.innerHTML = '<div class="sp-empty">The project has no input actions. Add one: <code>swallowtail input_map add_action --action jump</code>, or use the key field below.</div>';
      return;
    }
    el.innerHTML = st.actions.map(function (a) {
      return '<div class="rt-act">' +
        '<button class="sp-btn rt-hold rt-ctl rt-play-only" type="button" data-action="' + esc(a.name) + '" title="hold to press, release to let go">' + esc(a.name) + "</button>" +
        '<span class="sp-dim rt-bind">' + esc((a.bindings || []).join(", ")) + "</span>" +
        '<button class="sp-btn rt-tap rt-ctl rt-play-only" type="button" data-tap="' + esc(a.name) + '">TAP</button></div>';
    }).join("");
    applyDisabled();
  }

  function bindHold(container) {
    var held = null; // {btn, action, pointer}
    function release() {
      if (!held) return;
      var h = held; held = null;
      h.btn.classList.remove("held");
      sendInput("input.action", { action: h.action, pressed: false });
    }
    container.addEventListener("pointerdown", function (e) {
      var btn = e.target.closest(".rt-hold");
      if (!btn || btn.disabled || e.button !== 0) return;
      e.preventDefault();
      release();
      held = { btn: btn, action: btn.getAttribute("data-action") };
      btn.classList.add("held");
      try { btn.setPointerCapture(e.pointerId); } catch (err) { /* not capturable */ }
      sendInput("input.action", { action: held.action, pressed: true });
    });
    container.addEventListener("pointerup", release);
    container.addEventListener("pointercancel", release);
    container.addEventListener("lostpointercapture", release);
    window.addEventListener("blur", release);
    container.addEventListener("click", function (e) {
      var tap = e.target.closest(".rt-tap");
      if (!tap || tap.disabled) return;
      var a = tap.getAttribute("data-tap");
      sendInput("input.action", { action: a, pressed: true });
      sendInput("input.action", { action: a, pressed: false });
    });
  }

  function tapKey(ev) {
    ev.preventDefault();
    var key = $("rt-key").value.trim();
    if (!key) { $("rt-input-out").innerHTML = '<div class="sp-error">Name a key, e.g. KEY_SPACE.</div>'; return; }
    sendInput("input.tap", { keycode: key });
  }

  // --- Eval -----------------------------------------------------------------------------

  function runEval() {
    var code = $("rt-code").value;
    if (!code.trim()) return;
    var out = $("rt-eval-out");
    var btn = $("rt-eval");
    st.history = [code].concat(st.history.filter(function (h) { return h !== code; })).slice(0, HISTORY_MAX);
    saveHistory();
    renderHistory();
    btn.disabled = true;
    $("rt-eval-ms").textContent = "running…";
    out.innerHTML = "";
    call("runtime.eval", { code: code }).then(function (res) {
      btn.disabled = false;
      applyDisabled();
      $("rt-eval-ms").textContent = res.ms !== undefined ? res.ms + "ms" : "";
      var html = [];
      if (res.error) {
        html.push(S.errorHTML(res.error));
        var partial = res.error.data && res.error.data.output;
        if (partial && partial.length) html.push('<div class="rt-meta">output before the error</div><pre class="sp-pre">' + esc(partial.join("\n")) + "</pre>");
      } else {
        var r = res.result || {};
        var output = r.output || [];
        html.push(output.length ? '<pre class="sp-pre">' + esc(output.join("\n")) + "</pre>" : '<div class="rt-meta">no output (call emit(value) to return data)</div>');
        if (Object.prototype.hasOwnProperty.call(r, "returned")) {
          html.push('<div class="rt-returned"><span class="sp-label">returned</span> <span class="rt-mono">' + esc(r.returned) + "</span></div>");
        }
        if ((r.errors || []).length) {
          html.push('<div class="rt-meta">logged while it ran</div>' + r.errors.map(function (e) {
            return errorRow(e, e.line ? "line " + e.line + " of your code" : "");
          }).join(""));
        }
      }
      out.innerHTML = html.join("");
    });
  }

  function renderHistory() {
    var el = $("rt-history");
    if (!st.history.length) { el.innerHTML = ""; return; }
    el.innerHTML = '<div class="rt-meta">history</div>' + st.history.map(function (h, i) {
      var first = h.split("\n")[0];
      var more = h.indexOf("\n") >= 0 ? " …" : "";
      return '<div class="sp-row clickable rt-hist" data-i="' + i + '" title="' + esc(h) + '">' + esc(first) + '<span class="sp-dim">' + more + "</span></div>";
    }).join("");
  }

  // --- Errors ---------------------------------------------------------------------------

  function pollErrors() {
    return single("errors", function () {
      var params = {};
      if (st.errSeq !== null) params.since_seq = st.errSeq;
      return call("runtime.errors", params).then(function (res) {
        if (res.error) { st.errErr = res.error; renderErrors(); return; }
        st.errErr = null;
        var r = res.result || {};
        var next = typeof r.next_seq === "number" ? r.next_seq : null;
        if (st.errSeq !== null && next !== null && next < st.errSeq) {
          // The game restarted under us: its sequence began again. Read it whole.
          st.errSeq = null; st.errors = [];
          return pollErrors();
        }
        var got = (r.errors || []).slice().reverse();
        if (got.length) st.errors = got.concat(st.errors).slice(0, ERRORS_MAX);
        if (next !== null) st.errSeq = next;
        renderErrors();
      });
    });
  }

  function clearErrors() {
    call("runtime.errors", { clear: true }).then(function (res) {
      if (res.error) { st.errErr = res.error; renderErrors(); return; }
      st.errors = [];
      var next = res.result && res.result.next_seq;
      if (typeof next === "number") st.errSeq = next;
      renderErrors();
    });
  }

  function renderErrors() {
    var el = $("rt-errors");
    var sub = $("rt-err-sub");
    sub.textContent = st.errors.length ? st.errors.length + (st.playing ? "" : " · last run") : "";
    var head = st.errErr ? S.errorHTML(st.errErr) : "";
    if (!st.errors.length) {
      var empty;
      if (!st.online) empty = '<div class="sp-empty">&#8212;</div>';
      else if (!st.playing) empty = '<div class="sp-empty">The error feed reads the running game. Start it: PLAY above, or <code>swallowtail scene play</code>.</div>';
      else if (st.errSeq === null && !st.errErr) empty = '<div class="sp-busy rt-pad">reading runtime.errors&hellip;</div>';
      else empty = '<div class="sp-empty rt-quiet">No runtime errors this run.</div>';
      el.innerHTML = head + empty;
      return;
    }
    el.innerHTML = head + st.errors.map(function (e) {
      // The top backtrace frame names the script line; the logger's own
      // file:line is often the engine's C++ (push_error lives there).
      var bt = (e.backtrace || [])[0];
      var at = bt ? bt["function"] + "  " + bt.file + ":" + bt.line
        : [e["function"], e.file ? e.file + (e.line ? ":" + e.line : "") : ""].filter(Boolean).join("  ");
      return errorRow(e, (e.kind && e.kind !== "warning" ? e.kind + "  " : "") + at, e.seq);
    }).join("");
  }

  // errorRow renders one logged error or warning in the TIMELINE's error-row
  // grammar: a red wash and left rule (warn orange for a warning), the seq when
  // known, the chip, the message, and a detail line.
  function errorRow(e, detail, seq) {
    var warn = e.kind === "warning";
    return '<div class="rt-err' + (warn ? " is-warn" : "") + '">' +
      '<div class="rt-err-main"><span class="rt-err-seq">' + (seq !== undefined ? "#" + esc(seq) : "") + "</span>" +
      '<span class="' + (warn ? "rt-warntag" : "chip-errtag") + '">' + (warn ? "WARN" : "ERR") + "</span>" +
      '<span class="rt-err-msg">' + esc(e.message || e.code) + "</span></div>" +
      (detail ? '<div class="rt-err-detail">' + esc(detail) + "</div>" : "") + "</div>";
  }

  // --- Playtest -------------------------------------------------------------------------

  function pollPlaytest() {
    return single("pt", function () {
      return call("playtest.status", {}).then(function (res) {
        st.ptChecked = true;
        if (res.error) return;
        var r = res.result || {};
        st.recording = !!r.recording;
        st.ptStatus = r.recording ? r : null;
        renderPlaytest();
      });
    });
  }

  function ptKV(pairs) {
    return '<div class="sp-kv rt-kv rt-pt-kv">' + pairs.map(function (p) {
      return '<div class="k">' + esc(p[0]) + '</div><div class="v">' + esc(p[1]) + "</div>";
    }).join("") + "</div>";
  }
  function num(v, d) { return typeof v === "number" ? (d ? v.toFixed(d) : String(Math.round(v))) : "—"; }

  function renderPlaytest(summaryHTML) {
    var out = $("rt-pt-out");
    var sub = $("rt-pt-sub");
    sub.innerHTML = st.recording ? '<span class="rt-rec">RECORDING</span>' : "";
    if (summaryHTML !== undefined) { out.innerHTML = summaryHTML; return; }
    if (!st.recording || !st.ptStatus) {
      if (!out.getAttribute("data-summary")) {
        out.innerHTML = st.playing ? '<div class="sp-empty rt-quiet">Not recording. Saved sessions open in PLAYTESTS, or <code>swallowtail playtest report --latest</code>.</div>' : "";
      }
      return;
    }
    out.removeAttribute("data-summary");
    var s = st.ptStatus;
    var rf = s.recent_frames || {};
    out.innerHTML = ptKV([
      ["session", s.name || ""],
      ["elapsed", num((s.elapsed_ms || 0) / 1000, 1) + "s"],
      ["section", s.section || "—"],
      ["frames", num(s.frames)],
      ["fps", num(s.fps)],
      ["frame avg / max", num(rf.avg_ms, 2) + " / " + num(rf.max_ms, 2) + " ms"],
      ["marks", num(s.marks)],
      ["inputs", num(s.inputs)],
      ["events", num(s.events)],
      ["errors", num(s.errors)]
    ]);
  }

  function ptStart() {
    var name = $("rt-pt-name").value.trim();
    var params = name ? { name: name } : {};
    call("playtest.start", params).then(function (res) {
      if (res.error) { renderPlaytest(S.errorHTML(res.error)); return; }
      st.recording = true;
      $("rt-pt-out").removeAttribute("data-summary");
      return pollPlaytest();
    });
  }

  function ptMark() {
    var label = $("rt-pt-label").value.trim() || ("mark " + (((st.ptStatus && st.ptStatus.marks) || 0) + 1));
    call("playtest.mark", { label: label }).then(function (res) {
      if (res.error) { renderPlaytest(S.errorHTML(res.error)); return; }
      $("rt-pt-label").value = "";
      return pollPlaytest();
    });
  }

  function ptStop() {
    return call("playtest.stop", {}).then(function (res) {
      if (res.error) { renderPlaytest(S.errorHTML(res.error)); return res; }
      st.recording = false; st.ptStatus = null;
      var r = res.result || {};
      var f = r.frames || {};
      var out = $("rt-pt-out");
      out.setAttribute("data-summary", "1");
      renderPlaytest('<div class="rt-meta">saved ' + esc(r.path || "") + "</div>" + ptKV([
        ["duration", num((r.duration_ms || 0) / 1000, 1) + "s"],
        ["frames", num(f.count)],
        ["avg fps", num(f.avg_fps, 1)],
        ["p50 / p95 / p99", num(f.p50_ms, 2) + " / " + num(f.p95_ms, 2) + " / " + num(f.p99_ms, 2) + " ms"],
        ["marks", num(r.marks)],
        ["errors", num(r.errors)]
      ]) + '<div class="sp-empty rt-quiet">Report: <code>' + esc(r.next || "swallowtail playtest report --latest") + "</code></div>");
      return res;
    });
  }

  // --- Play / stop ----------------------------------------------------------------------

  function loadScenes() {
    st.scenesLoaded = true;
    return fetch("/panel/runtime/scenes", { cache: "no-store" }).then(function (r) { return r.json(); }).then(function (j) {
      if (j.error) { st.scenesLoaded = false; return; }
      var sel = $("rt-mode");
      var keep = sel.value;
      var old = sel.querySelector("optgroup");
      if (old) old.remove();
      if (!(j.scenes || []).length) return;
      var g = document.createElement("optgroup");
      g.label = "scenes";
      j.scenes.forEach(function (p) {
        var o = document.createElement("option");
        o.value = p; o.textContent = p;
        g.appendChild(o);
      });
      sel.appendChild(g);
      sel.value = keep;
    }).catch(function () { st.scenesLoaded = false; });
  }

  function play() {
    var out = $("rt-run-out");
    out.innerHTML = "";
    $("rt-play").disabled = true;
    call("scene.play", { mode: $("rt-mode").value }).then(function (res) {
      if (res.error) { out.innerHTML = S.errorHTML(res.error); applyDisabled(); return; }
      setPlaying(!!(res.result && res.result.playing));
      applyDisabled();
    });
  }

  function stop() {
    var out = $("rt-run-out");
    out.innerHTML = "";
    $("rt-stop").disabled = true;
    // An editor-stopped game is killed and its recording lost, so save it first.
    var first = st.recording ? ptStop() : Promise.resolve();
    first.then(function () { return call("scene.stop", {}); }).then(function (res) {
      if (res.error) { out.innerHTML = S.errorHTML(res.error); applyDisabled(); return; }
      setPlaying(false);
    });
  }

  function resume() {
    call("debug.resume", {}).then(function (res) {
      if (res.error) { $("rt-run-out").innerHTML = S.errorHTML(res.error); return; }
      $("rt-break").hidden = true;
      restartLoop();
    });
  }

  // --- Render ---------------------------------------------------------------------------

  function applyDisabled() {
    var root = $("rt-root");
    if (!root) return;
    root.querySelectorAll(".rt-ctl").forEach(function (b) {
      var need = b.classList.contains("rt-play-only") ? st.online && st.playing : st.online;
      b.disabled = !need;
    });
    $("rt-play").disabled = !st.online || st.playing;
    $("rt-stop").disabled = !st.online || !st.playing;
    $("rt-mode").disabled = !st.online;
    ["rt-code", "rt-key", "rt-call-node", "rt-call-method", "rt-call-args", "rt-pt-name", "rt-pt-label", "rt-prop-filter"].forEach(function (id) {
      $(id).disabled = !st.online || !st.playing;
    });
  }

  function renderTick() {
    var el = $("rt-tick");
    if (!el) return;
    if (!st.online || !st.playing) { el.textContent = ""; return; }
    el.textContent = st.lastTick ? (auto() ? "refreshed " : "errors polled ") + clock(new Date(st.lastTick)) : "";
  }

  function renderAll() {
    var root = $("rt-root");
    if (!root) return;
    root.setAttribute("data-online", st.online ? "1" : "0");
    root.setAttribute("data-playing", st.playing ? "1" : "0");
    $("rt-offline").hidden = st.online;
    $("rt-status").innerHTML = st.online ? (st.playing ? '<span class="rt-on">PLAYING</span>' : "STOPPED") : "&#8212;";
    if (!st.online) $("rt-break").hidden = true;
    renderTree(); renderProps(); renderShot(); renderInput(); renderErrors(); renderPlaytest(); renderHistory(); renderTick();
    applyDisabled();
  }

  // --- Wiring ---------------------------------------------------------------------------

  function bind() {
    st.bound = true;
    $("rt-play").addEventListener("click", play);
    $("rt-stop").addEventListener("click", stop);
    $("rt-resume").addEventListener("click", resume);
    $("rt-auto").addEventListener("change", function () { restartLoop(); });
    $("rt-interval").addEventListener("change", function () { restartLoop(); });
    $("rt-half").addEventListener("change", function () { if (live()) refreshShot(); });
    $("rt-shot-refresh").addEventListener("click", function () { refreshShot(); });
    $("rt-tree-refresh").addEventListener("click", function () { loadTree(); });
    $("rt-err-clear").addEventListener("click", clearErrors);

    $("rt-tree").addEventListener("click", function (e) {
      var row = e.target.closest(".rt-node");
      if (!row) return;
      var path = row.getAttribute("data-path");
      if (e.target.closest("[data-twist]")) {
        var depth = Math.round((parseInt(row.style.paddingLeft, 10) - 6) / 14);
        st.fold[path] = !collapsed(path, depth);
        renderTree();
        return;
      }
      select(path);
    });

    var props = $("rt-props");
    props.addEventListener("focusin", function (e) { if (e.target.classList.contains("rt-val")) st.editing = true; });
    props.addEventListener("focusout", function (e) { if (e.target.classList.contains("rt-val")) st.editing = false; });
    props.addEventListener("keydown", function (e) {
      if (!e.target.classList.contains("rt-val")) return;
      if (e.key === "Enter") { e.preventDefault(); e.target.blur(); }
      if (e.key === "Escape") { e.target.value = e.target.getAttribute("data-orig"); e.target.blur(); }
    });
    props.addEventListener("change", function (e) { if (e.target.classList.contains("rt-val")) setProp(e.target); });
    $("rt-prop-filter").addEventListener("input", renderProps);

    $("rt-call-form").addEventListener("submit", callMethod);
    bindHold($("rt-actions"));
    $("rt-key-form").addEventListener("submit", tapKey);
    $("rt-input-out").addEventListener("click", function (e) {
      var b = e.target.closest("[data-usekey]");
      if (b) { $("rt-key").value = b.getAttribute("data-usekey"); $("rt-key").focus(); }
    });

    $("rt-eval").addEventListener("click", runEval);
    $("rt-code").addEventListener("keydown", function (e) {
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); runEval(); }
    });
    $("rt-history").addEventListener("click", function (e) {
      var row = e.target.closest(".rt-hist");
      if (row) { $("rt-code").value = st.history[+row.getAttribute("data-i")] || ""; $("rt-code").focus(); }
    });

    $("rt-pt-start").addEventListener("click", ptStart);
    $("rt-pt-mark").addEventListener("click", ptMark);
    $("rt-pt-stop").addEventListener("click", function () { ptStop(); });

    // Hidden tab: gmTab only flips the section's display, so watch it.
    new MutationObserver(function () { if (!shown()) schedule(0); }).observe(section(), { attributes: true, attributeFilter: ["style"] });
    document.addEventListener("visibilitychange", function () { schedule(0); });
  }

  S.onShow("runtime", function () {
    if (!$("rt-root")) return;
    if (!st.bound) bind();
    seed().then(function () {
      if (st.online && !st.actions) loadActions();
      if (st.online && !st.scenesLoaded) loadScenes();
      renderAll();
      restartLoop();
    });
  });

  S.on("connection", function (d) { if (st.bound) setOnline(!!d.connected); });
  S.on("game", function (d) { if (st.bound) setPlaying(!!d.playing); });
})();
