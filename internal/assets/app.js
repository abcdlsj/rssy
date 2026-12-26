(function () {
  "use strict";

  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };

  function post(url, data) {
    var body = new URLSearchParams();
    if (data) {
      Object.keys(data).forEach(function (k) {
        var v = data[k];
        if (Array.isArray(v)) v.forEach(function (x) { body.append(k, x); });
        else if (v !== undefined && v !== null) body.append(k, String(v));
      });
    }
    return fetch(url, {
      method: "POST",
      headers: {
        Accept: "application/json",
        "X-Requested-With": "fetch",
        "Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
      },
      body: body.toString(),
      credentials: "same-origin",
    }).then(function (r) {
      if (!r.ok) throw new Error(r.status);
      var ct = r.headers.get("content-type") || "";
      return ct.indexOf("json") >= 0 ? r.json() : {};
    });
  }

  // ---- Toast + undo ----
  var toastEl = $("#toast");
  var toastTimer, undoFn;
  function toast(msg, onUndo) {
    if (!toastEl) return;
    clearTimeout(toastTimer);
    undoFn = onUndo || null;
    toastEl.textContent = "";
    toastEl.appendChild(document.createTextNode(msg));
    if (onUndo) {
      var b = document.createElement("button");
      b.type = "button";
      b.textContent = "Undo";
      b.addEventListener("click", function () {
        var fn = undoFn;
        hideToast();
        if (fn) fn();
      });
      toastEl.appendChild(b);
    }
    toastEl.hidden = false;
    toastTimer = setTimeout(hideToast, onUndo ? 6000 : 2800);
  }
  function hideToast() {
    clearTimeout(toastTimer);
    undoFn = null;
    if (toastEl) toastEl.hidden = true;
  }
  function fail() { toast("Something went wrong. Try again."); }

  // Server flash toast
  var flash = $("[data-toast]");
  if (flash) {
    toast(flash.getAttribute("data-toast"));
    var strip = flash.getAttribute("data-strip");
    if (strip) {
      var u = new URL(location.href);
      u.searchParams.delete(strip);
      history.replaceState({}, "", u);
    }
  }

  // ---- Theme switcher (system -> light -> dark) ----
  (function () {
    var order = ["system", "light", "dark"];
    var labels = { system: "Theme: System", light: "Theme: Light", dark: "Theme: Dark" };
    var root = document.documentElement;
    var btn = $("[data-theme-toggle]");

    function getMode() {
      var m = root.dataset.theme;
      return order.indexOf(m) >= 0 ? m : "system";
    }
    function syncHljs(mode) {
      var darkLink = $('link[href*="github-dark"]');
      var lightLink = $('link[href*="github.min.css"]');
      if (!darkLink || !lightLink) return;
      if (mode === "dark") {
        darkLink.media = "all";
        lightLink.media = "not all";
      } else if (mode === "light") {
        darkLink.media = "not all";
        lightLink.media = "all";
      } else {
        darkLink.media = "(prefers-color-scheme: dark)";
        lightLink.media = "(prefers-color-scheme: light), (prefers-color-scheme: no-preference)";
      }
    }
    function apply(mode, persist) {
      root.dataset.theme = mode;
      if (persist) {
        try { localStorage.setItem("rssy-theme", mode); } catch (e) {}
      }
      if (btn) {
        var label = labels[mode] || labels.system;
        btn.setAttribute("title", label);
        btn.setAttribute("aria-label", label);
      }
      syncHljs(mode);
    }

    apply(getMode(), false);
    if (btn) {
      btn.addEventListener("click", function () {
        var next = order[(order.indexOf(getMode()) + 1) % order.length];
        apply(next, true);
      });
    }
  })();

  // ---- Active nav (desktop sidebar + mobile bottom bar) ----
  (function () {
    var p = location.pathname;
    var active = "home";
    if (p.indexOf("/stream") === 0) active = "stream";
    else if (p.indexOf("/favorites") === 0) active = "favorites";
    else if (p.indexOf("/feed") === 0 || p.indexOf("/explore") === 0) active = "sources";
    else if (p.indexOf("/preference") === 0) active = "preference";
    $$("[data-nav]").forEach(function (el) {
      el.classList.toggle("active", el.getAttribute("data-nav") === active);
    });

    // Immediate visual feedback on mobile bottom nav taps
    var navBar = $("#nav-progress");
    $$(".mob-btn").forEach(function (btn) {
      btn.addEventListener("click", function (e) {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        if (btn.classList.contains("active")) return;
        btn.classList.add("loading");
        if (navBar) navBar.classList.add("active");
      });
    });
    window.addEventListener("pageshow", function () {
      if (navBar) navBar.classList.remove("active");
      $$(".mob-btn.loading").forEach(function (b) { b.classList.remove("loading"); });
    });
  })();

  // ---- Keyboard shortcuts ----
  var help = $("#help");
  var closeHelp = $("[data-close-help]");
  if (closeHelp && help) closeHelp.addEventListener("click", function () { help.close(); });

  var keyHandlers = [];
  var gWait = false, gTimer;
  var gMap = { u: "/", t: "/stream", a: "/favorites", f: "/feed", e: "/explore", p: "/preference" };

  function typing(t) {
    if (!t) return false;
    var tag = t.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || t.isContentEditable;
  }

  document.addEventListener("keydown", function (e) {
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    if (typing(e.target)) {
      if (e.key === "Escape") e.target.blur();
      return;
    }
    if (gWait) {
      gWait = false;
      clearTimeout(gTimer);
      var dest = gMap[e.key];
      if (dest) { e.preventDefault(); location.href = dest; return; }
    }
    if (e.key === "g") {
      gWait = true;
      gTimer = setTimeout(function () { gWait = false; }, 800);
      return;
    }
    if (e.key === "?") {
      if (!help) return;
      e.preventDefault();
      if (help.open) help.close(); else help.showModal();
      return;
    }
    if (e.key === "u" && undoFn) {
      e.preventDefault();
      var fn = undoFn;
      hideToast();
      fn();
      return;
    }
    for (var i = 0; i < keyHandlers.length; i++) {
      if (keyHandlers[i](e)) { e.preventDefault(); return; }
    }
  });

  // ---- Floating filter popover ----
  var filterBtn = $("[data-toggle-filter]");
  var filterPop = $("#filter-pop");
  if (filterBtn && filterPop) {
    var closePop = function () {
      filterPop.hidden = true;
      filterBtn.classList.remove("armed");
    };
    filterBtn.addEventListener("click", function (e) {
      e.stopPropagation();
      var open = filterPop.hidden;
      filterPop.hidden = !open;
      filterBtn.classList.toggle("armed", open);
    });
    filterPop.addEventListener("click", function (e) { e.stopPropagation(); });
    document.addEventListener("click", function () { if (!filterPop.hidden) closePop(); });
    document.addEventListener("keydown", function (e) { if (e.key === "Escape" && !filterPop.hidden) closePop(); });
  }

  // =====================================================================
  // Timeline (articles.html)
  // =====================================================================
  var list = $("[data-list]");
  if (list) {
    var page = list.getAttribute("data-page");
    var rows = $$(".article-item", list);
    var st = { time: "all", cat: "all", hidden: !!($("#show-hidden") && $("#show-hidden").checked), hl: false };
    var cur = -1;
    var CHUNK = 24;
    var matchedRows = [];
    var renderLimit = CHUNK;
    var pendingClamp = [];
    var clampRaf = 0;

    // Lazy read-then-write prose clamp check (zero startup reflow / scroll thrash)
    function flushClampBatch() {
      clampRaf = 0;
      var batch = pendingClamp;
      pendingClamp = [];
      var toUnclamp = [];
      for (var i = 0; i < batch.length; i++) {
        var prose = batch[i];
        if (!prose.classList.contains("prose-clamped")) continue;
        if (prose.scrollHeight <= prose.clientHeight + 8) toUnclamp.push(prose);
      }
      for (var j = 0; j < toUnclamp.length; j++) {
        var p = toUnclamp[j];
        p.classList.remove("prose-clamped");
        var r = p.closest(".article-item");
        var btn = r && $("[data-act=expand]", r);
        if (btn) btn.hidden = true;
      }
    }
    var clampIO = "IntersectionObserver" in window ? new IntersectionObserver(function (entries) {
      var queued = false;
      for (var i = 0; i < entries.length; i++) {
        if (!entries[i].isIntersecting) continue;
        var el = entries[i].target;
        clampIO.unobserve(el);
        pendingClamp.push(el);
        queued = true;
      }
      if (queued && !clampRaf) clampRaf = requestAnimationFrame(flushClampBatch);
    }, { rootMargin: "320px 0px" }) : null;

    function observeClamp(row) {
      if (!clampIO || row.dataset.clampObserved) return;
      var prose = $(".prose-clamped", row);
      if (prose) {
        row.dataset.clampObserved = "1";
        clampIO.observe(prose);
      }
    }

    var sentinel = document.createElement("div");
    sentinel.className = "stream-sentinel";
    sentinel.setAttribute("aria-hidden", "true");
    list.parentNode.insertBefore(sentinel, list.nextSibling);

    function revealMore() {
      if (renderLimit >= matchedRows.length) {
        sentinel.hidden = true;
        return;
      }
      var prev = renderLimit;
      renderLimit = Math.min(matchedRows.length, renderLimit + CHUNK);
      requestAnimationFrame(function () {
        for (var i = prev; i < renderLimit; i++) {
          matchedRows[i].hidden = false;
          observeClamp(matchedRows[i]);
        }
        sentinel.hidden = renderLimit >= matchedRows.length;
      });
    }

    if ("IntersectionObserver" in window) {
      var loadIO = new IntersectionObserver(function (entries) {
        if (entries[0] && entries[0].isIntersecting) revealMore();
      }, { rootMargin: "900px 0px" });
      loadIO.observe(sentinel);
    }

    function rowMatches(r, ignoreTime) {
      if (r.classList.contains("removed")) return false;
      if (!st.hidden && r.getAttribute("data-hidden") === "1") return false;
      if (st.hl && r.getAttribute("data-hl") !== "1") return false;
      if (st.cat !== "all") {
        var rc = r.getAttribute("data-category") || "";
        if (st.cat === "inbox" ? rc !== "" : rc !== st.cat) return false;
      }
      if (!ignoreTime && st.time !== "all" && r.getAttribute("data-time") !== st.time) return false;
      return true;
    }

    function visibleRows() {
      return matchedRows.filter(function (r) { return !r.classList.contains("removed"); });
    }

    function paintCur(scroll) {
      var vis = visibleRows();
      rows.forEach(function (r) { r.classList.remove("cur"); });
      if (cur < 0 || cur >= vis.length) { cur = -1; return; }
      if (vis[cur].hidden) {
        vis[cur].hidden = false;
        observeClamp(vis[cur]);
      }
      vis[cur].classList.add("cur");
      if (scroll) vis[cur].scrollIntoView({ block: "nearest" });
    }

    function refresh(resetWindow) {
      if (resetWindow) renderLimit = CHUNK;
      matchedRows = [];
      var tCounts = { all: 0, recent: 0, week: 0, older: 0 };
      var cCounts = { all: 0, inbox: 0 };
      for (var i = 0; i < rows.length; i++) {
        var r = rows[i];
        var baseOk = !r.classList.contains("removed") &&
          (st.hidden || r.getAttribute("data-hidden") !== "1") &&
          (!st.hl || r.getAttribute("data-hl") === "1") &&
          (st.time === "all" || r.getAttribute("data-time") === st.time);
        if (baseOk) {
          cCounts.all++;
          var rc = r.getAttribute("data-category") || "";
          if (rc === "") cCounts.inbox++;
          else cCounts[rc] = (cCounts[rc] || 0) + 1;
        }
        if (rowMatches(r, true)) {
          tCounts.all++;
          var tc = r.getAttribute("data-time");
          if (tCounts[tc] !== undefined) tCounts[tc]++;
        }
        var ok = rowMatches(r, false);
        if (ok) {
          var idx = matchedRows.length;
          matchedRows.push(r);
          var shouldShow = idx < renderLimit;
          r.hidden = !shouldShow;
          if (shouldShow) observeClamp(r);
        } else {
          r.hidden = true;
        }
      }
      var vis = matchedRows.length;
      sentinel.hidden = renderLimit >= vis;
      Object.keys(tCounts).forEach(function (k) {
        var el = $("[data-count-time=" + k + "]");
        if (el) el.textContent = tCounts[k];
      });
      var totalEl = $("[data-unread-total]");
      if (totalEl && page === "home") totalEl.textContent = cCounts.all > 0 ? String(cCounts.all) : "";
      $$("[data-count-cat]").forEach(function (el) {
        var k = el.getAttribute("data-count-cat");
        var n = cCounts[k] || 0;
        el.textContent = n > 0 ? String(n) : "";
        if (k === "inbox") {
          var rowBtn = el.closest("[data-cat]");
          if (rowBtn) rowBtn.hidden = n === 0 && st.cat !== "inbox";
        }
      });
      var empty = $("#empty");
      if (empty) empty.hidden = vis !== 0;

      var markAll = $("[data-act=mark-all]");
      if (markAll) markAll.hidden = vis === 0;

      var filtered = st.hl || st.hidden;
      if (filterBtn) filterBtn.classList.toggle("has-filter", filtered);
      var resetRow = $("#filter-reset-row");
      if (resetRow) resetRow.hidden = !(st.time !== "all" || st.cat !== "all" || st.hl || st.hidden);

      if (cur >= vis) cur = vis - 1;
      paintCur(false);
    }

    $$("[data-time]").forEach(function (b) {
      b.addEventListener("click", function () {
        st.time = b.getAttribute("data-time");
        $$("[data-time]").forEach(function (x) { x.classList.toggle("active", x.getAttribute("data-time") === st.time); });
        refresh(true);
      });
    });

    $$("[data-cat]").forEach(function (b) {
      b.addEventListener("click", function () {
        st.cat = b.getAttribute("data-cat");
        $$("[data-cat]").forEach(function (x) { x.classList.toggle("active", x.getAttribute("data-cat") === st.cat); });
        refresh(true);
      });
    });

    var sh = $("#show-hidden");
    if (sh) sh.addEventListener("change", function () { st.hidden = sh.checked; refresh(true); });
    var hl = $("#only-hl");
    if (hl) hl.addEventListener("change", function () { st.hl = hl.checked; refresh(true); });

    var resetBtn = $("[data-reset-filter]");
    if (resetBtn) {
      resetBtn.addEventListener("click", function () {
        st.time = "all";
        st.cat = "all";
        st.hl = false;
        st.hidden = false;
        $$("[data-time]").forEach(function (x) { x.classList.toggle("active", x.getAttribute("data-time") === "all"); });
        $$("[data-cat]").forEach(function (x) { x.classList.toggle("active", x.getAttribute("data-cat") === "all"); });
        if (sh) sh.checked = false;
        if (hl) hl.checked = false;
        refresh();
      });
    }

    function markDone(r) {
      var uid = r.getAttribute("data-uid");
      r.classList.add("removed");
      r.hidden = true;
      refresh();
      post("/article/" + encodeURIComponent(uid) + "/mark", { read: "true" }).then(function () {
        toast("Marked read", function () {
          post("/article/" + encodeURIComponent(uid) + "/mark", { read: "false" }).then(function () {
            r.classList.remove("removed");
            r.hidden = false;
            refresh();
          }).catch(fail);
        });
      }).catch(function () {
        r.classList.remove("removed");
        r.hidden = false;
        refresh();
        fail();
      });
    }

    var markAllBtn = $("[data-act=mark-all]");
    if (markAllBtn) {
      var maArmed = false, maTimer;
      markAllBtn.addEventListener("click", function () {
        var vis = visibleRows();
        if (!vis.length) return;
        if (!maArmed) {
          maArmed = true;
          markAllBtn.classList.add("armed");
          toast("Click again to mark " + vis.length + " read");
          clearTimeout(maTimer);
          maTimer = setTimeout(function () {
            maArmed = false;
            markAllBtn.classList.remove("armed");
          }, 3500);
          return;
        }
        maArmed = false;
        clearTimeout(maTimer);
        markAllBtn.classList.remove("armed");
        var uids = vis.map(function (r) { return r.getAttribute("data-uid"); });
        vis.forEach(function (r) { r.classList.add("removed"); r.hidden = true; });
        refresh();
        post("/articles/mark", { uid: uids, read: "true" }).then(function () {
          toast("Marked " + uids.length + " read", function () {
            post("/articles/mark", { uid: uids, read: "false" }).then(function () {
              vis.forEach(function (r) { r.classList.remove("removed"); r.hidden = false; });
              refresh();
            }).catch(fail);
          });
        }).catch(function () {
          vis.forEach(function (r) { r.classList.remove("removed"); r.hidden = false; });
          refresh();
          fail();
        });
      });
    }

    function paintFavBtn(b, on) {
      if (!b) return;
      b.classList.toggle("active", on);
      var p = $("svg path", b);
      if (p) {
        p.setAttribute("fill", on ? "currentColor" : "none");
        p.setAttribute("stroke", on ? "none" : "currentColor");
      }
    }

    // Send the state the user asked for and paint only the latest reply, so a
    // double click or "f f" always ends where the click count says.
    var favSeq = {};
    function toggleFav(r, quiet) {
      var uid = r.getAttribute("data-uid");
      var want = r.getAttribute("data-fav") !== "1";
      var seq = (favSeq[uid] || 0) + 1;
      favSeq[uid] = seq;
      r.setAttribute("data-fav", want ? "1" : "0");
      post("/article/" + encodeURIComponent(uid) + "/favorite", { favorite: want ? 1 : 0 }).then(function (res) {
        if (favSeq[uid] !== seq) return;
        var on = !!res.favorite;
        r.setAttribute("data-fav", on ? "1" : "0");
        paintFavBtn($("[data-act=fav]", r), on);
        if (page === "favorites" && !on) {
          r.classList.add("removed");
          r.hidden = true;
        }
        refresh();
        if (!quiet) toast(on ? "Starred" : "Removed from Starred", function () { toggleFav(r, true); });
      }).catch(function (err) {
        if (favSeq[uid] === seq) r.setAttribute("data-fav", want ? "0" : "1");
        fail(err);
      });
    }

    list.addEventListener("click", function (e) {
      var t = e.target.closest("[data-act]");
      var r = e.target.closest(".article-item");
      if (!r) return;
      cur = visibleRows().indexOf(r);
      paintCur(false);
      if (!t) return;
      var act = t.getAttribute("data-act");
      if (act === "done") { e.preventDefault(); markDone(r); }
      else if (act === "fav") { e.preventDefault(); toggleFav(r); }
      else if (act === "open") { r.classList.add("seen"); }
      else if (act === "expand") {
        e.preventDefault();
        var prose = $(".prose", r);
        if (!prose) return;
        var expanded = !prose.classList.toggle("prose-clamped");
        t.textContent = expanded ? "Show less" : "Show more";
      }
    });

    keyHandlers.push(function (e) {
      var vis = visibleRows();
      var k = e.key;
      if (k === "j") { cur = Math.min(vis.length - 1, cur + 1); paintCur(true); return true; }
      if (k === "k") { cur = Math.max(0, cur - 1); paintCur(true); return true; }
      var r = vis[cur];
      if (!r) return false;
      if (k === "Enter") { var rd = $("[data-act=read]", r) || $(".article-link", r); if (rd) rd.click(); return true; }
      if (k === "o") { var lnk = $(".article-link", r); if (lnk) lnk.click(); return true; }
      if (k === "f") { toggleFav(r); return true; }
      if (k === "e" && $("[data-act=done]", r)) { markDone(r); return true; }
      return false;
    });

    refresh(true);
  }

  // =====================================================================
  // Feed settings panel (on /feed/:id and /feed)
  // =====================================================================
  $$("[data-feed-panel]").forEach(function (panel) {
    var id = panel.getAttribute("data-feed-panel");
    function save(msg) {
      var data = {};
      ["hide_unread", "enable_readability", "highlight"].forEach(function (n) {
        var el = $("[name=" + n + "]", panel);
        if (el && el.checked) data[n] = "true";
      });
      var cat = $("[name=category]", panel);
      if (cat) { data.category = cat.value; data.set_category = "true"; }
      post("/feed/" + id + "/update", data).then(function () {
        toast(msg || "Saved");
        var item = panel.closest(".feed-item");
        if (item) {
          if (cat) item.setAttribute("data-category", cat.value);
          var hid = $(".is-hidden", item);
          var hu = $("[name=hide_unread]", panel);
          if (hid && hu) hid.hidden = !hu.checked;
        }
      }).catch(fail);
    }
    $$("input[type=checkbox], select", panel).forEach(function (el) {
      el.addEventListener("change", function () { save(el.tagName === "SELECT" ? "Topic saved" : "Saved"); });
    });
    var noscript = $(".panel-save", panel);
    if (noscript) noscript.hidden = true;
  });

  $$("[data-toggle-panel]").forEach(function (b) {
    b.hidden = false;
    var panel = document.getElementById(b.getAttribute("data-toggle-panel"));
    if (panel) panel.hidden = true;
    b.addEventListener("click", function () {
      if (!panel) return;
      panel.hidden = !panel.hidden;
      b.classList.toggle("armed", !panel.hidden);
    });
  });

  $$("[data-refresh]").forEach(function (b) {
    b.addEventListener("click", function (e) {
      e.preventDefault();
      var id = b.getAttribute("data-refresh");
      b.disabled = true;
      b.style.opacity = "0.4";
      post("/feed/" + id + "/refresh", {}).then(function () {
        if (b.hasAttribute("data-reload")) { location.reload(); return; }
        b.disabled = false;
        b.style.opacity = "";
        toast("Refreshed");
      }).catch(function () {
        b.disabled = false;
        b.style.opacity = "";
        fail();
      });
    });
  });

  $$("[data-confirm]").forEach(function (b) {
    var armed = false, label = b.textContent, timer;
    b.addEventListener("click", function (e) {
      if (armed) return;
      e.preventDefault();
      armed = true;
      b.textContent = b.getAttribute("data-confirm");
      b.classList.add("danger-t");
      timer = setTimeout(function () {
        armed = false;
        b.textContent = label;
        b.classList.remove("danger-t");
      }, 4000);
    });
  });

  // ---- Feeds page topic chips ----
  var feedChips = $("[data-feed-chips]");
  if (feedChips) {
    var switchCategory = function (category, updateURL) {
      var n = 0;
      $$("[data-fcat]").forEach(function (c) { c.classList.toggle("active", c.getAttribute("data-fcat") === category); });
      $$(".feed-item").forEach(function (f) {
        var fc = f.getAttribute("data-category") || "";
        var vis = category === "all" || (category === "inbox" ? fc === "" : fc === category);
        f.hidden = !vis;
        if (vis) n++;
      });
      var empty = $("#feeds-empty");
      if (empty) empty.hidden = n !== 0;
      if (updateURL) {
        var url = new URL(location.href);
        if (category === "all") url.searchParams.delete("category");
        else url.searchParams.set("category", category);
        history.replaceState({}, "", url);
      }
    };
    $$("[data-fcat]").forEach(function (c) {
      c.addEventListener("click", function () { switchCategory(c.getAttribute("data-fcat"), true); });
    });
    switchCategory(feedChips.getAttribute("data-current") || "all", false);
  }

  var opml = $("#upfile");
  if (opml) {
    var imp = $("[data-act=import]");
    if (imp) imp.addEventListener("click", function () { opml.click(); });
    opml.addEventListener("change", function () {
      if (opml.files.length) { toast("Importing…"); opml.form.submit(); }
    });
  }

  // =====================================================================
  // Reader
  // =====================================================================
  var reader = $(".reader");
  if (reader) {
    var bar = $(".progress");
    if (bar) {
      var progressTick = false;
      var updateProgress = function () {
        progressTick = false;
        var h = document.documentElement.scrollHeight - innerHeight;
        var p = h > 0 ? Math.min(1, Math.max(0, scrollY / h)) : 0;
        bar.style.transform = "scaleX(" + p + ")";
      };
      window.addEventListener("scroll", function () {
        if (progressTick) return;
        progressTick = true;
        requestAnimationFrame(updateProgress);
      }, { passive: true });
    }
    var favBtn = $("[data-reader-fav]");
    var setFav = function (on) {
      favBtn.classList.toggle("active", on);
      var p = $("svg path", favBtn);
      if (p) {
        p.setAttribute("fill", on ? "currentColor" : "none");
        p.setAttribute("stroke", on ? "none" : "currentColor");
      }
    };
    var readerFavSeq = 0;
    var flipFav = function (quiet) {
      var want = !favBtn.classList.contains("active");
      var seq = ++readerFavSeq;
      setFav(want);
      post("/article/" + encodeURIComponent(favBtn.getAttribute("data-reader-fav")) + "/favorite", { favorite: want ? 1 : 0 }).then(function (res) {
        if (seq !== readerFavSeq) return;
        setFav(!!res.favorite);
        if (!quiet) toast(res.favorite ? "Starred" : "Removed from Starred", function () { flipFav(true); });
      }).catch(function (err) {
        if (seq === readerFavSeq) setFav(!want);
        fail(err);
      });
    };
    if (favBtn) favBtn.addEventListener("click", function (e) { e.preventDefault(); flipFav(false); });
    keyHandlers.push(function (e) {
      var go = function (sel) { var a = $(sel); if (a) { location.href = a.href; return true; } return false; };
      if (e.key === "j") return go("[data-next]");
      if (e.key === "k") return go("[data-prev]");
      if (e.key === "Escape") return go("[data-back]");
      if (e.key === "o") { var o = $("[data-orig]"); if (o) { window.open(o.href, "_blank", "noopener"); return true; } }
      if (e.key === "f" && favBtn) { flipFav(false); return true; }
      return false;
    });
  }

  // =====================================================================
  // Explore / Stream
  // =====================================================================
  var xq = $("#explore-q");
  if (xq) keyHandlers.push(function (e) { if (e.key === "/") { xq.focus(); return true; } return false; });
  $$("form.explore-add").forEach(function (form) {
    form.addEventListener("submit", function () {
      var b = $("button", form);
      b.disabled = true;
      b.textContent = "Adding…";
    });
  });

  // =====================================================================
  // Buzzing Recommended Stream
  // =====================================================================
  var buzLoading = $("[data-buz-loading]");
  if (buzLoading) {
    setTimeout(function () { location.reload(); }, 1500);
  }
  var buzList = $("[data-buz-list]");
  if (buzList) {
    var buzSource = "all";
    var buzItems = $$(".buz-item", buzList);
    var buzEmpty = $("#buz-empty");
    var BUZ_CHUNK = 24;
    var buzMatched = [];
    var buzLimit = BUZ_CHUNK;

    var buzSentinel = document.createElement("div");
    buzSentinel.className = "stream-sentinel";
    buzSentinel.setAttribute("aria-hidden", "true");
    buzList.parentNode.insertBefore(buzSentinel, buzList.nextSibling);

    function revealMoreBuz() {
      if (buzLimit >= buzMatched.length) {
        buzSentinel.hidden = true;
        return;
      }
      var prev = buzLimit;
      buzLimit = Math.min(buzMatched.length, buzLimit + BUZ_CHUNK);
      requestAnimationFrame(function () {
        for (var i = prev; i < buzLimit; i++) buzMatched[i].hidden = false;
        buzSentinel.hidden = buzLimit >= buzMatched.length;
      });
    }

    if ("IntersectionObserver" in window) {
      var buzIO = new IntersectionObserver(function (entries) {
        if (entries[0] && entries[0].isIntersecting) revealMoreBuz();
      }, { rootMargin: "900px 0px" });
      buzIO.observe(buzSentinel);
    }

    var HEART_EMPTY = '<svg class="ki" width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 21.4L3.548 13.131A5.15 5.15 0 1 1 12 7.718A5.15 5.15 0 1 1 20.452 13.131Z"/></svg>';
    var HEART_FULL = '<svg class="ki" width="17" height="17" viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 21.4L3.548 13.131A5.15 5.15 0 1 1 12 7.718A5.15 5.15 0 1 1 20.452 13.131Z" fill="currentColor" stroke="currentColor"/></svg>';

    function syncBuzView(resetWindow) {
      if (resetWindow) buzLimit = BUZ_CHUNK;
      buzMatched = [];
      var counts = { all: 0 };
      for (var i = 0; i < buzItems.length; i++) {
        var el = buzItems[i];
        if (el.dataset.dismissed === "1") {
          el.hidden = true;
          continue;
        }
        var src = el.getAttribute("data-source") || "";
        counts.all++;
        counts[src] = (counts[src] || 0) + 1;
        var show = buzSource === "all" || src === buzSource;
        if (show) {
          var idx = buzMatched.length;
          buzMatched.push(el);
          el.hidden = idx >= buzLimit;
        } else {
          el.hidden = true;
        }
      }
      buzSentinel.hidden = buzLimit >= buzMatched.length;
      $$("[data-buz-cnt]").forEach(function (c) {
        var k = c.getAttribute("data-buz-cnt");
        c.textContent = counts[k] || "";
      });
      if (buzEmpty) buzEmpty.hidden = buzMatched.length > 0;
    }

    function sendBuzFeedback(el, action) {
      return post("/stream/feedback", {
        id: el.getAttribute("data-buz-id") || "",
        action: action,
        source: el.getAttribute("data-source") || "",
        category: el.getAttribute("data-category") || "",
        tags: el.getAttribute("data-tags") || "",
        title: el.getAttribute("data-title") || "",
      });
    }

    $$("[data-buz-src]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        buzSource = btn.getAttribute("data-buz-src") || "all";
        $$("[data-buz-src]").forEach(function (b) {
          b.classList.toggle("active", (b.getAttribute("data-buz-src") || "all") === buzSource);
        });
        syncBuzView(true);
      });
    });

    syncBuzView(true);

    buzList.addEventListener("click", function (e) {
      var actBtn = e.target.closest("[data-buz-act]");
      if (actBtn) {
        var card = actBtn.closest(".buz-item");
        if (!card) return;
        var act = actBtn.getAttribute("data-buz-act");
        if (act === "like") {
          var liked = card.getAttribute("data-liked") === "1";
          var next = !liked;
          card.setAttribute("data-liked", next ? "1" : "0");
          actBtn.classList.toggle("active", next);
          actBtn.innerHTML = next ? HEART_FULL : HEART_EMPTY;
          sendBuzFeedback(card, next ? "like" : "unlike")
            .then(function () { if (next) toast("More like this in For You"); })
            .catch(fail);
        } else if (act === "dismiss") {
          card.dataset.dismissed = "1";
          syncBuzView();
          sendBuzFeedback(card, "dismiss").catch(fail);
          toast("Less like this", function () {
            delete card.dataset.dismissed;
            syncBuzView();
            sendBuzFeedback(card, "undo_dismiss").catch(fail);
          });
        }
        return;
      }

      var openLink = e.target.closest("[data-buz-open]");
      if (openLink) {
        var openCard = openLink.closest(".buz-item");
        if (openCard) sendBuzFeedback(openCard, "open").catch(function () {});
      }
    });

    var buzRefresh = $("[data-buz-refresh]");
    if (buzRefresh) {
      buzRefresh.addEventListener("click", function () {
        buzRefresh.disabled = true;
        post("/stream/refresh")
          .then(function () { location.reload(); })
          .catch(function () { buzRefresh.disabled = false; fail(); });
      });
    }
  }

  // =====================================================================
  // Preferences
  // =====================================================================
  var prefs = $("#prefs");
  if (prefs) {
    var bar2 = $(".savebar", prefs), dirty = false;
    var markDirty = function () {
      if (dirty) return;
      dirty = true;
      bar2.hidden = false;
      bar2.classList.add("dirty");
    };
    prefs.addEventListener("input", function (e) { if (e.target.name) markDirty(); });
    prefs.addEventListener("change", function (e) { if (e.target.name) markDirty(); });
    $("[data-act=discard]", bar2).addEventListener("click", function () { location.reload(); });
    prefs.addEventListener("submit", function () { dirty = false; });
    window.addEventListener("beforeunload", function (e) { if (dirty) { e.preventDefault(); e.returnValue = ""; } });

    $$("[data-collapse]", prefs).forEach(function (el) {
      var src = document.getElementById(el.getAttribute("data-collapse"));
      if (!src) return;
      var sync = function () { el.hidden = !src.checked; };
      src.addEventListener("change", sync);
      sync();
    });
    $$("[data-copy]", prefs).forEach(function (b) {
      b.addEventListener("click", function () {
        var text = b.getAttribute("data-copy") || "";
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text).then(function () { toast("Copied"); }).catch(fail);
        } else {
          toast("Copied");
        }
      });
    });
    $$("[data-reveal]", prefs).forEach(function (b) {
      b.hidden = false;
      b.addEventListener("click", function () {
        var el = document.getElementById(b.getAttribute("data-reveal"));
        if (!el) return;
        var show = el.type === "password";
        el.type = show ? "text" : "password";
        b.classList.toggle("shown", show);
      });
    });
    $$("[data-clean]", prefs).forEach(function (b) {
      b.addEventListener("click", function () {
        var box = document.getElementById("clean-" + b.getAttribute("data-clean"));
        $$("[data-clean]", prefs).forEach(function (x) { x.hidden = true; });
        box.hidden = false;
      });
    });
    $$("[data-act=cleanno]", prefs).forEach(function (b) {
      b.addEventListener("click", function () {
        b.closest(".confirm").hidden = true;
        $$("[data-clean]", prefs).forEach(function (x) { x.hidden = false; });
      });
    });
  }
})();
