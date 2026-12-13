// api panel script (Studio). Owned by panel_api.go.
// A live ClassDB browser: search (GET /panel/api/search), a class page
// (GET /panel/api/class) and doc prose (GET /panel/api/doc, already escaped
// server-side). Other panels open a class with StudioAPI.open("Label"); the
// URL hash #api:Label does the same at load.
(function () {
  "use strict";

  var esc = function (s) { return window.Studio.esc(s); };
  var MAX_ROWS = 300;          // rows per result group before "+N more"
  var TRAIL_MAX = 8;           // classes shown in the breadcrumb

  var st = {
    ready: false,              // the fragment is in the DOM
    pending: null,             // a class asked for before the fragment loaded
    query: "",
    cls: null,                 // the open class name
    view: null,                // its last class view
    chain: {},                 // class -> cached inheritance chain
    inherited: false,
    filter: "",
    trail: [],                 // visited classes, oldest first
    member: null,              // the member whose doc is shown
    seq: 0                     // drops stale responses
  };

  function $(id) { return document.getElementById(id); }

  function getJSON(url) {
    return fetch(url, { headers: { "Accept": "application/json" } }).then(function (r) {
      return r.json().then(function (body) { body.__status = r.status; return body; });
    });
  }

  function setOffline(off) {
    var el = $("api-offline");
    if (el) el.hidden = !off;
  }

  function status(text) { var el = $("api-status"); if (el) el.textContent = text || ""; }

  function errBlock(body) {
    if (body.__status === 502) setOffline(true);
    return window.Studio.errorHTML(body.error);
  }

  // --- Search ---------------------------------------------------------------

  function search(q) {
    q = (q || "").trim();
    if (!q) return;
    st.query = q;
    $("api-q").value = q;
    var mine = ++st.seq;
    status("searching…");
    var t0 = performance.now();
    getJSON("/panel/api/search?q=" + encodeURIComponent(q)).then(function (body) {
      if (mine !== st.seq) return;
      status(Math.round(performance.now() - t0) + " ms");
      var out = $("api-results-body");
      if (body.error) { out.innerHTML = errBlock(body); return; }
      setOffline(false);
      out.innerHTML = renderResults(body);
      markSelected();
      $("api-results-sub").textContent = body.match_mode === "fuzzy" ? "fuzzy match" : "substring";
    }).catch(function () { status("studio server unreachable"); });
  }

  function group(title, items, rowFn) {
    if (!items.length) return "";
    var shown = items.slice(0, MAX_ROWS);
    var h = '<div class="api-group"><div class="api-group-head"><span class="sp-label">' + esc(title) +
      '</span><span class="sp-dim mono">' + items.length + "</span></div><ul class=\"sp-list\">";
    shown.forEach(function (it) { h += rowFn(it); });
    h += "</ul>";
    if (items.length > shown.length) h += '<div class="sp-busy api-more">+' + (items.length - shown.length) + " more; narrow the query</div>";
    return h + "</div>";
  }

  function renderResults(v) {
    var total = v.classes.length + v.properties.length + v.methods.length + v.scripts.length;
    if (!total) {
      return '<div class="sp-empty">No class, property or method matches \'' + esc(v.query) +
        "'. Try <code>swallowtail engine search --query " + esc(v.query) + "</code></div>";
    }
    var h = "";
    if (v.truncated) {
      h += '<div class="api-note">Showing the first ' + v.entries + " of " + v.total_matched +
        " matching classes. Narrow the query to see the rest.</div>";
    }
    h += group("Classes", v.classes, function (c) {
      return '<li class="sp-row clickable" data-open="' + esc(c.class) + '">' + esc(c.class) + "</li>";
    });
    h += group("Properties", v.properties, function (m) {
      return '<li class="sp-row clickable" data-open="' + esc(m.class) + '" data-member="' + esc(m.name) + '">' +
        esc(m.name) + ' <span class="sp-dim">' + esc(m.class) + "</span></li>";
    });
    h += group("Methods", v.methods, function (m) {
      return '<li class="sp-row clickable" data-open="' + esc(m.class) + '" data-member="' + esc(m.name) + '">' +
        esc(m.name) + '() <span class="sp-dim">' + esc(m.class) + "</span></li>";
    });
    h += group("Scripts (class_name)", v.scripts, function (c) {
      return '<li class="sp-row clickable" data-open="' + esc(c.class) + '">' + esc(c.class) +
        ' <span class="sp-dim">' + esc(c.base) + "</span></li>";
    });
    return h;
  }

  // --- Class page -----------------------------------------------------------

  function open(cls, opts) {
    opts = opts || {};
    cls = String(cls || "").trim();
    if (!cls) return;
    if (!st.ready) { st.pending = { cls: cls, member: opts.member || null }; return; }
    if (cls !== st.cls) {
      st.filter = "";
      var body = $("api-class-body");
      if (body) body.removeAttribute("data-class");
      if (!opts.fromHistory) pushTrail(cls);
    }
    st.cls = cls;
    st.member = opts.member || null;
    renderTrail();
    setHash();
    markSelected();
    loadClass(true);
    if (st.member) loadMemberDoc(st.member); else loadClassDoc();
  }

  function pushTrail(cls) {
    var i = st.trail.indexOf(cls);
    if (i >= 0) st.trail.splice(i, 1);
    st.trail.push(cls);
    if (st.trail.length > 50) st.trail.shift();
  }

  function back() {
    if (st.trail.length < 2) return;
    st.trail.pop();
    open(st.trail[st.trail.length - 1], { fromHistory: true });
  }

  function renderTrail() {
    var el = $("api-trail");
    if (!el) return;
    var items = st.trail.slice(-TRAIL_MAX);
    el.innerHTML = items.map(function (c, i) {
      var cur = i === items.length - 1;
      return (i ? '<span class="api-trail-sep">/</span>' : "") +
        '<a class="api-trail-item' + (cur ? " current" : "") + '" data-trail="' + esc(c) + '">' + esc(c) + "</a>";
    }).join("");
    $("api-back").disabled = st.trail.length < 2;
  }

  // setHash records the open class as #api:Class. Deferred, because gmTab
  // writes #api after it runs the show hooks.
  function setHash() {
    setTimeout(function () {
      var sec = document.getElementById("panel-api");
      if (!st.cls || !sec || sec.style.display === "none") return;
      try { history.replaceState(null, "", "#api:" + encodeURIComponent(st.cls)); } catch (e) { /* sandbox */ }
    }, 0);
  }

  function loadClass(withChain) {
    var cls = st.cls;
    var mine = ++st.seq;
    var url = "/panel/api/class?class=" + encodeURIComponent(cls) +
      (st.inherited ? "&inherited=1" : "") +
      (st.filter ? "&filter=" + encodeURIComponent(st.filter) : "") +
      (!withChain && st.chain[cls] ? "&chain=0" : "");
    status("loading " + cls + "…");
    var t0 = performance.now();
    getJSON(url).then(function (body) {
      if (mine !== st.seq || cls !== st.cls) return;
      status(Math.round(performance.now() - t0) + " ms");
      if (body.error) {
        st.view = null;
        $("api-class-body").innerHTML = classHeader(cls, null) + (body.__status === 502 ? errBlock(body) :
          '<div class="api-note">No ClassDB class or <code>class_name</code> script is named <code>' + esc(cls) +
          "</code>. If it is a built-in type or a doc page (Vector2, int, @GlobalScope), its documentation is on the right.</div>" +
          '<div class="sp-dim api-errline">' + esc(body.error.message) + "</div>");
        return;
      }
      setOffline(false);
      if (body.chain && body.chain.length) st.chain[cls] = body.chain;
      st.view = body;
      renderClass(body);
    }).catch(function () { status("studio server unreachable"); });
  }

  function classHeader(cls, v) {
    var chain = (v && st.chain[cls]) || [cls];
    var h = '<div class="api-class-head"><div class="api-class-name">' + esc(cls) + "</div>";
    if (v) {
      h += '<div class="api-chips">' +
        (v.kind === "script" ? '<span class="sp-chip accent">script</span>' : '<span class="sp-chip">class</span>') +
        (v.can_instantiate ? '<span class="sp-chip ok">instantiable</span>' : '<span class="sp-chip">not instantiable</span>') +
        (v.script_path ? '<span class="sp-dim mono">' + esc(v.script_path) + "</span>" : "") + "</div>";
    }
    h += "</div>";
    if (chain.length > 1) {
      h += '<div class="api-chain"><span class="sp-label">Inherits</span> ' + chain.map(function (c, i) {
        return i === 0 ? '<span class="api-chain-self">' + esc(c) + "</span>"
          : '<a class="api-chain-link" data-open="' + esc(c) + '">' + esc(c) + "</a>";
      }).join('<span class="api-chain-sep">&#8250;</span>') + "</div>";
      if (v && v.chain_error) h += '<div class="sp-dim api-errline">' + esc(v.chain_error) + "</div>";
    } else if (v && v.inherits === "") {
      h += '<div class="api-chain"><span class="sp-label">Inherits</span> <span class="sp-dim">nothing (root class)</span></div>';
    }
    return h;
  }

  function renderClass(v) {
    var body = $("api-class-body");
    var members = $("api-members");
    if (members && body.getAttribute("data-class") === v.class) {
      // a filter or toggle refetch: keep the controls (and the typing focus)
      members.innerHTML = membersHTML(v);
      $("api-scope").textContent = scopeText(v);
      markSelected();
      return;
    }
    var h = classHeader(v.class, v);
    h += '<div class="api-brief" id="api-brief"></div>';
    h += '<div class="api-controls">' +
      '<label class="api-toggle"><input type="checkbox" id="api-inherited"' + (st.inherited ? " checked" : "") + "> Inherited members</label>" +
      '<input class="sp-input api-filter" id="api-filter" type="search" placeholder="Filter members" value="' + esc(st.filter) + '" spellcheck="false">' +
      '<span class="sp-dim mono" id="api-scope">' + esc(scopeText(v)) + "</span>" +
      "</div>";
    h += '<div id="api-members">' + membersHTML(v) + "</div>";
    body.innerHTML = h;
    body.setAttribute("data-class", v.class);
    body.scrollTop = 0;
    if (st.brief && st.brief.cls === v.class) $("api-brief").innerHTML = st.brief.html;
    markSelected();
  }

  function scopeText(v) {
    if (v.kind === "script") return "script members, inherited script members included";
    return v.inherited ? "own and inherited members" : "own members only";
  }

  function membersHTML(v) {
    var h = table("Properties", v.properties, ["Name", "Type"], function (p) {
      return '<tr class="api-member" data-member="' + esc(p.name) + '"><td class="api-name">' + esc(p.name) + '</td><td class="api-type">' + esc(p.type) + "</td></tr>";
    });
    h += table("Methods", v.methods, ["Signature"], function (m) {
      return '<tr class="api-member" data-member="' + esc(m.name) + '"><td class="api-sig">' + sigHTML(m) + "</td></tr>";
    });
    h += table("Signals", v.signals, ["Signature"], function (s) {
      return '<tr class="api-member" data-member="' + esc(s.name) + '"><td class="api-sig">' + sigHTML(s) + "</td></tr>";
    });
    if (!v.properties.length && !v.methods.length && !v.signals.length) {
      h += '<div class="sp-empty">' + (st.filter
        ? "No member of " + esc(v.class) + " contains '" + esc(st.filter) + "'." + (st.inherited ? "" : " Tick Inherited members to search its ancestors too.")
        : esc(v.class) + " declares no members of its own." + (st.inherited ? "" : " Tick Inherited members to see what it inherits.")) + "</div>";
    }
    return h;
  }

  function sigHTML(m) {
    var args = (m.args || []).map(function (a) {
      return esc(a.name) + ': <span class="api-type">' + esc(a.type) + "</span>";
    }).join(", ");
    var ret = m.return !== undefined && m.return !== "" ? ' <span class="sp-dim">-&gt;</span> <span class="api-type">' + esc(m.return) + "</span>" : "";
    return '<span class="api-name">' + esc(m.name) + "</span>(" + args + ")" + ret;
  }

  function table(title, rows, cols, rowFn) {
    if (!rows.length) return "";
    return '<div class="api-section"><div class="sp-pane-head"><span class="sp-pane-title">' + esc(title) +
      '</span><span class="sp-pane-sub">' + rows.length + '</span></div><table class="api-table"><thead><tr>' +
      cols.map(function (c) { return "<th>" + esc(c) + "</th>"; }).join("") + "</tr></thead><tbody>" +
      rows.map(rowFn).join("") + "</tbody></table></div>";
  }

  function markSelected() {
    document.querySelectorAll("#api-class-body .api-member").forEach(function (tr) {
      tr.classList.toggle("selected", tr.getAttribute("data-member") === st.member);
    });
    document.querySelectorAll("#api-results-body [data-open]").forEach(function (li) {
      var m = li.getAttribute("data-member");
      li.classList.toggle("selected", li.getAttribute("data-open") === st.cls && (m ? m === st.member : !st.member));
    });
  }

  // --- Docs -----------------------------------------------------------------

  function docHead(sub) { $("api-doc-sub").textContent = sub; }

  function loadClassDoc() {
    var cls = st.cls;
    docHead("engine.docs " + cls);
    $("api-doc-body").innerHTML = '<div class="sp-busy">loading…</div>';
    getJSON("/panel/api/doc?class=" + encodeURIComponent(cls)).then(function (body) {
      if (cls !== st.cls || st.member) return;
      var out = $("api-doc-body");
      if (body.error) {
        st.brief = { cls: cls, html: "" };
        out.innerHTML = body.__status === 502 ? errBlock(body) :
          '<div class="sp-empty">No engine documentation for <code>' + esc(cls) + "</code>. The engine docs cover engine classes and built-in pages, not the project's own scripts; read those with <code>swallowtail script symbols</code>.</div>";
        return;
      }
      st.brief = { cls: cls, html: body.brief_html || "" };
      var brief = $("api-brief");
      if (brief) brief.innerHTML = st.brief.html;
      var h = "";
      if (body.deprecated_html) h += '<div class="api-flag err">Deprecated: ' + body.deprecated_html + "</div>";
      if (body.experimental_html) h += '<div class="api-flag">Experimental: ' + body.experimental_html + "</div>";
      h += '<div class="api-prose">' + (body.description_html || body.brief_html || '<span class="sp-dim">No description in the docs.</span>') + "</div>";
      if (body.tutorials && body.tutorials.length) {
        h += '<div class="sp-label api-tut-head">Tutorials</div><ul class="api-tut">' + body.tutorials.map(function (t) {
          return '<li><a href="' + esc(t.link) + '" target="_blank" rel="noopener noreferrer">' + esc(t.title || t.link) + "</a></li>";
        }).join("") + "</ul>";
      }
      out.innerHTML = h;
    });
  }

  function loadMemberDoc(member) {
    var cls = st.cls;
    st.member = member;
    markSelected();
    docHead("engine.docs " + cls + " " + member);
    var out = $("api-doc-body");
    out.innerHTML = '<div class="sp-busy">loading…</div>';
    getJSON("/panel/api/doc?class=" + encodeURIComponent(cls) + "&member=" + encodeURIComponent(member)).then(function (body) {
      if (cls !== st.cls || member !== st.member) return;
      var back = '<button class="sp-btn api-classdoc" type="button">&#8592; ' + esc(cls) + " doc</button>";
      if (body.error) {
        var sugg = "";
        var hint = body.error.data && body.error.data.suggestion;
        var m = /Did you mean: (.+)$/.exec(hint || "");
        if (m) {
          sugg = '<div class="api-sugg"><span class="sp-label">Did you mean</span> ' + m[1].split(/,\s*/).map(function (n) {
            return '<a class="api-xref" data-member="' + esc(n) + '"><code>' + esc(n) + "</code></a>";
          }).join(" ") + "</div>";
        }
        out.innerHTML = back + '<div class="api-member-title">' + esc(member) + "</div>" +
          (body.__status === 502 ? errBlock(body) : '<div class="sp-empty">No doc entry for <code>' + esc(member) + "</code> on " + esc(cls) +
            " or its ancestors. Accessor methods such as setters and getters are documented under their property.</div>") + sugg;
        return;
      }
      var h = back + '<div class="api-member-title">' + esc(body.member || member) + "</div>";
      (body.hits || []).forEach(function (hit) {
        h += '<div class="api-hit"><div class="api-hit-head"><span class="sp-chip">' + esc(hit.kind) + "</span>" +
          (hit.owner && hit.owner !== cls ? ' <span class="sp-dim">from</span> <a class="api-xref" data-class="' + esc(hit.owner) + '">' + esc(hit.owner) + "</a>" : "") +
          '</div><div class="api-hit-sig">' + esc(hit.signature) + '</div><div class="api-prose">' +
          (hit.html || '<span class="sp-dim">No description in the docs.</span>') + "</div></div>";
      });
      if (body.values_truncated) h += '<div class="sp-dim">' + body.values_truncated + " more values not shown.</div>";
      out.innerHTML = h;
      out.scrollTop = 0;
    });
  }

  // --- Wiring ---------------------------------------------------------------

  var filterTimer = null;

  function wire() {
    var root = $("api-root");
    if (!root || root.__wired) return;
    root.__wired = true;

    $("api-search-form").addEventListener("submit", function (e) { e.preventDefault(); search($("api-q").value); });
    $("api-back").addEventListener("click", back);

    root.addEventListener("click", function (e) {
      var ex = e.target.closest("[data-example]");
      if (ex) { search(ex.getAttribute("data-example")); return; }
      var tr = e.target.closest("[data-trail]");
      if (tr) { open(tr.getAttribute("data-trail")); return; }
      var row = e.target.closest("[data-open]");
      if (row) {
        open(row.getAttribute("data-open"), { member: row.getAttribute("data-member") || null });
        return;
      }
      if (e.target.closest(".api-classdoc")) { st.member = null; markSelected(); loadClassDoc(); return; }
      var x = e.target.closest(".api-xref");
      if (x) {
        var c = x.getAttribute("data-class"), m = x.getAttribute("data-member");
        if (c && c !== st.cls) open(c, { member: m }); else if (m) loadMemberDoc(m); else if (c) { st.member = null; loadClassDoc(); }
        return;
      }
      var mem = e.target.closest(".api-member");
      if (mem) loadMemberDoc(mem.getAttribute("data-member"));
    });

    root.addEventListener("change", function (e) {
      if (e.target.id === "api-inherited") { st.inherited = e.target.checked; loadClass(false); }
    });
    root.addEventListener("input", function (e) {
      if (e.target.id !== "api-filter") return;
      clearTimeout(filterTimer);
      var val = e.target.value;
      filterTimer = setTimeout(function () { st.filter = val.trim(); loadClass(false); }, 250);
    });
  }

  function checkState() {
    fetch("/api/state").then(function (r) { return r.json(); }).then(function (s) { setOffline(!s.connected); }).catch(function () {});
  }

  window.Studio.onShow("api", function () {
    wire();
    st.ready = true;
    checkState();
    if (st.pending) {
      var p = st.pending;
      st.pending = null;
      open(p.cls, { member: p.member });
    } else {
      setHash();
      var q = $("api-q");
      if (q && !st.cls) q.focus();
    }
  });

  window.Studio.on("connection", function (d) {
    if (st.ready) setOffline(!d.connected);
  });

  window.StudioAPI = {
    // open(className[, member]): show a class on the API tab, switching to it.
    open: function (cls, member) {
      var sec = document.getElementById("panel-api");
      if (!sec || sec.style.display === "none") {
        st.pending = { cls: String(cls), member: member || null };
        window.gmTab("api");
        return;
      }
      open(cls, { member: member || null });
    },
    search: function (q) { if (st.ready) search(q); }
  };

  function fromHash() {
    var m = /^#api:(.+)$/.exec(location.hash || "");
    if (!m) return;
    var cls = m[1];
    try { cls = decodeURIComponent(cls); } catch (e) { /* keep raw */ }
    window.StudioAPI.open(cls);
  }
  document.addEventListener("DOMContentLoaded", fromHash);
  window.addEventListener("hashchange", fromHash);
})();
