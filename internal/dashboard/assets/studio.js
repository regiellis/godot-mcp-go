// Studio core: the one shared helper every panel script uses. Loaded before the
// panel scripts. Panels never talk to the editor directly; they go through
// Studio.call (POST /api/call with the session token) and Studio.on (the
// server-sent event stream).
(function () {
  "use strict";

  var meta = document.querySelector('meta[name="studio-token"]');
  var token = meta ? meta.getAttribute("content") : "";
  var listeners = {};      // topic -> [fn]
  var showHooks = {};      // panel -> [fn]
  var state = { connected: false, push: false, playing: false };

  function emit(topic, data) {
    (listeners[topic] || []).forEach(function (fn) {
      try { fn(data); } catch (e) { console.error("studio listener", topic, e); }
    });
    (listeners["*"] || []).forEach(function (fn) {
      try { fn(data, topic); } catch (e) { console.error("studio listener *", e); }
    });
  }

  var Studio = {
    token: token,
    state: state,

    // call(method, params) -> Promise<{result, error, ms}>. Never rejects for an
    // addon refusal: check .error ({code, message, data}). Rejects only when the
    // Studio server itself cannot be reached.
    call: function (method, params) {
      return fetch("/api/call", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Studio-Token": token },
        body: JSON.stringify({ method: method, params: params || {} })
      }).then(function (r) { return r.json(); });
    },

    // on(topic, fn): topics are activity, calls, game, connection, or "*".
    on: function (topic, fn) {
      (listeners[topic] = listeners[topic] || []).push(fn);
    },

    // onShow(panel, fn): run fn each time the panel's tab is shown (after its
    // fragment first loads).
    onShow: function (panel, fn) {
      (showHooks[panel] = showHooks[panel] || []).push(fn);
    },

    // esc(s): HTML-escape any value for innerHTML.
    esc: function (s) {
      return String(s === undefined || s === null ? "" : s)
        .replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;").replace(/'/g, "&#39;");
    },

    // pretty(v): a compact, readable rendering of a JSON value.
    pretty: function (v) {
      try { return JSON.stringify(v, null, 2); } catch (e) { return String(v); }
    },

    // errorHTML(err): the standard error block for an addon or transport error.
    errorHTML: function (err) {
      if (!err) return "";
      var hint = err.data && (err.data.suggestion || err.data.unknown_params_hint);
      return '<div class="sp-error"><span class="err-chip">' + Studio.esc(err.code) + '</span> ' +
        Studio.esc(err.message) + (hint ? '<div class="sp-error-hint">' + Studio.esc(hint) + "</div>" : "") + "</div>";
    },

    _fireShow: function (panel) {
      (showHooks[panel] || []).forEach(function (fn) {
        try { fn(); } catch (e) { console.error("studio onShow", panel, e); }
      });
    }
  };
  window.Studio = Studio;

  // --- Event stream ---------------------------------------------------------
  var es = null;
  function connect() {
    es = new EventSource("/events?token=" + encodeURIComponent(token));
    ["activity", "calls", "game", "connection"].forEach(function (topic) {
      es.addEventListener(topic, function (ev) {
        var data = null;
        try { data = JSON.parse(ev.data); } catch (e) { return; }
        if (topic === "connection") { state.connected = !!data.connected; state.push = !!data.push; }
        if (topic === "game") { state.playing = !!data.playing; }
        emit(topic, data);
      });
    });
    es.onerror = function () {
      // EventSource reconnects on its own; tell panels the stream is down.
      if (state.connected) { state.connected = false; emit("connection", { connected: false, push: false, stream: false }); }
    };
  }
  connect();

  // --- Tabs -----------------------------------------------------------------
  // A tab shows its section. A panel section (data-panel) loads its fragment the
  // first time it is shown (hx-trigger="studio-show once"), then runs the
  // panel's onShow hooks on every show.
  var loaded = {};
  window.gmTab = function (name) {
    document.querySelectorAll(".stage > section").forEach(function (sec) {
      sec.style.display = sec.getAttribute("data-tab") === name ? "" : "none";
    });
    document.querySelectorAll(".topbar .tab").forEach(function (t) {
      t.classList.toggle("active", t.getAttribute("data-tab") === name);
    });
    var sec = document.querySelector('.stage > section[data-tab="' + name + '"]');
    if (sec && sec.hasAttribute("data-panel")) {
      if (!loaded[name]) {
        loaded[name] = true;
        sec.addEventListener("htmx:afterSwap", function once(e) {
          if (e.target !== sec) return;
          sec.removeEventListener("htmx:afterSwap", once);
          Studio._fireShow(name);
        });
        window.htmx.trigger(sec, "studio-show");
      } else {
        Studio._fireShow(name);
      }
    }
    // Keep a deep link (#api:Label) when it already names this tab.
    if (Studio.hashTab() !== name) {
      try { history.replaceState(null, "", "#" + name); } catch (e) { /* file:// or sandbox */ }
    }
  };

  // hashTab / hashArg split a "#<tab>[:<arg>]" deep link, e.g. #api:Label.
  Studio.hashTab = function () { return decodeURIComponent((location.hash || "").slice(1)).split(":")[0]; };
  Studio.hashArg = function () {
    var h = decodeURIComponent((location.hash || "").slice(1));
    var i = h.indexOf(":");
    return i < 0 ? "" : h.slice(i + 1);
  };
  document.addEventListener("DOMContentLoaded", function () {
    var start = Studio.hashTab();
    if (start && document.querySelector('.topbar .tab[data-tab="' + start + '"]')) window.gmTab(start);
  });
})();
