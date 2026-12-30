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
/* The rail's tasks per session, so a session the page already read (the first
 * screen's head answer carried its summary) paints without another request. */
var tasksBySession = {};
var railOpen = readOpen();
var railFilter = readFilter();
var refreshTimer = 0;
/* Expanded parents per task_key. A row only redraws when its data changes
 * (the 600ms stream refresh), so the state lives here and not on the node. */
var taskExpanded = new Map();

/* syncTaskRail decides whether the rail is on screen. The reader's open state
 * is independent of the file preview's: both can be on, and the preview wins
 * the column while it is. */
export function syncTaskRail() {
  var panel = taskRail();
  if (!panel) { return; }
  var narrow = window.matchMedia && window.matchMedia("(max-width: 960px)").matches;
  /* On a narrow screen the rail is a drawer: while a task is focused it would
   * cover the transcript the reader just opened, so it stays shut until the
   * task button opens it (which leaves the task view). */
  panel.hidden = !(railOpen && railSession && !previewOpen() && !(narrow && activeTaskKey));
}

export function toggleTasksRail() {
  var narrow = window.matchMedia && window.matchMedia("(max-width: 960px)").matches;
  /* On a narrow screen the drawer covers the transcript and a task focus hides
   * it, so pressing the task button is the way back to the list: open the
   * drawer and leave the task view in one step. */
  if (narrow && activeTaskKey) {
    railOpen = true;
    writeOpen(true);
    exitTaskView(activeSessionID || railSession);
    syncTaskRail();
    if (railSession && !railTasks) { fetchTasks(railSession); }
    return;
  }
  railOpen = !railOpen;
  writeOpen(railOpen);
  syncTaskRail();
  if (railOpen && railSession && !railTasks) { fetchTasks(railSession); }
}

/* renderTasks is called on every route change: switching sessions swaps the
 * list, leaving for the list page hides the rail. */
export function renderTasks(sessionID) {
  var panel = taskRail();
  if (!panel) { return; }
  if (railSession !== (sessionID || "")) {
    railFilter = "";
    writeFilter("");
    taskExpanded = new Map();
  }
  railSession = sessionID || "";
  if (!railSession) {
    railTasks = null;
    clear(panel);
    syncTaskRail();
    return;
  }
  /* The first screen's head answer carries the session's task summary, so the
   * route change paints from what is already known instead of asking /tasks
   * again. A session with no answer yet shows its loading line until the head
   * lands; the rail's own refreshes (a live task, the rail toggled open) still
   * read the /tasks endpoint on demand. */
  railTasks = tasksBySession[railSession] || null;
  if (railTasks) {
    paintTasks();
  } else {
    clear(panel);
    panel.appendChild(el("div", { class: "task-head" },
      el("b", null, "任务"),
      el("span", { class: "task-count" }, "…")));
    panel.appendChild(el("div", { class: "task-empty" }, "加载中…"));
  }
  syncTaskRail();
}

/* applyHeadTasks takes the task summary the first screen answered with and
 * paints it for the session it belongs to. */
export function applyHeadTasks(sessionID, payload) {
  if (!sessionID) { return; }
  var view = payload || { summary: { total: 0 }, tasks: [] };
  tasksBySession[sessionID] = view;
  if (railSession !== sessionID) { return; }
  railTasks = view;
  paintTasks();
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
      if (!payload) { payload = { summary: { total: 0 }, tasks: [] }; }
      tasksBySession[sessionID] = payload;
      if (railSession !== sessionID) { return; }
      railTasks = payload;
      paintTasks();
    })
    .catch(function (error) {
      if (!error || error.unauthorized) { return; }
      if (railSession !== sessionID) { return; }
      var panel = taskRail();
      if (!panel) { return; }
      clear(panel);
      panel.appendChild(el("div", { class: "task-head" }, el("b", null, "任务")));
      panel.appendChild(el("div", { class: "task-empty" }, "任务列表读取失败：" + error.message));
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
  var tree = taskTreeOf(tasks);
  var hasShown = !railFilter || tasks.some(function (task) {
    return task && task.state === railFilter;
  });
  if (!hasShown) {
    list.appendChild(el("div", { class: "task-empty" }, "\u8fd9\u4e2a\u72b6\u6001\u4e0b\u6ca1\u6709\u4efb\u52a1"));
  }
  tree.roots.forEach(function (task) {
    var node = renderTaskNode(task, 0, tree, railFilter ? tree.keep : null, tree.forceOpen);
    if (node) { list.appendChild(node); }
  });
  panel.appendChild(list);
}

/* taskTreeOf turns the flat sidebar rows into parent/children links. A row
 * whose parent is absent (older records, or a task not in this view) is a
 * root; a cyclic record is broken by rendering the unreachable rows as roots. */
function taskTreeOf(tasks) {
  var byKey = {};
  tasks.forEach(function (task) {
    if (task && task.task_key) { byKey[task.task_key] = task; }
  });
  var childrenOf = {};
  var roots = [];
  tasks.forEach(function (task) {
    if (!task || !task.task_key) { return; }
    var parent = task.parent_task_key || "";
    if (parent && parent !== task.task_key && byKey[parent]) {
      if (!childrenOf[parent]) { childrenOf[parent] = []; }
      childrenOf[parent].push(task);
    } else {
      roots.push(task);
    }
  });
  var reachable = {};
  function mark(key, seen) {
    if (!key || reachable[key] || seen[key]) { return; }
    seen[key] = true;
    reachable[key] = true;
    (childrenOf[key] || []).forEach(function (child) { mark(child.task_key, seen); });
  }
  roots.forEach(function (task) { mark(task.task_key, {}); });
  tasks.forEach(function (task) {
    if (task && task.task_key && !reachable[task.task_key]) {
      roots.push(task);
      mark(task.task_key, {});
    }
  });

  /* A state filter keeps the matches and the chain of parents that leads to
   * them; the parents are drawn muted so the match reads as the row. */
  var keep = null;
  var muted = {};
  var forceOpen = {};
  if (railFilter) {
    keep = {};
    tasks.forEach(function (task) {
      if (!task || task.state !== railFilter) { return; }
      var cur = task;
      keep[cur.task_key] = true;
      for (var guard = 0; cur && cur.parent_task_key && byKey[cur.parent_task_key] && guard < 1000; guard++) {
        cur = byKey[cur.parent_task_key];
        keep[cur.task_key] = true;
      }
    });
    Object.keys(keep).forEach(function (key) {
      forceOpen[key] = true;
      if (byKey[key] && byKey[key].state !== railFilter) { muted[key] = true; }
    });
  }
  /* The selected task's parents are opened so its row is on screen. */
  var selected = taskByKey(byKey, activeTaskKey);
  for (var guard = 0; selected && selected.parent_task_key && byKey[selected.parent_task_key] && guard < 1000; guard++) {
    selected = byKey[selected.parent_task_key];
    forceOpen[selected.task_key] = true;
  }
  return { byKey: byKey, childrenOf: childrenOf, roots: roots, keep: keep, muted: muted, forceOpen: forceOpen };
}

function taskByKey(byKey, key) {
  return key && byKey[key] ? byKey[key] : null;
}

function renderTaskNode(task, depth, tree, keep, forceOpen) {
  if (!task || !task.task_key) { return null; }
  if (keep && !keep[task.task_key]) { return null; }
  if (tree.rendered && tree.rendered[task.task_key]) { return null; }
  if (!tree.rendered) { tree.rendered = {}; }
  tree.rendered[task.task_key] = true;

  var kids = (tree.childrenOf[task.task_key] || []).filter(function (child) {
    return !keep || keep[child.task_key];
  });
  var expanded = kids.length ? taskExpandedOf(task, tree, forceOpen) : false;

  var node = el("div", { class: "task-node", "data-depth": String(depth) });
  var head = el("div", { class: "task-node-head" });
  if (kids.length) {
    var toggle = el("button", {
      type: "button",
      class: "task-toggle",
      "aria-expanded": expanded ? "true" : "false",
      "aria-label": expanded ? "\u6536\u8d77\u5b50\u4efb\u52a1" : "\u5c55\u5f00\u5b50\u4efb\u52a1",
      title: expanded ? "\u6536\u8d77\u5b50\u4efb\u52a1" : "\u5c55\u5f00\u5b50\u4efb\u52a1"
    }, icon("caret", true));
    toggle.addEventListener("click", function () {
      taskExpanded.set(task.task_key, !expanded);
      paintTasks();
    });
    head.appendChild(toggle);
  }
  head.appendChild(taskRow(task, !!tree.muted[task.task_key]));
  node.appendChild(head);

  if (kids.length && expanded) {
    var children = el("div", { class: "task-children" });
    kids.forEach(function (child) {
      var childNode = renderTaskNode(child, depth + 1, tree, keep, forceOpen);
      if (childNode) { children.appendChild(childNode); }
    });
    node.appendChild(children);
  }
  return node;
}

/* A parent is open when the filter or the selection needs it, when the reader
 * toggled it, or by default when a descendant is still running or waiting:
 * a live task must not hide behind a collapsed row. */
function taskExpandedOf(task, tree, forceOpen) {
  if (forceOpen && forceOpen[task.task_key]) { return true; }
  if (taskExpanded.has(task.task_key)) { return !!taskExpanded.get(task.task_key); }
  return (tree.childrenOf[task.task_key] || []).some(function (child) {
    return taskHasActiveDescendant(child, tree, {});
  });
}

function taskHasActiveDescendant(task, tree, seen) {
  if (!task || seen[task.task_key]) { return false; }
  seen[task.task_key] = true;
  if (task.state === "running" || task.state === "waiting") { return true; }
  return (tree.childrenOf[task.task_key] || []).some(function (child) {
    return taskHasActiveDescendant(child, tree, seen);
  });
}

function taskRow(task, muted) {
  var selected = activeTaskKey === task.task_key;
  var metaParts = [];
  if (task.team) { metaParts.push(task.team); }
  if (task.instance_count > 1) { metaParts.push(task.instance_count + " \u4e2a\u5b9e\u4f8b"); }
  if (task.dispatch_count > 1) { metaParts.push(task.dispatch_count + " \u6b21\u6d3e\u53d1"); }
  if (task.updated_at) { metaParts.push(relativeTime(task.updated_at)); }
  /* The selected row is the focus: clicking it again leaves the task view and
   * returns to the whole conversation. */
  var href = "/s/" + encodeURIComponent(railSession) +
    (selected ? "" : "?task=" + encodeURIComponent(task.task_key));
  var row = el("a", {
    class: "task-row" + (selected ? " active" : "") + (muted ? " muted" : ""),
    href: href,
    "data-link": "1",
    "aria-current": selected ? "true" : "",
    "data-task-key": task.task_key,
    "data-state": task.state || "",
    title: selected ? (task.title || task.task_key) + "\uff08\u70b9\u51fb\u9000\u51fa\u4efb\u52a1\u89c6\u56fe\uff09" : (task.title || task.task_key)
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

/* Leaving the task view is a route change to the same session: the record
 * reads the whole conversation again and the rail loses its highlight. */
export function exitTaskView(sessionID) {
  if (!sessionID) { return; }
  var href = "/s/" + encodeURIComponent(sessionID);
  if (location.pathname + location.search === href) { return; }
  history.pushState(null, "", href);
  window.dispatchEvent(new PopStateEvent("popstate"));
}
