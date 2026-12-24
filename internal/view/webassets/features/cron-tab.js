/* The cron tab of the settings page: a read-only table over /api/crons plus a
 * component-driven form for creating and editing schedules. */
import { clear, el, tag } from "../core/dom.js";
import { apiFetch } from "../core/api.js";
import { relativeTime } from "../core/format.js";

export var CRON_POLL_MS = 5000;

var LEADER_STALE_MS = 30000;
var pollTimer = 0;
var refreshTimer = 0;
var active = false;
var visibilityBound = false;
var panelRef = null;
var editingOtherTab = false;
var snapshot = { leader: false, leader_heartbeat_at: "", crons: [] };
var loadNotice = "";
var form = null;
var preview = { valid: false, error: "", next: [], pending: false };
var expanded = {};

var WEEKDAYS = [
  [1, "周一"], [2, "周二"], [3, "周三"], [4, "周四"],
  [5, "周五"], [6, "周六"], [0, "周日"]
];
var TIMEZONES = [
  ["", "宿主本地时区"],
  ["UTC", "UTC"],
  ["Asia/Shanghai", "Asia/Shanghai"],
  ["Asia/Tokyo", "Asia/Tokyo"],
  ["Europe/London", "Europe/London"],
  ["America/New_York", "America/New_York"],
  ["America/Los_Angeles", "America/Los_Angeles"]
];

function card(title, content) {
  return el("section", { class: "config-card" }, el("h2", null, title), content);
}

function option(value, label, selected) {
  return el("option", { value: value, selected: selected ? "selected" : null }, label);
}

function selectNode(values, current) {
  var node = el("select", { class: "config-input config-select cron-control" });
  values.forEach(function (item) {
    node.appendChild(option(String(item[0]), item[1], String(item[0]) === String(current)));
  });
  return node;
}

function numberRange(from, to, pad) {
  var items = [];
  for (var value = from; value <= to; value += 1) {
    var label = pad ? String(value).padStart(2, "0") : String(value);
    items.push([value, label]);
  }
  return items;
}

export function stopCronTabPolling() {
  active = false;
  if (pollTimer) { clearTimeout(pollTimer); pollTimer = 0; }
  if (refreshTimer) { clearTimeout(refreshTimer); refreshTimer = 0; }
}

export function paintCronTab(panel, options) {
  panelRef = panel;
  editingOtherTab = Boolean(options && options.editing);
  active = true;
  if (!visibilityBound) {
    visibilityBound = true;
    document.addEventListener("visibilitychange", function () {
      if (!document.hidden && active) { refreshCronTab(); }
    });
  }
  renderLoading(panel);
  refreshCronTab();
}

function renderLoading(panel) {
  clear(panel);
  panel.appendChild(el("div", { class: "muted" }, "读取中…"));
}

function schedulePoll() {
  if (!active) { return; }
  if (pollTimer) { clearTimeout(pollTimer); }
  if (document.hidden) { return; }
  pollTimer = setTimeout(function () {
    pollTimer = 0;
    refreshCronTab();
  }, CRON_POLL_MS);
}

function refreshCronTab() {
  if (!active) { return; }
  apiFetch("/api/crons")
    .then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    })
    .then(function (data) {
      if (!active) { return; }
      snapshot = {
        leader: Boolean(data && data.leader),
        leader_heartbeat_at: (data && data.leader_heartbeat_at) || "",
        crons: (data && data.crons) || []
      };
      loadNotice = "";
      // A poll must not rebuild the page under an open form: it would drop
      // focus and the caret. The next render after the form closes shows the
      // newer snapshot.
      if (form) {
        schedulePoll();
        return;
      }
      renderCronTab();
      schedulePoll();
    })
    .catch(function (error) {
      if (error && error.unauthorized) { return; }
      if (!active) { return; }
      loadNotice = "刷新失败，重试中";
      renderCronTab();
      schedulePoll();
    });
}

function renderCronTab() {
  var panel = panelRef;
  if (!panel) { return; }
  clear(panel);
  if (loadNotice) {
    panel.appendChild(el("div", { class: "muted cron-notice" }, loadNotice));
  }
  if (editingOtherTab) {
    panel.appendChild(el("div", { class: "muted cron-notice" },
      "其它标签页有未保存的改动：这里的操作不会提交或丢弃它，保存请回到对应标签页。"));
  }
  panel.appendChild(statusCard());
  panel.appendChild(tableCard());
  panel.appendChild(el("div", { class: "muted config-hint" },
    "表内每行不可直接改。新建用上方「新建定时」；修改走 .agents/crons/*.yml、meta 的 Define 或行内编辑；定义改了调度器自动重算。"));
}

function statusCard() {
  var children = [];
  var leader = snapshot.leader;
  var heartbeat = snapshot.leader_heartbeat_at || "";
  if (!heartbeat) {
    children.push(tag("调度器未运行", "warn", "没有 serve 进程持有调度锁，定时不会被触发"));
  } else {
    children.push(tag(leader ? "调度中 · 本进程" : "调度中 · 其他进程", leader ? "ok" : "",
      leader ? "本进程持有调度锁" : "调度由其他进程执行"));
    var age = Date.now() - Date.parse(heartbeat);
    children.push(el("span", { class: "muted", title: heartbeat }, "心跳 " + relativeTime(heartbeat)));
    if (age > LEADER_STALE_MS) {
      children.push(tag("调度器心跳中断", "warn",
        "持锁进程可能已退出；锁 30 秒过期后会被其他进程接手，期间 next 为旧值"));
    }
  }
  return el("div", { class: "cron-strip" }, children);
}

function untilText(iso) {
  if (!iso) { return ""; }
  var then = Date.parse(iso);
  if (isNaN(then)) { return iso; }
  var seconds = Math.round((then - Date.now()) / 1000);
  if (seconds <= 0) { return "即将触发"; }
  if (seconds < 60) { return seconds + " 秒后"; }
  if (seconds < 3600) { return Math.round(seconds / 60) + " 分钟后"; }
  if (seconds < 86400) { return Math.round(seconds / 3600) + " 小时后"; }
  return Math.round(seconds / 86400) + " 天后";
}

function statusBadge(status) {
  switch (status) {
    case "ok": return tag("成功", "ok");
    case "failed": return tag("失败", "danger");
    case "skipped": return tag("跳过", "warn", "上一轮还没结束，这一拍跳过");
    case "missed": return tag("错过", null, "到点时引擎不在或执行中崩溃");
    case "firing": return tag("执行中", "warn");
    default: return tag("未触发", null, "还没有跑过");
  }
}

function tableCard() {
  var content = el("div", null);
  var head = el("div", { class: "cron-actions" },
    el("button", {
      type: "button", class: "config-action primary", "data-cron-action": "new"
    }, "新建定时"));
  head.addEventListener("click", function (event) {
    if (event.target.getAttribute("data-cron-action") === "new") {
      openForm(null);
    }
  });
  content.appendChild(head);

  if (form) {
    content.appendChild(formNode());
  }

  var rows = snapshot.crons || [];
  if (!rows.length) {
    content.appendChild(el("div", { class: "muted cron-empty" },
      form ? "还没有别的定时任务。" : "还没有定时任务。用上方「新建定时」创建，或在 .agents/crons/ 新建 <id>.yml、让 meta 用 Define 创建。"));
    return card("\u5b9a\u65f6\u4efb\u52a1", content);
  }

  var table = el("table", { class: "cron-table" });
  var thead = el("thead", null, el("tr", null,
    el("th", null, "任务"), el("th", null, "目标"), el("th", null, "下次"),
    el("th", null, "上次"), el("th", null, "操作")));
  table.appendChild(thead);
  var tbody = el("tbody", null);
  rows.forEach(function (row) { tbody.appendChild(cronRowNode(row)); });
  table.appendChild(tbody);
  content.appendChild(table);
  return card("\u5b9a\u65f6\u4efb\u52a1", content);
}

function cronRowNode(row) {
  var tr = el("tr", { class: row.enabled ? "" : "cron-disabled", "data-cron-id": row.id });

  var titleCell = el("td", null,
    el("div", { class: "cron-id" }, row.id),
    el("div", { class: "muted cron-expr", title: row.expr }, row.expr + (row.tz ? " · " + row.tz : "")));
  if (!row.enabled) { titleCell.appendChild(tag("已停用")); }
  tr.appendChild(titleCell);

  tr.appendChild(el("td", { title: row.team === "entry" ? "flow 的入口 team" : row.team },
    row.team || "entry"));

  var nextText = "—";
  if (row.enabled) {
    nextText = row.next_fire_at
      ? el("span", { title: row.next_fire_at }, untilText(row.next_fire_at))
      : "待调度器计算";
  }
  tr.appendChild(el("td", null, nextText));

  var lastCell = el("td", null);
  if (row.last_fired_at) {
    lastCell.appendChild(el("span", { title: row.last_fired_at }, relativeTime(row.last_fired_at)));
    lastCell.appendChild(document.createTextNode(" "));
  }
  lastCell.appendChild(statusBadge(row.last_status));
  if (row.last_error) {
    var full = row.last_error;
    var short = full.length > 60 ? full.slice(0, 60) + "…" : full;
    var errNode = el("div", {
      class: "cron-error" + (expanded[row.id] ? " expanded" : ""),
      title: "点击展开/收起"
    }, expanded[row.id] ? full : short);
    errNode.addEventListener("click", function (event) {
      event.stopPropagation();
      expanded[row.id] = !expanded[row.id];
      renderCronTab();
    });
    lastCell.appendChild(errNode);
  }
  tr.appendChild(lastCell);

  var actions = el("td", { class: "cron-row-actions" });
  if (row.session_id) {
    actions.appendChild(el("a", {
      class: "event-detail-link", href: "/s/" + encodeURIComponent(row.session_id), "data-link": "1"
    }, "打开会话"));
  } else {
    actions.appendChild(el("span", {
      class: "event-detail-link disabled", title: "这条定时还没有会话"
    }, "打开会话"));
  }
  actions.appendChild(el("button", {
    type: "button", class: "event-detail-link", "data-cron-toggle": row.id
  }, row.enabled ? "停用" : "启用"));
  actions.appendChild(el("button", {
    type: "button", class: "event-detail-link", "data-cron-edit": row.id
  }, "编辑"));
  actions.addEventListener("click", function (event) {
    var toggleID = event.target.getAttribute("data-cron-toggle");
    var editID = event.target.getAttribute("data-cron-edit");
    if (toggleID) { toggleCron(toggleID); }
    if (editID) { openForm(rowFor(editID)); }
  });
  tr.appendChild(actions);
  return tr;
}

function rowFor(id) {
  var rows = snapshot.crons || [];
  for (var i = 0; i < rows.length; i += 1) {
    if (rows[i].id === id) { return rows[i]; }
  }
  return null;
}

function toggleCron(id) {
  var row = rowFor(id);
  if (!row) { return; }
  apiFetch("/api/crons/" + encodeURIComponent(id), {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ enabled: !row.enabled })
  }).then(function (response) {
    if (!response.ok) {
      return response.text().then(function (text) { throw new Error(text || ("HTTP " + response.status)); });
    }
    return response.json();
  }).then(function () {
    refreshCronTab();
  }).catch(function (error) {
    if (error && error.unauthorized) { return; }
    window.alert("启停失败：" + error.message);
  });
}

/* ---------- form ---------- */

function defaultForm() {
  return {
    id: "", editing: false, freq: "daily",
    n: 5, minute: 0, second: 0, hour: 8, days: { 1: true }, dom: 1,
    rawExpr: "", tz: "", prompt: "", team: "", enabled: true,
    notice: ""
  };
}

function formFromRow(row) {
  return {
    id: row.id, editing: true, freq: "custom",
    n: 5, minute: 0, second: 0, hour: 8, days: { 1: true }, dom: 1,
    rawExpr: row.expr, tz: row.tz || "", prompt: row.prompt || "",
    team: row.team === "entry" ? "" : row.team, enabled: row.enabled,
    notice: ""
  };
}

function openForm(row) {
  form = row ? formFromRow(row) : defaultForm();
  preview = { valid: false, error: "", next: [], pending: false };
  renderCronTab();
  var panel = panelRef;
  if (panel) {
    var box = panel.querySelector(".cron-form");
    if (box && box.scrollIntoView) { box.scrollIntoView({ block: "nearest" }); }
  }
  schedulePreview(0);
}

function formNode() {
  var box = el("div", { class: "cron-form" });
  var title = form.editing ? "编辑定时 " + form.id : "新建定时";
  box.appendChild(el("div", { class: "config-sub" }, title));

  function controlRow(label, node) {
    return el("div", { class: "cron-field" },
      el("span", { class: "cron-label" }, label), node);
  }

  var freqSelect = selectNode([
    ["every_second", "每秒"],
    ["every_n_seconds", "每 N 秒"],
    ["every_minute", "每分钟"],
    ["hourly", "每小时"],
    ["daily", "每天"],
    ["weekly", "每周"],
    ["monthly", "每月"],
    ["custom", "自定义"]
  ], form.freq);
  freqSelect.setAttribute("data-cron-freq", "1");
  box.appendChild(controlRow("频率", freqSelect));

  var controls = el("div", { class: "cron-controls" });
  if (form.freq === "every_n_seconds") {
    controls.appendChild(el("label", null, "N（2–59）：",
      el("input", { type: "number", min: "2", max: "59", class: "config-input cron-control",
        value: String(form.n), "data-cron-field": "n" })));
  } else if (form.freq === "every_minute") {
    var sec = selectNode(numberRange(0, 59, true), form.second);
    sec.setAttribute("data-cron-field", "second");
    controls.appendChild(el("label", null, "秒：", sec));
  } else if (form.freq === "hourly") {
    var m = selectNode(numberRange(0, 59, true), form.minute);
    m.setAttribute("data-cron-field", "minute");
    var s = selectNode(numberRange(0, 59, true), form.second);
    s.setAttribute("data-cron-field", "second");
    controls.appendChild(el("label", null, "分：", m));
    controls.appendChild(el("label", null, "秒：", s));
  } else if (form.freq === "daily" || form.freq === "weekly" || form.freq === "monthly") {
    if (form.freq === "weekly") {
      var days = el("div", { class: "cron-days" });
      WEEKDAYS.forEach(function (item) {
        var checked = Boolean(form.days[item[0]]);
        var box2 = el("input", { type: "checkbox", class: "config-toggle",
          "data-cron-day": String(item[0]), checked: checked ? "checked" : null });
        days.appendChild(el("label", { class: "cron-day" }, box2, item[1]));
      });
      controls.appendChild(days);
    }
    if (form.freq === "monthly") {
      var dom = selectNode(numberRange(1, 31, false), form.dom);
      dom.setAttribute("data-cron-field", "dom");
      controls.appendChild(el("label", null, "几号：", dom));
    }
    var h = selectNode(numberRange(0, 23, true), form.hour);
    h.setAttribute("data-cron-field", "hour");
    var mm = selectNode(numberRange(0, 59, true), form.minute);
    mm.setAttribute("data-cron-field", "minute");
    var ss = selectNode(numberRange(0, 59, true), form.second);
    ss.setAttribute("data-cron-field", "second");
    controls.appendChild(el("label", null, "时：", h));
    controls.appendChild(el("label", null, "分：", mm));
    controls.appendChild(el("label", null, "秒：", ss));
  }
  box.appendChild(controls);

  if (form.freq === "custom") {
    box.appendChild(controlRow("表达式",
      el("input", { class: "config-input config-input-wide cron-control", "data-cron-field": "rawExpr",
        value: form.rawExpr, placeholder: "秒 分 时 日 月 周" })));
  }

  var tzSelect = selectNode(TIMEZONES, form.tz);
  if (form.tz && !TIMEZONES.some(function (item) { return item[0] === form.tz; })) {
    tzSelect.insertBefore(option(form.tz, form.tz, true), tzSelect.firstChild);
  }
  tzSelect.setAttribute("data-cron-field", "tz");
  box.appendChild(controlRow("时区", tzSelect));

  box.appendChild(controlRow("任务内容", el("textarea", {
    class: "config-input config-input-wide cron-prompt", "data-cron-field": "prompt",
    placeholder: "每个触发轮次要做的事（必填）"
  }, form.prompt)));
  var promptNode = box.querySelector(".cron-prompt");
  if (promptNode && form.prompt) { promptNode.value = form.prompt; }

  var previewBox = el("div", { class: "cron-preview muted" }, previewText());
  box.appendChild(previewBox);

  var advanced = el("details", { class: "config-fold" },
    el("summary", null, "高级选项（id / 目标 team / 启用）"));
  var advBody = el("div", { class: "cron-advanced" });
  if (!form.editing) {
    advBody.appendChild(controlRow("ID（可省）", el("input", {
      class: "config-input cron-control", "data-cron-field": "id",
      value: form.id, placeholder: "缺省自动生成"
    })));
  }
  advBody.appendChild(controlRow("目标 team", el("input", {
    class: "config-input cron-control", "data-cron-field": "team",
    value: form.team, placeholder: "缺省 = flow 的 entry"
  })));
  var enabledBox = el("input", {
    type: "checkbox", class: "config-toggle", "data-cron-field": "enabled",
    checked: form.enabled ? "checked" : null
  });
  advBody.appendChild(controlRow("启用", el("label", null, enabledBox, " 启用后按下一次触发")));
  advanced.appendChild(advBody);
  box.appendChild(advanced);

  if (form.notice) {
    box.appendChild(el("div", { class: "cron-form-error" }, form.notice));
  }

  var saveLabel = form.editing ? "保存" : "创建";
  var buttons = el("div", { class: "config-actions cron-form-actions" },
    el("button", { type: "button", class: "config-action", "data-cron-form": "cancel" }, "取消"),
    el("button", {
      type: "button", class: "config-action primary", "data-cron-form": "save",
      disabled: preview.pending || !preview.valid ? "disabled" : null
    }, saveLabel));
  box.appendChild(buttons);

  box.addEventListener("change", onFormChange);
  box.addEventListener("input", onFormChange);
  box.addEventListener("click", function (event) {
    var action = event.target.getAttribute ? event.target.getAttribute("data-cron-form") : "";
    if (action === "cancel") {
      form = null;
      renderCronTab();
      return;
    }
    if (action === "save") { saveForm(); }
  });
  return box;
}

function previewText() {
  if (!form) { return ""; }
  if (preview.pending) { return "校验中…"; }
  if (preview.error) { return preview.error; }
  if (!preview.valid) { return ""; }
  var parts = (preview.next || []).map(function (iso) {
    var when = new Date(iso);
    if (isNaN(when.getTime())) { return iso; }
    return when.toLocaleString();
  });
  return "接下来 " + parts.length + " 次：" + parts.join("、");
}

function onFormChange(event) {
  if (!form) { return; }
  var target = event.target;
  var field = target.getAttribute("data-cron-field");
  var dayKey = target.getAttribute("data-cron-day");
  if (target.getAttribute("data-cron-freq") !== null) {
    if (form.freq === target.value) { return; }
    form.freq = target.value;
    form.notice = "";
    renderFormInPlace();
    return;
  }
  if (dayKey !== null && dayKey !== "") {
    form.days[dayKey] = Boolean(target.checked);
  } else if (field === "n") {
    form.n = parseInt(target.value, 10) || 5;
  } else if (field === "minute" || field === "second" || field === "hour" || field === "dom") {
    form[field] = parseInt(target.value, 10) || 0;
  } else if (field === "tz") {
    form.tz = target.value;
  } else if (field === "prompt") {
    form.prompt = target.value;
  } else if (field === "team") {
    form.team = target.value;
  } else if (field === "id") {
    form.id = target.value;
  } else if (field === "rawExpr") {
    form.rawExpr = target.value;
  } else if (field === "enabled") {
    form.enabled = Boolean(target.checked);
  }
  form.notice = "";
  schedulePreview(250);
  var noticeNode = panelRef ? panelRef.querySelector(".cron-form-error") : null;
  if (noticeNode && noticeNode.parentNode) { noticeNode.parentNode.removeChild(noticeNode); }
}

function renderFormInPlace() {
  var rebuilt = formNode();
  var old = panelRef ? panelRef.querySelector(".cron-form") : null;
  if (old && old.parentNode) {
    old.parentNode.replaceChild(rebuilt, old);
  } else {
    renderCronTab();
  }
  preview.valid = false;
  preview.error = "";
  preview.next = [];
  schedulePreview(0);
}

function buildExpr(state) {
  function two(value) { return String(value).padStart(2, "0"); }
  switch (state.freq) {
    case "every_second": return "* * * * * *";
    case "every_n_seconds": {
      var n = Math.max(2, Math.min(59, parseInt(state.n, 10) || 5));
      return "*/" + n + " * * * * *";
    }
    case "every_minute": return parseInt(state.second, 10) + " * * * * *";
    case "hourly": return parseInt(state.second, 10) + " " + parseInt(state.minute, 10) + " * * * *";
    case "daily": return parseInt(state.second, 10) + " " + parseInt(state.minute, 10) + " " + parseInt(state.hour, 10) + " * * *";
    case "weekly": {
      var days = Object.keys(state.days).filter(function (key) { return state.days[key]; }).sort();
      var list = days.length ? days.join(",") : "*";
      return parseInt(state.second, 10) + " " + parseInt(state.minute, 10) + " " + parseInt(state.hour, 10) + " * * " + list;
    }
    case "monthly": return parseInt(state.second, 10) + " " + parseInt(state.minute, 10) + " " + parseInt(state.hour, 10) + " " + parseInt(state.dom, 10) + " * *";
    case "custom": return String(state.rawExpr || "").trim();
    default: return "";
  }
}

function schedulePreview(delay) {
  if (refreshTimer) { clearTimeout(refreshTimer); refreshTimer = 0; }
  refreshTimer = setTimeout(function () { runPreview(); }, delay);
}

function runPreview() {
  if (!form) { return; }
  var expr = buildExpr(form);
  if (!expr) {
    preview = { valid: false, error: "先选一个频率或填写表达式", next: [], pending: false };
    updatePreviewBox();
    return;
  }
  preview.pending = true;
  updatePreviewBox();
  apiFetch("/api/crons/preview", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ expr: expr, tz: form.tz || "", n: 3 })
  }).then(function (response) {
    if (!response.ok) { throw new Error("HTTP " + response.status); }
    return response.json();
  }).then(function (result) {
    if (!form) { return; }
    preview = {
      pending: false,
      valid: Boolean(result && result.valid),
      error: (result && result.error) || "",
      next: (result && result.next) || []
    };
    updatePreviewBox();
  }).catch(function (error) {
    if (error && error.unauthorized) { return; }
    preview = { pending: false, valid: false, error: "预览失败：" + error.message, next: [] };
    updatePreviewBox();
  });
}

function updatePreviewBox() {
  if (!panelRef) { return; }
  var box = panelRef.querySelector(".cron-preview");
  if (box) {
    box.textContent = previewText();
    box.classList.toggle("cron-invalid", Boolean(preview.error));
  }
  var save = panelRef.querySelector('[data-cron-form="save"]');
  if (save) {
    var disabled = preview.pending || !preview.valid;
    if (disabled) { save.setAttribute("disabled", "disabled"); } else { save.removeAttribute("disabled"); }
  }
}

function saveForm() {
  if (!form) { return; }
  if (!String(form.prompt || "").trim()) {
    form.notice = "任务内容（prompt）必填";
    renderCronTab();
    return;
  }
  if (!preview.valid) {
    form.notice = preview.error || "表达式还没通过校验";
    renderCronTab();
    return;
  }
  var expr = buildExpr(form);
  var payload = {
    expr: expr,
    prompt: form.prompt,
    tz: form.tz || "",
    team: String(form.team || "").trim(),
    enabled: Boolean(form.enabled)
  };
  var method = "POST";
  var path = "/api/crons";
  if (form.editing) {
    method = "PATCH";
    path = "/api/crons/" + encodeURIComponent(form.id);
  } else if (String(form.id || "").trim()) {
    payload.id = String(form.id).trim();
  }
  apiFetch(path, {
    method: method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload)
  }).then(function (response) {
    if (!response.ok) {
      return response.text().then(function (text) { throw new Error(text || ("HTTP " + response.status)); });
    }
    return response.json();
  }).then(function () {
    form = null;
    refreshCronTab();
  }).catch(function (error) {
    if (error && error.unauthorized) { return; }
    if (form) {
      form.notice = "保存失败：" + error.message;
      renderCronTab();
    }
  });
}
