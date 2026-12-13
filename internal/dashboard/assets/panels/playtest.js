// playtest panel script (Studio). Owned by panel_playtest.go.
// The list, reports and comparisons are server-rendered HTML fragments
// (GET /panel/playtest/list|report|compare). Recording goes through
// Studio.call: playtest.start, playtest.mark, playtest.stop, and
// playtest.status for the live counters while the panel is open.
(function () {
  "use strict";

  var esc = function (s) { return window.Studio.esc(s); };
  var st = {
    wired: false,
    selected: null,         // file name of the open report
    view: null,             // "report" | "compare"
    recording: false,
    playing: null,          // null = unknown
    timer: null,
    seq: 0
  };

  function $(id) { return document.getElementById(id); }
  function visible() {
    var sec = $("panel-playtest");
    return !!sec && sec.style.display !== "none";
  }
  function fps() {
    var v = parseFloat(($("pt-fps") || {}).value);
    return v > 0 && v <= 1000 ? v : 60;
  }
  function status(t) { var el = $("pt-status"); if (el) el.textContent = t || ""; }

  // --- List -----------------------------------------------------------------

  function loadList(thenOpen) {
    return fetch("/panel/playtest/list", { cache: "no-store" }).then(function (r) { return r.text(); }).then(function (html) {
      var list = $("pt-list");
      if (!list) return;
      list.innerHTML = html;
      fillSelects();
      if (thenOpen) openReport(thenOpen);
      else markSelected();
    }).catch(function () { status("studio server unreachable"); });
  }

  function sessions() {
    return Array.prototype.slice.call(document.querySelectorAll("#pt-list .pt-session:not([data-bad])"));
  }

  function fillSelects() {
    var rows = sessions();
    var b = $("pt-before"), a = $("pt-after");
    var keepB = b.value, keepA = a.value;
    var opts = rows.map(function (li) {
      var f = li.getAttribute("data-file");
      var when = (li.querySelector(".pt-s-when") || {}).textContent || "";
      return '<option value="' + esc(f) + '">' + esc(li.getAttribute("data-name")) + "  " + esc(when) + "</option>";
    }).join("");
    if (!rows.length) opts = '<option value="">no sessions</option>';
    b.innerHTML = opts; a.innerHTML = opts;
    b.disabled = a.disabled = rows.length < 2;
    // default: the second newest before, the newest after (compare --latest)
    var files = rows.map(function (li) { return li.getAttribute("data-file"); });
    b.value = files.indexOf(keepB) >= 0 ? keepB : (files[1] || files[0] || "");
    a.value = files.indexOf(keepA) >= 0 ? keepA : (files[0] || "");
    $("pt-compare").disabled = rows.length < 2;
  }

  function markSelected() {
    document.querySelectorAll("#pt-list .pt-session").forEach(function (li) {
      li.classList.toggle("selected", st.view === "report" && li.getAttribute("data-file") === st.selected);
    });
  }

  // --- Report and compare ---------------------------------------------------

  function show(url, label) {
    var mine = ++st.seq;
    var main = $("pt-main");
    status("reading " + label + "…");
    var t0 = performance.now();
    fetch(url, { cache: "no-store" }).then(function (r) { return r.text(); }).then(function (html) {
      if (mine !== st.seq) return;
      main.innerHTML = html;
      main.scrollTop = 0;
      status(Math.round(performance.now() - t0) + " ms");
    }).catch(function () { status("studio server unreachable"); });
  }

  function openReport(file) {
    st.selected = file;
    st.view = "report";
    markSelected();
    show("/panel/playtest/report?file=" + encodeURIComponent(file) + "&fps=" + fps(), file);
  }

  function compare() {
    var b = $("pt-before").value, a = $("pt-after").value;
    if (!b || !a) return;
    st.view = "compare";
    markSelected();
    show("/panel/playtest/compare?before=" + encodeURIComponent(b) + "&after=" + encodeURIComponent(a) + "&fps=" + fps(), "comparison");
  }

  // --- Recording ------------------------------------------------------------

  function setButtons() {
    var canRec = st.playing === true;
    $("pt-start").disabled = !canRec || st.recording;
    $("pt-mark").disabled = !st.recording;
    $("pt-stop").disabled = !st.recording;
  }

  function live(html) { var el = $("pt-live"); if (el) el.innerHTML = html; }

  function fmtS(ms) { return (ms / 1000).toFixed(1) + "s"; }

  function poll() {
    if (!visible()) { stopPolling(); return; }
    var wasRec = st.recording;
    window.Studio.call("playtest.status", {}).then(function (res) {
      if (res.error) {
        st.recording = false;
        st.playing = res.error.code === -1 ? null : false;
        live(res.error.code === -1
          ? '<span class="sp-dim">editor offline</span>'
          : '<span class="sp-dim">game not running: start it with <code>swallowtail scene play</code></span>');
        setButtons();
        return;
      }
      var s = res.result || {};
      var was = st.recording;
      st.playing = true;
      st.recording = !!s.recording;
      if (st.recording) {
        var rf = s.recent_frames || {};
        live('<span class="pt-rec-dot"></span><b>REC</b> ' + esc(s.name) +
          '<span class="pt-live-v">' + fmtS(s.elapsed_ms || 0) + "</span>" +
          '<span class="pt-live-v">' + (s.frames || 0) + " frames</span>" +
          '<span class="pt-live-v">' + (s.marks || 0) + " marks</span>" +
          '<span class="pt-live-v">' + (s.events || 0) + " events</span>" +
          (s.errors ? '<span class="pt-live-v err">' + s.errors + " errors</span>" : "") +
          (rf.count ? '<span class="pt-live-v">avg ' + Number(rf.avg_ms).toFixed(2) + " / worst " + Number(rf.max_ms).toFixed(2) + " ms</span>" : "") +
          (s.section ? '<span class="pt-live-v sp-dim">in ' + esc(s.section) + "</span>" : ""));
      } else {
        live('<span class="sp-dim">game running, not recording</span>');
        if (was) loadList(); // stopped elsewhere (CLI, game code): the file is new
      }
      setButtons();
      if (st.recording !== wasRec) schedule();
    }).catch(function () { live('<span class="sp-dim">studio server unreachable</span>'); });
  }

  // Polling is gentle on the editor's call log: once a second while a session
  // records, every four seconds while the game runs idle, never while the game
  // is stopped (the "game" event wakes it).
  function schedule() {
    stopPolling();
    if (!visible() || st.playing === false) return;
    st.timer = setTimeout(function () { st.timer = null; poll(); schedule(); }, st.recording ? 1000 : 4000);
  }
  function stopPolling() { if (st.timer) { clearTimeout(st.timer); st.timer = null; } }

  function refreshState() {
    fetch("/api/state", { cache: "no-store" }).then(function (r) { return r.json(); }).then(function (s) {
      if (!s.connected) {
        st.playing = null;
        live('<span class="sp-dim">editor offline: start it with <code>swallowtail launch</code></span>');
        setButtons();
        return;
      }
      st.playing = !!s.playing;
      if (st.playing) { poll(); schedule(); }
      else { st.recording = false; live('<span class="sp-dim">game not running: start it with <code>swallowtail scene play</code></span>'); setButtons(); }
    }).catch(function () {});
  }

  function act(method, params, after) {
    status(method + "…");
    window.Studio.call(method, params).then(function (res) {
      if (res.error) {
        status("");
        $("pt-main").insertAdjacentHTML("afterbegin", '<div class="pt-actionerr">' + window.Studio.errorHTML(res.error) + "</div>");
        return;
      }
      status(method + " ok (" + res.ms + " ms)");
      if (after) after(res.result || {});
      poll();
      schedule();
    });
  }

  function start() {
    var name = $("pt-name").value.trim();
    act("playtest.start", name ? { name: name } : {});
  }
  function mark() {
    var label = $("pt-label").value.trim();
    if (!label) { $("pt-label").focus(); status("name the checkpoint first"); return; }
    act("playtest.mark", { label: label }, function () { $("pt-label").value = ""; });
  }
  function stop() {
    act("playtest.stop", {}, function (r) {
      st.recording = false;
      var p = String(r.absolute_path || r.path || "");
      var file = p.split(/[\\/]/).pop();
      loadList(file && /\.json$/i.test(file) ? file : null);
    });
  }

  // --- Wiring ---------------------------------------------------------------

  function wire() {
    var root = $("pt-root");
    if (!root || st.wired) return;
    st.wired = true;
    $("pt-start").addEventListener("click", start);
    $("pt-mark").addEventListener("click", mark);
    $("pt-stop").addEventListener("click", stop);
    $("pt-compare").addEventListener("click", compare);
    $("pt-refresh").addEventListener("click", function () { loadList(); });
    $("pt-label").addEventListener("keydown", function (e) { if (e.key === "Enter") mark(); });
    $("pt-name").addEventListener("keydown", function (e) { if (e.key === "Enter" && !$("pt-start").disabled) start(); });
    $("pt-fps").addEventListener("change", function () {
      if (st.view === "report" && st.selected) openReport(st.selected);
      else if (st.view === "compare") compare();
    });
    $("pt-list").addEventListener("click", function (e) {
      var li = e.target.closest(".pt-session");
      if (li && !li.hasAttribute("data-bad")) openReport(li.getAttribute("data-file"));
      else if (li) {
        st.selected = li.getAttribute("data-file");
        st.view = "report";
        markSelected();
        show("/panel/playtest/report?file=" + encodeURIComponent(st.selected) + "&fps=" + fps(), st.selected);
      }
    });
  }

  window.Studio.onShow("playtest", function () {
    wire();
    loadList();
    refreshState();
  });

  window.Studio.on("game", function (d) {
    if (!visible()) return;
    st.playing = !!d.playing;
    if (!d.playing) {
      var was = st.recording;
      st.recording = false;
      stopPolling();
      live('<span class="sp-dim">game not running: start it with <code>swallowtail scene play</code></span>');
      setButtons();
      if (was) loadList();
      return;
    }
    poll();
    schedule();
  });
})();
