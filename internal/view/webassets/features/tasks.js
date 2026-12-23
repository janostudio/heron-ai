/* The task rail: the opened session's isolated tasks folded by task_key.
 *
 * A task is a business unit of work: one task_key may own several Team
 * instances (an analyze instance and a coding instance of the same task), and
 * the list shows it once. States are computed by the server from the last turn
 * of every instance; the page only draws them and filters by them.
 *
 * The rail shares the right column with the file preview. The file panel is
 * the higher priority: when both are open the preview covers the rail, and
 * closing the preview brings the rail back as it was. */
import { clear, el, icon } from "../core/dom.js";
import { relativeTime } from "../core/format.js";
import { apiFetch } from "../core/api.js";
import { activeSessionID, activeTaskKey } from "../core/state.js";

export var TASK_STATE_LABELS = {
  running: "\u8fdb\u884c\u4e2d",
  waiting: "\u7b49\u5f85\u786e\u8ba4",
  done: "\u5df2\u5b8c\u6210",
  failed: "\u5931\u8d25",
  cancelled: "\u5df2\u53d6\u6d88",
  interrupted: "\u5df2\u4e2d\u65ad"
};

export function taskStateLabel(state, closed) {
  var label = TASK_STATE_LABELS[state] || state || "";
  if (closed) { label = label ? label + " \u00b7 \u5df2\u5173\u95ed" : "\u5df2\u5173\u95ed"; }
  return label;
}

var OPEN_KEY = "heron.tasks.open";
var FILTER_KEY = "heron.tasks.filter";

function readOpen() {
  try {
    var stored = window.localStorage.getItem(OPEN_KEY);
    if (stored === "0") { return false; }
    if (stored === "1") { return true; }
  } catch (error) { /* storage disabled */ }
  /* Under the narrow breakpoint the rail is a drawer over the transcript, so it
   * starts closed: covering the conversation before the reader asked for it
   * would hide the page they navigated to. */
  return window.innerWidth > 960;
}

function writeOpen(open) {
  try { window.localStorage.setItem(OPEN_KEY, open ? "1" : "0"); } catch (error) { /* storage disabled */ }
}

function readFilter() {
  try { return window.localStorage.getItem(FILTER_KEY) || ""; } catch (error) { return ""; }
}

function writeFilter(value) {
  try {
    if (value) { window.localStorage.setItem(FILTER_KEY, value); }
    else { window.localStorage.removeItem(FILTER_KEY); }
  } catch (error) { /* storage disabled */ }
}

export function taskRail() { return document.getElementById("tasks"); }

function previewOpen() {
  var panel = document.getElementById("preview");
  return !!(panel && !panel.hidden);
}

var railSession = "";
var railTasks = null;      // the last sidebar answer
var railOpen = readOpen();
var railFilter = readFilter();
var refreshTimer = 0;

/* syncTaskRail decides whether the rail is on screen. The reader's open state
 * is independent of the file preview's: both can be on, and the preview wins
 * the column while it is. */
export function syncTaskRail() {
  var panel = taskRail();
  if (!panel) { return; }
  var narrow = window.matchMedia && window.matchMedia("(max-width: 960px)").matches;
  /* On a narrow screen the rail is a drawer: while a task is focused it would
   * cover the transcript the reader just opened, so the focus strip is the only
   * control until it is exited. */
  panel.hidden = !(railOpen && railSession && !previewOpen() && !(narrow && activeTaskKey));
}

export function toggleTasksRail() {
  railOpen = !railOpen;
  writeOpen(railOpen);
  /* On a narrow screen the drawer covers the transcript, so it cannot sit
   * beside a task focus: opening it leaves the focus view. */
  var narrow = window.matchMedia && window.matchMedia("(max-width: 960px)").matches;
  if (railOpen && narrow && activeTaskKey) {
    exitTaskView(activeSessionID || railSession);
  }
  syncTaskRail();
  if (railOpen && railSession && !railTasks) { fetchTasks(railSession); }
}

/* renderTasks is called on every route change: switching sessions swaps the
 * list, leaving for the list page hides the rail. */
export function renderTasks(sessionID) {
  var panel = taskRail();
  if (!panel) { return; }
  if (railSession !== (sessionID || "")) {
    railTasks = null;
    railFilter = "";
    writeFilter("");
  }
  railSession = sessionID || "";
  if (!railSession) {
    clear(panel);
    syncTaskRail();
    return;
  }
  if (railTasks) {
    /* The list is already in memory: repaint so the selected row follows the
     * focus right away, then refresh it from the server. */
    paintTasks();
  } else {
    clear(panel);
    panel.appendChild(el("div", { class: "task-head" },
      el("b", null, "\u4efb\u52a1"),
      el("span", { class: "task-count" }, "\u2026")));
    panel.appendChild(el("div", { class: "task-empty" }, "\u52a0\u8f7d\u4e2d\u2026"));
  }
  syncTaskRail();
  fetchTasks(railSession);
}

export function fetchTasks(sessionID) {
  if (!sessionID) { return; }
  apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/tasks?view=sidebar")
    .then(function (response) {
      if (response.status === 404) { return null; }
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    })
    .then(function (payload) {
      if (railSession !== sessionID) { return; }
      if (!payload) { railTasks = { summary: { total: 0 }, tasks: [] }; paintTasks(); return; }
      railTasks = payload;
      paintTasks();
      syncFocusState();
    })
    .catch(function (error) {
      if (!error || error.unauthorized) { return; }
      if (railSession !== sessionID) { return; }
      var panel = taskRail();
      if (!panel) { return; }
      clear(panel);
      panel.appendChild(el("div", { class: "task-head" }, el("b", null, "\u4efb\u52a1")));
      panel.appendChild(el("div", { class: "task-empty" }, "\u4efb\u52a1\u5217\u8868\u8bfb\u53d6\u5931\u8d25\uff1a" + error.message));
    });
}

/* A running task writes many events; the rail only needs to be asked again
 * once the burst settles. */
export function scheduleTaskRailRefresh(sessionID) {
  if (!sessionID) { return; }
  if (refreshTimer) { return; }
  refreshTimer = setTimeout(function () {
    refreshTimer = 0;
    if (railSession === sessionID) { fetchTasks(sessionID); }
  }, 600);
}

var CHIP_STATES = ["running", "waiting", "failed", "done", "cancelled", "interrupted"];

function paintTasks() {
  var panel = taskRail();
  if (!panel) { return; }
  clear(panel);
  var tasks = (railTasks && railTasks.tasks) || [];
  var summary = (railTasks && railTasks.summary) || { total: tasks.length };

  var head = el("div", { class: "task-head" },
    el("b", null, "\u4efb\u52a1"),
    el("span", { class: "task-count" }, String(summary.total || 0)));
  var collapse = el("button", { type: "button", class: "task-collapse",
    title: "\u6536\u8d77\u4efb\u52a1\u5217", "aria-label": "\u6536\u8d77\u4efb\u52a1\u5217" }, icon("close", true));
  collapse.addEventListener("click", function () { toggleTasksRail(); });
  head.appendChild(collapse);
  panel.appendChild(head);

  if (!tasks.length) {
    panel.appendChild(el("div", { class: "task-empty" }, "\u8fd9\u4e2a\u4f1a\u8bdd\u8fd8\u6ca1\u6709\u4efb\u52a1"));
    return;
  }

  var chips = el("div", { class: "task-chips", role: "tablist", "aria-label": "\u4efb\u52a1\u72b6\u6001" });
  function chip(value, label, count) {
    var button = el("button", {
      type: "button",
      class: "task-chip" + (railFilter === value ? " active" : ""),
      "data-state": value,
      "aria-pressed": railFilter === value ? "true" : "false"
    }, label, el("span", { class: "task-chip-count" }, String(count)));
    button.addEventListener("click", function () {
      railFilter = railFilter === value ? "" : value;
      writeFilter(railFilter);
      paintTasks();
    });
    return button;
  }
  chips.appendChild(chip("", "\u5168\u90e8", summary.total || tasks.length));
  CHIP_STATES.forEach(function (state) {
    var count = summary[state] || 0;
    if (!count) { return; }
    chips.appendChild(chip(state, TASK_STATE_LABELS[state], count));
  });
  panel.appendChild(chips);

  var list = el("div", { class: "task-list" });
  var shown = tasks.filter(function (task) {
    return !railFilter || task.state === railFilter;
  });
  if (!shown.length) {
    list.appendChild(el("div", { class: "task-empty" }, "\u8fd9\u4e2a\u72b6\u6001\u4e0b\u6ca1\u6709\u4efb\u52a1"));
  }
  shown.forEach(function (task) {
    list.appendChild(taskRow(task));
  });
  panel.appendChild(list);
}

function taskRow(task) {
  var selected = activeTaskKey === task.task_key;
  var metaParts = [];
  if (task.team) { metaParts.push(task.team); }
  if (task.instance_count > 1) { metaParts.push(task.instance_count + " \u4e2a\u5b9e\u4f8b"); }
  if (task.dispatch_count > 1) { metaParts.push(task.dispatch_count + " \u6b21\u6d3e\u53d1"); }
  if (task.updated_at) { metaParts.push(relativeTime(task.updated_at)); }
  var href = "/s/" + encodeURIComponent(railSession) + "?task=" + encodeURIComponent(task.task_key);
  var row = el("a", {
    class: "task-row" + (selected ? " active" : ""),
    href: href,
    "data-link": "1",
    "data-task-key": task.task_key,
    "data-state": task.state || "",
    title: task.title || task.task_key
  },
    el("span", { class: "task-dot " + (task.state || "") }),
    el("span", { class: "task-body" },
      el("span", { class: "task-row-title" }, task.title || task.task_key),
      el("span", { class: "task-row-state" }, taskStateLabel(task.state, task.closed)),
      el("span", { class: "task-row-meta" }, metaParts.join(" \u00b7 "))));
  if (task.conclusion) {
    row.appendChild(el("span", { class: "task-row-conclusion" }, task.conclusion));
  }
  return row;
}

/* The focus strip is painted by the record page; when the rail re-reads the
 * task list its row is fresher than the page's copy, so the strip follows. */
function syncFocusState() {
  var strip = document.querySelector(".task-focus");
  if (!strip || !activeTaskKey || !railTasks) { return; }
  var match = null;
  (railTasks.tasks || []).forEach(function (task) {
    if (task.task_key === activeTaskKey) { match = task; }
  });
  if (!match) { return; }
  strip.dataset.state = match.state || "";
  var dot = strip.querySelector(".task-dot");
  if (dot) { dot.className = "task-dot " + (match.state || ""); }
  var label = strip.querySelector(".task-focus-state");
  if (label) { label.textContent = taskStateLabel(match.state, match.closed); }
}

/* Leaving the task view is a route change to the same session: the record
 * reads the whole conversation again and the rail loses its highlight. */
export function exitTaskView(sessionID) {
  if (!sessionID) { return; }
  var href = "/s/" + encodeURIComponent(sessionID);
  if (location.pathname + location.search === href) { return; }
  history.pushState(null, "", href);
  window.dispatchEvent(new PopStateEvent("popstate"));
}
