/* The settings page: the fields the server owns, the definition tables, the
 * model pickers, and the appearance controls. */
import { clear, el, icon, text } from "../core/dom.js";
import { app } from "../core/refs.js";
import { setRecordView } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { confirmAction } from "./turns.js";
import { paintCronTab, stopCronTabPolling } from "./cron-tab.js";

/* ---------- config ---------- */
/* What this server is actually running, and the little of it that can be
 * changed from here. Edits go to .agents/settings.json through
 * PATCH /api/config; those values are read when the runtime is built, so the
 * page says "restart to apply" instead of pretending they are live. */
export var CONFIG_LABELS = {
  max_team_turns: "\u5355\u8f6e\u6700\u5927 team \u56de\u5408",
  max_calls_per_team_turn: "\u5355 team \u56de\u5408\u6700\u5927 call",
  max_agent_rounds: "\u5355\u8f6e\u6700\u5927 agent \u6b65\u6570",
  max_parallel: "\u5e76\u884c\u4e0a\u9650",
  max_coordinate_retries: "\u56de\u9000\u534f\u8c03\u6b21\u6570\u4e0a\u9650",
  max_active_team_sessions: "\u5e76\u5b58 team \u5b9e\u4f8b\u4e0a\u9650",
  max_task_context_depth: "\u4efb\u52a1\u5d4c\u5957\u5c42\u6570",
  level: "\u7ea7\u522b",
  dir: "\u76ee\u5f55",
  max_file_size: "\u5355\u6587\u4ef6\u4e0a\u9650",
  max_backups: "\u5907\u4efd\u4e2a\u6570",
  retention_days: "\u4fdd\u7559\u5929\u6570",
  bash: "Bash",
  write: "Write",
  websearch: "WebSearch",
  webfetch: "WebFetch",
  enabled: "\u5f00\u5173",
  timeout_ms: "\u8d85\u65f6\uff08ms\uff09",
  max_steps: "\u5d4c\u5957\u5de5\u5177\u6b21\u6570\u4e0a\u9650",
  max_output_bytes: "\u8f93\u51fa\u4e0a\u9650\uff08\u5b57\u8282\uff09",
  catalog_budget: "\u5de5\u5177\u76ee\u5f55\u9884\u7b97",
  summary_model: "\u603b\u7ed3\u6a21\u578b",
  provider: "\u63d0\u4f9b\u65b9",
  restricted_bash_phrases: "\u7981\u6b62\u547d\u4ee4\u7247\u6bb5"
};

// The order a reader expects, which is not the alphabetical order a JSON
// object comes back in.
export var CONFIG_FIELD_ORDER = {
  runtime: ["max_team_turns", "max_calls_per_team_turn", "max_agent_rounds",
    "max_parallel", "max_coordinate_retries",
    "max_active_team_sessions", "max_task_context_depth"],
  logging: ["level", "dir", "max_file_size", "max_backups", "retention_days"],
  permissions: ["bash", "write", "websearch", "webfetch"],
  repl: ["enabled", "timeout_ms", "max_steps", "max_output_bytes", "catalog_budget"]
};

/* Definition fields as a reader names them.
 *
 * The keys come from the definition format, so they are exact and stay exact in
 * the secondary line — that is what a reader greps for in the file. The primary
 * label is what the field means, and the hint says when to care. A page that
 * shows only `context.max_tool_output_chars` is a JSON viewer, not a
 * configuration page. */
export var DEFINITION_LABELS = {
  id: "ID",
  goal: "目标",
  calls: "调用",
  inputs: "输入",
  output: "输出",
  outputs: "输出",
  state: "状态",
  workspace: "工作区",
  bindings: "Flow 绑定",
  persona: "人设",
  "persona.role": "角色",
  "persona.goal": "目标",
  "persona.backstory": "背景",
  model: "模型",
  "model.model": "模型名",
  "model.provider": "服务商",
  "model.protocol": "协议",
  "model.max_input_tokens": "上下文预算",
  "model.max_output_tokens": "输出上限",
  "model.temperature": "温度",
  "model.top_p": "top_p",
  "model.stream": "流式",
  "model.fallback": "备用模型",
  tools: "工具",
  "tools.builtin": "内置工具",
  "tools.custom": "自定义工具",
  "tools.mcp": "MCP 工具",
  "tools.direct": "直接暴露",
  skills: "技能",
  rules: "规则",
  knowledge: "私有知识",
  hooks: "钩子",
  loop: "循环",
  "loop.max_rounds": "单轮最大步数",
  "loop.stuck": "卡死检测",
  "loop.stuck.max_same_tool_calls": "同参数工具调用上限",
  "loop.stuck.max_no_progress_rounds": "无新证据轮数上限",
  "loop.stuck.max_same_model_texts": "同文回复上限",
  "loop.stuck.max_repeated_reads": "重复读取上限",
  "loop.stuck.action": "无进展处理",
  "loop.tool_execution": "工具执行方式",
  context: "上下文",
  "context.max_tool_output_chars": "单次工具输出上限",
  "context.compaction_threshold": "压缩触发比例",
  "context.target_ratio": "压缩目标比例",
  budget: "预算",
  "budget.max_file_changes": "文件改动上限",
  "budget.max_input_tokens": "输入 token 上限",
  completion: "完成判据",
  hitl: "人工确认",
  "hitl.enabled": "开关",
  structured_output: "结构化输出",
  body: "正文"
};

/* One line per field that needs it: what the number or switch actually bounds.
 * Hovering a key that already reads clearly should still say what it is, so the
 * table doubles as the key's own tooltip. */
export var DEFINITION_HINTS = {
  "model.model": "agent 实际调用的模型名，指向 models.json 里注册的条目",
  "model.max_input_tokens": "上下文预算；不写时按模型在 models.json 里的容量回退",
  "model.max_output_tokens": "单次回复的输出上限",
  "model.fallback": "可重试错误（限流/5xx/超时）时按序尝试的备用模型",
  "tools.builtin": "引擎内置工具，逐个按名字暴露给模型",
  "tools.direct": "直接暴露给模型的工具名；不写则由工具可见性规则推导",
  "skills": "随该 agent 加载的技能包，每个对应 .agents/skills 下的一项",
  "rules": "该 agent 加载的规则文件，命中路径条件时才注入",
  "knowledge": "该 agent 的私有知识目录，问答检索时使用",
  "loop.max_rounds": "单个 agent 回合最多走多少步模型调用",
  "loop.stuck.max_same_tool_calls": "同一个工具调用（同参数）连续重复多少轮判停",
  "loop.stuck.max_no_progress_rounds": "连续多少轮没有新证据（重复内容或失败）判停",
  "loop.stuck.max_same_model_texts": "相同回复连续出现多少次判停",
  "loop.stuck.max_repeated_reads": "同一个只读调用（同参数）重复几次判停",
  "loop.stuck.action": "检测到没有进展时的动作：ask_user 会停下来问",
  "context.max_tool_output_chars": "单次工具结果进入上下文的字符上限，超出会被截断",
  "budget.max_file_changes": "整个任务累计可改动的文件数上限",
  "hitl.enabled": "开启后关键动作需要人工批准才继续",
  state: "可选的状态扩展：跨回合保留结构化状态",
  workspace: "该层的工作区根与只读扩展目录"
};

export var PERMISSION_CHOICES = [
  ["allow", "\u5141\u8bb8"],
  ["ask", "\u8be2\u95ee"],
  ["deny", "\u62d2\u7edd"]
];

export var PERMISSION_MODE_CHOICES = [
  ["default", "\u6807\u51c6\uff08\u4fdd\u7559\u5185\u7f6e\u5b89\u5168\u5e95\u7ebf\uff09"],
  ["bypass", "\u7ed5\u8fc7\u5ba1\u6279\uff08\u4e0d\u8be2\u95ee\uff09"]
];

// Which fields are numbers. The edit form cannot infer this from a value the
// file does not set yet: an unset budget would render as a text box and be
// sent back as a string.
export var CONFIG_NUMBER_FIELDS = {
  runtime: ["max_team_turns", "max_calls_per_team_turn", "max_agent_rounds",
    "max_parallel", "max_coordinate_retries",
    "max_active_team_sessions", "max_task_context_depth"],
  logging: ["max_backups", "retention_days"],
  repl: ["timeout_ms", "max_steps", "max_output_bytes", "catalog_budget"]
};

export function isNumberField(group, key) {
  var fields = CONFIG_NUMBER_FIELDS[group];
  return Boolean(fields && fields.indexOf(key) >= 0);
}

export var configState = { data: null, editing: false, envDrafts: [], drafts: {}, notice: "", tab: "global" };

export function renderConfig() {
  clear(app);
  setRecordView(false);
  app.appendChild(el("div", { class: "top" },
    el("h1", null, "\u914d\u7f6e"),
    /* On a wide screen the list sits beside this page; here it is a band above
       it, so the header carries the way back. */
    el("a", { class: "back-link", href: "/", "data-link": "1", "aria-label": "\u8fd4\u56de\u4f1a\u8bdd\u5217\u8868" },
      icon("back", true), el("span", null, "\u4f1a\u8bdd\u5217\u8868"))));
  var body = el("div", { class: "config-view" },
    el("div", { class: "muted" }, "\u8bfb\u53d6\u4e2d\u2026"));
  app.appendChild(body);

  configState.editing = false;
  configState.envDrafts = [];
  configState.notice = "";

  apiFetch("/api/config")
    .then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    })
    .then(function (config) {
      configState.data = config || {};
      paintConfig(body);
    })
    .catch(function (error) {
      if (error && error.unauthorized) { return; }
      clear(body);
      body.appendChild(el("div", { class: "error-box" },
        "\u8bfb\u53d6\u914d\u7f6e\u5931\u8d25\uff1a" + error.message));
    });
}

export function configCard(title, content) {
  return el("section", { class: "config-card" }, el("h2", null, title), content);
}

/* Rows are a definition list, not a table: every value is one line of text
 * and labels are short, so there is nothing to align across columns. */
export function configRows(pairs) {
  var list = el("dl", { class: "config-rows" });
  pairs.forEach(function (pair) {
    var value = pair[1];
    if (value === null || value === undefined || value === "") { return; }
    // false is a value here, not an absence: a tool that is switched off is
    // exactly what a settings page has to say.
    var hint = pair[2] || "";
    list.appendChild(el("dt", hint ? { title: hint } : null, pair[0]));
    list.appendChild(el("dd", null, value === true ? "\u5f00\u542f" : value === false ? "\u5173\u95ed" : value));
  });
  return list;
}

export function sectionValues(section) {
  return (section && section.values) || {};
}

export function sectionExplicit(section) {
  var set = {};
  ((section && section.explicit) || []).forEach(function (key) { set[key] = true; });
  return set;
}

export function orderedFields(group, values, includeMissing) {
  var order = CONFIG_FIELD_ORDER[group];
  if (!order) { return Object.keys(values || {}); }
  if (includeMissing) { return order.slice(); }
  return order.filter(function (key) { return values && values[key] !== undefined; });
}

export function formatConfigValue(value) {
  if (value === true) { return "\u5f00\u542f"; }
  if (value === false) { return "\u5173\u95ed"; }
  if (value === null || value === undefined || value === "") { return "\u2014"; }
  return String(value);
}

/* A value the file does not set is shown with its default and a marker: the
 * difference between "this workspace chose 200" and "200 is the fallback" is
 * the first thing a reader needs from this page. */
export function configValueRows(group, values, explicit) {
  var list = el("dl", { class: "config-rows" });
  // Every field the section can hold is listed: a reader has to see that
  // logging.dir exists and is unset, not just the keys someone happened to
  // write into the file.
  orderedFields(group, values, true).forEach(function (key) {
    var dd = el("dd", null, formatConfigValue(values[key]));
    if (explicit && !explicit[key]) {
      dd.appendChild(el("span", { class: "config-default" }, "\u9ed8\u8ba4"));
    }
    list.appendChild(el("dt", null, CONFIG_LABELS[key] || key));
    list.appendChild(dd);
  });
  return list;
}

/* rememberDrafts keeps what has been typed when the reader switches tabs.
 *
 * Panels are rebuilt from the snapshot on every switch, so without this a
 * half-filled form silently reverts. Only touched controls are kept; everything
 * else keeps following the file. */
export function rememberDrafts(container) {
  var drafts = {};
  Array.prototype.forEach.call(container.querySelectorAll("[data-path]"), function (control) {
    var before = control.getAttribute("data-before") || "";
    var value = control.classList.contains("config-toggle")
      ? (control.checked ? "1" : "0")
      : control.value;
    if (String(value) !== before) { drafts[control.getAttribute("data-path")] = value; }
  });
  Array.prototype.forEach.call(container.querySelectorAll("[data-tool-model]"), function (control) {
    var before = control.getAttribute("data-before") || "";
    if (control.value !== before) {
      drafts["tools." + control.getAttribute("data-tool-model") + ".model"] = control.value;
    }
  });
  // A model switch is a definition edit rather than a settings field, but it is
  // still an unsaved change and has to survive a tab switch the same way.
  Array.prototype.forEach.call(container.querySelectorAll("[data-default-model]"), function (control) {
    var before = control.getAttribute("data-before") || "";
    if (control.value !== before) { drafts["default-model"] = control.value; }
  });
  Array.prototype.forEach.call(container.querySelectorAll("[data-agent-model]"), function (control) {
    var before = control.getAttribute("data-before") || "";
    if (control.value !== before) {
      drafts["agent:" + control.getAttribute("data-agent-model")] = control.value;
    }
  });
  Array.prototype.forEach.call(container.querySelectorAll("[data-default-effort]"), function (control) {
    var before = control.getAttribute("data-before") || "";
    if (control.value !== before) { drafts["effort:default"] = control.value; }
  });
  Array.prototype.forEach.call(container.querySelectorAll("[data-agent-effort]"), function (control) {
    var before = control.getAttribute("data-before") || "";
    if (control.value !== before) {
      drafts["effort:" + control.getAttribute("data-agent-effort")] = control.value;
    }
  });
  configState.drafts = drafts;
}

/* Switching tabs rebuilds the panel, so an unsaved change is carried over on
 * purpose — and the reader is told, because "I changed the model and it did not
 * apply" is the failure this prevents. */
export function confirmTabSwitch() {
  if (!configState.drafts || !Object.keys(configState.drafts).length) { return Promise.resolve(true); }
  return confirmAction({
    title: "有未保存的改动",
    body: "切换标签页会保留草稿，但要回到「保存」才生效。继续？",
    okLabel: "继续"
  });
}

export function draftValue(path) {
  if (!configState.drafts) { return undefined; }
  return configState.drafts[path];
}

export function configEditInput(path, value, numeric) {
  var draft = draftValue(path);
  if (typeof value === "boolean") {
    var box = el("input", { class: "config-toggle", type: "checkbox", "data-path": path });
    box.checked = draft === undefined ? value : draft === "1";
    box.setAttribute("data-before", value ? "1" : "0");
    return box;
  }
  var text = value === null || value === undefined ? "" : String(value);
  // Zero means "not set" for these budgets, and a 0 in the box would fail the
  // "positive integer" check on save.
  if (numeric && Number(value) === 0) { text = ""; }
  if (draft !== undefined) { text = draft; }
  return el("input", {
    class: "config-input",
    type: numeric ? "number" : "text",
    value: text,
    "data-path": path,
    "data-before": text
  });
}

export function configEditRows(group, values, explicit, prefix) {
  var list = el("dl", { class: "config-rows" });
  orderedFields(group, values, true).forEach(function (key) {
    var numeric = isNumberField(group, key) || typeof values[key] === "number";
    var dd = el("dd", null, configEditInput((prefix || group) + "." + key, values[key], numeric));
    if (explicit && !explicit[key]) {
      dd.appendChild(el("span", { class: "config-default" }, "\u9ed8\u8ba4"));
    }
    list.appendChild(el("dt", null, CONFIG_LABELS[key] || key));
    list.appendChild(dd);
  });
  return list;
}

export function configPermissionModeRow(mode) {
  var value = mode === "bypass" ? "bypass" : "default";
  var label = value === "bypass" ? "\u7ed5\u8fc7\u5ba1\u6279" : "\u6807\u51c6";
  if (!configState.editing) { return configRows([["\u6743\u9650\u6a21\u5f0f", label]]); }
  var list = el("dl", { class: "config-rows" });
  var select = el("select", { class: "config-input config-select", "data-path": "permission_mode", "data-before": value });
  PERMISSION_MODE_CHOICES.forEach(function (choice) {
    var option = el("option", { value: choice[0] }, choice[1]);
    if (value === choice[0]) { option.selected = true; }
    select.appendChild(option);
  });
  list.appendChild(el("dt", null, "\u6743\u9650\u6a21\u5f0f"));
  list.appendChild(el("dd", null, select));
  return list;
}

export function configPermissionRows(values, explicit) {
  if (!configState.editing) { return configValueRows("permissions", values, explicit); }
  var list = el("dl", { class: "config-rows" });
  orderedFields("permissions", values).forEach(function (key) {
    var select = el("select", { class: "config-input config-select", "data-path": "permissions." + key, "data-before": values[key] });
    PERMISSION_CHOICES.forEach(function (choice) {
      var option = el("option", { value: choice[0] }, choice[1]);
      if (values[key] === choice[0]) { option.selected = true; }
      select.appendChild(option);
    });
    list.appendChild(el("dt", null, CONFIG_LABELS[key] || key));
    list.appendChild(el("dd", null, select));
  });
  return list;
}

/* data-path values are dotted because the write is one nested object:
 * tools.repl.enabled has to end up inside tools.repl, not as a flat key. */
export function assignConfigPath(target, path, value) {
  var parts = path.split(".");
  var node = target;
  for (var index = 0; index < parts.length - 1; index++) {
    if (!node[parts[index]] || typeof node[parts[index]] !== "object") { node[parts[index]] = {}; }
    node = node[parts[index]];
  }
  node[parts[parts.length - 1]] = value;
}

/* The edit/save pair sits above the cards: one mode for the whole page beats a
 * button per card, because the write is one PATCH either way. */
export function configToolbar(container) {
  var actions;
  if (configState.editing) {
    // Editing outranks the tab: a draft started in another tab must stay
    // savable from here, otherwise switching tabs after an edit strands it.
    actions = [el("button", { type: "button", class: "config-action", "data-config-action": "cancel" }, "\u53d6\u6d88"),
      el("button", { type: "button", class: "config-action primary", "data-config-action": "save" }, "\u4fdd\u5b58")];
  } else if (configState.tab === "team") {
    // A live button that does nothing is worse than no button: the Team tab has
    // no editable field of its own, and saying so is the whole message.
    actions = el("span", { class: "config-notice" }, "team \u5b9a\u4e49\u6682\u4e0d\u652f\u6301\u5728\u9875\u9762\u4e0a\u7f16\u8f91");
  } else if (configState.tab === "cron") {
    actions = null;
  } else {
    actions = el("button", { type: "button", class: "config-action", "data-config-action": "edit" }, "\u7f16\u8f91");
  }

  var bar = el("div", { class: "config-bar" },
    el("span", { class: "config-notice" }, configState.notice || ""),
    el("span", { class: "config-actions" }, actions));

  bar.addEventListener("click", function (event) {
    var action = event.target.getAttribute ? event.target.getAttribute("data-config-action") : "";
    if (!action) { return; }
    if (action === "save") { saveConfig(container); return; }
    configState.editing = action === "edit";
    configState.envDrafts = [];
    configState.drafts = {};
    configState.notice = "";
    paintConfig(container);
  });
  return bar;
}

export function showConfigNotice(text) {
  configState.notice = text || "";
  var notice = document.querySelector(".config-notice");
  if (notice) { notice.textContent = configState.notice; }
}

/* The REPL block and the bash phrases the gate refuses. Both halves live in
 * the tools section, so both are edited here. */
export function configToolsCard(tools) {
  var repl = tools.repl || {};
  var phrases = tools.restricted_bash_phrases || [];
  var body = el("div", null);

  body.appendChild(el("div", { class: "config-sub" }, "REPL"));
  if (configState.editing) {
    var replValues = {};
    CONFIG_FIELD_ORDER.repl.forEach(function (key) {
      replValues[key] = repl[key] === undefined ? "" : repl[key];
    });
    body.appendChild(configEditRows("repl", replValues, null, "tools.repl"));
  } else {
    body.appendChild(configValueRows("repl", repl, null));
  }

  body.appendChild(el("div", { class: "config-sub" }, "\u7981\u6b62\u547d\u4ee4\u7247\u6bb5"));
  if (configState.editing) {
    body.appendChild(el("input", {
      class: "config-input config-input-wide",
      type: "text",
      value: phrases.join(", "),
      "data-before": phrases.join(", "),
      "data-path": "tools.restricted_bash_phrases",
      placeholder: "\u9017\u53f7\u5206\u9694\uff0c\u7559\u7a7a\u8868\u793a\u4e0d\u9650\u5236"
    }));
  } else {
    body.appendChild(phrases.length
      ? el("div", { class: "config-phrases" }, phrases.join("\u3001"))
      : el("div", { class: "muted" }, "\u672a\u8bbe\u7f6e"));
  }
  return body;
}

/* Web tools carry an API key and an endpoint, and either can hold a token:
 * this page reports the provider and whether a key is set, nothing else. */
export function describeWebEndpoint(endpoint) {
  var parts = [];
  if (endpoint.provider) { parts.push(endpoint.provider); }
  if (endpoint.max_results) { parts.push(endpoint.max_results + " \u6761"); }
  if (endpoint.format) { parts.push(endpoint.format); }
  if (endpoint.location) { parts.push(endpoint.location); }
  if (endpoint.language) { parts.push(endpoint.language); }
  if (endpoint.timeout_ms) { parts.push(endpoint.timeout_ms + "ms"); }
  if (endpoint.url_set) { parts.push("\u81ea\u5b9a\u4e49 endpoint"); }
  return parts.join(" \u00b7 ");
}

export function configWebCard(web) {
  var rows = [
    ["\u63d0\u4f9b\u65b9", web.provider || "duckduckgo"],
    ["API Key", web.api_key_set ? "\u5df2\u914d\u7f6e" : "\u672a\u914d\u7f6e"]
  ];
  var search = describeWebEndpoint(web.search || {});
  var fetch = describeWebEndpoint(web.fetch || {});
  if (search) { rows.push(["search", search]); }
  if (fetch) { rows.push(["fetch", fetch]); }
  return configRows(rows);
}

export function configMCPCard(servers) {
  var body = el("div", { class: "config-teams" });
  servers.forEach(function (server) {
    var meta = [];
    if (server.transport) { meta.push(server.transport); }
    if (server.command) { meta.push(server.command); }
    if (server.args_count) { meta.push(server.args_count + " \u4e2a\u53c2\u6570"); }
    if (server.url_set) { meta.push("url \u5df2\u914d\u7f6e"); }
    if ((server.header_keys || []).length) { meta.push("header: " + server.header_keys.join("\u3001")); }
    if ((server.env_keys || []).length) { meta.push("env: " + server.env_keys.join("\u3001")); }
    body.appendChild(el("div", { class: "config-team" },
      el("span", { class: "config-team-name" }, server.name || "(\u672a\u547d\u540d)"),
      el("span", { class: "config-team-meta" }, meta.join(" \u00b7 "))));
  });
  return body;
}

/* The files that define this workspace. Folded by default: they answer "what
 * is in here", not "what is in force" — the cards above do that. */
export function configAssetsCard(assets) {
  var groups = [
    ["flows", "Flow"], ["teams", "Team"], ["agents", "Agent"],
    ["skills", "Skill"], ["rules", "\u89c4\u5219"], ["knowledge", "\u77e5\u8bc6"]
  ];
  var body = el("div", { class: "config-assets" });
  var total = 0;
  groups.forEach(function (pair) {
    var names = assets[pair[0]] || [];
    total += names.length;
    if (!names.length) { return; }
    body.appendChild(el("div", { class: "config-asset" },
      el("span", { class: "config-asset-kind" }, pair[1] + "\uff08" + names.length + "\uff09"),
      el("span", { class: "config-asset-names" }, names.join("\u3001"))));
  });
  if (!total) { body.appendChild(el("div", { class: "muted" }, "\u6ca1\u6709\u5b9a\u4e49\u6587\u4ef6\u3002")); }
  return el("details", { class: "config-fold" },
    el("summary", null, "\u5df2\u52a0\u8f7d\u7684\u5b9a\u4e49\uff08" + total + " \u4e2a\u6587\u4ef6\uff09"),
    body);
}

/* Environment values never come back from the server, so editing is
 * write-only: a name and a new value go into a draft list, and nothing here
 * can show what the current value is. */
export function configEnvCard(config) {
  var keys = config.env_keys || [];
  var wrap = el("div", null,
    configRows([["\u540d\u79f0", keys.length ? keys.join("\u3001") : "\uff08\u65e0\uff09"]]));
  if (!configState.editing) { return wrap; }

  var drafts = el("div", { class: "config-drafts" });
  function paintDrafts() {
    clear(drafts);
    configState.envDrafts.forEach(function (item) {
      drafts.appendChild(el("span", { class: "config-draft" }, item.name));
    });
  }
  paintDrafts();

  var nameInput = el("input", { class: "config-input", type: "text", placeholder: "\u53d8\u91cf\u540d" });
  var valueInput = el("input", { class: "config-input", type: "password", placeholder: "\u65b0\u503c\uff08\u5df2\u6709\u503c\u4e0d\u56de\u663e\uff09" });
  var add = el("button", { type: "button", class: "config-action" }, "\u52a0\u5165");
  add.addEventListener("click", function () {
    var name = nameInput.value.trim();
    if (!name) { nameInput.focus(); return; }
    configState.envDrafts.push({ name: name, value: valueInput.value });
    nameInput.value = "";
    valueInput.value = "";
    paintDrafts();
  });

  wrap.appendChild(el("div", { class: "config-env-editor" }, nameInput, valueInput, add));
  wrap.appendChild(drafts);
  return wrap;
}

export function saveConfig(container) {
  var update = {};
  var invalid = null;
  var agentUpdates = [];

  /* The default model is not a settings path: it travels to its own endpoint,
     so the "nothing changed" gate below has to know about it too. It used to
     look only at `update` and the agent edits, and choosing a model then
     pressing save answered "没有改动" without sending anything. */
  var defaultControl = container.querySelector("[data-default-model]");
  var effortControl = container.querySelector("[data-default-effort]");
  var modelChanged = Boolean(defaultControl) &&
    defaultControl.value !== defaultControl.getAttribute("data-before");
  // The thinking level is the other half of the same choice: picking one
  // without touching the model is a change of its own.
  var effortChanged = Boolean(effortControl) &&
    effortControl.value !== (effortControl.getAttribute("data-before") || "");
  var defaultModel = null;
  var defaultEffort = null;
  if (modelChanged || effortChanged) {
    defaultModel = defaultControl ? defaultControl.value : null;
    defaultEffort = effortControl && effortControl.value ? effortControl.value : null;
  }

  // Agent model switches are definition edits, not settings: they travel to a
  // different endpoint and land in AGENT.md rather than settings.json.
  Array.prototype.forEach.call(container.querySelectorAll("[data-agent-model]"), function (control) {
    var name = control.getAttribute("data-agent-model");
    var effort = container.querySelector('[data-agent-effort="' + name + '"]');
    // Either half of the pair is a change on its own: picking a thinking level
    // without touching the model is the whole point of the second control.
    var modelChanged = control.value !== (control.getAttribute("data-before") || "");
    var effortChanged = effort && effort.value !== (effort.getAttribute("data-before") || "");
    if (!modelChanged && !effortChanged) { return; }
    var update = { agent: name, model: control.value };
    // "跟随文件" sends nothing: a model switch must not also rewrite how hard
    // the agent thinks.
    if (effort && effort.value) { update.reasoning = effort.value; }
    agentUpdates.push(update);
  });

  // Opt-in tool models are settings fields with a nested path, so they use the
  // same assignment as every other settings control. Choosing 自动 deletes the
  // key rather than writing an empty string: the file should not grow a field
  // that only says "unset".
  Array.prototype.forEach.call(container.querySelectorAll("[data-tool-model]"), function (control) {
    var before = control.getAttribute("data-before") || "";
    if (control.value === before) { return; }
    assignConfigPath(update, "tools." + control.getAttribute("data-tool-model") + ".model",
      control.value === "" ? null : control.value);
  });

  Array.prototype.forEach.call(container.querySelectorAll("[data-path]"), function (control) {
    var path = control.getAttribute("data-path");
    var before = control.getAttribute("data-before");
    var value;

    if (control.classList.contains("config-toggle")) {
      value = control.checked;
      if ((before === "1") === value) { return; }
    } else if (control.tagName === "SELECT") {
      value = control.value;
      if (value === before) { return; }
    } else {
      var raw = control.value.trim();
      if (path === "tools.restricted_bash_phrases") {
        if (raw === (before || "")) { return; }
        value = raw ? raw.split(",").map(function (item) { return item.trim(); }).filter(Boolean) : [];
      } else if (control.type === "number") {
        if (!raw) { return; }
        value = Number(raw);
        if (!isFinite(value) || value <= 0) { invalid = control; return; }
      } else {
        value = raw;
      }
      // Compare as text: a number field yields a number here while the
      // original is the string it was rendered from.
      if (String(value) === before) { return; }
    }
    assignConfigPath(update, path, value);
  });
  if (invalid) {
    showConfigNotice("\u8bf7\u586b\u5199\u6b63\u6574\u6570");
    invalid.focus();
    return;
  }

  if (configState.envDrafts.length) {
    if (!update.env) { update.env = {}; }
    configState.envDrafts.forEach(function (item) { update.env[item.name] = item.value; });
  }

  if (!Object.keys(update).length && !agentUpdates.length && !defaultModel) {
    showConfigNotice("\u6ca1\u6709\u6539\u52a8");
    return;
  }

  showConfigNotice("\u4fdd\u5b58\u4e2d\u2026");
  var writtenFiles = [];
  var restartNeeded = false;
  submitAgentModels(agentUpdates)
    .then(function (files) {
      writtenFiles = files || [];
      if (!defaultModel) { return null; }
      return apiFetch("/api/models/default", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(defaultEffort
          ? { model: defaultModel, reasoning: defaultEffort }
          : { model: defaultModel })
      }).then(function (response) {
        if (!response.ok) {
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        }
        restartNeeded = true;
        writtenFiles.push(".agents/models.json");
        return null;
      });
    })
    .then(function () {
      if (!Object.keys(update).length) { return null; }
      return apiFetch("/api/config", {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(update)
      }).then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      });
    })
    .then(function (config) {
      configState.editing = false;
      configState.envDrafts = [];
      configState.drafts = {};
      configState.notice = writtenFiles.length
        ? "\u5df2\u66f4\u65b0 " + writtenFiles.join("\u3001") + (restartNeeded ? "\uff0c\u91cd\u542f\u540e\u751f\u6548" : "")
        : (config && config.restart_required
          ? "\u5df2\u4fdd\u5b58\uff0c\u91cd\u542f\u540e\u751f\u6548"
          : "\u5df2\u4fdd\u5b58");
      if (!agentUpdates.length) {
        configState.data = config || configState.data;
        paintConfig(container);
        return null;
      }
      // The definition files changed, so the snapshot on screen is stale:
      // re-read it instead of patching the agent list by hand.
      return refreshConfig().then(function () { paintConfig(container); });
    })
    .catch(function (error) {
      if (error && error.unauthorized) { return; }
      showConfigNotice("\u4fdd\u5b58\u5931\u8d25\uff1a" + error.message);
    });
}

/* submitAgentModels writes one definition file per changed agent.
 *
 * Sequential on purpose: each call stages and validates the whole config
 * tree, and two concurrent applies would race on the compare-and-swap check
 * that protects a human editing the same file. */
export function submitAgentModels(updates) {
  var written = [];
  return updates.reduce(function (chain, item) {
    return chain.then(function () {
      var target = { model: item.model };
      if (item.reasoning !== undefined) { target.reasoning = item.reasoning; }
      return apiFetch("/api/agents/" + encodeURIComponent(item.agent) + "/model", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(target)
      }).then(function (response) {
        if (!response.ok) {
          return response.text().then(function (text) {
            throw new Error(item.agent + "\uff1a" + ((text || "").trim() || ("HTTP " + response.status)));
          });
        }
        return response.json();
      }).then(function (result) {
        ((result && result.files) || []).forEach(function (file) {
          var short = shortRepoPath(file);
          if (written.indexOf(short) === -1) { written.push(short); }
        });
      });
    });
  }, Promise.resolve()).then(function () { return written; });
}

/* shortRepoPath trims the workspace root off an absolute path: the page has no
 * business printing where the config tree lives. */
export function shortRepoPath(file) {
  var parts = String(file || "").split("/");
  var index = parts.lastIndexOf(".agents");
  if (index !== -1) { return parts.slice(index).join("/"); }
  return parts.slice(-2).join("/");
}

/* Theme: three choices, one of which is "no choice".
 *
 * The preference is per browser, not per workspace: it lives in localStorage
 * and never in settings.json, because it describes this screen rather than the
 * deployment. index.html resolves it before the first paint; this keeps it
 * resolved while the page is open. */
export var THEME_KEY = "heron.theme";
export var THEME_CHOICES = [
  { key: "system", label: "\u8ddf\u968f\u7cfb\u7edf" },
  { key: "light", label: "\u6d45\u8272" },
  { key: "dark", label: "\u6df1\u8272" }
];

export function themePreference() {
  try {
    var stored = localStorage.getItem(THEME_KEY);
    if (stored === "light" || stored === "dark" || stored === "system") { return stored; }
  } catch (error) { /* storage disabled: follow the system for this session */ }
  return "system";
}

export function prefersDark() {
  return Boolean(window.matchMedia) && window.matchMedia("(prefers-color-scheme: dark)").matches;
}

export function applyTheme(preference) {
  var dark = preference === "dark" || (preference === "system" && prefersDark());
  document.documentElement.setAttribute("data-theme", dark ? "dark" : "light");
}

export function setTheme(preference) {
  try { localStorage.setItem(THEME_KEY, preference); } catch (error) { /* storage disabled */ }
  applyTheme(preference);
}

// "Follow the system" has to keep following it after the page is open.
export function watchSystemTheme() {
  if (!window.matchMedia) { return; }
  var query = window.matchMedia("(prefers-color-scheme: dark)");
  var onChange = function () { if (themePreference() === "system") { applyTheme("system"); } };
  if (query.addEventListener) { query.addEventListener("change", onChange); }
  else if (query.addListener) { query.addListener(onChange); }
}

/* Type size: the same "no choice" pattern as the theme, for the same reason —
 * it describes this screen, not the workspace. --fs-scale is the factor the
 * CSS type scale multiplies, so one variable moves every step together and no
 * rule has to be overridden for the larger settings. */
export var SCALE_KEY = "heron.scale";
export var SCALE_CHOICES = [
  { key: "1", label: "\u6807\u51c6" },
  { key: "1.08", label: "\u5927" },
  { key: "1.16", label: "\u66f4\u5927" }
];

export function scalePreference() {
  try {
    var stored = localStorage.getItem(SCALE_KEY);
    var known = SCALE_CHOICES.some(function (choice) { return choice.key === stored; });
    if (known) { return stored; }
  } catch (error) { /* storage disabled: the default size for this session */ }
  return "1";
}

export function applyScale(scale) {
  document.documentElement.style.setProperty("--fs-scale", scale);
}

export function setScale(scale) {
  try { localStorage.setItem(SCALE_KEY, scale); } catch (error) { /* storage disabled */ }
  applyScale(scale);
}

/* Every per-browser choice on this page is one of a few named options: they
 * differ in what they store, not in how they are picked. */
export function segmentedControl(choices, current, onPick) {
  var group = el("div", { class: "seg-choice", role: "group" });
  choices.forEach(function (choice) {
    var button = el("button", {
      type: "button",
      "aria-pressed": choice.key === current ? "true" : "false"
    }, choice.label);
    button.addEventListener("click", function () {
      onPick(choice.key);
      Array.prototype.forEach.call(group.querySelectorAll("button"), function (node) {
        node.setAttribute("aria-pressed", node === button ? "true" : "false");
      });
    });
    group.appendChild(button);
  });
  return group;
}

export function appearanceCard() {
  var themeGroup = segmentedControl(THEME_CHOICES, themePreference(), setTheme);
  themeGroup.setAttribute("aria-label", "\u4e3b\u9898");
  var scaleGroup = segmentedControl(SCALE_CHOICES, scalePreference(), setScale);
  scaleGroup.setAttribute("aria-label", "\u5b57\u53f7");
  return configCard("\u5916\u89c2", configRows([
    [
      "\u4e3b\u9898",
      themeGroup,
      "\u4ec5\u4fdd\u5b58\u5728\u8fd9\u4e2a\u6d4f\u89c8\u5668\uff1b\u4e0d\u5199\u5165 settings.json"
    ],
    [
      "\u5b57\u53f7",
      scaleGroup,
      "\u6574\u9875\u5b57\u53f7\u540c\u6b65\u653e\u5927\uff1b\u540c\u6837\u4ec5\u4fdd\u5b58\u5728\u8fd9\u4e2a\u6d4f\u89c8\u5668"
    ]
  ]));
}

export var CONFIG_TABS = [
  { key: "global", label: "\u5168\u5c40" },
  { key: "team", label: "Team" },
  { key: "agent", label: "Agent" },
  { key: "cron", label: "\u5b9a\u65f6" }
];

/* The page is split by where the configuration lives, not by what it looks
 * like: settings.json governs the whole workspace, teams/*.yml is one layer,
 * agents/AGENT.md is another. Stacking all three in one scroll made the reader
 * hunt for the level they came for. */
export function paintConfig(container) {
  clear(container);
  stopCronTabPolling();
  var config = configState.data || {};
  container.appendChild(configToolbar(container));
  container.appendChild(configTabBar(container, config));

  var panel = el("div", { class: "config-panel" });
  container.appendChild(panel);
  if (configState.tab === "team") { paintTeamTab(panel, config); return; }
  if (configState.tab === "agent") { paintAgentTab(panel, config); return; }
  if (configState.tab === "cron") { paintCronTab(panel); return; }
  paintGlobalTab(panel, config);
}

export function configTabBar(container, config) {
  var bar = el("div", { class: "config-tabs" });
  CONFIG_TABS.forEach(function (tab) {
    var count = tab.key === "team" ? (config.teams || []).length
      : tab.key === "agent" ? (config.agents || []).length : 0;
    var button = el("button", {
      type: "button",
      class: "config-tab" + (configState.tab === tab.key ? " active" : "")
    }, tab.label + (count ? "\uff08" + count + "\uff09" : ""));
    button.addEventListener("click", function () {
      if (configState.tab === tab.key) { return; }
      rememberDrafts(container);
      confirmTabSwitch().then(function (ok) {
        if (!ok) { return; }
        configState.tab = tab.key;
        paintConfig(container);
      });
    });
    bar.appendChild(button);
  });
  return bar;
}

/* A source build reports dev/unknown; printing that makes the page look like an
 * unconfigured install, so only a named build earns a row. */
export function buildLabel(version, commit) {
  var parts = [];
  [version, commit].forEach(function (value) {
    var text = String(value || "").trim();
    if (!text) { return; }
    var lowered = text.toLowerCase();
    if (lowered === "unknown" || lowered === "dev") { return; }
    parts.push(text);
  });
  return parts.join(" \u00b7 ");
}

/* The workspace root is a process path; the page needs the directory a reader
 * recognises, with the absolute path kept in the tooltip. */
export function workdirLabel(path) {
  var full = String(path || "").trim();
  if (!full) { return ""; }
  var parts = full.split("/").filter(Boolean);
  var name = parts.length ? parts[parts.length - 1] : full;
  return el("span", { class: "config-path", title: full }, name);
}

/* The model card answers two questions at once: what the pool holds, and which
 * agent runs what. The second one is why people open this page, and the default
 * model alone does not answer it — most agents name their own. */
/* defaultModelSelect is the workspace default: the fallback for agents that
 * declare no model. It is writable, and the row says what changing it does — a
 * deployment whose agents all name their own model sees no effect from it. */
/* A native <select> sizes its popup to the option count. With fifty models
 * that is taller than the window: it covers the form it belongs to, and there
 * is no way to narrow the list. This is the same control with a bounded,
 * searchable popup, and it keeps the value in a hidden input carrying the same
 * attributes — the save path reads it exactly as it read the select. */
export function modelCombo(attrs, current, available, groups, onPick) {
  var wrapper = el("div", { class: "combo" });
  var hidden = el("input", { type: "hidden" });
  Object.keys(attrs).forEach(function (key) { hidden.setAttribute(key, attrs[key]); });
  hidden.value = current || "";

  var trigger = el("button", { type: "button", class: "config-input combo-trigger",
    "aria-haspopup": "listbox", "aria-expanded": "false" });
  function paintTrigger() {
    clear(trigger);
    trigger.appendChild(el("span", { class: "combo-value" }, hidden.value || "\uff08\u672a\u8bbe\u7f6e\uff09"));
    trigger.appendChild(icon("back", true));
  }
  paintTrigger();
  wrapper.appendChild(hidden);
  wrapper.appendChild(trigger);

  var entries = [];
  (groups && groups.length ? groups : [{ label: "", names: available }]).forEach(function (group) {
    (group.names || []).forEach(function (name) {
      entries.push({ name: name, group: group.label || "" });
    });
  });

  var popup = null;
  var list = null;
  var search = null;
  var active = -1;

  function visibleEntries() {
    var needle = (search && search.value || "").trim().toLowerCase();
    if (!needle) { return entries; }
    return entries.filter(function (entry) {
      return entry.name.toLowerCase().indexOf(needle) !== -1;
    });
  }

  function paintList() {
    clear(list);
    var items = visibleEntries();
    var shownGroup = null;
    if (!items.length) {
      list.appendChild(el("div", { class: "combo-empty" }, "\u6ca1\u6709\u5339\u914d\u7684\u6a21\u578b"));
      return;
    }
    items.forEach(function (entry, index) {
      if (entry.group && entry.group !== shownGroup) {
        shownGroup = entry.group;
        list.appendChild(el("div", { class: "combo-group" }, entry.group));
      }
      var option = el("button", { type: "button", class: "combo-opt", role: "option",
        "aria-selected": entry.name === hidden.value ? "true" : "false" });
      option.appendChild(el("span", { class: "tick" }, entry.name === hidden.value ? "\u2713" : ""));
      option.appendChild(el("span", { class: "combo-name" }, entry.name));
      if (entry.name === hidden.value) { option.classList.add("is-selected"); }
      if (index === active) { option.classList.add("is-active"); }
      option.addEventListener("click", function () { pick(entry.name); });
      list.appendChild(option);
    });
  }

  function closePopup() {
    if (!popup) { return; }
    popup.remove();
    popup = null;
    list = null;
    search = null;
    active = -1;
    trigger.setAttribute("aria-expanded", "false");
    document.removeEventListener("mousedown", onOutside, true);
    document.removeEventListener("keydown", onKey, true);
  }

  function onOutside(event) {
    if (!wrapper.contains(event.target)) { closePopup(); }
  }

  function onKey(event) {
    if (!popup) { return; }
    var items = visibleEntries();
    if (event.key === "Escape") { event.preventDefault(); closePopup(); trigger.focus(); return; }
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      if (!items.length) { return; }
      active = (active + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length;
      paintList();
      var node = list.querySelectorAll(".combo-opt")[Math.max(0, active)];
      if (node) { node.scrollIntoView({ block: "nearest" }); }
      return;
    }
    if (event.key === "Enter" && (event.target === search || event.target === trigger)) {
      event.preventDefault();
      if (items.length) { pick(items[Math.max(0, active)].name); }
    }
  }

  function pick(name) {
    hidden.value = name;
    paintTrigger();
    closePopup();
    trigger.focus();
    if (onPick) { onPick(name); }
  }

  function openPopup() {
    if (popup) { closePopup(); return; }
    popup = el("div", { class: "combo-pop", role: "listbox" });
    // Flip above the trigger when the window below cannot hold the popup; the
    // cap keeps it inside the viewport either way.
    var rect = trigger.getBoundingClientRect();
    var below = window.innerHeight - rect.bottom;
    wrapper.classList.toggle("up", below < 280 && rect.top > 280);
    if (entries.length > 12) {
      search = el("input", { class: "combo-search", type: "search",
        placeholder: "\u7b5b\u9009\u6a21\u578b\uff08" + entries.length + " \u4e2a\uff09" });
      search.addEventListener("input", function () { active = -1; paintList(); });
      popup.appendChild(search);
    }
    list = el("div", { class: "combo-list" });
    popup.appendChild(list);
    wrapper.appendChild(popup);
    trigger.setAttribute("aria-expanded", "true");
    active = entries.findIndex(function (entry) { return entry.name === hidden.value; });
    paintList();
    if (search) { search.focus(); }
    var chosen = list.querySelector(".is-active") || list.querySelector(".is-selected");
    if (chosen) { chosen.scrollIntoView({ block: "nearest" }); }
    document.addEventListener("mousedown", onOutside, true);
    document.addEventListener("keydown", onKey, true);
  }

  trigger.addEventListener("click", function (event) {
    event.preventDefault();
    openPopup();
  });
  return wrapper;
}

export function defaultModelSelect(config) {
  var model = config.model || {};
  var current = model.default || "";
  var available = (model.available || []).slice();
  if (current && available.indexOf(current) === -1) { available.push(current); }
  available.sort();

  var effort = effortOf(model);
  var cell = el("div", { class: "model-cell" });
  var field = effortField(
    { "data-default-effort": "1", "data-before": effort }, effort, "effort:default",
    reasoningProfileOf(config, current));
  cell.appendChild(modelCombo(
    { "data-default-model": "1", "data-before": current }, current, available, null,
    function (name) {
      // The next model may not accept what the previous one did: keep the level
      // when it still applies, otherwise fall back to the model's declared default.
      var next = effortField(
        { "data-default-effort": "1", "data-before": effort }, effort, "effort:default",
        reasoningProfileOf(config, name));
      cell.replaceChild(next, field);
      field = next;
    }));
  cell.appendChild(field);
  return cell;
}

export function modelCard(config) {
  var model = config.model || {};
  var body = el("div", null, configRows([[
    "默认模型",
    configState.editing ? defaultModelSelect(config) : (model.default || ""),
    "没有单独声明模型的 agent 使用它；改后需要重启才生效"
  ]]));

  var available = model.available || [];
  var profiles = model.profiles || [];
  if (available.length) {
    // Names alone answer "which models exist"; the registry answers "what does
    // this one do", which is the next question and the reason models.json has
    // settings at all.
    var listContent = profiles.length
      ? el("div", null, profiles.map(modelProfileRow))
      : el("div", { class: "config-model-list" }, available.join("\u3001"));
    body.appendChild(el("details", { class: "config-fold" },
      el("summary", null, "\u5df2\u6ce8\u518c\u6a21\u578b\uff08" + available.length + " \u4e2a\uff09"),
      listContent));
  }

  var discovery = discoverySection(config);
  if (discovery) { body.appendChild(discovery); }

  return configCard("\u6a21\u578b", body);
}

/* How each filter reason reads to a person. The counts come from the report the
 * provider ran, so the page never has to guess why an entry is missing. */
export var DROP_LABELS = {
  include: "\u4e0d\u5728 include",
  exclude: "\u547d\u4e2d exclude",
  tool_call: "\u4e0d\u652f\u6301\u5de5\u5177",
  min_input_tokens: "\u4e0a\u4e0b\u6587\u8fc7\u5c0f",
  no_context: "\u672a\u58f0\u660e\u4e0a\u4e0b\u6587",
  no_id: "\u7f3a id",
  max_models: "\u8d85\u8fc7\u4e0a\u9650",
  unsupported_type: "\u975e\u5bf9\u8bdd\u6a21\u578b",
  unsupported_api: "\u63a5\u53e3\u65cf\u4e0d\u652f\u6301"
};

/* What each catalog type means in one word: the difference between a chat model
 * and an embedding model is the first thing a reader needs from this list. */
export var TYPE_LABELS = {
  chat: "\u5bf9\u8bdd",
  embedding: "\u5411\u91cf",
  image: "\u56fe\u7247",
  video: "\u89c6\u9891",
  decision: "\u51b3\u7b56",
  realtime: "\u5b9e\u65f6\u8bed\u97f3",
  transcription: "\u8bed\u97f3\u8f6c\u5199"
};

/* The wire protocol each family needs, in the same words the engine uses. */
export var FAMILY_LABELS = {
  "chat-completions": "chat-completions",
  "messages": "messages\uff08Anthropic\uff09",
  responses: "responses",
  "generate-content": "generateContent\uff08\u4e0d\u652f\u6301\uff09",
  interactions: "interactions\uff08\u4e0d\u652f\u6301\uff09",
  embeddings: "embeddings",
  images: "images",
  systemone: "systemone"
};

/* The catalog is what the provider returned, before this deployment's filters.
 *
 * The registry cannot explain a model that the provider lists and this
 * deployment does not run, and switching discovery on raises exactly that
 * question. Both halves belong on the same card so the difference is visible
 * rather than something to reconstruct from a log.
 */
export function discoverySection(config) {
  var snapshots = (config.model && config.model.discovery) || [];
  if (!snapshots.length) { return null; }

  var body = el("div", null);
  snapshots.forEach(function (snapshot) {
    body.appendChild(discoveryProvider(snapshot));
  });
  return el("div", null,
    el("div", { class: "config-sub" }, "\u76ee\u5f55\u53d1\u73b0"),
    el("div", { class: "muted config-hint" },
      "\u53ea\u6709\u5bf9\u8bdd\u7c7b\u6a21\u578b\u3001\u4e14\u534f\u8bae\u4e3a chat-completions\u3001messages \u6216 responses \u65f6\u624d\u4f1a\u6ce8\u518c"),
    body);
}

export function discoveryProvider(snapshot) {
  var reasons = Object.keys(snapshot.dropped || {})
    .filter(function (key) { return snapshot.dropped[key]; })
    .map(function (key) { return (DROP_LABELS[key] || key) + " -" + snapshot.dropped[key]; })
    .join("\u3001");
  var headline = [
    SOURCE_LABELS[snapshot.source] || snapshot.source || "",
    (snapshot.fetched || 0) + " \u6761",
    "\u4fdd\u7559 " + (snapshot.kept || 0),
    (snapshot.elapsed_ms || 0) + "ms",
    reasons
  ].filter(Boolean).join(" \u00b7 ");

  var details = el("details", { class: "config-fold" },
    el("summary", null, (snapshot.provider || "") + " \u2014 " + headline));
  if (snapshot.error) {
    details.appendChild(el("div", { class: "config-error" }, snapshot.error));
  }
  var catalog = snapshot.catalog || [];
  if (!catalog.length) {
    details.appendChild(el("div", { class: "muted config-hint" }, "\u76ee\u5f55\u4e3a\u7a7a"));
    return details;
  }
  // Usable entries first, the rest behind one fold: a catalog where 40 of 116
  // entries can never be registered should not make the reader scroll past them
  // to find the 76 that can. The count stays visible either way, so the list is
  // still the whole truth rather than a filtered one.
  var usable = catalog.filter(catalogUsable);
  var skipped = catalog.filter(function (entry) { return !catalogUsable(entry); });

  var list = el("div", { class: "config-catalog" });
  usable.forEach(function (entry) { list.appendChild(catalogRow(entry)); });
  details.appendChild(list);

  if (skipped.length) {
    var fold = el("details", { class: "config-fold config-catalog-skipped" },
      el("summary", null, "\u4e0d\u53ef\u7528\u7684 " + skipped.length + " \u6761"));
    skipped.forEach(function (entry) { fold.appendChild(catalogRow(entry)); });
    details.appendChild(fold);
  }
  return details;
}

export var SUPPORTED_FAMILIES = { "chat-completions": true, messages: true, responses: true, "": true };

export var SOURCE_LABELS = {
  network: "\u5b9e\u65f6\u8bf7\u6c42",
  cache: "\u7f13\u5b58\u547d\u4e2d",
  "cache-stale": "\u8fc7\u671f\u7f13\u5b58",
  disabled: "\u5df2\u5173\u95ed",
  error: "\u8bf7\u6c42\u5931\u8d25"
};

/* What the provider charges, in USD per million tokens.
 *
 * Three states matter and two of them look alike from the outside: a price, a
 * tiered price that only applies past a context size, and no published price
 * at all. The last one is NOT free — printing $0 there would be a claim the
 * catalog never made. */
export function formatCatalogCost(cost) {
  var text = cost && cost.text;
  if (!text) { return ""; }
  var input = text.input || null;
  var output = text.output || null;
  if (!input && !output) { return ""; }

  var parts = [];
  var priceLabel = function (unit, label) {
    if (!unit) { return ""; }
    var text = "$" + formatPrice(unit.price);
    if (unit.cache_read) { text += "\uff08\u7f13\u5b58 $" + formatPrice(unit.cache_read) + "\uff09"; }
    return label + " " + text;
  };
  var inputLabel = priceLabel(input, "\u5165");
  var outputLabel = priceLabel(output, "\u51fa");
  parts.push([inputLabel, outputLabel].filter(Boolean).join(" / "));

  // A tier is a different price for the same model, so it gets its own clause
  // rather than replacing the base one.
  var tiers = []
    .concat((input && input.overrides) || [])
    .concat((output && output.overrides) || []);
  if (tiers.length) {
    var threshold = tiers[0].when_context_gt || 0;
    parts.push("\u8d85 " + formatTokenCount(threshold) + " \u540e\u52a0\u4ef7");
  }
  return "\u4ef7\u683c " + parts.join(" \u00b7 ") + " /1M";
}

/* Two decimals covers the published prices (0.15, 4.4, 0.003), and trailing
 * zeros are dropped so a whole number does not read as precision. */
export function formatPrice(value) {
  if (typeof value !== "number") { return "?"; }
  var text = value.toFixed(3).replace(/0+$/, "").replace(/\.$/, "");
  return text === "" ? "0" : text;
}

/* A catalog row shows the two attributes that decide most drops, so a reader
 * can see why an entry was not registered without reading the filter config. */
/* catalogRow states three things per entry: what kind of model it is, which
 * protocol would call it, and whether this engine can call that protocol at all.
 * A list of ids alone cannot explain why one of them is selectable. */
export function catalogUsable(entry) {
  return (!entry.type || entry.type === "chat") && Boolean(SUPPORTED_FAMILIES[entry.api_family]);
}

export function catalogRow(entry) {
  var usable = catalogUsable(entry);
  var meta = [
    TYPE_LABELS[entry.type] || entry.type || "\u672a\u6807\u6ce8",
    entry.api_family ? (FAMILY_LABELS[entry.api_family] || entry.api_family) : "",
    entry.context_tokens ? "\u4e0a\u4e0b\u6587 " + formatTokenCount(entry.context_tokens) : "",
    entry.output_tokens ? "\u8f93\u51fa " + formatTokenCount(entry.output_tokens) : "",
    entry.tool_call === false ? "\u4e0d\u652f\u6301\u5de5\u5177" : "",
    formatCatalogCost(entry.cost)
  ].filter(Boolean).join(" \u00b7 ");

  var row = el("div", { class: "config-catalog-row" },
    el("code", null, entry.id || ""),
    el("span", { class: "config-model-meta" }, meta));
  if (usable) {
    row.appendChild(el("span", { class: "config-badge" }, "\u53ef\u7528"));
    return row;
  }
  row.classList.add("config-catalog-row-skip");
  row.appendChild(el("span", { class: "config-badge config-badge-muted" },
    entry.type && entry.type !== "chat" ? "\u975e\u5bf9\u8bdd\u6a21\u578b" : "\u534f\u8bae\u4e0d\u652f\u6301"));
  return row;
}

/* modelProfileRow is one line of the registry: identity plus the three numbers
 * that decide whether a model is usable for a task. Everything else — endpoint,
 * temperature, fallbacks — is in the tooltip, because a table wide enough to
 * hold them all would scroll sideways on a laptop. */
export function modelProfileRow(profile) {
  var meta = [
    profile.protocol || "",
    profile.maxInputTokens ? "\u4e0a\u4e0b\u6587 " + formatTokenCount(profile.maxInputTokens) : "",
    profile.maxOutputTokens ? "\u8f93\u51fa " + formatTokenCount(profile.maxOutputTokens) : "",
    profile.api_key_set ? "\u51ed\u636e\u5df2\u914d\u7f6e" : "\u51ed\u636e\u672a\u914d\u7f6e"
  ].filter(Boolean).join(" \u00b7 ");
  var row = el("div", { class: "config-model-item", title: modelProfileTooltip(profile) },
    el("code", null, profile.name || ""),
    el("span", { class: "config-model-meta" }, meta));
  if (profile.origin === "discovery") {
    row.appendChild(el("span", { class: "config-badge" }, "目录发现"));
  } else if (profile.origin === "static+discovery") {
    row.appendChild(el("span", { class: "config-badge" }, "静态+发现"));
  }
  return row;
}

export function modelProfileTooltip(profile) {
  var temperature = profile.temperature;
  return [
    "\u7aef\u70b9 " + (profile.base_url || "\u672a\u58f0\u660e"),
    "\u534f\u8bae " + (profile.protocol || "openai_chat\uff08\u9ed8\u8ba4\uff09"),
    "\u4e0a\u4e0b\u6587\u9884\u7b97 " + (profile.maxInputTokens || "\u672a\u58f0\u660e"),
    "\u8f93\u51fa\u4e0a\u9650 " + (profile.maxOutputTokens || "\u672a\u58f0\u660e"),
    "\u6e29\u5ea6 " + (temperature === undefined || temperature === null ? "\u672a\u58f0\u660e" : temperature),
    (profile.stream ? "\u6d41\u5f0f\u8bf7\u6c42" : ""),
    (profile.fallback && profile.fallback.length ? "\u5907\u7528 " + profile.fallback.join("\u3001") : ""),
    (profile.cooldown_seconds ? "\u5931\u8d25\u51b7\u5374 " + profile.cooldown_seconds + "s" : "")
  ].filter(Boolean).join("\n");
}

export function formatTokenCount(value) {
  var number = Number(value) || 0;
  if (number >= 1000000) { return (number / 1000000) + "M"; }
  if (number >= 1000) { return Math.round(number / 1000) + "K"; }
  return String(number);
}

/* agentModelHint turns the agent's model name into the registry entry behind
 * it, so hovering the model on an agent card explains that model too. */
export function agentModelHint(config, modelName) {
  var profiles = (config && config.model && config.model.profiles) || [];
  for (var index = 0; index < profiles.length; index++) {
    if (profiles[index].name === modelName) { return modelProfileTooltip(profiles[index]); }
  }
  return "\u8be5\u6a21\u578b\u4e0d\u5728\u6ce8\u518c\u8868\u4e2d";
}

/* Which models the opt-in tools use.
 *
 * The card exists only when a tool is enabled: someone who never turns on image
 * generation should not be asked to pick an image model. "自动" means the first
 * model of that type the catalog offered, which is what an empty setting does. */
export function toolsCard(config) {
  var tools = config.tools || {};
  var rows = [];

  [["image", "\u56fe\u7247\u6a21\u578b", "Image \u5de5\u5177\u7528\u54ea\u4e2a\u6a21\u578b\uff1b\u81ea\u52a8 = \u76ee\u5f55\u91cc\u7b2c\u4e00\u4e2a image \u6a21\u578b"],
    ["judge", "\u5224\u5b9a\u6a21\u578b", "Judge \u5de5\u5177\u7528\u54ea\u4e2a\u6a21\u578b\uff1b\u81ea\u52a8 = \u76ee\u5f55\u91cc\u7b2c\u4e00\u4e2a decision \u6a21\u578b"]
  ].forEach(function (spec) {
    var key = spec[0];
    var state = tools[key] || {};
    if (!state.enabled) { return; }
    var type = key === "image" ? "image" : "decision";
    var candidates = capabilityNames(config, type);
    var current = state.model || "";
    var cell;
    if (configState.editing) {
      var select = el("select", {
        class: "config-input config-model-select",
        "data-tool-model": key,
        "data-before": current
      });
      var auto = el("option", { value: "" }, "\u81ea\u52a8\uff08\u76ee\u5f55\u91cc\u7b2c\u4e00\u4e2a\uff09");
      if (current === "") { auto.selected = true; }
      select.appendChild(auto);
      candidates.forEach(function (name) {
        var option = el("option", { value: name }, name);
        if (name === current) { option.selected = true; }
        select.appendChild(option);
      });
      cell = select;
    } else {
      cell = current || "\u81ea\u52a8";
    }
    rows.push([spec[1], cell, spec[2]]);
  });

  if (!rows.length) { return null; }
  return configCard("\u5de5\u5177\u6a21\u578b", el("div", null,
    configRows(rows),
    el("div", { class: "muted config-hint" },
      "\u53ea\u6709\u5728 settings.json \u91cc\u5f00\u542f\u5de5\u5177\u540e\uff0c\u8fd9\u91cc\u624d\u4f1a\u51fa\u73b0\u5bf9\u5e94\u7684\u6a21\u578b\u9009\u62e9")));
}

/* capabilityNames lists the catalog entries of one type, which is the only
 * place an image or decision model name exists: they are not chat profiles. */
export function capabilityNames(config, type) {
  var names = [];
  ((config.model || {}).discovery || []).forEach(function (snapshot) {
    (snapshot.catalog || []).forEach(function (entry) {
      if (entry && entry.type === type && entry.id) { names.push(entry.id); }
    });
  });
  return names.sort();
}

export function paintGlobalTab(container, config) {
  // Appearance first: the one thing on this page that belongs to the reader
  // rather than to the workspace.
  container.appendChild(appearanceCard());

  var runRows = [["\u5de5\u4f5c\u76ee\u5f55", workdirLabel(config.workdir)]];
  var build = buildLabel(config.version, config.commit);
  if (build) { runRows.push(["\u6784\u5efa", build]); }
  container.appendChild(configCard("\u8fd0\u884c", configRows(runRows)));

  container.appendChild(modelCard(config));

  var tools = toolsCard(config);
  if (tools) { container.appendChild(tools); }

  var flow = config.flow || {};
  if (flow.flow_id) {
    // The Team list used to be repeated here; the Team tab shows the same Teams
    // with their calls and bindings, so this card keeps the identity of the Flow
    // and points at the tab that owns the rest.
    container.appendChild(configCard("Flow", el("div", null,
      configRows([
        ["Flow", flow.flow_id],
        ["\u5165\u53e3 team", flow.entry || ""],
        ["team \u6570", String((flow.teams || []).length)]
      ]),
      el("div", { class: "muted config-hint" }, "\u5404 team \u7684 calls \u4e0e\u7ed1\u5b9a\u89c1 Team \u6807\u7b7e\u9875"))));
  }

  var runtime = config.runtime || {};
  var runtimeValues = sectionValues(runtime);
  var runtimeExplicit = sectionExplicit(runtime);
  container.appendChild(configCard("\u8fd0\u884c\u65f6\u9650\u5236",
    configState.editing
      ? configEditRows("runtime", runtimeValues, runtimeExplicit)
      : configValueRows("runtime", runtimeValues, runtimeExplicit)));

  var permissions = config.permissions || {};
  container.appendChild(configCard("\u6743\u9650", el("div", null,
    configPermissionModeRow(config.permission_mode),
    configPermissionRows(sectionValues(permissions), sectionExplicit(permissions)))));

  container.appendChild(configCard("\u5de5\u5177", configToolsCard(config.tools || {})));

  // Everything below is read rarely and changed less often. Folded, it stops
  // competing with the four sections a reader comes here for, and the fold's
  // summary says what is inside so nothing is hidden without being named.
  var more = el("div", { class: "config-more" });

  var logging = config.logging || {};
  more.appendChild(configCard("\u65e5\u5fd7",
    configState.editing
      ? configEditRows("logging", sectionValues(logging), sectionExplicit(logging))
      : configValueRows("logging", sectionValues(logging), sectionExplicit(logging))));

  more.appendChild(configCard("Web", configWebCard(config.web || {})));

  var knowledge = config.knowledge || {};
  var summaryModel = sectionValues(knowledge).summary_model || "";
  more.appendChild(configCard("\u77e5\u8bc6",
    configState.editing
      ? configEditRows("knowledge", { summary_model: summaryModel }, null)
      : configRows([["\u603b\u7ed3\u6a21\u578b", summaryModel || "\u9ed8\u8ba4\u6a21\u578b"]])));

  if ((config.mcp || []).length) {
    more.appendChild(configCard("MCP", configMCPCard(config.mcp)));
  }

  more.appendChild(configCard("\u73af\u5883\u53d8\u91cf", configEnvCard(config)));

  var files = config.files || {};
  var fileRows = [];
  if (files.settings) { fileRows.push(["\u8bbe\u7f6e", files.settings]); }
  if (files.models) { fileRows.push(["\u6a21\u578b", files.models]); }
  if (fileRows.length) { more.appendChild(configCard("\u914d\u7f6e\u6587\u4ef6", configRows(fileRows))); }

  container.appendChild(el("details", { class: "config-group" },
    el("summary", null, "\u66f4\u591a\u8bbe\u7f6e\uff08\u65e5\u5fd7\u3001Web\u3001\u77e5\u8bc6\u3001MCP\u3001\u73af\u5883\u53d8\u91cf\u3001\u914d\u7f6e\u6587\u4ef6\uff09"),
    more));
}

export function paintTeamTab(container, config) {
  if (configState.editing) {
    container.appendChild(el("div", { class: "muted config-hint" },
      "team \u5b9a\u4e49\u672c\u8eab\u53ea\u8bfb\uff1b\u5f53\u524d\u5904\u4e8e\u7f16\u8f91\u6001\u662f\u56e0\u4e3a\u5176\u5b83\u6807\u7b7e\u9875\u6709\u672a\u4fdd\u5b58\u7684\u6539\u52a8\uff0c\u4fdd\u5b58\u4f1a\u4e00\u5e76\u63d0\u4ea4\u3002"));
  }
  var teams = config.teams || [];
  if (!teams.length) {
    container.appendChild(configCard("team \u5b9a\u4e49",
      el("div", { class: "muted" },
        "\u6ca1\u6709\u8bfb\u5230 team \u5b9a\u4e49\uff1a\u670d\u52a1\u672a\u6302\u8f7d definitions\uff0c\u6216 .agents/teams \u4e3a\u7a7a\u3002")));
    return;
  }
  teams.forEach(function (team) { container.appendChild(teamCard(team)); });
}

/* Lifecycle is a property of the Flow binding, not of the Team, so the card
 * says which bindings activate this Team instead of showing a lifecycle field
 * that would be right for only one of them. */
export function teamCard(team) {
  var calls = team.calls || {};
  var callNames = Object.keys(calls).sort();
  var bindings = (team.bindings || []).map(function (binding) {
    return binding.alias + "\uff08" + binding.lifecycle + "\uff09";
  }).join("\u3001");

  var body = el("div", null, configRows([
    ["ID", team.id || ""],
    ["Flow \u7ed1\u5b9a", bindings || "\u672a\u88ab\u4efb\u4f55 flow \u5f15\u7528"],
    ["call \u6570", String(callNames.length)],
    ["goal", team.goal || ""]
  ]));

  if (callNames.length) {
    var list = el("div", { class: "config-call-list" });
    callNames.forEach(function (name) {
      var call = calls[name] || {};
      var target = call.agent || (call.command ? "command" : "") || (call.webhook ? "webhook" : "");
      list.appendChild(el("div", { class: "config-call" },
        el("code", null, name),
        el("span", { class: "config-team-meta" },
          " " + [call.type, target].filter(Boolean).join(" \u00b7 "))));
    });
    body.appendChild(el("details", foldAttrs(),
      el("summary", null, "calls\uff08" + callNames.length + "\uff09"), list));
  }

  var rest = [];
  flattenInto(team, "", rest, ["name", "id", "calls", "goal", "bindings"]);
  if (rest.length) {
    body.appendChild(el("details", foldAttrs(),
      el("summary", null, "\u5168\u90e8\u914d\u7f6e"), configDefinitionRows(rest)));
  }
  return configCard("team " + team.name, body);
}

/* The model column is the reason this list exists: an Agent declares one model
 * and the deployment may override it, so the row shows the model that runs plus
 * where it came from. */
export function paintAgentTab(container, config) {
  var agents = config.agents || [];
  if (!agents.length) {
    container.appendChild(configCard("agent \u5b9a\u4e49",
      el("div", { class: "muted" },
        "\u6ca1\u6709\u8bfb\u5230 agent \u5b9a\u4e49\uff1a\u670d\u52a1\u672a\u6302\u8f7d definitions\uff0c\u6216 .agents/agents \u4e3a\u7a7a\u3002")));
    return;
  }
  agents.forEach(function (agent) { container.appendChild(agentCard(agent, config)); });
}

export function agentCard(agent, config) {
  var model = agent.model || {};
  var tools = agent.tools || {};
  var toolNames = (tools.direct && tools.direct.length ? tools.direct
    : (tools.builtin || []).concat(tools.custom || []).concat(tools.mcp || []));

  var modelCell = configState.editing
    ? agentModelEditor(agent, config)
    : (model.model || "");

  var summaryRows = [["\u6a21\u578b", modelCell, agentModelHint(config, model.model)]];
  // "Defined in AGENT.md" is the normal case, and saying it on every card is
  // noise. Only an override earns a line, because only then is the model shown
  // here different from the one in the file the reader is about to open.
  if (agent.model_source && agent.model_source !== "AGENT.md") {
    summaryRows.push(["\u6765\u6e90", modelSourceText(agent),
      "settings.json \u7684 agents \u6bb5\u8986\u76d6\u4e86\u5b9a\u4e49\u6587\u4ef6\u91cc\u7684\u6a21\u578b"]);
  }
  summaryRows.push(["\u5de5\u5177", nameSummary(toolNames), "\u8be5 agent \u53ef\u7528\u7684\u5de5\u5177"]);
  summaryRows.push(["\u6280\u80fd", nameSummary(agent.skills), DEFINITION_HINTS.skills]);
  summaryRows.push(["\u89c4\u5219", nameSummary(agent.rules), DEFINITION_HINTS.rules]);

  var body = el("div", null, configRows(summaryRows));

  var rows = [];
  flattenInto(agent, "", rows, AGENT_FOLD_SKIP);
  if (rows.length) {
    body.appendChild(el("details", foldAttrs(),
      el("summary", null, "\u5168\u90e8\u914d\u7f6e"),
      configDefinitionRows(orderDefinitionRows(rows, AGENT_FOLD_FIRST))));
  }

  return configCard("agent " + agent.name, body);
}

/* modelSourceText names the authority in words a reader outside the format can
 * follow: "AGENT.md" alone does not say it is the fallback the deployment may
 * have overridden. */
export function modelSourceText(agent) {
  var source = agent.model_source || "AGENT.md";
  if (source === "AGENT.md") { return "\u5b9a\u4e49\u6587\u4ef6"; }
  if (source === "settings.agents.*") { return "\u90e8\u7f72\u8986\u76d6\uff08settings.agents." + "*" + "\uff09"; }
  return "\u90e8\u7f72\u8986\u76d6\uff08" + source + "\uff09";
}

/* The model picker edits in place and saves with the page.
 *
 * A second save button per card looked like a second transaction, but every
 * change on this page lands through one mode: enter edit, change what is needed
 * across the tabs, save once. One button is the honest shape. */
export function agentModelEditor(agent, config) {
  return agentModelSelect(agent, config);
}

export function refreshConfig() {
  return apiFetch("/api/config")
    .then(function (response) { return response.json(); })
    .then(function (fresh) {
      if (fresh) { configState.data = fresh; }
    });
}

/* agentModelSelect renders the registered models as the options.
 *
 * The current value is added when the pool does not carry it — a provider
 * catalog can be unreachable while the definition still names its model — so
 * opening the editor never silently changes what the agent runs. */
/* modelOriginsOf answers "where did this model come from" for the picker.
 *
 * A flat list hides that two entries arrived by different routes, and that
 * matters: a discovered model can disappear on the next start when the
 * provider stops listing it or a filter no longer matches. */
export function modelOriginsOf(config) {
  var origins = {};
  ((config && config.model && config.model.profiles) || []).forEach(function (profile) {
    if (profile && profile.name) { origins[profile.name] = profile.origin || ""; }
  });
  return origins;
}

/* Thinking effort is a property of the model call, not of the text it returns:
 * the same model answers differently at low and high, and until now the page
 * only let a reader pick the model. The empty value names no explicit effort:
 * the model's own default applies; the other options write
 * model.reasoning.effort. Levels are shown by the names the model declares
 * rather than translated, so `low` and `high` read the same here and in
 * models.json. */

/* Which efforts exist is a property of the model, not of this page: a model
 * that reasons in three levels does not have a fourth, and an opus-class model
 * cannot be told to stop reasoning at all. So the picker asks the registry what
 * the selected model accepts, and follows when the model changes. */
export function reasoningProfileOf(config, name) {
  var list = (config && config.model && config.model.profiles) || [];
  for (var i = 0; i < list.length; i += 1) {
    if (list[i] && list[i].name === name) { return list[i]; }
  }
  return null;
}

export function effortOptionsFor(profile) {
  if (profile && profile.supportsReasoning === false) {
    return { options: [], disabled: true, hint: "\u8be5\u6a21\u578b\u4e0d\u652f\u6301\u601d\u8003" };
  }
  var declared = (profile && profile.reasoning_efforts) || [];
  var values = declared.length ? declared.slice() : ["low", "medium", "high"];
  var options = [{ value: "", label: "\u6a21\u578b\u9ed8\u8ba4" }];
  values.forEach(function (value) {
    options.push({ value: value, label: value });
  });
  if (!(profile && profile.onlyReasoning)) {
    options.push({ value: "off", label: "off" });
  }
  return { options: options, disabled: false, hint: "" };
}

export function effortAllowed(profile, value) {
  var spec = effortOptionsFor(profile);
  if (spec.disabled) { return value === ""; }
  for (var i = 0; i < spec.options.length; i += 1) {
    if (spec.options[i].value === (value || "")) { return true; }
  }
  return false;
}

export function effortOf(holder) {
  var reasoning = (holder || {}).reasoning || {};
  if (reasoning.effort) { return String(reasoning.effort); }
  if (String(reasoning.type || "").toLowerCase() === "none") { return "off"; }
  return "";
}

/* effortDefaultFor is the model's declared default effort when the model
 * accepts it; a level the model does not declare must not be shown as selected
 * just because some older file still names it. */
export function effortDefaultFor(profile) {
  var fallback = ((profile || {}).reasoning || {}).effort;
  if (!fallback) { return ""; }
  fallback = String(fallback);
  return effortAllowed(profile, fallback) ? fallback : "";
}

export function effortField(attrs, current, draftKey, profile) {
  var draft = draftKey ? draftValue(draftKey) : undefined;
  var selected = draft === undefined ? current : draft;
  if (!effortAllowed(profile, selected)) { selected = effortDefaultFor(profile); }
  var spec = effortOptionsFor(profile);
  var field = el("span", { class: "effort-field",
    title: spec.disabled
      ? "\u8be5\u6a21\u578b\u4e0d\u652f\u6301\u601d\u8003\u5f3a\u5ea6"
      : "\u601d\u8003\u5f3a\u5ea6\uff08model.reasoning.effort\uff09" });
  if (spec.disabled) {
    field.appendChild(el("span", { class: "effort-hint" }, spec.hint));
    return field;
  }
  var select = el("select", Object.assign({ class: "config-input effort-select" }, attrs),
    spec.options.map(function (option) {
      return el("option", { value: option.value }, option.label);
    }));
  select.value = selected || "";
  field.appendChild(el("span", { class: "effort-label" }, "\u601d\u8003"));
  field.appendChild(select);
  return field;
}

export function agentModelSelect(agent, config) {
  var current = (agent.model || {}).model || "";
  var draft = draftValue("agent:" + agent.name);
  var selected = draft === undefined ? current : draft;
  var available = ((config && config.model && config.model.available) || []).slice();
  if (current && available.indexOf(current) === -1) { available.push(current); }
  if (selected && available.indexOf(selected) === -1) { available.push(selected); }
  available.sort();

  var origins = modelOriginsOf(config);
  var written = [];
  var discovered = [];
  available.forEach(function (name) {
    if (origins[name] === "discovery") { discovered.push(name); } else { written.push(name); }
  });

  // Two groups only when the distinction exists: a single "static" group when
  // nothing was discovered would be a label with no other side.
  var groups = [];
  if (discovered.length) {
    if (written.length) { groups.push({ label: "\u9759\u6001\uff08models.json\uff09", names: written }); }
    groups.push({ label: "\u76ee\u5f55\u53d1\u73b0", names: discovered });
  } else {
    groups.push({ label: "", names: written });
  }
  var effort = effortOf(agent.model);
  var cell = el("div", { class: "model-cell" });
  var field = effortField(
    { "data-agent-effort": agent.name, "data-before": effort }, effort, "effort:" + agent.name,
    reasoningProfileOf(config, selected));
  cell.appendChild(modelCombo(
    { "data-agent-model": agent.name, "data-before": current }, selected, available, groups,
    function (name) {
      var next = effortField(
        { "data-agent-effort": agent.name, "data-before": effort }, effort, "effort:" + agent.name,
        reasoningProfileOf(config, name));
      cell.replaceChild(next, field);
      field = next;
    }));
  cell.appendChild(field);
  return cell;
}

/* flattenInto collects (key, value) pairs: nested objects become dotted paths so
 * every leaf can be matched against DEFINITION_LABELS, and empty values are
 * dropped — a page that prints "knowledge —" is noise, not information. */
export function flattenInto(object, prefix, rows, skip) {
  var ignored = skip || [];
  Object.keys(object || {}).forEach(function (key) {
    if (ignored.indexOf(key) !== -1) { return; }
    var value = object[key];
    if (value === null || value === undefined || value === "") { return; }
    if (Array.isArray(value)) {
      if (!value.length) { return; }
      rows.push([prefix + key, value]);
      return;
    }
    if (typeof value === "object") {
      flattenInto(value, prefix + key + ".", rows, []);
      return;
    }
    rows.push([prefix + key, value]);
  });
}

/* configDefinitionRows renders those pairs.
 *
 * Each row carries three things: the label a person uses, the key the file
 * uses (kept, because that is what you search for when editing), and the key's
 * explanation on hover. */
/* foldAttrs keeps the definition fold closed while reading and opens it while
 * editing: twenty fields per card bury the next card, but hiding the fields
 * someone just asked to change would be worse. */
export function foldAttrs() {
  return configState.editing
    ? { class: "config-fold", open: true }
    : { class: "config-fold" };
}

/* The summary at the top of the card already says model / tools / skills /
 * rules. Repeating them in the fold made the reader compare two lists to be
 * sure they agreed — and they always did. What is left is ordered by what the
 * agent *is* (persona) rather than by config key, then the budgets and
 * switches in a stable order. */
export var AGENT_FOLD_SKIP = ["name", "model_source", "body", "model", "tools", "skills", "rules"];
export var AGENT_FOLD_FIRST = ["persona.role", "persona.goal", "persona.backstory"];

export function orderDefinitionRows(rows, first) {
  function rank(key) {
    var at = first.indexOf(key);
    return at < 0 ? first.length : at;
  }
  return rows.slice().sort(function (a, b) {
    var difference = rank(a[0]) - rank(b[0]);
    if (difference) { return difference; }
    return a[0] < b[0] ? -1 : (a[0] > b[0] ? 1 : 0);
  });
}

export function configDefinitionRows(rows) {
  var list = el("dl", { class: "config-rows" });
  rows.forEach(function (row) {
    var key = row[0];
    var label = DEFINITION_LABELS[key] || key;
    var hint = DEFINITION_HINTS[key] || "";
    var dt = el("dt", { title: hint || key }, label);
    if (label !== key) { dt.appendChild(el("span", { class: "config-key" }, key)); }
    list.appendChild(dt);
    list.appendChild(el("dd", null, formatDefinitionValue(row[1])));
  });
  return list;
}

export function formatDefinitionValue(value) {
  if (Array.isArray(value)) { return value.join("\u3001"); }
  if (value === true) { return "\u5f00\u542f"; }
  if (value === false) { return "\u5173\u95ed"; }
  return String(value);
}

/* nameSummary answers "which ones?" instead of "how many?": a count of skills
 * tells a reader nothing they can act on.
 *
 * The tail is a button, not a dead "+8": three of eleven skills still hides the
 * one the reader is looking for, and a tooltip is no help on a touch screen. */
export function nameSummary(values) {
  var list = values || [];
  if (!list.length) { return "\u2014"; }
  if (list.length <= 3) { return list.join("\u3001"); }

  var summary = el("span", { class: "config-name-summary" }, list.slice(0, 3).join("\u3001"));
  var more = el("button", {
    type: "button",
    class: "config-more-names",
    title: list.join("\n")
  }, "+" + (list.length - 3));
  more.addEventListener("click", function (event) {
    event.preventDefault();
    summary.textContent = list.join("\u3001");
  });
  summary.appendChild(el("span", null, " "));
  summary.appendChild(more);
  return summary;
}
