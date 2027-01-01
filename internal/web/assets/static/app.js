// MediaManager front-end helpers.
(function () {
  "use strict";

  // Live-filter the findings table rows by the search box value and the
  // selected library filter.
  function filterFindings() {
    var box = document.getElementById("finding-search");
    var q = (box ? box.value : "").toLowerCase().trim();
    var libSel = document.getElementById("finding-lib-filter");
    var lib = libSel ? libSel.value : "";
    var rows = document.querySelectorAll("#findings tbody tr");
    for (var i = 0; i < rows.length; i++) {
      var textMatch = rows[i].textContent.toLowerCase().indexOf(q) !== -1;
      var memberships = (rows[i].getAttribute("data-libraries") || "").split(" ");
      var libMatch = !lib || rows[i].getAttribute("data-library") === lib || memberships.indexOf(lib) !== -1;
      rows[i].style.display = textMatch && libMatch ? "" : "none";
    }
  }
  window.mmFilterFindings = filterFindings;

  // Copy text to the clipboard, falling back to execCommand for non-secure
  // (plain http) contexts where navigator.clipboard is unavailable.
  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).catch(function () {
        legacyCopy(text);
      });
      return;
    }
    legacyCopy(text);
  }

  function legacyCopy(text) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.top = "-1000px";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try {
      document.execCommand("copy");
    } catch (e) {
      /* ignore */
    }
    document.body.removeChild(ta);
  }

  function onCopyClick(e) {
    var el = e.target.closest ? e.target.closest("[data-copy]") : null;
    if (!el) return;
    e.preventDefault();
    copyText(el.getAttribute("data-copy") || "");
    el.classList.add("copied");
    setTimeout(function () {
      el.classList.remove("copied");
    }, 1200);
  }

  // Limit how many rows of a rated list are visible, controlled by its dropdown.
  function applyRatedLimit(select) {
    var card = select.closest ? select.closest(".card") : null;
    if (!card) return;
    var list = card.querySelector(".rated-list");
    if (!list) return;
    var limit = parseInt(select.value, 10) || 10;
    var rows = list.querySelectorAll(".rated-row");
    for (var i = 0; i < rows.length; i++) {
      rows[i].hidden = i >= limit;
    }
  }

  // Reorder a rated list by the "<data attribute>:<direction>" of its dropdown.
  function applySort(select) {
    var card = select.closest ? select.closest(".card") : null;
    if (!card) return;
    var list = card.querySelector(".rated-list");
    if (!list) return;
    var parts = (select.value || "").split(":");
    var attr = "data-" + parts[0];
    var dir = parts[1] === "asc" ? 1 : -1;
    var rows = Array.prototype.slice.call(list.querySelectorAll(".rated-row"));
    rows.sort(function (a, b) {
      var av = a.getAttribute(attr) || "";
      var bv = b.getAttribute(attr) || "";
      var an = parseFloat(av);
      var bn = parseFloat(bv);
      if (!isNaN(an) && !isNaN(bn)) return (an - bn) * dir;
      return av.localeCompare(bv) * dir;
    });
    for (var i = 0; i < rows.length; i++) {
      list.appendChild(rows[i]);
    }
    var limit = card.querySelector(".rated-limit");
    if (limit) applyRatedLimit(limit);
  }

  function onRatedLimitChange(e) {
    var t = e.target;
    if (!t || !t.classList) return;
    if (t.classList.contains("rated-limit")) {
      applyRatedLimit(t);
    } else if (t.classList.contains("sort-list")) {
      applySort(t);
    }
  }

  // The menu for phones opens without scripts; this only closes it again.
  var desktopNav = window.matchMedia("(min-width: 768px)");

  function closeNav() {
    var menu = document.getElementById("nav-menu");
    if (menu) menu.removeAttribute("open");
  }

  function onNavClick(e) {
    if (e.target.closest && (e.target.closest("#nav-menu a") || !e.target.closest("#nav-menu"))) closeNav();
  }

  function onNavKeydown(e) {
    if (e.key === "Escape") closeNav();
  }

  function onViewportChange(e) {
    if (e.matches) closeNav();
  }

  // back on every polling GET so the server can answer 204 when nothing changed
  // and htmx leaves the DOM untouched instead of re-swapping it.
  var VIEW_TAG = "X-MM-View";
  var viewTags = {};

  function regionID(detail) {
    var el = detail.target || detail.elt;
    return el && el.id ? el.id : "";
  }

  // A polled region is left alone while somebody has a menu in it open or chooses
  // something there. It is asked for again as soon as that is over.
  var keptRegions = {};

  function onBeforeSwap(e) {
    var el = e.detail.target;
    if (!el || !el.id || !el.hasAttribute || !el.hasAttribute("data-keep-open")) return;
    var focused = document.activeElement;
    var chosen = el.querySelector('input[type="checkbox"]:checked') && !(e.detail.requestConfig && e.detail.requestConfig.triggeringEvent);
    var busy = el.querySelector("details[data-menu][open]") || chosen || (focused && focused.tagName === "SELECT" && el.contains(focused));
    keptRegions[el.id] = !!busy;
    if (busy) e.detail.shouldSwap = false;
  }

  function onConfigRequest(e) {
    var id = regionID(e.detail);
    if (id && viewTags[id] && String(e.detail.verb).toLowerCase() === "get") {
      e.detail.headers[VIEW_TAG] = viewTags[id];
    }
  }

  function onAfterRequest(e) {
    var id = regionID(e.detail);
    var xhr = e.detail.xhr;
    if (!id || !xhr) return;
    var tag = xhr.getResponseHeader(VIEW_TAG);
    if (tag && !keptRegions[id]) {
      viewTags[id] = tag;
    } else {
      delete viewTags[id];
    }
  }

  // The search in the header. What is known here comes at once, TMDB only after a pause.
  // Without this it is a plain form with a page of results.
  var OWN_PAUSE = 90;
  var MORE_PAUSE = 400;
  var LEAST_MORE = 3;

  function siteSearch() {
    var form = document.querySelector("[data-search]");
    if (!form) return;
    var input = form.querySelector('[role="combobox"]');
    var panel = form.querySelector("#search-panel");
    var own = form.querySelector("[data-search-own]");
    var more = form.querySelector("[data-search-more]");
    var busy = form.querySelector("[data-search-busy]");
    var status = form.querySelector("[data-search-status]");
    var toggle = document.querySelector("[data-search-toggle]");
    var timers = [];
    var request = null;
    var shown = "";

    function options() { return Array.prototype.slice.call(panel.querySelectorAll('[role="option"]')); }

    function choose(option) {
      options().forEach(function (o) { o.setAttribute("aria-selected", o === option ? "true" : "false"); });
      if (option) {
        input.setAttribute("aria-activedescendant", option.id);
        option.scrollIntoView({ block: "nearest" });
      } else {
        input.removeAttribute("aria-activedescendant");
      }
    }

    function chosen() { return panel.querySelector('[role="option"][aria-selected="true"]'); }

    function open() {
      var any = !!(own.firstElementChild || more.firstElementChild || !busy.hidden);
      panel.hidden = !any;
      input.setAttribute("aria-expanded", any ? "true" : "false");
    }

    function close() {
      panel.hidden = true;
      input.setAttribute("aria-expanded", "false");
      choose(null);
    }

    function stop() {
      timers.forEach(clearTimeout);
      timers = [];
      if (request) request.abort();
      request = null;
      busy.hidden = true;
    }

    function announce() {
      var n = options().filter(function (o) { return o.id !== "find-all"; }).length;
      status.textContent = (n === 1 ? form.dataset.one : n ? form.dataset.many : form.dataset.none).replace("%d", n);
    }

    function load(path, text, into, done) {
      var signal = request.signal;
      fetch(path + "?q=" + encodeURIComponent(text), { signal: signal, headers: { Accept: "text/html" }, credentials: "same-origin" })
        .then(function (r) { return r.ok && !r.redirected ? r.text() : ""; })
        .then(function (html) {
          if (signal.aborted) return;
          var active = chosen() && chosen().id;
          into.innerHTML = html;
          if (active) choose(document.getElementById(active));
          done();
        })
        .catch(function () { if (!signal.aborted) { into.innerHTML = ""; done(); } });
    }

    function changed() {
      var text = input.value.trim().replace(/\s+/g, " ");
      if (text === shown) return;
      shown = text;
      stop();
      if (!text) {
        own.innerHTML = more.innerHTML = status.textContent = "";
        close();
        return;
      }
      choose(null);
      request = new AbortController();
      timers.push(setTimeout(function () {
        load(form.dataset.own, text, own, function () { more.innerHTML = ""; open(); announce(); });
      }, OWN_PAUSE));
      if (text.length < LEAST_MORE) return;
      timers.push(setTimeout(function () {
        busy.hidden = false;
        open();
        load(form.dataset.more, text, more, function () { busy.hidden = true; open(); announce(); });
      }, MORE_PAUSE));
    }

    function show(on) {
      form.toggleAttribute("data-open", on);
      if (toggle) toggle.setAttribute("aria-expanded", on ? "true" : "false");
      if (on) {
        closeNav();
        input.focus();
        input.select();
      } else {
        close();
      }
    }

    input.addEventListener("input", changed);
    input.addEventListener("focus", function () { if (shown && shown === input.value.trim()) open(); });
    input.addEventListener("keydown", function (e) {
      if (e.isComposing) return;
      var list = options();
      var at = list.indexOf(chosen());
      if ((e.key === "ArrowDown" || e.key === "ArrowUp") && list.length) {
        e.preventDefault();
        if (panel.hidden) open();
        // Above the first one is the field itself, so that somebody can go on typing.
        at = e.key === "ArrowDown" ? (at + 1 >= list.length ? -1 : at + 1) : (at < 0 ? list.length - 1 : at - 1);
        choose(at < 0 ? null : list[at]);
      } else if (e.key === "Enter" && !panel.hidden && at >= 0) {
        e.preventDefault();
        list[at].click();
      } else if (e.key === "Escape") {
        e.preventDefault();
        if (!panel.hidden) close();
        else if (form.hasAttribute("data-open")) { show(false); if (toggle) toggle.focus(); }
        else if (input.value) { input.value = ""; changed(); }
        else input.blur();
      }
    });
    form.addEventListener("submit", function (e) {
      if (!input.value.trim()) e.preventDefault();
      stop();
    });
    // The field keeps the focus while somebody uses the mouse.
    panel.addEventListener("mousedown", function (e) { e.preventDefault(); });
    form.addEventListener("focusout", function (e) { if (!form.contains(e.relatedTarget)) close(); });
    if (toggle) toggle.addEventListener("click", function (e) {
      e.preventDefault();
      show(!form.hasAttribute("data-open"));
    });
    document.addEventListener("click", function (e) {
      if (form.hasAttribute("data-open") && !form.contains(e.target) && !(toggle && toggle.contains(e.target))) show(false);
    });
    document.addEventListener("keydown", function (e) {
      if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey || e.defaultPrevented) return;
      var at = document.activeElement;
      if (at && (/^(INPUT|TEXTAREA|SELECT)$/.test(at.tagName) || at.isContentEditable)) return;
      if (document.querySelector("dialog[open]")) return;
      e.preventDefault();
      if (desktopNav.matches) { input.focus(); input.select(); } else show(true);
    });
  }

  // A suggested search term goes into the field, where somebody can still change it.
  function onTermClick(e) {
    var chip = e.target.closest ? e.target.closest("[data-term]") : null;
    var form = chip && chip.closest("[data-term-form]");
    var field = form && form.querySelector('input[type="text"][name="term"]');
    if (!field) return;
    e.preventDefault();
    field.value = chip.dataset.term;
    field.focus();
  }

  // How much is chosen stands beside the button that hides it.
  function countChosen() {
    var n = document.querySelectorAll('input[name="gap"]:checked').length;
    document.querySelectorAll("[data-hide-count]").forEach(function (el) { el.textContent = n || ""; });
  }

  // Filter the series dropdown of the statistics page from a search box and
  // load the first match right away.
  function filterSeries() {
    var box = document.getElementById("series-search");
    var select = document.getElementById("series-select");
    if (!box || !select) return;
    var q = box.value.toLowerCase().trim();
    var firstVisible = null;
    var selectedVisible = false;
    for (var i = 0; i < select.options.length; i++) {
      var opt = select.options[i];
      var match = !q || opt.text.toLowerCase().indexOf(q) !== -1;
      opt.hidden = !match;
      opt.disabled = !match;
      if (!match) continue;
      if (!firstVisible) firstVisible = opt;
      if (opt.selected) selectedVisible = true;
    }
    if (!selectedVisible && firstVisible) {
      firstVisible.selected = true;
      select.dispatchEvent(new Event("change", { bubbles: true }));
    }
  }

  // Live preview of the resulting TMDB request volume on the settings page.
  function fillTemplate(tpl, values) {
    return tpl.replace(/\{(\w+)\}/g, function (all, key) {
      return key in values ? values[key] : all;
    });
  }

  function num(value) {
    return Math.round(value).toLocaleString();
  }

  function formatSpan(minutes) {
    if (minutes < 90) return Math.round(minutes) + " min";
    var hours = minutes / 60;
    if (hours < 48) return Math.round(hours * 10) / 10 + " h";
    return Math.round((hours / 24) * 10) / 10 + " d";
  }

  function fieldValue(name, fallback) {
    var el = document.querySelector('[name="' + name + '"]');
    if (!el) return fallback;
    var v = parseFloat(el.value);
    return isNaN(v) ? fallback : v;
  }

  function updateRequestEstimates() {
    var rateOut = document.getElementById("tmdb-rate-estimate");
    if (rateOut) {
      var rps = fieldValue("scan_rate", 0);
      rateOut.textContent = fillTemplate(rateOut.getAttribute("data-tpl") || "", {
        rps: Math.round(rps * 10) / 10,
        perMin: num(rps * 60),
        perHour: num(rps * 3600),
      });
    }

    var cacheOut = document.getElementById("cache-estimate");
    if (!cacheOut) return;
    var enabled = document.querySelector('[name="cache_refresh_enabled"]');
    if (enabled && !enabled.checked) {
      cacheOut.textContent = cacheOut.getAttribute("data-tpl-off") || "";
      return;
    }
    var entries = parseInt(cacheOut.getAttribute("data-entries"), 10) || 0;
    var interval = fieldValue("cache_refresh_interval", 0);
    var percent = fieldValue("cache_refresh_percent", 0);
    if (interval <= 0 || percent <= 0) {
      cacheOut.textContent = "";
      return;
    }
    var batch = Math.ceil((entries * percent) / 100);
    cacheOut.textContent = fillTemplate(cacheOut.getAttribute("data-tpl") || "", {
      entries: num(entries),
      batch: num(batch),
      interval: num(interval),
      perHour: num((batch * 60) / interval),
      full: formatSpan((100 / percent) * interval),
    });
  }

  function sourceAutosave(form) {
    var dialog = form.closest("dialog");
    var status = form.querySelector("[data-source-save-status]");
    var retry = form.querySelector("[data-source-retry]");
    var baseline, pending = null, committed = false, flushing = false, composing = false;
    var failed = form.dataset.sourceDirty === "true", draft = failed;
    var compositionWaiters = [];
    function entries() {
      return Array.from(new FormData(form).entries()).filter(function (entry) { return entry[0] !== "revision"; });
    }
    baseline = JSON.stringify(entries());
    function dirty() { return draft || JSON.stringify(entries()) !== baseline; }
    function indicate(message, error) {
      if (status) status.textContent = message;
      if (retry) retry.hidden = !error;
    }
    function changed() {
      form.dataset.sourceDirty = String(dirty() || failed || !!pending);
    }
    function text(root, selector, value) {
      var el = root.querySelector(selector);
      if (el) el.textContent = value;
    }
    function applySaved(saved, sent) {
      dialog.querySelectorAll('input[name="revision"]').forEach(function (input) { input.value = String(saved.revision); });
      // Acknowledged secrets must not be sent again, nor erase a newer replacement.
      var key = form.querySelector('[name="key"]');
      var sentKey = sent.find(function (entry) { return entry[0] === "key"; });
      if (key && sentKey && key.value === sentKey[1]) key.value = "";
      sent = sent.map(function (entry) { return entry[0] === "key" ? ["key", ""] : entry; });
      if (saved.librariesChanged) {
        var options = form.querySelector("[data-source-library-options]");
        if (options) options.textContent = form.dataset.noLibraries;
        sent = sent.filter(function (entry) { return entry[0] !== "library"; });
      }
      baseline = JSON.stringify(sent);
      draft = false;
      text(dialog, "[data-source-heading-name]", saved.name);
      document.querySelectorAll("[data-source-tile]").forEach(function (tile) {
        if (tile.dataset.sourceTile !== form.dataset.sourceId) return;
        text(tile, "[data-source-name]", saved.name);
        text(tile, "[data-source-url]", saved.url);
        text(tile, "[data-source-libraries]", saved.librarySummary);
        text(tile, "[data-source-schedule]", saved.scanSummary);
        text(tile, "[data-source-next]", "");
      });
      dialog.querySelectorAll('form[action$="/scan"] button[type="submit"]').forEach(function (button) {
        button.disabled = !saved.enabled;
      });
    }
    function save() {
      if (pending) return pending;
      if (composing) return Promise.resolve(false);
      if (!dirty()) {
        committed = false;
        if (failed) indicate(form.dataset.saved, false);
        failed = false;
        changed();
        return Promise.resolve(true);
      }
      if (!form.reportValidity()) {
        failed = true;
        indicate(form.dataset.failed, true);
        changed();
        return Promise.resolve(false);
      }
      committed = false;
      var sent = entries();
      var body = new URLSearchParams(new FormData(form));
      indicate(form.dataset.saving, false);
      pending = Promise.resolve().then(function () {
        return fetch(form.action, {
          method: "POST", credentials: "same-origin", body: body,
          headers: { "X-MM-Source-Autosave": "true", "Content-Type": "application/x-www-form-urlencoded" }
        });
      }).then(function (response) {
        return response.json().catch(function () { return null; }).then(function (saved) {
          if (response.status !== 200 || !saved || !Number.isInteger(saved.revision)) {
            throw { sourceSaveError: saved && typeof saved.error === "string" ? saved.error : form.dataset.failed };
          }
          applySaved(saved, sent);
          failed = false;
          indicate(form.dataset.saved, false);
          return true;
        });
      }).catch(function (error) {
        failed = true;
        // Network/middleware errors have no localized JSON message.
        indicate(error && error.sourceSaveError || form.dataset.failed, true);
        return false;
      }).then(function (ok) {
        pending = null;
        changed();
        if (ok && dirty() && (committed || flushing) && !composing) return save();
        return ok;
      });
      changed();
      return pending;
    }
    function commit() {
      changed();
      committed = true;
      if (!composing) save();
    }
    form.addEventListener("input", function () {
      committed = false;
      changed();
    });
    form.addEventListener("change", commit);
    form.addEventListener("focusout", function (e) {
      if (e.target.name && e.target.type !== "hidden") commit();
    });
    form.addEventListener("compositionstart", function () { composing = true; committed = false; });
    form.addEventListener("compositionend", function () {
      composing = false;
      compositionWaiters.splice(0).forEach(function (resolve) { resolve(); });
      if (committed) save();
    });
    form.addEventListener("submit", function (e) { e.preventDefault(); commit(); });
    if (retry) retry.addEventListener("click", commit);
    if (failed) indicate(form.dataset.failed, true);
    return {
      form: form,
      unsettled: function () { return dirty() || failed || !!pending; },
      flush: function () {
        flushing = true;
        var ready = composing ? new Promise(function (resolve) { compositionWaiters.push(resolve); }) : Promise.resolve();
        return ready.then(save).then(function (ok) {
          flushing = false;
          return ok && !dirty() && !failed;
        });
      }
    };
  }

  // Existing sources save before leaving; only new-source drafts may be discarded.
  function sourceNavigationGuard() {
    var forms = document.querySelectorAll("form[data-source-edit]");
    var dirtySources = new Set();
    var allowed = false;
    var autosaves = [];
    var navigate = function (href) { window.location.assign(href); };
    var navigationPending = false;
    forms.forEach(function (sourceForm) {
      if (sourceForm.dataset.sourceAutosave === "true") {
        autosaves.push(sourceAutosave(sourceForm));
        return;
      }
      var draft = sourceForm.dataset.sourceDirty === "true";
      var baseline = JSON.stringify(Array.from(new FormData(sourceForm).entries()));
      if (draft) dirtySources.add(sourceForm);
      function changed() {
        allowed = false;
        var current = JSON.stringify(Array.from(new FormData(sourceForm).entries()));
        if (draft || current !== baseline) dirtySources.add(sourceForm);
        else dirtySources.delete(sourceForm);
      }
      sourceForm.addEventListener("input", changed);
      sourceForm.addEventListener("change", changed);
      sourceForm.addEventListener("submit", function () {
        dirtySources.delete(sourceForm);
        allowed = false;
      });
      sourceForm.addEventListener("source-discard", function () {
        sourceForm.reset();
        draft = false;
        baseline = JSON.stringify(Array.from(new FormData(sourceForm).entries()));
        dirtySources.delete(sourceForm);
        allowed = false;
      });
    });
    function confirmNavigation() {
      if (!dirtySources.size || allowed) return true;
      var first = dirtySources.values().next().value;
      allowed = window.confirm(first.dataset.unsavedPrompt);
      return allowed;
    }
    document.addEventListener("click", function (e) {
      var link = e.target.closest ? e.target.closest("a[href]") || e.target.closest("a[data-settings-tab]") : null;
      if (!link || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey || e.button > 0) return;
      if (link.closest("a[data-source-close]") || link.closest("a[data-source-dialog]")) return;
      if (autosaves.some(function (state) { return state.unsettled(); })) {
        e.preventDefault();
        e.stopImmediatePropagation();
        if (!navigationPending) {
          navigationPending = true;
          guard.run(function () { navigate(link.href); }).then(function () { navigationPending = false; });
        }
        return;
      }
      if (!confirmNavigation()) {
        e.preventDefault();
        e.stopImmediatePropagation();
      }
    }, true);
    window.addEventListener("beforeunload", function (e) {
      if ((dirtySources.size && !allowed) || autosaves.some(function (state) { return state.unsettled(); })) {
        e.preventDefault();
        e.returnValue = "";
      }
    });
    var guard = {
      confirmNavigation: confirmNavigation,
      cancelNavigation: function () { allowed = false; },
      setNavigator: function (fn) { navigate = fn; },
      run: function (action, dialog) {
        var states = autosaves.filter(function (state) { return !dialog || dialog.contains(state.form); });
        function finish() {
          if (dialog ? guard.discardDialog(dialog) : confirmNavigation()) action();
        }
        if (!states.some(function (state) { return state.unsettled(); })) {
          finish();
          return Promise.resolve();
        }
        return Promise.all(states.map(function (state) { return state.flush(); })).then(function (results) {
          if (results.every(Boolean)) finish();
        });
      },
      discardDialog: function (dialog) {
        var dirty = Array.from(dirtySources).filter(function (form) { return dialog.contains(form); });
        if (!dirty.length) return true;
        if (!window.confirm(dirty[0].dataset.unsavedPrompt)) return false;
        dirty.forEach(function (form) { form.dispatchEvent(new Event("source-discard")); });
        return true;
      }
    };
    return guard;
  }

  function sourceDialogs(guard) {
    var dialogs = document.querySelectorAll("dialog.source-dialog");
    if (!dialogs.length) return;
    dialogs.forEach(function (dialog) {
      var closing = false, actionPending = false, replay = null, backdropStarted = false;
      function close() {
        if (closing || actionPending) return;
        closing = true;
        var failedDraft = dialog.querySelector('form[data-source-dirty="true"]:not([data-source-autosave="true"])');
        guard.run(function () {
          var link = dialog.querySelector("a[data-source-close]");
          if (failedDraft && link) window.location.assign(link.href);
          else dialog.close();
        }, dialog).then(function () { closing = false; });
      }
      dialog.sourceClose = close;
      if (dialog.dataset.sourceAutoOpen === "true" && dialog.showModal) {
        dialog.removeAttribute("open");
        dialog.showModal();
      }
      dialog.addEventListener("cancel", function (e) {
        e.preventDefault();
        close();
      });
      dialog.addEventListener("submit", function (e) {
        if (e.target.matches("form[data-source-edit]")) return;
        if (replay === e.target) { replay = null; return; }
        e.preventDefault();
        e.stopImmediatePropagation();
        if (actionPending || closing) return;
        actionPending = true;
        var form = e.target, submitter = e.submitter, submitted = false;
        guard.run(function () {
          replay = form;
          try {
            form.requestSubmit(submitter || undefined);
            submitted = replay === null;
          }
          finally { replay = null; }
        }, dialog).then(function () { if (!submitted) actionPending = false; });
      }, true);
      function outside(e) {
        var rect = dialog.getBoundingClientRect();
        return e.target === dialog && (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom);
      }
      dialog.addEventListener("pointerdown", function (e) { backdropStarted = e.button === 0 && outside(e); });
      dialog.addEventListener("pointercancel", function () { backdropStarted = false; });
      dialog.addEventListener("click", function (e) {
        var hit = backdropStarted && outside(e);
        backdropStarted = false;
        if (hit) close();
      });
    });
    document.addEventListener("click", function (e) {
      var open = e.target.closest ? e.target.closest("a[data-source-dialog]") : null;
      if (open && !e.ctrlKey && !e.metaKey && !e.shiftKey && !e.altKey && e.button === 0) {
        var dialog = document.getElementById(open.dataset.sourceDialog);
        if (dialog && dialog.showModal) {
          e.preventDefault();
          dialog.showModal();
        }
      }
      var close = e.target.closest ? e.target.closest("a[data-source-close]") : null;
      if (close) {
        var owner = close.closest("dialog");
        if (owner && owner.close) {
          e.preventDefault();
          owner.sourceClose();
        }
      }
    });
  }

  // A tab navigation waits for the active form's final save, never aborting it.
  // Failed saves keep the form and its draft in place instead of navigating.
  function settingsDialogs(flush) {
    var dialogs = document.querySelectorAll("dialog.metadata-dialog");
    dialogs.forEach(function (dialog) {
      var backdropStarted = false;
      function close() { flush(function () { dialog.close(); }); }
      dialog.settingsClose = close;
      if (dialog.dataset.settingsAutoOpen === "true" && dialog.showModal) {
        dialog.removeAttribute("open");
        dialog.showModal();
      }
      dialog.addEventListener("cancel", function (e) { e.preventDefault(); close(); });
      function outside(e) {
        var rect = dialog.getBoundingClientRect();
        return e.target === dialog && (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom);
      }
      dialog.addEventListener("pointerdown", function (e) { backdropStarted = e.button === 0 && outside(e); });
      dialog.addEventListener("pointercancel", function () { backdropStarted = false; });
      dialog.addEventListener("click", function (e) {
        var dismiss = backdropStarted && outside(e);
        backdropStarted = false;
        if (dismiss) close();
      });
    });
    document.addEventListener("click", function (e) {
      var open = e.target.closest ? e.target.closest("a[data-settings-dialog]") : null;
      if (open && !e.ctrlKey && !e.metaKey && !e.shiftKey && !e.altKey && e.button === 0) {
        var dialog = document.getElementById(open.dataset.settingsDialog);
        if (dialog && dialog.showModal) { e.preventDefault(); dialog.showModal(); }
      }
      var close = e.target.closest ? e.target.closest("a[data-settings-dialog-close]") : null;
      if (close) {
        var owner = close.closest("dialog");
        if (owner && owner.close) { e.preventDefault(); owner.settingsClose(); }
      }
    });
  }

  function settingsNavigation() {
    var sourceGuard = sourceNavigationGuard();
    sourceDialogs(sourceGuard);
    var form = document.getElementById("settings-form");
    if (!form || !window.htmx) {
      settingsDialogs(function (done) { done(); });
      return;
    }
    var dirty = false, busy = false, destination = "", field = "", afterSave = null;
    var retry = document.getElementById("settings-retry");
    var metadataRetry = document.getElementById("metadata-settings-retry");
    function retryVisible(visible) {
      if (retry) retry.hidden = !visible;
      if (metadataRetry) metadataRetry.hidden = !visible;
    }
    function indicator(message) {
      var el = document.getElementById("save-indicator");
      if (el) el.textContent = message;
      var metadata = document.getElementById("metadata-save-indicator");
      if (metadata) metadata.textContent = message;
    }
    form.addEventListener("input", function (e) {
      dirty = true;
      field = e.target.name || "";
    }, true);
    form.addEventListener("change", function (e) {
      dirty = true;
      field = e.target.name || "";
    }, true);
    form.addEventListener("htmx:configRequest", function (e) {
      if (field) e.detail.headers["HX-Trigger-Name"] = field;
    });
    form.addEventListener("htmx:beforeRequest", function () {
      busy = true;
      dirty = false;
      retryVisible(false);
      indicator(form.dataset.saving);
    });
    form.addEventListener("htmx:afterRequest", function (e) {
      busy = false;
      var saved = e.detail.xhr && e.detail.xhr.getResponseHeader("X-MM-Save") === "ok";
      if (!saved) {
        dirty = true;
        destination = "";
        afterSave = null;
        sourceGuard.cancelNavigation();
        retryVisible(true);
        if (!e.detail.xhr || !e.detail.xhr.status || e.detail.xhr.status >= 400) indicator(form.dataset.failed);
        return;
      }
      retryVisible(false);
      if (!destination) destination = e.detail.xhr.getResponseHeader("X-MM-Redirect") || "";
      if (destination) {
        if (dirty) window.htmx.trigger(form, "settings-save");
        else {
          var next = destination;
          destination = "";
          afterSave = null;
          sourceGuard.run(function () { window.location.assign(next); });
        }
      } else if (afterSave) {
        if (dirty) window.htmx.trigger(form, "settings-save");
        else {
          var finish = afterSave;
          afterSave = null;
          finish();
        }
      }
    });
    function navigate(href) {
      if (!dirty && !busy) {
        sourceGuard.run(function () { window.location.assign(href); });
        return;
      }
      destination = href;
      if (!busy) {
        if (!form.reportValidity()) { destination = ""; sourceGuard.cancelNavigation(); return; }
        window.htmx.trigger(form, "settings-save");
      }
    }
    sourceGuard.setNavigator(navigate);
    document.addEventListener("click", function (e) {
      var link = e.target.closest ? e.target.closest("a[href]") || e.target.closest("a[data-settings-tab]") : null;
      if (e.defaultPrevented || !link || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey || (!dirty && !busy)) return;
      if (link.closest("a[data-source-close]") || link.closest("a[data-source-dialog]") || link.closest("a[data-settings-dialog]") || link.closest("a[data-settings-dialog-close]")) return;
      e.preventDefault();
      navigate(link.href);
    });
    function submit() {
      if (!busy && form.reportValidity()) window.htmx.trigger(form, "settings-save");
    }
    if (retry) retry.addEventListener("click", submit);
    if (metadataRetry) metadataRetry.addEventListener("click", submit);
    settingsDialogs(function (done) {
      if (!dirty && !busy) { done(); return; }
      afterSave = done;
      if (!busy) {
        if (!form.reportValidity()) { afterSave = null; retryVisible(true); indicator(form.dataset.failed); return; }
        window.htmx.trigger(form, "settings-save");
      }
    });
    form.addEventListener("submit", function (e) { e.preventDefault(); submit(); });
    window.addEventListener("beforeunload", function (e) {
      if (dirty || busy) {
        e.preventDefault();
        e.returnValue = "";
      }
    });
  }

  function collectionActions() {
    var pending = new Set();
    function controls(kind, id) {
      return Array.from(document.querySelectorAll("[data-watch-control]")).filter(function (el) {
        return el.dataset.kind === kind && el.dataset.id === id;
      });
    }
    document.addEventListener("submit", async function (e) {
      var form = e.target;
      if (!form.matches || !form.matches("form[data-watch-add]") || form.getAttribute("action") !== "/collection/add") return;
      e.preventDefault();
      var control = form.closest("[data-watch-control]");
      if (!control || !form.reportValidity()) return;
      var kind = control.dataset.kind, id = control.dataset.id, key = kind + ":" + id;
      var failureMessage = control.dataset.failed;
      if (pending.has(key)) return;
      pending.add(key);
      controls(kind, id).forEach(function (el) {
        var button = el.querySelector("button");
        if (button) button.disabled = true;
        var feedback = el.querySelector("[data-watch-feedback]");
        if (feedback) { feedback.hidden = true; feedback.textContent = ""; }
      });
      try {
        var response = await fetch(form.action, {
          method: "POST", credentials: "same-origin",
          headers: { "Content-Type": "application/x-www-form-urlencoded", "X-MM-Collection-Async": "true" },
          body: new URLSearchParams(new FormData(form))
        });
        if (!response.ok) {
          failureMessage = await response.text() || control.dataset.failed;
          throw new Error(failureMessage);
        }
        var result = await response.json();
        if (result.kind !== kind || String(result.id) !== id || !Number.isSafeInteger(result.count) ||
            result.count < 0 || !Number.isSafeInteger(result.revision) || result.revision < 0 || typeof result.entryHTML !== "string") {
          throw new Error(control.dataset.failed);
        }
        var x = window.scrollX, y = window.scrollY;
        controls(kind, id).forEach(function (el) {
          var current = el.querySelector("form");
          if (!current) return;
          if (el.dataset.watchContext === "suggestions") {
            var link = document.createElement("a");
            link.href = "/collection";
            link.className = "btn-ghost w-full text-xs";
            link.title = el.dataset.added;
            var label = document.createElement("span");
            label.className = "truncate";
            label.textContent = el.dataset.added;
            link.appendChild(label);
            current.replaceWith(link);
          } else {
            current.action = "/collection/remove";
            current.removeAttribute("data-watch-add");
            var button = current.querySelector("button");
            button.textContent = el.dataset.remove;
            button.disabled = false;
          }
        });
        var list = document.getElementById("virtual-entries");
        if (list) {
          var entryKey = kind.toLowerCase() + ":" + id;
          if (!Array.from(list.querySelectorAll("[data-collection-entry]")).some(function (el) { return el.dataset.collectionEntry === entryKey; })) {
            var template = document.createElement("template");
            template.innerHTML = result.entryHTML;
            list.appendChild(template.content);
          }
          if (result.revision >= Number(list.dataset.collectionRevision || 0)) {
            list.dataset.collectionRevision = String(result.revision);
            var count = document.getElementById("virtual-entry-count");
            if (count) count.textContent = String(result.count);
          }
          var empty = document.getElementById("virtual-entries-empty");
          if (empty) empty.remove();
        }
        window.scrollTo(x, y);
      } catch (error) {
        var feedback = control.querySelector("[data-watch-feedback]");
        if (feedback) {
          feedback.textContent = failureMessage;
          feedback.hidden = false;
        }
      } finally {
        pending.delete(key);
        controls(kind, id).forEach(function (el) {
          var button = el.querySelector("button");
          if (button) button.disabled = false;
        });
      }
    });
  }

  // Some modules only work together with the library, so its switch moves along. The server
  // sees to it as well.
  function onModuleChange(e) {
    var box = e.target;
    var group = box.closest && box.closest("[data-modules]");
    if (!group || box.name !== "module") return;
    var library = group.querySelector('input[value="library.view"]');
    if (!library) return;
    if (box.checked && box.hasAttribute("data-needs-library")) library.checked = true;
    if (box === library && !library.checked) {
      group.querySelectorAll("[data-needs-library]").forEach(function (other) {
        other.checked = false;
      });
    }
  }

  document.addEventListener("DOMContentLoaded", function () {
    document.body.addEventListener("change", onModuleChange);
    collectionActions();
    document.body.addEventListener("htmx:afterRequest", function (e) {
      var el = e.detail.elt;
      var action = el && el.getAttribute ? el.getAttribute("action") || "" : "";
      if (!action.startsWith("/activity/") || !action.endsWith("/start")) return;
      var feedback = document.getElementById("activity-start-feedback");
      if (!feedback) return;
      var xhr = e.detail.xhr;
      var success = xhr && xhr.status >= 200 && xhr.status < 300;
      feedback.hidden = !!success;
      feedback.textContent = success ? "" : (xhr && xhr.responseText ? xhr.responseText : feedback.dataset.failed);
    });
    document.addEventListener("click", function (e) {
      var link = e.target.closest ? e.target.closest("a[data-diagnostics-link]") : null;
      var panel = document.getElementById("diagnostics");
      if (link && panel) panel.open = true;
    });
    settingsNavigation();
    siteSearch();
    document.body.addEventListener("click", onTermClick);
    var box = document.getElementById("finding-search");
    if (box) {
      box.addEventListener("input", filterFindings);
    }
    var libSel = document.getElementById("finding-lib-filter");
    if (libSel) {
      libSel.addEventListener("change", filterFindings);
    }
    var seriesBox = document.getElementById("series-search");
    if (seriesBox) {
      seriesBox.addEventListener("input", filterSeries);
    }
    if (document.getElementById("tmdb-rate-estimate")) {
      updateRequestEstimates();
      document.body.addEventListener("input", updateRequestEstimates);
      document.body.addEventListener("change", updateRequestEstimates);
    }
    // Re-apply the filter right after any HTMX swap (polling, sorting, scanning)
    // so filtered-out rows never flash back in.
    document.body.addEventListener("htmx:afterSwap", filterFindings);
    // Skip swaps of unchanged polled regions (see viewTags above).
    document.body.addEventListener("htmx:configRequest", onConfigRequest);
    document.body.addEventListener("htmx:beforeSwap", onBeforeSwap);
    document.body.addEventListener("htmx:afterRequest", onAfterRequest);
    // Click-to-copy for finding names (delegated; survives HTMX swaps).
    document.body.addEventListener("click", onCopyClick);
    // Menu for phones (delegated: its links and everything outside).
    document.body.addEventListener("click", onNavClick);
    document.addEventListener("keydown", onNavKeydown);
    if (desktopNav.addEventListener) {
      desktopNav.addEventListener("change", onViewportChange);
    } else if (desktopNav.addListener) {
      desktopNav.addListener(onViewportChange);
    }
    // Keep the open page visible in a menu row that scrolls sideways.
    document.querySelectorAll(".sub-nav [aria-current]").forEach(function (link) {
      link.parentNode.scrollLeft = link.offsetLeft - link.parentNode.offsetLeft - 16;
    });
    document.body.addEventListener("change", countChosen);
    document.body.addEventListener("htmx:afterSwap", countChosen);
    window.addEventListener("pageshow", countChosen);
    // Expandable rated lists on the statistics page (delegated).
    document.body.addEventListener("change", onRatedLimitChange);
  });
})();
