/* The answers bar: a sticky index of the answers in the loaded transcript.
 *
 * A block can run for pages of process before its answer lands at the bottom,
 * and a session running several tasks at once stacks several such blocks in
 * one page. Each answer is listed on top of the chat column; a click scrolls
 * to it, and the entry for the answer in view stays marked.
 *
 * It sits on the transcript's own 42rem axis rather than floating over the
 * page, which is a single prose column. Narrow screens drop the excerpt and
 * keep numbered bookmarks.
 */
import { clear, el } from "../core/dom.js";
import { recordPane } from "../core/shell.js";

var FLASH_MS = 1600;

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
  var list = el("div", { class: "ab-list" });
  bar.appendChild(el("span", { class: "ab-label" }, "答复"));
  bar.appendChild(list);

  var entries = [];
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

  function labelOf(node, index) {
    var full = excerpt(node);
    var short = full.length > 60 ? full.slice(0, 60) + "\u2026" : (full || "\uff08\u7a7a\u7b54\u590d\uff09");
    return { short: short, title: (index + 1) + ". " + short + (timeOf(node) ? " \u00b7 " + timeOf(node) : "") };
  }

  /* A jump lands the answer under the sticky bar, not behind it. */
  function barOffset() {
    var height = bar.getBoundingClientRect().height;
    return height ? height + 8 : 0;
  }

  function paintItem(entry, index) {
    var label = labelOf(entry.node, index);
    var failed = entry.node.classList.contains("failed");
    entry.item.classList.toggle("failed", failed);
    entry.item.setAttribute("title", label.title);
    entry.item.querySelector(".ab-no").textContent = String(index + 1);
    entry.item.querySelector(".ab-text").textContent = label.short;
    entry.item.querySelector(".ab-time").textContent = timeOf(entry.node);
  }

  function setActive(item) {
    entries.forEach(function (entry) {
      if (entry.item === item) { entry.item.setAttribute("aria-current", "true"); }
      else { entry.item.removeAttribute("aria-current"); }
    });
  }

  /* The entry the reader is at: the last answer whose top has passed the bar.
   * On a page already at its bottom that is the last answer, which stays
   * current even when the page cannot scroll it up to the bar. */
  function syncActive() {
    if (!pane || !entries.length) { return; }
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
    setActive(found.item);
  }

  function jump(node, item) {
    if (!pane || !node.isConnected) { return; }
    var delta = node.getBoundingClientRect().top - pane.getBoundingClientRect().top;
    var top = Math.max(0, pane.scrollTop + delta - barOffset());
    var reduce = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (pane.scrollTo) {
      pane.scrollTo({ top: top, behavior: reduce ? "auto" : "smooth" });
    } else {
      pane.scrollTop = top;
    }
    setActive(item);
    node.classList.remove("flash");
    void node.offsetWidth;
    node.classList.add("flash");
    if (flashTimer) { clearTimeout(flashTimer); }
    flashTimer = setTimeout(function () {
      node.classList.remove("flash");
      flashTimer = 0;
    }, FLASH_MS);
  }

  function makeEntry(node, index) {
    var label = labelOf(node, index);
    var button = el("button", {
      type: "button",
      class: "ab-item" + (node.classList.contains("failed") ? " failed" : ""),
      title: label.title,
    },
      el("span", { class: "ab-no" }, String(index + 1)),
      el("span", { class: "ab-text" }, label.short),
      el("span", { class: "ab-time" }, timeOf(node)));
    button.addEventListener("click", function () { jump(node, button); });
    return { node: node, item: button };
  }

  function sync() {
    var nodes = answers();
    var same = nodes.length === entries.length && nodes.every(function (node, index) {
      return entries[index].node === node;
    });
    if (!same) {
      clear(list);
      entries = nodes.map(function (node, index) {
        var entry = makeEntry(node, index);
        list.appendChild(entry.item);
        return entry;
      });
    } else {
      entries.forEach(paintItem);
    }
    bar.hidden = entries.length === 0;
    syncActive();
  }

  var onScroll = function () { syncActive(); };

  /* renderChat has already built the blocks when the bar is created, so the
   * list is filled here rather than on a first change. */
  sync();
  if (pane) { pane.addEventListener("scroll", onScroll); }
  current = {
    sync: sync,
    bar: bar,
    destroy: function () {
      if (pane) { pane.removeEventListener("scroll", onScroll); }
      if (current && current.bar === bar) { current = null; }
    },
  };
  return bar;
}
