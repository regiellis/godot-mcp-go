// scene panel script (Studio). Owned by panel_scene.go.
//
// The edited scene's tree (scene.tree), an inspector for one node
// (GET /panel/scene/inspect, written back with node.set), and the node's facts.
// Kept in step with the editor by activity events: a selection change selects
// here when FOLLOW EDITOR is on, scene_changed reloads the tree, and saves and
// edits re-read what is shown. Every project string is escaped (Studio.esc).
(function () {
  "use strict";

  var esc = Studio.esc;
  var st = {
    loaded: false,      // the fragment is in the page
    online: true,       // the editor answers
    projectDir: "",     // for the exact commands empty states name
    scenePath: "",      // "" = no scene open
    scenes: [],         // project scenes, for the picker
    treeLoaded: false,  // scene.tree has answered at least once
    tree: null,         // scene.tree's root node
    nodes: {},          // path -> tree node
    selected: null,     // path relative to the scene root
    follow: true,
    collapsed: {},      // tree path -> true
    closedSections: {}, // inspector class section -> true
    prefix: "",         // node.get --category
    pinned: {},         // node path -> [property names read by name]
    insp: null,         // last inspect result for the selected node
    treeSeq: 0,         // drop out-of-order replies
    inspSeq: 0
  };

  function $(id) { return document.getElementById(id); }
  function visible() {
    var sec = $("panel-scene");
    return st.loaded && sec && sec.style.display !== "none";
  }

  // GET a panel endpoint; answers {error} on transport failure like Studio.call.
  function get(url) {
    return fetch(url, { headers: { "X-Studio-Token": Studio.token } })
      .then(function (r) { return r.json(); })
      .catch(function (e) { return { error: { code: -1, message: "Studio not reachable: " + e.message } }; });
  }

  // call is Studio.call that never rejects: a Studio server that cannot be
  // reached reads as an unreachable editor (code -1), like every other failure.
  function call(method, params) {
    return Studio.call(method, params).catch(function (e) {
      return { error: { code: -1, message: "Studio not reachable: " + e.message } };
    });
  }

  function status(text) { var el = $("sc-status"); if (el) el.textContent = text || ""; }
  function msg(err) { var el = $("sc-msg"); if (el) el.innerHTML = err ? Studio.errorHTML(err) : ""; }

  function projectArg() {
    return st.projectDir ? " --project " + shellQuote(st.projectDir) : "";
  }

  // --- Connection -----------------------------------------------------------

  function setOnline(on) {
    var was = st.online;
    st.online = !!on;
    if (!st.loaded) return;
    $("sc-offline").hidden = st.online;
    updateControls();
    if (!st.online) renderOffline();
    else if (!was && visible()) refreshAll();
  }

  // Writes need the editor; SAVE needs a scene, the inspector tools a node.
  function updateControls() {
    if (!st.loaded) return;
    document.querySelectorAll("#sc-root .sc-write, #sc-insp input").forEach(function (el) { el.disabled = !st.online; });
    $("sc-save").disabled = !st.online || !st.tree;
    ["sc-prefix", "sc-read-name", "sc-read"].forEach(function (id) { $(id).disabled = !st.online || st.selected === null; });
  }

  // Offline shows no values at all: the last ones read may no longer be true.
  function renderOffline() {
    $("sc-tree").innerHTML = '<div class="sp-empty">The editor is not reachable. Start it with ' +
      "<code class=\"sc-cmd\">swallowtail launch" + esc(projectArg()) + "</code>Studio reconnects on its own.</div>";
    $("sc-tree-sub").textContent = "";
    $("sc-insp-sub").textContent = "";
    $("sc-insp").innerHTML = '<div class="sp-empty">Nothing to inspect while the editor is offline.</div>';
    $("sc-node").innerHTML = "";
    status("");
    $("sc-scene-path").textContent = "\u2014";
    st.insp = null;
  }

  // --- Tree -----------------------------------------------------------------

  function loadTree() {
    var seq = ++st.treeSeq;
    return call("scene.tree", {}).then(function (res) {
      if (seq !== st.treeSeq) return;
      st.treeLoaded = true;
      if (res.error) {
        if (res.error.code === -1) { setOnline(false); return; }
        if (!st.online) setOnline(true);
        st.tree = null; st.nodes = {}; st.scenePath = "";
        $("sc-scene-path").textContent = "\u2014";
        $("sc-tree-sub").textContent = "";
        if (res.error.code === -32000) {
          renderNoScene();
        } else {
          $("sc-tree").innerHTML = Studio.errorHTML(res.error);
        }
        select(null, true);
        return;
      }
      if (!st.online) setOnline(true);
      var r = res.result || {};
      st.scenePath = r.scene_path || "";
      st.tree = r.tree || null;
      st.nodes = {};
      var count = 0;
      (function index(n) {
        if (!n) return;
        st.nodes[n.path] = n; count++;
        (n.children || []).forEach(index);
      })(st.tree);
      $("sc-scene-path").textContent = st.scenePath || "(unsaved scene)";
      $("sc-tree-sub").textContent = count + (count === 1 ? " node" : " nodes");
      syncPick();
      renderTree();
      updateControls();
      if (st.selected !== null && !st.nodes[st.selected]) select(null, true);
      else renderNode();
    });
  }

  function renderNoScene() {
    var example = st.scenes.length ? st.scenes[0] : "res://<scene>.tscn";
    $("sc-tree").innerHTML = '<div class="sp-empty">No scene is open in the editor. Pick one above and press OPEN, or run ' +
      "<code class=\"sc-cmd\">swallowtail" + esc(projectArg()) + " scene open --path " + esc(shellQuote(example)) + "</code></div>";
  }

  function renderTree() {
    if (!st.tree) return;
    var out = [];
    (function row(n, depth) {
      var kids = n.children || [];
      var open = !st.collapsed[n.path];
      out.push('<div class="sp-row clickable sc-tn' + (n.path === st.selected ? " selected" : "") +
        '" data-path="' + esc(n.path) + '">' +
        '<span class="sp-indent" style="width:' + (depth * 14) + 'px"></span>' +
        (kids.length ? '<span class="sc-tog" data-tog="' + esc(n.path) + '">' + (open ? "\u25BE" : "\u25B8") + "</span>"
          : '<span class="sc-tog sc-leaf"></span>') +
        '<span class="sc-tn-name" title="' + esc(n.name) + '">' + esc(n.name) + "</span>" +
        '<span class="sp-chip">' + esc(n.type) + "</span>" +
        (n.script ? '<span class="sp-chip sc-script-chip" title="' + esc(n.script) + '">script</span>' : "") +
        "</div>");
      if (open) kids.forEach(function (c) { row(c, depth + 1); });
    })(st.tree, 0);
    $("sc-tree").innerHTML = out.join("");
  }

  function highlightTree() {
    document.querySelectorAll("#sc-tree .sc-tn").forEach(function (el) {
      el.classList.toggle("selected", el.getAttribute("data-path") === st.selected);
    });
  }

  // --- Selection ------------------------------------------------------------

  // select(path, fromEditor): show path here; push it to the editor unless the
  // editor is where it came from.
  function select(path, fromEditor) {
    var changed = path !== st.selected;
    st.selected = path;
    if (changed) { st.insp = null; $("sc-read-msg").innerHTML = ""; }
    // A selected node inside a collapsed branch: open its ancestors.
    if (path && path !== ".") {
      var parts = path.split("/"), acc = "", reopened = false;
      for (var i = 0; i < parts.length - 1; i++) {
        acc = acc ? acc + "/" + parts[i] : parts[i];
        if (st.collapsed[acc]) { delete st.collapsed[acc]; reopened = true; }
      }
      if (st.collapsed["."]) { delete st.collapsed["."]; reopened = true; }
      if (reopened) renderTree();
    }
    highlightTree();
    renderNode();
    updateControls();
    loadInspector();
    if (!fromEditor && st.follow && st.online && path !== null) pushSelection(path);
  }

  // Selections pushed to the editor come back as activity events, up to a
  // second later (the bridge polls). Clicking A then B must not bounce back to
  // A when A's echo lands: an event for a pushed path is ours, and is acted on
  // only when no later push is still on its way.
  var pushed = []; // [{path, at}], oldest first

  function isEcho(path) {
    var now = Date.now();
    pushed = pushed.filter(function (p) { return now - p.at < 3000; });
    for (var i = 0; i < pushed.length; i++) {
      if (pushed[i].path === path) {
        pushed = pushed.slice(i + 1);
        return pushed.length > 0;
      }
    }
    return false;
  }

  function pushSelection(path) {
    pushed.push({ path: path, at: Date.now() });
    if (pushed.length > 10) pushed.shift();
    return call("editor.select", { node_paths: [path] }).then(function (res) {
      if (res.error) { msg(res.error); return; }
      status("editor.select " + path + " \u00b7 " + res.ms + "ms");
    });
  }

  // syncFromEditor resolves true when it changed the selection (select() then
  // loaded the inspector itself).
  function syncFromEditor() {
    if (!st.follow || !st.tree) return Promise.resolve(false);
    return call("editor.selection", {}).then(function (res) {
      if (res.error || !res.result) return false;
      var sel = res.result.selected || [];
      var first = sel.length ? sel[0] : null;
      if (first === st.selected) return false;
      select(first, true);
      return true;
    });
  }

  // --- Inspector ------------------------------------------------------------

  function inspectURL(path, extra) {
    return "/panel/scene/inspect?node=" + encodeURIComponent(path) + (extra || "");
  }

  function loadInspector() {
    var path = st.selected;
    var seq = ++st.inspSeq;
    if (path === null) {
      $("sc-insp-sub").textContent = "";
      $("sc-insp").innerHTML = st.tree
        ? '<div class="sp-empty">No node selected. Click one in the tree, or select one in the editor with FOLLOW EDITOR on. This selects the root: ' +
          "<code class=\"sc-cmd\">swallowtail" + esc(projectArg()) + " editor select --node-paths '[\".\"]'</code></div>"
        : "";
      return Promise.resolve();
    }
    var reads = [get(inspectURL(path, st.prefix ? "&category=" + encodeURIComponent(st.prefix) : ""))];
    var pins = st.pinned[path] || [];
    if (pins.length) reads.push(get(inspectURL(path, "&props=" + encodeURIComponent(pins.join(",")))));
    return Promise.all(reads).then(function (got) {
      if (seq !== st.inspSeq || path !== st.selected) return;
      var main = got[0];
      if (main.error) {
        if (main.error.code === -1) { setOnline(false); return; }
        $("sc-insp").innerHTML = Studio.errorHTML(main.error);
        return;
      }
      var data = main;
      data.pinned = got[1] && !got[1].error ? flatten(got[1]) : [];
      renderInspector(data);
    });
  }

  function flatten(res) {
    var rows = [];
    (res.sections || []).forEach(function (s) { rows = rows.concat(s.props || []); });
    return rows;
  }

  function renderInspector(data) {
    var prev = st.insp;
    st.insp = data;
    var sub = data.count + " properties" + (st.prefix ? " \u00b7 prefix " + st.prefix : "");
    $("sc-insp-sub").textContent = sub;
    var root = $("sc-insp");
    var focused = document.activeElement && root.contains(document.activeElement)
      ? document.activeElement.closest(".sc-prop") : null;
    // Same rows as before: refresh values in place so a field being typed in
    // keeps its text and focus.
    if (prev && sameRows(prev, data) && root.querySelector(".sc-prop")) {
      allRows(data).forEach(function (p) {
        var row = root.querySelector('.sc-prop[data-key="' + cssEsc(rowKey(p)) + '"]');
        if (!row || row === focused) return;
        row.querySelector(".v").innerHTML = editorHTML(p);
      });
      renderNode();
      return;
    }
    var html = [];
    if (data.pinned && data.pinned.length) html.push(sectionHTML({ class: "read by name", props: data.pinned }, true));
    (data.sections || []).forEach(function (s) { html.push(sectionHTML(s, false)); });
    if (!html.length) {
      html.push('<div class="sp-empty">No properties' + (st.prefix ? " start with <code>" + esc(st.prefix) + "</code>; clear the prefix filter." : ".") + "</div>");
    }
    root.innerHTML = html.join("");
    renderNode();
  }

  function rowKey(p) { return (p._pinned ? "pin:" : "") + p.name; }
  function cssEsc(s) { return window.CSS && CSS.escape ? CSS.escape(s) : s.replace(/["\\]/g, "\\$&"); }

  function allRows(data) {
    var rows = (data.pinned || []).map(function (p) { p._pinned = true; return p; });
    (data.sections || []).forEach(function (s) { rows = rows.concat(s.props || []); });
    return rows;
  }

  function sameRows(a, b) {
    if (a.node_path !== b.node_path) return false;
    var ka = allRows(a).map(function (p) { return rowKey(p) + "|" + p.kind; }).join(",");
    var kb = allRows(b).map(function (p) { return rowKey(p) + "|" + p.kind; }).join(",");
    return ka === kb;
  }

  function sectionHTML(sec, pinned) {
    var closed = !!st.closedSections[sec.class];
    var out = ['<div class="sc-sec' + (closed ? " closed" : "") + '">' +
      '<div class="sc-sec-head" data-sec="' + esc(sec.class) + '"><span class="sc-tog">' + (closed ? "\u25B8" : "\u25BE") + "</span>" +
      esc(sec.class) + '<span class="sc-sec-n">' + sec.props.length + "</span></div>",
      '<div class="sc-props">'];
    sec.props.forEach(function (p) {
      if (pinned) p._pinned = true;
      out.push('<div class="sc-prop" data-key="' + esc(rowKey(p)) + '" data-name="' + esc(p.name) + '" data-kind="' + esc(p.kind) + '">' +
        '<div class="k" title="' + esc(p.name + " : " + p.type) + '">' + esc(p.name) + '<span class="sc-type">' + esc(p.type) + "</span></div>" +
        '<div class="v">' + editorHTML(p) + "</div>" +
        '<div class="sc-perr"></div></div>');
    });
    out.push("</div></div>");
    return out.join("");
  }

  function dis() { return st.online ? "" : " disabled"; }

  // Rounded for display; the raw value rides along so an untouched component
  // is written back exactly as it was read.
  function num(v) {
    if (typeof v !== "number") return v;
    return Math.abs(v) >= 1e4 || Number.isInteger(v) ? v : Math.round(v * 1e4) / 1e4;
  }

  function compInput(key, v, step) {
    return '<label class="sc-comp"><span>' + key + '</span><input class="sp-input" type="number" step="' + step +
      '" data-c="' + key + '" data-raw="' + esc(v) + '" value="' + esc(num(v)) + '"' + dis() + "></label>";
  }

  function editorHTML(p) {
    var v = p.value;
    switch (p.kind) {
      case "bool":
        return '<label class="sc-bool"><input type="checkbox"' + (v ? " checked" : "") + dis() + "><span>" + (v ? "true" : "false") + "</span></label>";
      case "int":
        return '<input class="sp-input sc-num" type="number" step="1" value="' + esc(v) + '"' + dis() + ">";
      case "float":
        return '<input class="sp-input sc-num" type="number" step="any" data-raw="' + esc(v) + '" value="' + esc(num(v)) + '"' + dis() + ">";
      case "string":
        return '<input class="sp-input sc-text" type="text" spellcheck="false" value="' + esc(v) + '"' + dis() + ">";
      case "vector2": case "vector2i": case "vector3": case "vector3i": {
        var step = p.kind.slice(-1) === "i" ? "1" : "any";
        var keys = p.kind.indexOf("3") >= 0 ? ["x", "y", "z"] : ["x", "y"];
        return '<div class="sc-comps">' + keys.map(function (k) { return compInput(k, v[k], step); }).join("") + "</div>";
      }
      case "color": {
        var html = typeof v.html === "string" && /^#[0-9a-fA-F]{6,8}$/.test(v.html) ? v.html : "transparent";
        return '<div class="sc-comps"><span class="sc-swatch" title="' + esc(v.html) + '"><span style="background:' + html + '"></span></span>' +
          ["r", "g", "b", "a"].map(function (k) { return compInput(k, v[k], "any"); }).join("") + "</div>";
      }
      default:
        return '<input class="sp-input sc-json" type="text" spellcheck="false" value="' + esc(JSON.stringify(v)) + '"' + dis() +
          ' title="JSON, or a Godot literal such as Rect2(0, 0, 8, 8)">';
    }
  }

  function readValue(row) {
    var kind = row.getAttribute("data-kind");
    var v = row.querySelector(".v");
    function n(input, integer) {
      if (input.value === input.defaultValue && input.hasAttribute("data-raw")) return Number(input.getAttribute("data-raw"));
      var x = integer ? parseInt(input.value, 10) : parseFloat(input.value);
      if (isNaN(x)) throw new Error((input.getAttribute("data-c") || "value") + " must be a number");
      return x;
    }
    switch (kind) {
      case "bool": return v.querySelector("input").checked;
      case "int": return n(v.querySelector("input"), true);
      case "float": return n(v.querySelector("input"), false);
      case "string": return v.querySelector("input").value;
      case "vector2": case "vector2i": case "vector3": case "vector3i": case "color": {
        var out = {};
        v.querySelectorAll("input[data-c]").forEach(function (i) { out[i.getAttribute("data-c")] = n(i, kind.slice(-1) === "i"); });
        return out;
      }
      default: {
        var text = v.querySelector("input").value;
        try { return JSON.parse(text); } catch (e) { return text; } // a Godot literal goes as text
      }
    }
  }

  function commit(row) {
    if (!st.online || st.selected === null) return;
    var name = row.getAttribute("data-name");
    var perr = row.querySelector(".sc-perr");
    var value;
    try { value = readValue(row); } catch (e) {
      perr.innerHTML = Studio.errorHTML({ code: "input", message: e.message });
      return;
    }
    var path = st.selected;
    row.classList.add("busy");
    call("node.set", { node_path: path, property: name, value: value }).then(function (res) {
      perr.innerHTML = res.error ? Studio.errorHTML(res.error) : "";
      if (res.error && res.error.code === -1) { row.classList.remove("busy"); setOnline(false); return; }
      if (!res.error) status("node.set " + name + " \u00b7 " + res.ms + "ms");
      // Re-read so the field shows what the editor holds, written or refused.
      return get(inspectURL(path, "&props=" + encodeURIComponent(name))).then(function (got) {
        row.classList.remove("busy");
        if (path !== st.selected || got.error) return;
        var fresh = flatten(got)[0];
        if (!fresh) return;
        fresh.kind = row.getAttribute("data-kind"); // keep the declared editor
        var had = document.activeElement && row.contains(document.activeElement) ? document.activeElement : null;
        var comp = had ? had.getAttribute("data-c") : null;
        row.querySelector(".v").innerHTML = editorHTML(fresh);
        if (had) { // Enter keeps the caret in the field it committed
          var again = row.querySelector(comp ? 'input[data-c="' + comp + '"]' : ".v input");
          if (again) again.focus();
        }
        updateCached(name, fresh.value);
        // Accepted but not taken: a setter can refuse a value (an enum out of
        // range) inside a success reply. Say what the editor holds.
        if (!res.error && !sameScalar(value, fresh.value)) {
          perr.innerHTML = '<div class="sc-warn">written, but the editor reads back ' + esc(JSON.stringify(fresh.value)) + "</div>";
        }
      });
    }).catch(function (e) {
      row.classList.remove("busy");
      perr.innerHTML = Studio.errorHTML({ code: -1, message: "Studio not reachable: " + e.message });
    });
  }

  // sameScalar compares a written scalar with its read-back; composite values
  // are not compared (the editor may normalize them, e.g. a Color's html).
  function sameScalar(sent, got) {
    if (typeof sent === "number" && typeof got === "number") return Math.abs(sent - got) <= 1e-6 * Math.max(1, Math.abs(sent));
    if (typeof sent === "boolean" || typeof sent === "string" || typeof sent === "number") return sent === got;
    return true;
  }

  function updateCached(name, value) {
    if (!st.insp) return;
    allRows(st.insp).forEach(function (p) { if (p.name === name) p.value = value; });
  }

  function readByName() {
    var input = $("sc-read-name");
    var name = input.value.trim();
    if (!name || st.selected === null) return;
    var path = st.selected;
    get(inspectURL(path, "&props=" + encodeURIComponent(name))).then(function (got) {
      if (path !== st.selected) return;
      if (got.error) { $("sc-read-msg").innerHTML = Studio.errorHTML(got.error); return; }
      if (got.missing && got.missing.length) {
        $("sc-read-msg").innerHTML = Studio.errorHTML({ code: "missing", message: "'" + name + "' does not resolve on " + path +
          " (a sub-property path needs a resource in the property, e.g. shape:size)" });
        return;
      }
      $("sc-read-msg").innerHTML = "";
      var pins = st.pinned[path] = st.pinned[path] || [];
      if (pins.indexOf(name) < 0) pins.push(name);
      input.value = "";
      st.insp = null; // the row set changed
      loadInspector();
    });
  }

  // --- Node facts -----------------------------------------------------------

  function renderNode() {
    var el = $("sc-node");
    if (!el) return;
    var path = st.selected;
    var n = path !== null ? st.nodes[path] : null;
    if (!n) {
      el.innerHTML = '<div class="sp-empty">' + (st.tree ? "Select a node to see its path, class and actions." : "") + "</div>";
      return;
    }
    var chain = st.insp && st.insp.node_path !== undefined && st.insp.chain ? st.insp.chain : [n.type];
    var kids = (n.children || []).length;
    el.innerHTML =
      '<div class="sp-kv sc-facts">' +
      '<div class="k">name</div><div class="v">' + esc(n.name) + "</div>" +
      '<div class="k">path</div><div class="v">' + esc(path) + "</div>" +
      '<div class="k">class</div><div class="v"><a href="#api" class="sc-class-link" data-class="' + esc(n.type) + '" title="Open this class in the API tab">' + esc(n.type) + "</a></div>" +
      '<div class="k">inherits</div><div class="v sp-dim">' + esc(chain.slice(1).join(" \u203a ") || "\u2014") + "</div>" +
      '<div class="k">script</div><div class="v">' + (n.script ? esc(n.script) : '<span class="sp-dim">\u2014</span>') + "</div>" +
      '<div class="k">children</div><div class="v">' + kids + "</div>" +
      "</div>" +
      '<div class="sc-actions">' +
      '<button class="sp-btn sc-write" type="button" data-act="select"' + dis() + ">SELECT IN EDITOR</button>" +
      '<button class="sp-btn" type="button" data-act="copy">COPY PATH</button>' +
      '<button class="sp-btn" type="button" data-act="copy-cli">COPY CLI</button>' +
      "</div>" +
      '<div class="sp-label sc-cli-label">CLI</div>' +
      '<pre class="sp-pre sc-cli">' + esc(cliFor(path)) + "</pre>";
  }

  function cliFor(path) {
    return "swallowtail" + projectArg() + " node get --node-path " + shellQuote(path);
  }
  // Single quotes read the same in bash and PowerShell, backslashes included.
  function shellQuote(s) { return /^[\w.\/:-]+$/.test(s) ? s : "'" + s.replace(/'/g, "'\\''") + "'"; }

  function copy(text) {
    var done = function () { status("copied " + text); };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(done, function () { status("copy refused by the browser"); });
    } else {
      status("clipboard unavailable in this browser");
    }
  }

  // --- Scenes picker, save --------------------------------------------------

  function loadScenes() {
    return get("/panel/scene/scenes").then(function (res) {
      var pick = $("sc-pick");
      if (res.error) {
        if (res.error.code === -1) return;
        pick.innerHTML = '<option value="">scenes unavailable</option>';
        return;
      }
      st.scenes = res.scenes || [];
      if (!st.tree && st.online && st.treeLoaded) renderNoScene();
      var opts = ['<option value="">open scene\u2026</option>'];
      st.scenes.forEach(function (p) { opts.push('<option value="' + esc(p) + '">' + esc(p) + "</option>"); });
      pick.innerHTML = opts.join("");
      syncPick();
    });
  }

  function syncPick() {
    var pick = $("sc-pick");
    if (!pick) return;
    var match = Array.prototype.some.call(pick.options, function (o) { return o.value === st.scenePath; });
    pick.value = match ? st.scenePath : "";
  }

  function openScene() {
    var path = $("sc-pick").value;
    if (!path) { msg({ code: "pick", message: "Choose a scene in the list first." }); return; }
    msg(null);
    call("scene.open", { path: path }).then(function (res) {
      if (res.error) { msg(res.error); return; }
      status("scene.open " + path + " \u00b7 " + res.ms + "ms");
      st.pinned = {};
      select(null, true);
      loadTree().then(syncFromEditor);
    });
  }

  function saveScene() {
    msg(null);
    call("scene.save", {}).then(function (res) {
      if (res.error) { msg(res.error); return; }
      status("scene.save " + ((res.result && res.result.path) || st.scenePath) + " \u00b7 " + res.ms + "ms");
    });
  }

  // --- Lifecycle ------------------------------------------------------------

  function refreshAll() {
    msg(null);
    return get("/api/state").then(function (s) {
      if (s && s.project_dir) st.projectDir = s.project_dir;
      return Promise.all([loadTree(), loadScenes()]);
    }).then(function () {
      if (!st.online) return;
      return syncFromEditor().then(function (changed) { if (!changed) loadInspector(); });
    });
  }

  function wire() {
    st.loaded = true;
    $("sc-tree").addEventListener("click", function (e) {
      var tog = e.target.closest("[data-tog]");
      if (tog) {
        var p = tog.getAttribute("data-tog");
        if (st.collapsed[p]) delete st.collapsed[p]; else st.collapsed[p] = true;
        renderTree();
        return;
      }
      var row = e.target.closest(".sc-tn");
      if (row) select(row.getAttribute("data-path"), false);
    });
    var insp = $("sc-insp");
    insp.addEventListener("click", function (e) {
      var head = e.target.closest(".sc-sec-head");
      if (!head) return;
      var sec = head.getAttribute("data-sec");
      if (st.closedSections[sec]) delete st.closedSections[sec]; else st.closedSections[sec] = true;
      head.parentNode.classList.toggle("closed", !!st.closedSections[sec]);
      head.querySelector(".sc-tog").textContent = st.closedSections[sec] ? "\u25B8" : "\u25BE";
    });
    insp.addEventListener("change", function (e) {
      var row = e.target.closest(".sc-prop");
      if (row) commit(row);
    });
    insp.addEventListener("keydown", function (e) {
      if (e.key === "Escape") {
        var row = e.target.closest(".sc-prop");
        if (row && st.insp) { // put the editor's value back
          var p = allRows(st.insp).filter(function (r) { return rowKey(r) === row.getAttribute("data-key"); })[0];
          if (p) row.querySelector(".v").innerHTML = editorHTML(p);
        }
      }
    });
    $("sc-node").addEventListener("click", function (e) {
      var link = e.target.closest(".sc-class-link");
      if (link) {
        e.preventDefault();
        var cls = link.getAttribute("data-class");
        if (window.StudioAPI && cls) window.StudioAPI.open(cls); else window.gmTab("api");
        return;
      }
      var btn = e.target.closest("[data-act]");
      if (!btn || st.selected === null) return;
      var act = btn.getAttribute("data-act");
      if (act === "select") pushSelection(st.selected);
      if (act === "copy") copy(st.selected);
      if (act === "copy-cli") copy(cliFor(st.selected));
    });
    $("sc-open").addEventListener("click", openScene);
    $("sc-save").addEventListener("click", saveScene);
    $("sc-refresh").addEventListener("click", function () { st.insp = null; refreshAll(); });
    $("sc-follow").addEventListener("change", function (e) {
      st.follow = e.target.checked;
      if (st.follow) syncFromEditor();
    });
    $("sc-prefix").addEventListener("change", function (e) {
      st.prefix = e.target.value.trim();
      st.insp = null;
      loadInspector();
    });
    $("sc-read").addEventListener("click", readByName);
    $("sc-read-name").addEventListener("keydown", function (e) { if (e.key === "Enter") readByName(); });
    setOnline(st.online);
  }

  Studio.onShow("scene", function () {
    if (!st.loaded) wire();
    refreshAll();
  });

  // --- Live -----------------------------------------------------------------

  var editTimer = null;
  Studio.on("activity", function (e) {
    if (!visible() || !e) return;
    switch (e.type) {
      case "selection":
        if (!st.follow) return;
        var first = e.nodes && e.nodes.length ? e.nodes[0] : null;
        if (isEcho(first)) return;
        if (first !== st.selected) select(first, true);
        return;
      case "scene_changed":
      case "scene_closed":
        st.pinned = {};
        select(null, true);
        loadTree().then(syncFromEditor);
        return;
      case "scene_saved":
      case "resource_saved":
        status("saved " + (e.path || ""));
        loadInspector();
        return;
      case "edit":
        // An undo, a redo, or a committed action (ours included): the tree may
        // have changed shape, and the shown values may be stale.
        clearTimeout(editTimer);
        editTimer = setTimeout(function () { loadTree(); loadInspector(); }, 200);
        return;
    }
  });

  Studio.on("connection", function (d) {
    if (d && "connected" in d) setOnline(d.connected);
  });
})();
