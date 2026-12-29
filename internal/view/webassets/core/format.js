/* Value formatting for the page: identifiers, timestamps, counts and the
 * one-line summary of an event. Nothing here keeps state.
 */
import { el } from "./dom.js";

export function shortId(id) {
  if (!id) { return ""; }
  return id.length > 14 ? id.slice(0, 13) + "\u2026" : id;
}

export function relativeTime(iso) {
  if (!iso) { return ""; }
  var then = new Date(iso).getTime();
  if (isNaN(then)) { return ""; }
  var seconds = Math.round((Date.now() - then) / 1000);
  if (seconds < 60) { return "\u521a\u521a"; }
  if (seconds < 3600) { return Math.round(seconds / 60) + " \u5206\u949f\u524d"; }
  if (seconds < 86400) { return Math.round(seconds / 3600) + " \u5c0f\u65f6\u524d"; }
  return Math.round(seconds / 86400) + " \u5929\u524d";
}

export function clock(iso) {
  if (!iso) { return ""; }
  var d = new Date(iso);
  if (isNaN(d.getTime())) { return ""; }
  return d.toTimeString().slice(0, 8);
}

/* Wall-clock gap between two timestamps. Minutes stay readable with the
   seconds attached: a probe that ran 8m33s should not read as "8m". */
export function elapsed(startISO, endISO) {
  var start = new Date(startISO).getTime();
  var end = new Date(endISO).getTime();
  if (isNaN(start) || isNaN(end) || end < start) { return ""; }
  var ms = end - start;
  if (ms < 1000) { return ms + "ms"; }
  if (ms < 60000) { return (ms / 1000).toFixed(1) + "s"; }
  var minutes = Math.floor(ms / 60000);
  var seconds = Math.round((ms % 60000) / 1000);
  return minutes + "m" + (seconds ? seconds + "s" : "");
}

/* Timestamp chip that goes on a message header. The clock alone is what the
   eye needs; the full timestamp (with date) stays in the tooltip so a
   transcript that spans days is still decidable. */
export function stamp(iso) {
  if (!iso) { return null; }
  var text = clock(iso);
  if (!text) { return null; }
  var when = new Date(iso);
  var title = isNaN(when.getTime()) ? iso : when.toLocaleString();
  return el("span", { class: "when", title: title }, text);
}

export function duration(node) {
  if (!node.started_at) { return ""; }
  var start = new Date(node.started_at).getTime();
  var end = node.finished_at ? new Date(node.finished_at).getTime() : Date.now();
  if (isNaN(start) || isNaN(end) || end < start) { return ""; }
  var ms = end - start;
  if (ms < 1000) { return ms + "ms"; }
  if (ms < 60000) { return (ms / 1000).toFixed(1) + "s"; }
  return Math.round(ms / 60000) + "m";
}

/* A turn that never emitted session.turn.started (a dispatched Team runs as
 * its own flow turn) has no timestamps on its node; the events it owns do, so
 * the span is taken from them. */
export function nodeSpanDuration(node, record) {
  if (node.started_at) { return duration(node); }
  var start = 0;
  var end = 0;
  (record.events || []).forEach(function (event) {
    if (!event.created_at) { return; }
    if (event.flow_turn_id !== node.id && event.team_turn_id !== node.id &&
        event.call_turn_id !== node.id) { return; }
    var at = new Date(event.created_at).getTime();
    if (isNaN(at)) { return; }
    if (!start || at < start) { start = at; }
    if (!end || at > end) { end = at; }
  });
  if (!start || !end || end <= start) { return duration(node); }
  return elapsed(new Date(start).toISOString(), new Date(end).toISOString()) || "";
}

// A count is a magnitude, not an accounting figure: "23976.3k" is harder to
// read than "24m", and the digits after the point are never what the reader is
// comparing. One unit step per three digits; a decimal only below 10.
export function shortNumber(value) {
  var n = Number(value) || 0;
  var units = [[1e9, "b"], [1e6, "m"], [1e3, "k"]];
  for (var index = 0; index < units.length; index += 1) {
    if (n < units[index][0]) { continue; }
    var scaled = n / units[index][0];
    var text = scaled >= 10 ? String(Math.round(scaled)) : scaled.toFixed(1).replace(/\.0$/, "");
    return text + units[index][1];
  }
  return String(Math.round(n));
}

export function tokenCount(value) {
  if (!value) { return "0"; }
  return shortNumber(value);
}

// cacheRate 把一个 Go 侧投影好的命中率（cache_hit_rate，分母是完整 prompt
// token、已封顶 100%）渲染成百分比。reported 为假说明 provider 根本没报缓存
// 字段，此时返回空串让调用方显示 "—"，不要用 0% 冒充"没命中"。
// cacheHitPercent 把命中的 token 与 prompt token 按 Go TokenUsage.CacheHitRate 的
// 同一公式算成百分比（0..100 封顶）。只在客户端合并多条事件时才用它；单条或
// 页面投影的命中率直接读 Go 给的 cache_hit_rate。
export function cacheHitPercent(hit, prompt) {
  var total = Number(prompt) || 0;
  if (total <= 0) { return 0; }
  var pct = (Number(hit) || 0) / total * 100;
  return Math.max(0, Math.min(100, pct));
}

export function cacheRate(reported, rate) {
  if (!reported) { return ""; }
  var pct = Math.min(100, Math.max(0, Number(rate) || 0));
  return (pct >= 10 ? String(Math.round(pct)) : pct.toFixed(1).replace(/\.0$/, "")) + "%";
}

// cacheKpi 是 KPI 里那一格：命中率 + 命中量。百分比是判断"前缀有没有被复用"
// 的唯一直接信号，命中量说明这个百分比有没有分量（1 token 的 100% 没意义）。
export function cacheKpi(facts) {
  var rate = cacheRate(facts.cache_reported, facts.cache_hit_rate);
  if (!rate) { return "\u2014"; }
  return rate + " \u00b7 " + tokenCount(facts.cache_hit_tokens);
}

export function statusDot(status) {
  var kind = "dot";
  if (status === "completed") { kind += " ok"; }
  else if (status === "failed") { kind += " bad"; }
  else if (status === "running") { kind += " warn"; }
  else if (status && status.indexOf("waiting") === 0) { kind += " warn"; }
  return el("span", { class: kind });
}

export function eventClass(event) {
  var type = (event && event.type) || "";
  var turn = (event && event.payload && event.payload.turn) || {};
  if (type === "session.turn.started") { return "mm-user"; }
  if (type === "session.tool_call.started" || type === "session.tool_call.completed" || type === "session.tool_call.failed") { return "mm-tool"; }
  if (type === "session.context.compacted") { return "mm-compact"; }
  if (type.indexOf("session.wakeup.") === 0) { return "mm-wakeup"; }
  if (type.indexOf("session.cron.") === 0) { return "mm-cron"; }
  // A failed turn reports `turn.status`, not a "failed" event name.
  if (turn.status === "failed" || type === "session.recovery.requested") { return "mm-error"; }
  return "mm-step";
}

export function eventSummary(event) {
  var payload = event.payload || {};
  if (payload.tool_name) {
    var args = payload.arguments ? JSON.stringify(payload.arguments) : "";
    return payload.tool_name + (args ? " " + args : "") + (payload.error ? " \u00b7 " + payload.error : "");
  }
  if (payload.limit) { return "\u9650\u5236\u89e6\u53d1\uff1a" + payload.limit.name + " " + payload.limit.value; }
  if (payload.text) { return payload.text; }
  if (payload.reply) { return payload.reply; }
  if (payload.input) { return payload.input; }
  if (payload.error) { return payload.error; }
  if (payload.reason) { return payload.reason; }
  return "";
}
