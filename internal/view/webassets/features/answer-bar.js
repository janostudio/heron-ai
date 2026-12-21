/* The answers bar: a sticky entry to every answer in the loaded transcript.
 *
 * A block can run for pages of process before its answer lands at the bottom,
 * and a session running several tasks at once stacks several such blocks in
 * one page. The bar keeps one line above the chat column with the current
 * position ("答复 5/12"); opening it lists every loaded answer by number,
 * excerpt and time, so the list can grow without squeezing the excerpts away.
 * A click scrolls to the answer, and the entry for the answer in view stays
 * marked.
 *
 * The panel is appended to the body: the bar is sticky inside the transcript
 * scroll box, and a fixed child of a sticky ancestor is painted inside that
 * ancestor's stacking order.
 */
import { clear, el } from "../core/dom.js";
import { recordPane } from "../core/shell.js";

var FLASH_MS = 1600;
var EXCERPT_CHARS = 60;

/* The bar currently mounted: the transcript repaints from several places
 * (stream refresh, older pages), and each has to refresh the same list. */
var current = null;

export function syncAnswerBar() {
  if (current && current.bar.isConnected) { current.sync(); }
}

export function teardownAnswerBar() {
  if (current) { current.destroy(); }
}

export function answerBar(chat) {
  var bar = el("nav", { class: "answer-bar", "aria-label": "答复导航", hidden: true });
  var count = el("span", { class: "ab-count" }, "");
  var trigger = el("button", {
    type: "button",
    class: "ab-trigger",
    "aria-haspopup": "dialog",
    "aria-expanded": "false",
  },
    el("span", { class: "ab-label" }, "\u7b54\u590d"),
    count,
    el("span", { class: "ab-caret", "aria-hidden": "true" }, "\u25be"));
  bar.appendChild(trigger);

  var search = el("input", {
    class: "ab-search",
    type: "search",
    placeholder: "\u641c\u7d22\u7b54\u590d\u2026",
    "aria-label": "\u641c\u7d22\u7b54\u590d",
  });
  var panelTitle = el("span", { class: "ab-panel-title" });
  var closeButton = el("button", { type: "button", class: "ab-close", "aria-label": "\u5173\u95ed" }, "\u00d7");
  var listBox = el("div", { class: "ab-list" });
  var panel = el("div", {
    class: "ab-panel",
    role: "dialog",
    "aria-modal": "true",
    "aria-label": "\u7b54\u590d\u5bfc\u822a",
  },
    el("div", { class: "ab-panel-head" }, panelTitle, search, closeButton),
    listBox);
  var overlay = el("div", { class: "ab-overlay hidden" }, panel);

  var entries = [];
  var activeNode = null;
  var open = false;
  var flashTimer = 0;
  var pane = recordPane();

  function answers() {
    var nodes = [];
    var sections = chat.querySelectorAll(".user-turn");
    Array.prototype.forEach.call(sections, function (section) {
      var answer = section.querySelector(".ut-answer");
      if (answer) { nodes.push(answer); }
    });
    return nodes;
  }

  function excerpt(node) {
    var body = node.querySelector(".body");
    return String((body && body.textContent) || "").replace(/\s+/g, " ").trim();
  }

  function timeOf(node) {
    var when = node.querySelector(".who .when");
    return String((when && when.textContent) || "").trim();
  }

  function shortOf(node) {
    var full = excerpt(node);
    var short = full.length > EXCERPT_CHARS ? full.slice(0, EXCERPT_CHARS) + "\u2026" : full;
    return short || "\uff08\u7a7a\u7b54\u590d\uff09";
  }

  function titleOf(entry) {
    return (entry.index + 1) + ". " + entry.short + (entry.time ? " \u00b7 " + entry.time : "");
  }

  function snapshot() {
    var nodes = answers();
    return nodes.map(function (node, index) {
      return {
        node: node,
        index: index,
        short: shortOf(node),
        time: timeOf(node),
        failed: node.classList.contains("failed"),
      };
    });
  }

  /* A jump lands the answer under the sticky bar, not behind it. */
  function barOffset() {
    var height = bar.getBoundingClientRect().height;
    return height ? height + 8 : 0;
  }

  function rowOf(node) {
    return Array.prototype.find.call(listBox.querySelectorAll(".ab-item"), function (row) {
      var entry = entries[Number(row.getAttribute("data-index"))];
      return Boolean(entry && entry.node === node);
    }) || null;
  }

  function paintCurrent() {
    var at = -1;
    entries.forEach(function (entry, index) {
      if (entry.node === activeNode) { at = index; }
    });
    count.textContent = at >= 0 ? (at + 1) + "/" + entries.length : String(entries.length);
    trigger.setAttribute("title", "\u67e5\u770b\u5df2\u52a0\u8f7d\u7684 " + entries.length + " \u4e2a\u7b54\u590d");
    Array.prototype.forEach.call(listBox.querySelectorAll(".ab-item"), function (row) {
      var entry = entries[Number(row.getAttribute("data-index"))];
      if (entry && entry.node === activeNode) { row.setAttribute("aria-current", "true"); }
      else { row.removeAttribute("aria-current"); }
    });
  }

  /* The entry the reader is at: the last answer whose top has passed the bar.
   * On a page already at its bottom that is the last answer, which stays
   * current even when the page cannot scroll it up to the bar. */
  function syncActive() {
    if (!pane || !entries.length) { activeNode = null; paintCurrent(); return; }
    var scrollable = pane.scrollHeight > pane.clientHeight + 2;
    var atBottom = scrollable && pane.scrollHeight - pane.scrollTop - pane.clientHeight <= 2;
    var found = entries[entries.length - 1];
    if (!atBottom) {
      var line = pane.getBoundingClientRect().top + barOffset();
      found = entries[0];
      entries.forEach(function (entry) {
        if (entry.node.getBoundingClientRect().top <= line) { found = entry; }
      });
    }
    activeNode = found.node;
    paintCurrent();
  }

  function jump(node) {
    if (!pane || !node.isConnected) { return; }
    var delta = node.getBoundingClientRect().top - pane.getBoundingClientRect().top;
    var top = Math.max(0, pane.scrollTop + delta - barOffset());
    var reduce = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (pane.scrollTo) {
      pane.scrollTo({ top: top, behavior: reduce ? "auto" : "smooth" });
    } else {
      pane.scrollTop = top;
    }
    activeNode = node;
    paintCurrent();
    node.classList.remove("flash");
    void node.offsetWidth;
    node.classList.add("flash");
    if (flashTimer) { clearTimeout(flashTimer); }
    flashTimer = setTimeout(function () {
      node.classList.remove("flash");
      flashTimer = 0;
    }, FLASH_MS);
  }

  function matches(entry, query, asNumber) {
    if (!query) { return true; }
    if (asNumber && entry.index + 1 === asNumber) { return true; }
    return entry.short.toLowerCase().indexOf(query) >= 0;
  }

  function fillList() {
    var query = String(search.value || "").trim().toLowerCase();
    var asNumber = /^\d+$/.test(query) ? Number(query) : 0;
    var kept = listBox.scrollTop;
    var focusedIndex = document.activeElement && listBox.contains(document.activeElement)
      ? document.activeElement.getAttribute("data-index") : null;
    var items = entries.filter(function (entry) { return matches(entry, query, asNumber); });

    clear(listBox);
    if (!items.length) {
      listBox.appendChild(el("div", { class: "ab-empty" }, "\u6ca1\u6709\u5339\u914d\u7684\u7b54\u590d"));
    }
    items.forEach(function (entry) {
      var row = el("button", {
        type: "button",
        class: "ab-item" + (entry.failed ? " failed" : ""),
        "data-index": String(entry.index),
        title: titleOf(entry),
      },
        el("span", { class: "ab-no" }, String(entry.index + 1)),
        el("span", { class: "ab-text" }, entry.short),
        el("span", { class: "ab-time" }, entry.time));
      if (entry.node === activeNode) { row.setAttribute("aria-current", "true"); }
      row.addEventListener("click", function () {
        closePanel();
        jump(entry.node);
        trigger.focus({ preventScroll: true });
      });
      listBox.appendChild(row);
    });
    listBox.scrollTop = kept;
    if (focusedIndex !== null) {
      var again = listBox.querySelector('.ab-item[data-index="' + focusedIndex + '"]');
      if (again) { again.focus({ preventScroll: true }); }
    }
    panelTitle.textContent = query
      ? "\u5339\u914d " + items.length + " / " + entries.length + " \u6761"
      : "\u7b54\u590d " + entries.length + " \u6761";
  }

  function centerRow(row) {
    var box = listBox.getBoundingClientRect();
    var rect = row.getBoundingClientRect();
    listBox.scrollTop += Math.round(rect.top - box.top - (box.height - rect.height) / 2);
  }

  function panelFocusables() {
    return [search, closeButton].concat(Array.prototype.slice.call(listBox.querySelectorAll(".ab-item")));
  }

  function onKey(event) {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      closePanel();
      trigger.focus({ preventScroll: true });
      return;
    }
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      var rows = Array.prototype.slice.call(listBox.querySelectorAll(".ab-item"));
      if (!rows.length) { return; }
      var at = rows.indexOf(document.activeElement);
      var next;
      if (at < 0) { next = event.key === "ArrowDown" ? 0 : rows.length - 1; }
      else if (event.key === "ArrowDown") { next = Math.min(rows.length - 1, at + 1); }
      else { next = Math.max(0, at - 1); }
      event.preventDefault();
      rows[next].focus();
      centerRow(rows[next]);
      return;
    }
    if (event.key === "Tab") {
      var focusables = panelFocusables();
      var idx = focusables.indexOf(document.activeElement);
      if (idx < 0) {
        event.preventDefault();
        focusables[0].focus();
        return;
      }
      var target = idx + (event.shiftKey ? -1 : 1);
      if (target >= 0 && target < focusables.length) { return; }
      event.preventDefault();
      var wrap = target < 0 ? focusables[focusables.length - 1] : focusables[0];
      wrap.focus();
      if (wrap.classList.contains("ab-item")) { centerRow(wrap); }
    }
  }

  function openPanel() {
    if (!entries.length || open) { return; }
    open = true;
    search.value = "";
    overlay.classList.remove("hidden");
    trigger.setAttribute("aria-expanded", "true");
    fillList();
    document.addEventListener("keydown", onKey, true);
    var target = rowOf(activeNode) || listBox.querySelector(".ab-item");
    if (target) {
      target.focus({ preventScroll: true });
      centerRow(target);
    }
  }

  function closePanel() {
    if (!open) { return; }
    open = false;
    overlay.classList.add("hidden");
    trigger.setAttribute("aria-expanded", "false");
    document.removeEventListener("keydown", onKey, true);
  }

  trigger.addEventListener("click", function () {
    if (open) { closePanel(); } else { openPanel(); }
  });
  closeButton.addEventListener("click", function () {
    closePanel();
    trigger.focus({ preventScroll: true });
  });
  search.addEventListener("input", function () { fillList(); });
  overlay.addEventListener("click", function (event) {
    if (event.target !== overlay) { return; }
    closePanel();
    trigger.focus({ preventScroll: true });
  });

  function sync() {
    var nodes = answers();
    var same = nodes.length === entries.length && nodes.every(function (node, index) {
      return entries[index].node === node;
    });
    var changed = !same;
    if (!same) {
      entries = snapshot();
    } else {
      entries.forEach(function (entry) {
        var short = shortOf(entry.node);
        var time = timeOf(entry.node);
        var failed = entry.node.classList.contains("failed");
        if (entry.short !== short || entry.time !== time || entry.failed !== failed) {
          entry.short = short;
          entry.time = time;
          entry.failed = failed;
          changed = true;
        }
      });
    }
    bar.hidden = entries.length === 0;
    if (!entries.length && open) { closePanel(); }
    if (open && changed) { fillList(); }
    syncActive();
  }

  var onScroll = function () { syncActive(); };

  /* renderChat has already built the blocks when the bar is created, so the
   * list is filled here rather than on a first change. */
  document.body.appendChild(overlay);
  sync();
  if (pane) { pane.addEventListener("scroll", onScroll); }
  current = {
    sync: sync,
    bar: bar,
    destroy: function () {
      if (pane) { pane.removeEventListener("scroll", onScroll); }
      document.removeEventListener("keydown", onKey, true);
      if (overlay.parentNode) { overlay.parentNode.removeChild(overlay); }
      if (current && current.bar === bar) { current = null; }
    },
  };
  return bar;
}
