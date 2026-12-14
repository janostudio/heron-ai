/* heron-ai session viewer.
 *
 * Read-only: it fetches /api/sessions and /api/sessions/:id/record and renders
 * them three ways. There is no framework and no build step; the whole page is
 * one file so a change here is one file in review.
 *
 * Everything that reaches the DOM goes through el()/text(). innerHTML is never
 * used: the content includes model output, and this page sits in front of an
 * agent that can run commands.
 */
(function () {
  "use strict";

  var app = document.getElementById("app");

  /* The session page pins its header, tab strip and composer; only the record
   * pane scrolls. Every "jump to the newest" therefore moves that pane, never
   * the window. */
  function recordPane() { return document.getElementById("record-body"); }

  function scrollRecordToBottom() {
    var pane = recordPane();
    if (pane) { pane.scrollTop = pane.scrollHeight; return; }
    window.scrollTo(0, document.body.scrollHeight);
  }

  /* A conversation that is still running is read in two ways: at the bottom,
   * where new content should follow, and up in the history, where it must not.
   * `chatFollow` is the reader's answer, and a scroll is the only thing that
   * changes it — appending a message never does. */
  var chatFollow = true;
  var CHAT_FOLLOW_SLACK = 80;

  function chatAtBottom(pane) {
    if (!pane) { return true; }
    return pane.scrollHeight - pane.scrollTop - pane.clientHeight <= CHAT_FOLLOW_SLACK;
  }

  /* Called after appending to the transcript. While the reader is up in the
   * history this is a no-op: pulling them to the bottom is what makes reading a
   * running turn impossible. */
  function followChat() {
    if (!chatFollow) {
      // Say that something arrived, without moving the page: the reader is the
      // one who decides when to come back down.
      var jump = document.querySelector(".scroll-bottom");
      if (jump) { jump.classList.add("has-new"); }
      return false;
    }
    scrollRecordToBottom();
    return true;
  }

  function setRecordView(inRecord) {
    app.className = inRecord ? "app record-view" : "app";
  }
  var sidebar = document.getElementById("sidebar");
  var shell = document.querySelector(".shell");
  var currentRecord = null;
  var currentMode = "chat";

  /* ---------- DOM helpers ---------- */
  function text(value) {
    return document.createTextNode(value === null || value === undefined ? "" : String(value));
  }

  function el(tag, attrs) {
    var node = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (key) {
        var value = attrs[key];
        if (value === null || value === undefined || value === false) { return; }
        if (key === "class") { node.className = value; return; }
        if (key === "dataset") {
          Object.keys(value).forEach(function (name) { node.dataset[name] = value[name]; });
          return;
        }
        node.setAttribute(key, value === true ? "" : value);
      });
    }
    for (var i = 2; i < arguments.length; i++) {
      appendChild(node, arguments[i]);
    }
    return node;
  }

  function appendChild(node, child) {
    if (child === null || child === undefined || child === false) { return; }
    if (Array.isArray(child)) {
      child.forEach(function (item) { appendChild(node, item); });
      return;
    }
    node.appendChild(typeof child === "string" || typeof child === "number" ? text(child) : child);
  }

  function clear(node) {
    while (node.firstChild) { node.removeChild(node.firstChild); }
  }

  /* One icon set for the page. The <symbol> definitions live in index.html and
   * this is the only builder: every mark here is drawn from the same 16-unit
   * grid with the same 1.6 stroke, and inherits the button's colour, so weight
   * and baseline cannot drift the way they did when the marks were characters. */
  var SVG_NS = "http://www.w3.org/2000/svg";
  function icon(name, small) {
    var node = document.createElementNS(SVG_NS, "svg");
    node.setAttribute("class", small ? "i i-sm" : "i");
    node.setAttribute("aria-hidden", "true");
    node.setAttribute("focusable", "false");
    var use = document.createElementNS(SVG_NS, "use");
    use.setAttribute("href", "#i-" + name);
    node.appendChild(use);
    return node;
  }

  function link(href, label) {
    return el("a", { href: href, "data-link": "1" }, label);
  }

  function tag(label, kind, title) {
    return el("span", { class: "tag" + (kind ? " " + kind : ""), title: title || "" }, label);
  }

  /* ---------- formatting ---------- */
  function shortId(id) {
    if (!id) { return ""; }
    return id.length > 14 ? id.slice(0, 13) + "\u2026" : id;
  }

  function relativeTime(iso) {
    if (!iso) { return ""; }
    var then = new Date(iso).getTime();
    if (isNaN(then)) { return ""; }
    var seconds = Math.round((Date.now() - then) / 1000);
    if (seconds < 60) { return "\u521a\u521a"; }
    if (seconds < 3600) { return Math.round(seconds / 60) + " \u5206\u949f\u524d"; }
    if (seconds < 86400) { return Math.round(seconds / 3600) + " \u5c0f\u65f6\u524d"; }
    return Math.round(seconds / 86400) + " \u5929\u524d";
  }

  function clock(iso) {
    if (!iso) { return ""; }
    var d = new Date(iso);
    if (isNaN(d.getTime())) { return ""; }
    return d.toTimeString().slice(0, 8);
  }

  /* Wall-clock gap between two timestamps. Minutes stay readable with the
     seconds attached: a probe that ran 8m33s should not read as "8m". */
  function elapsed(startISO, endISO) {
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
  function stamp(iso) {
    if (!iso) { return null; }
    var text = clock(iso);
    if (!text) { return null; }
    var when = new Date(iso);
    var title = isNaN(when.getTime()) ? iso : when.toLocaleString();
    return el("span", { class: "when", title: title }, text);
  }

  function duration(node) {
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
  function nodeSpanDuration(node, record) {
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
  function shortNumber(value) {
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

  function tokenCount(value) {
    if (!value) { return "0"; }
    return shortNumber(value);
  }

  // cacheRate 把命中量换成一个百分比。分母优先用 miss（网关亲口说"这部分
  // 是现读的"），没有 miss 时退回输入总量；两个都没有就返回空，让调用方
  // 显示 "—"，不要用 0% 冒充"没命中"。
  function cacheRate(hit, miss, input) {
    hit = hit || 0;
    var total = (miss || 0) > 0 ? hit + miss : (input || 0);
    if (!hit && !total) { return ""; }
    if (!total) { return ""; }
    var pct = hit / total * 100;
    return (pct >= 10 ? String(Math.round(pct)) : pct.toFixed(1).replace(/\.0$/, "")) + "%";
  }

  // cacheKpi 是 KPI 里那一格：命中率 + 命中量。百分比是判断"前缀有没有被复用"
  // 的唯一直接信号，命中量说明这个百分比有没有分量（1 token 的 100% 没意义）。
  function cacheKpi(facts) {
    var rate = cacheRate(facts.cache_hit_tokens, facts.cache_miss_tokens, facts.input_tokens);
    if (!rate) { return "\u2014"; }
    return rate + " \u00b7 " + tokenCount(facts.cache_hit_tokens);
  }

  function statusDot(status) {
    var kind = "dot";
    if (status === "completed") { kind += " ok"; }
    else if (status === "failed") { kind += " bad"; }
    else if (status === "running") { kind += " warn"; }
    else if (status && status.indexOf("waiting") === 0) { kind += " warn"; }
    return el("span", { class: kind });
  }

  function eventClass(event) {
    var type = (event && event.type) || "";
    var turn = (event && event.payload && event.payload.turn) || {};
    if (type === "session.turn.started") { return "mm-user"; }
    if (type === "session.tool_call.started" || type === "session.tool_call.completed" || type === "session.tool_call.failed") { return "mm-tool"; }
    if (type === "session.context.compacted") { return "mm-compact"; }
    if (type.indexOf("session.wakeup.") === 0) { return "mm-wakeup"; }
    // A failed turn reports `turn.status`, not a "failed" event name.
    if (turn.status === "failed" || type === "session.recovery.requested") { return "mm-error"; }
    return "mm-step";
  }

  function eventSummary(event) {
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

  /* ---------- markdown ---------- */
  /* A deliberately small renderer: headings, lists, fenced code, quotes, tables,
   * rules, and inline code/bold/italic/strikethrough/links. Enough for what
   * models actually emit, small enough to read in review.
   *
   * It builds DOM nodes and never touches innerHTML. The input is model output,
   * and the model sits in front of an agent that can run commands — HTML in the
   * text is shown as text, not parsed.
   */
  function renderMarkdown(source) {
    var root = el("div", { class: "md" });
    var lines = String(source === null || source === undefined ? "" : source)
      .replace(/\r\n?/g, "\n")
      .split("\n");
    var i = 0;

    while (i < lines.length) {
      var line = lines[i];

      if (/^```/.test(line)) {
        var lang = line.slice(3).trim();
        var code = [];
        i += 1;
        while (i < lines.length && !/^```/.test(lines[i])) {
          code.push(lines[i]);
          i += 1;
        }
        i += 1; // closing fence (a missing one just ends the block)
        root.appendChild(codeBlock(code.join("\n"), lang));
        continue;
      }

      var heading = line.match(/^(#{1,6})\s+(.*)$/);
      if (heading) {
        root.appendChild(el("h" + heading[1].length, null, inlineNodes(heading[2])));
        i += 1;
        continue;
      }

      if (/^\s*([-*_])\s*\1\s*\1[\s\S]*$/.test(line) && line.replace(/[\s\-*_]/g, "") === "") {
        root.appendChild(el("hr"));
        i += 1;
        continue;
      }

      if (/^>\s?/.test(line)) {
        var quoted = [];
        while (i < lines.length && /^>\s?/.test(lines[i])) {
          quoted.push(lines[i].replace(/^>\s?/, ""));
          i += 1;
        }
        root.appendChild(el("blockquote", null, renderMarkdown(quoted.join("\n"))));
        continue;
      }

      if (line.indexOf("|") >= 0 && i + 1 < lines.length && isTableDivider(lines[i + 1])) {
        var header = splitRow(line);
        i += 2;
        var rows = [];
        while (i < lines.length && lines[i].indexOf("|") >= 0 && lines[i].trim()) {
          rows.push(splitRow(lines[i]));
          i += 1;
        }
        root.appendChild(tableNode(header, rows));
        continue;
      }

      if (/^\s*([-*+]|\d+[.)])\s+/.test(line)) {
        var ordered = /^\s*\d+[.)]\s+/.test(line);
        var list = el(ordered ? "ol" : "ul");
        while (i < lines.length && /^\s*([-*+]|\d+[.)])\s+/.test(lines[i])) {
          var item = lines[i].replace(/^\s*([-*+]|\d+[.)])\s+/, "");
          list.appendChild(el("li", null, inlineNodes(item)));
          i += 1;
        }
        root.appendChild(list);
        continue;
      }

      if (!line.trim()) {
        i += 1;
        continue;
      }

      // Paragraph: consecutive plain lines until a blank line or a block start.
      var paragraph = [line];
      i += 1;
      while (i < lines.length && lines[i].trim() && !isBlockStart(lines[i])) {
        paragraph.push(lines[i]);
        i += 1;
      }
      root.appendChild(el("p", null, inlineNodes(paragraph.join("\n"))));
    }

    return root;
  }

  function isBlockStart(line) {
    return /^```/.test(line) || /^#{1,6}\s/.test(line) || /^>\s?/.test(line) ||
      /^\s*([-*+]|\d+[.)])\s+/.test(line) || line.indexOf("|") >= 0;
  }

  function isTableDivider(line) {
    return /^\s*\|?[\s:|-]+\|[\s:|-]*$/.test(line) && line.indexOf("-") >= 0;
  }

  function splitRow(line) {
    return line.replace(/^\s*\|/, "").replace(/\|\s*$/, "").split("|").map(function (cell) {
      return cell.trim();
    });
  }

  function tableNode(header, rows) {
    var table = el("table", { class: "md-table" });
    var head = el("thead", null, el("tr", null));
    header.forEach(function (cell) {
      head.firstChild.appendChild(el("th", null, inlineNodes(cell)));
    });
    table.appendChild(head);
    var body = el("tbody");
    rows.forEach(function (row) {
      var tr = el("tr");
      for (var index = 0; index < Math.max(row.length, header.length); index += 1) {
        tr.appendChild(el("td", null, inlineNodes(row[index] || "")));
      }
      body.appendChild(tr);
    });
    table.appendChild(body);
    return table;
  }

  /* Inline runs inside one line of text. Emphasis bodies are scanned again, so a
   * link written as **https://…** is still a link — that is how a model reports
   * a PR. Code is not scanned again: its body is shown as written.
   *
   * A bare URL is the last alternative because models paste links with no
   * markdown around them at all, and a link the reader cannot click is a link
   * they have to retype. */
  /* A path the model wrote is the ordinary way into the preview panel. Only a
   * string that names a file qualifies — a slash plus an extension — because a
   * code span that is a flag, a command or a function name must stay text. */
  var PREVIEW_PATH = /^[\w@.][\w@./-]*\.[a-z0-9]{1,5}$/i;

  function previewableCode(value) {
    var path = String(value || "").trim();
    if (path.indexOf("/") < 0 || /\s/.test(path) || !PREVIEW_PATH.test(path)) {
      return el("code", null, value);
    }
    var node = el("code", { class: "path-link", role: "button", tabindex: "0",
      title: "\u5728\u53f3\u4fa7\u6253\u5f00 " + path }, value);
    node.addEventListener("click", function () {
      openPreview({ kind: "file", path: path, name: previewBaseName(path) });
    });
    node.addEventListener("keydown", function (event) {
      if (event.key !== "Enter" && event.key !== " ") { return; }
      event.preventDefault();
      node.click();
    });
    return node;
  }

  /* An image in a reply: the model writes ![alt](path) and the path is a file in
   * the workspace, not a URL the browser can fetch — the token lives in a header
   * and a plain <img src> would arrive without it. So the bytes go through
   * apiFetch and become an object URL, the same way the preview panel loads them.
   *
   * Paths resolve the way a Tool resolves them: relative to the workspace root
   * ("./shots/a.png" and "shots/a.png" are the same file), absolute paths as
   * written. The mapping is the server's, not the page's: /api/preview/raw owns
   * both the root and the refusal to serve hidden or escaping paths. */
  var IMAGE_PATTERN = /!\[([^\]]*)\]\(([^)\s]+)\)/g;

  function inlineNodes(source) {
    var fragment = document.createDocumentFragment();
    IMAGE_PATTERN.lastIndex = 0;
    var last = 0;
    var match;
    while ((match = IMAGE_PATTERN.exec(source)) !== null) {
      if (match.index > last) {
        fragment.appendChild(inlineTextNodes(source.slice(last, match.index)));
      }
      fragment.appendChild(markdownImage(match[2], match[1]));
      last = match.index + match[0].length;
    }
    if (last === 0) { return inlineTextNodes(source); }
    if (last < source.length) { fragment.appendChild(inlineTextNodes(source.slice(last))); }
    return fragment;
  }

  /* Remote and inline sources are usable as-is; anything else is a workspace
   * path and has to be fetched. */
  function markdownImage(src, alt) {
    var figure = el("figure", { class: "md-figure" });
    var image = el("img", { class: "md-img", alt: alt || "", loading: "lazy" });
    figure.appendChild(image);
    if (alt) { figure.appendChild(el("figcaption", { class: "md-figcaption" }, alt)); }

    if (/^(https?:)?\/\//i.test(src) || /^data:/i.test(src)) {
      image.src = src;
      image.addEventListener("error", function () {
        figure.replaceChild(el("div", { class: "md-img-error" }, "\u56fe\u7247\u52a0\u8f7d\u5931\u8d25\uff1a" + src), image);
      });
      return figure;
    }

    var pending = el("span", { class: "md-img-pending" }, "\u56fe\u7247\u52a0\u8f7d\u4e2d\u2026");
    figure.replaceChild(pending, image);
    apiFetch("/api/preview/raw?path=" + encodeURIComponent(src))
      .then(function (response) {
        if (!response.ok) { throw new Error("HTTP " + response.status); }
        return response.blob();
      })
      .then(function (blob) {
        image.src = URL.createObjectURL(blob);
        image.title = src;
        image.addEventListener("click", function () { openPreview({ path: src }); });
        figure.replaceChild(image, pending);
      })
      .catch(function (error) {
        // Relative paths resolve from the workspace root, not from wherever the
        // file happens to live, so the failure has to say that much and offer the
        // way to find the real path.
        var chip = el("button", { type: "button", class: "md-img-error" },
          "\u56fe\u7247\u65e0\u6cd5\u663e\u793a\uff1a" + src + "\uff08" + (error.message || error) +
          "\uff1b\u76f8\u5bf9\u8def\u5f84\u6309\u5de5\u4f5c\u533a\u6839\u76ee\u5f55\u89e3\u6790\uff09\u00b7 \u6253\u5f00\u6587\u4ef6\u6d4f\u89c8");
        chip.addEventListener("click", function () { openPreviewBrowser(); });
        figure.replaceChild(chip, pending);
      });
    return figure;
  }

  function inlineTextNodes(source) {
    var fragment = document.createDocumentFragment();
    var pattern = /(`[^`]+`)|(\*\*[^*]+\*\*)|(__[^_]+__)|(\*[^*\n]+\*)|(~~[^~]+~~)|(\[([^\]]+)\]\(([^)\s]+)\))|(<(https?:\/\/[^\s>]+)>)|(https?:\/\/[^\s<>"'\u3000-\u303f\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff\uff00-\uffef]+)/g;
    var last = 0;
    var match;
    while ((match = pattern.exec(source)) !== null) {
      if (match.index > last) { fragment.appendChild(text(source.slice(last, match.index))); }
      last = match.index + match[0].length;
      if (match[1]) {
        fragment.appendChild(previewableCode(match[1].slice(1, -1)));
      } else if (match[2] || match[3]) {
        fragment.appendChild(el("strong", null, inlineTextNodes(match[2] ? match[2].slice(2, -2) : match[3].slice(2, -2))));
      } else if (match[4]) {
        fragment.appendChild(el("em", null, inlineTextNodes(match[4].slice(1, -1))));
      } else if (match[5]) {
        fragment.appendChild(el("del", null, inlineTextNodes(match[5].slice(2, -2))));
      } else if (match[6]) {
        fragment.appendChild(anchor(match[8], match[7]));
      } else if (match[9]) {
        fragment.appendChild(anchor(match[10], match[10]));
      } else if (match[11]) {
        var bare = splitUrlTail(match[11]);
        fragment.appendChild(anchor(bare.url, bare.url));
        if (bare.tail) { fragment.appendChild(text(bare.tail)); }
      }
    }
    if (last < source.length) { fragment.appendChild(text(source.slice(last))); }
    return fragment;
  }

  /* An outbound link leaves the viewer: it is not a route of this page, so it
   * carries no data-link and the router never sees its clicks.
   *
   * A path, though, is not outbound. `[plan](docs/plan.md)` names a file in the
   * workspace, and a new tab for it would arrive at a page that does not exist —
   * the same reason an image goes through the preview API. Both open the panel
   * beside the conversation, which is what the prompt tells the model they do. */
  function anchor(href, label) {
    if (workspacePath(href)) {
      var link = el("a", { href: "#", class: "md-file-link", title: "\u5728\u5de5\u4f5c\u533a\u4e2d\u6253\u5f00\uff1a" + href }, label);
      link.addEventListener("click", function (event) {
        event.preventDefault();
        openPreview({ path: href });
      });
      return link;
    }
    return el("a", { href: href, target: "_blank", rel: "noopener noreferrer" }, label);
  }

  /* True for a workspace path, false for anything the browser or this page owns:
   * schemes, fragments, and the routes of this app. Relative paths are workspace
   * paths by definition. */
  function workspacePath(href) {
    if (!href) { return false; }
    if (/^(https?:|mailto:|tel:|data:|#)/i.test(href)) { return false; }
    if (href.charAt(0) !== "/") { return true; }
    return !/^\/(s|config|api)(\/|$)/.test(href);
  }

  /* A URL ends where the sentence does: "see https://x/a." must not carry the
   * full stop into the target. A closing paren stays part of the URL when the
   * URL opened it (…/Foo_(bar)), and goes back to the sentence when it did not
   * ("(see https://x/a)"). */
  var URL_TAIL = /[.,;:!?)\]}>"'\u3000-\u303f\uff01-\uff0f\uff1a-\uff20]/;

  function splitUrlTail(url) {
    var tail = "";
    while (url.length) {
      var last = url.charAt(url.length - 1);
      if (!URL_TAIL.test(last)) { break; }
      if (last === ")" && url.split("(").length >= url.split(")").length) { break; }
      tail = last + tail;
      url = url.slice(0, -1);
    }
    return { url: url, tail: tail };
  }

  function codeBlock(code, lang) {
    var copy = el("button", { type: "button", class: "code-copy" }, "\u590d\u5236");
    copy.addEventListener("click", function () { copyText(code, copy); });
    return el("div", { class: "code-block" },
      el("div", { class: "code-head" },
        el("span", { class: "code-lang" }, lang || "text"),
        copy),
      el("pre", null, el("code", null, code)));
  }

  /* Clipboard with a fallback: the page is also served over plain HTTP on a LAN
   * address, where navigator.clipboard is unavailable (it needs a secure
   * context). */
  function copyText(value, button) {
    function done() {
      if (!button) { return; }
      // An icon button has no room for a word: it answers with a colour instead.
      if (button.dataset.icon === "1") {
        button.classList.add("copied");
        setTimeout(function () { button.classList.remove("copied"); }, 1200);
        return;
      }
      if (!button.dataset.original) { button.dataset.original = button.textContent; }
      button.textContent = "\u5df2\u590d\u5236";
      setTimeout(function () { button.textContent = button.dataset.original; }, 1200);
    }
    function fallback() {
      var area = el("textarea", { class: "copy-area" });
      area.value = value;
      document.body.appendChild(area);
      area.select();
      try { document.execCommand("copy"); done(); } catch (error) { /* nothing else to try */ }
      document.body.removeChild(area);
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(value).then(done, fallback);
      return;
    }
    fallback();
  }

  /* After the text rather than in the header: the controls of a message sit where
   * its reading ends. */
  function messageCopyButton(text) {
    var button = el("button", { type: "button", class: "copy-msg",
      title: "\u590d\u5236\u8fd9\u6761\u56de\u590d", "aria-label": "\u590d\u5236\u8fd9\u6761\u56de\u590d" },
      icon("copy", true));
    button.dataset.icon = "1";
    button.addEventListener("click", function () { copyText(text, button); });
    return button;
  }

  /* ---------- auth ---------- */
  /* The server leaves the page itself open and guards /api/. That split is what
   * makes a token field possible: the browser can load this script and ask for
   * the token here. A page served behind the token would answer 401 in plain
   * text, with no UI to type anything into.
   */
  var TOKEN_KEY = "heron.serve.token";

  function readToken() {
    try { return window.localStorage.getItem(TOKEN_KEY) || ""; } catch (error) { return ""; }
  }

  function writeToken(value) {
    try { window.localStorage.setItem(TOKEN_KEY, value); } catch (error) { /* storage disabled */ }
  }

  function dropToken() {
    try { window.localStorage.removeItem(TOKEN_KEY); } catch (error) { /* storage disabled */ }
  }

  function rejected(error) {
    dropToken();
    error.unauthorized = true;
    renderLogin("token \u4e0d\u6b63\u786e\u6216\u5df2\u5931\u6548\uff0c\u8bf7\u91cd\u65b0\u8f93\u5165\u3002");
    throw error;
  }

  /* apiFetch attaches the bearer token and turns 401 into the login screen.
   * Every data request goes through it: a bare fetch would fail with an
   * unreadable error whenever the token is missing or stale. */
  function apiFetch(path, options) {
    var init = options || {};
    var headers = init.headers || {};
    var token = readToken();
    if (token) { headers.Authorization = "Bearer " + token; }
    init.headers = headers;
    return fetch(path, init).then(function (response) {
      if (response.status === 401) { return rejected(new Error("HTTP 401")); }
      return response;
    });
  }

  function renderLogin(message) {
    if (sidebar) { sidebar.classList.add("hidden"); }
    // The collapse control belongs to the sidebar; on the login screen there is
    // no sidebar to collapse.
    if (shell) { shell.classList.add("logged-out"); }
    clear(app);
    setRecordView(false);
    var input = el("input", {
      type: "password",
      class: "token-input",
      placeholder: "\u8bbf\u95ee token",
      autocomplete: "current-password",
      spellcheck: "false"
    });
    var form = el("form", { class: "login" },
      el("h1", null, "heron-ai"),
      el("p", { class: "muted" }, "\u8fd9\u4e2a\u670d\u52a1\u8981\u6c42\u8bbf\u95ee token\u3002"),
      input,
      el("button", { type: "submit" }, "\u8fdb\u5165"),
      el("p", { class: "login-hint" }, message || ""));
    form.addEventListener("submit", function (event) {
      event.preventDefault();
      var value = input.value.trim();
      if (!value) { input.focus(); return; }
      writeToken(value);
      route();
    });
    app.appendChild(form);
    input.focus();
  }

  var narrowScreen = window.matchMedia ? window.matchMedia("(max-width: 900px)") : null;

  function isNarrow() { return Boolean(narrowScreen && narrowScreen.matches); }

  /* ---------- router ---------- */
  function navigate(href) {
    history.pushState(null, "", href);
    route();
  }

  document.addEventListener("click", function (event) {
    var anchor = event.target.closest ? event.target.closest("a[data-link]") : null;
    if (!anchor) { return; }
    event.preventDefault();
    navigate(anchor.getAttribute("href"));
  });

  window.addEventListener("popstate", route);

  function route() {
    /* No local "is there a token" gate here on purpose: loopback serves run
     * without a token, and asking for one up front would lock the reader out of
     * a server that never wanted it. The gate is the API's 401 — apiFetch turns
     * that into the login form, and a clean 200 renders straight through. */
    var match = location.pathname.match(/^\/s\/(.+)$/);
    var sessionID = match ? decodeURIComponent(match[1]) : "";
    // Where the reader was, read from the layout that is about to be replaced:
    // coming back to this conversation should land there, not at the newest
    // message.
    stashRecordView();
    // Leaving a conversation must close its stream: one open subscription per
    // visited session would pile up silently.
    stopSessionStream();
    renderSidebar(sessionID);
    // Narrow screens show one panel at a time, so the list owns the screen only
    // on the list route (see the stylesheet's 900px block).
    shell.classList.toggle("list-view", !sessionID && location.pathname === "/");
    // A link that names a file opens that file. The panel is chrome, so it is
    // opened after the page it sits beside, not by it.
    restorePreviewPanel(previewURLParam(),
      new URLSearchParams(location.search).get("files") || "");
    if (sessionID) {
      renderRecord(sessionID);
      return;
    }
    if (location.pathname === "/config") {
      renderConfig();
      return;
    }
    renderWelcome();
  }

  function fail(message) {
    clear(app);
    setRecordView(false);
    app.appendChild(el("div", { class: "error-box" }, message));
    app.appendChild(el("p", null,
      el("a", { href: "/", "data-link": "1", class: "back-link" },
        icon("back", true), "\u8fd4\u56de\u4f1a\u8bdd\u5217\u8868")));
  }

  /* ---------- new session helpers ---------- */
  /* currentSessionID is the id in the address bar, or "" on the list page. */
  function currentSessionID() {
    var match = location.pathname.match(/^\/s\/(.+)$/);
    return match ? decodeURIComponent(match[1]) : "";
  }

  /* isEmptyRecord answers "does this conversation have anything in it yet".
   * The created event is the session itself, not content. */
  function isEmptyRecord(record) {
    if (!record) { return false; }
    if ((record.facts || {}).turns) { return false; }
    var events = record.events || [];
    for (var i = 0; i < events.length; i++) {
      if (events[i].type !== "session.created") { return false; }
    }
    return events.length > 0;
  }

  function focusComposer() {
    var input = app.querySelector(".composer-input");
    if (input) { input.focus(); }
  }

  /* ---------- new session ---------- */
  /* A conversation with meta is an ordinary session whose every message
   * addresses "@meta": the prefix is the routing the runtime already
   * understands, so the persona needs no server-side switch. The marking lives
   * in this browser — a reload keeps it, and another browser simply types the
   * prefix itself. */
  var META_SESSION_PREFIX = "heron.meta.session:";
  var sessionIndex = {};

  /* The list is the authority on which session is the meta one: the runtime
   * records source="meta" on it, so any browser can find it. The localStorage
   * mark stays as a fallback for a session created before the source existed. */
  function rememberSessions(list) {
    sessionIndex = {};
    (list || []).forEach(function (session) {
      if (session && session.id) { sessionIndex[session.id] = session; }
    });
  }

  function isMetaSession(sessionID) {
    if (!sessionID) { return false; }
    var known = sessionIndex[sessionID];
    if (known && known.source === "meta") { return true; }
    try {
      return window.localStorage.getItem(META_SESSION_PREFIX + sessionID) === "1";
    } catch (error) {
      return false;
    }
  }

  /* existingMetaSession answers "which one is it" for the one-conversation rule:
   * a workspace has at most one, and the button opens it instead of making a
   * second. Archived ones are skipped — an archived conversation is one the
   * reader put away, not the one they are asking to reopen. */
  function existingMetaSession() {
    var ids = Object.keys(sessionIndex);
    for (var i = 0; i < ids.length; i += 1) {
      var session = sessionIndex[ids[i]];
      if (session && session.source === "meta" && !session.archived) { return session; }
    }
    return null;
  }

  function markMetaSession(sessionID) {
    if (!sessionID) { return; }
    try {
      window.localStorage.setItem(META_SESSION_PREFIX + sessionID, "1");
    } catch (error) { /* storage disabled */ }
  }

  /* A workspace with no conversations gets the meta one created once, without
   * navigating away from the welcome page. The guard keeps a list that stays
   * empty (an older runtime that ignores "source") from creating one per render. */
  var metaBootstrapStarted = false;
  function ensureMetaSession() {
    if (metaBootstrapStarted) { return; }
    metaBootstrapStarted = true;
    apiFetch("/api/sessions", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ source: "meta" })
    })
      .then(function (response) { return response.ok ? response.json() : null; })
      .then(function (payload) {
        var session = payload && payload.session;
        if (!session || !session.id) { return; }
        markMetaSession(session.id);
        /* The list that was just read is stale: one more read puts the new
         * conversation in the sidebar without moving the reader off this page. */
        sidebarReady = false;
        renderSidebar(currentSessionID());
      })
      .catch(function () { metaBootstrapStarted = false; });
  }
  /* POST /api/sessions with no body opens an empty conversation; the first turn
   * is typed into that page's composer. Creating a session and starting a turn
   * are two steps for a person: waiting on this form for the first answer — a
   * dispatch can take minutes — leaves them with nothing to look at. */
  function renderNewSession() {
    var busy = false;
    /* The label is rebuilt rather than overwritten: textContent would drop the
     * icon, and the button is the first thing on the page that must look like
     * every other button. */
    function paintToggle(label) {
      clear(toggle);
      toggle.appendChild(icon("plus", true));
      toggle.appendChild(text(label));
    }
    var toggle = el("button", { type: "button", class: "new-toggle", title: "\u65b0\u5efa\u4f1a\u8bdd" });
    paintToggle("\u65b0\u5efa");
    var metaToggle = el("button", { type: "button", class: "new-toggle",
      title: "\u53ea\u548c meta \u5bf9\u8bdd\uff1a\u95ee\u914d\u7f6e\u3001\u95ee\u4e3a\u4ec0\u4e48\u8fd9\u6837\u8dd1\u3001\u95ee\u600e\u4e48\u66f4\u7a33" },
      icon("search", true), text("\u95ee meta"));
    var notice = el("div", { class: "new-notice hidden" });
    var box = el("div", { class: "new-session" },
      el("div", { class: "new-actions" }, toggle, metaToggle), notice);

    function say(text) {
      notice.textContent = text || "";
      notice.classList.toggle("hidden", !text);
    }

    function reset() {
      busy = false;
      toggle.disabled = false;
      metaToggle.disabled = false;
      paintToggle("\u65b0\u5efa");
    }

    function create(meta) {
      if (busy) { return; }
      // Already sitting in an empty session: another one would render the same
      // page with a different id in 8pt grey, which reads as "the click did
      // nothing". Reuse it and move the caret where the next action is.
      //
      // The test is the page's own marker, not a remembered record: the badge is
      // drawn from the record that is on screen right now, so the two cannot
      // disagree about whether this conversation is still empty.
      /* Reusing an empty session is right for "new conversation, same kind". A
       * meta conversation is a different kind: turning this button into a notice
       * would make it impossible to start one from an empty session. */
      /* "Already in a blank session" is judged by the transcript, not by the
       * badge: the badge is drawn when the page is rendered and stays there
       * after the first message arrives over the stream, so trusting it made
       * this button answer "you are already in a new session" from a
       * conversation that had messages in it. */
      var blank = app.querySelector(".badge-new") && !app.querySelector(".chat .msg");
      if (!meta && currentSessionID() && blank) {
        say("\u5df2\u5728\u65b0\u4f1a\u8bdd\u91cc");
        focusComposer();
        return;
      }
      say("");
      busy = true;
      toggle.disabled = true;
      metaToggle.disabled = true;
      paintToggle("\u521b\u5efa\u4e2d\u2026");
      apiFetch("/api/sessions", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: meta ? JSON.stringify({ source: "meta" }) : "{}"
      })
        .then(function (response) {
          if (response.ok) { return response.json(); }
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        })
        .then(function (result) {
          var id = result && result.session && result.session.id;
          if (!id) { throw new Error("\u54cd\u5e94\u91cc\u6ca1\u6709\u4f1a\u8bdd ID"); }
          if (meta) { markMetaSession(id); }
          // The new session is not in the list already fetched; rebuild it so
          // the sidebar shows what was just created.
          sidebarReady = false;
          navigate("/s/" + encodeURIComponent(id));
        })
        .catch(function (error) {
          if (error && error.unauthorized) { return; }
          reset();
          // "创建失败" in a hover title is invisible on a click: the button goes
          // back to its normal text and the page stays put, which is exactly
          // what "the button did nothing" looks like.
          say("\u521b\u5efa\u5931\u8d25\uff1a" + error.message);
        });
    }

    function openMeta() {
      var existing = existingMetaSession();
      if (existing) {
        navigate("/s/" + encodeURIComponent(existing.id));
        return;
      }
      create(true);
    }

    toggle.addEventListener("click", function () { create(false); });
    metaToggle.addEventListener("click", openMeta);
    return box;
  }

  /* ---------- sidebar ---------- */
  /* The list lives beside the transcript instead of replacing it: switching
   * sessions used to mean a full page jump back to a list, then into another
   * session. Search filters what is already loaded — the list endpoint returns
   * every session, so there is nothing to ask the server for. */
  var sidebarSearch = "";
  var sidebarReady = false;

  /* A prompt is often several sentences long. The row shows two lines of it and
   * puts the rest in the tooltip: a list where every item is five lines tall is
   * a list nobody can scan. */
  /* Three states, not two: a session can be executing, waiting for a person, or
   * at rest. The dot carried only "active", which the list derived from "the last
   * turn has an awaiting value" — and every turn ends with one, so every row was
   * a blue dot forever. */
  var SESSION_STATE_LABELS = {
    running: "\u6267\u884c\u4e2d",
    waiting: "\u7b49\u5f85\u786e\u8ba4",
    interrupted: "\u5df2\u4e2d\u65ad"
  };

  /* 会话来源标签：引擎只存 "im:wecom:<instance>" 这样的归属串，怎么显示是页面
   * 的事。侧栏一行已经有两个标签位，来源只需要两个字——完整归属串与来源侧会话
   * id 放悬停里，排查时能直接对回平台里的那段对话。 */
  var SOURCE_PLATFORMS = { wecom: "\u4f01\u5fae", feishu: "\u98de\u4e66" };

  function sourceLabel(source) {
    if (source === "meta") { return "@meta"; }
    var parts = String(source || "").split(":");
    if (parts[0] === "im") {
      return SOURCE_PLATFORMS[parts[1]] || parts[1] || "IM";
    }
    return source;
  }

  function sessionRow(session, activeID) {
    var title = renamedTitles[session.id] || session.title || "(\u672a\u547d\u540d)";
    var state = session.state || "done";
    var meta = el("div", { class: "meta" },
      session.turns + " \u8f6e \u00b7 " + tokenCount(session.tokens) + " \u00b7 " + relativeTime(session.updated_at));
    if (session.source) {
      var sourceTitle = session.source + (session.source_ref ? "\n" + session.source_ref : "");
      meta.appendChild(el("span", { class: "row-source", title: sourceTitle }, sourceLabel(session.source)));
    }
    if (SESSION_STATE_LABELS[state]) {
      meta.appendChild(el("span", { class: "row-state " + state }, SESSION_STATE_LABELS[state]));
    }
    var titleNode = el("div", { class: "title", title: session.title ? session.title : "" }, title);
    titleNode.addEventListener("dblclick", function (event) {
      event.preventDefault();
      event.stopPropagation();
      startTitleEdit(titleNode, session.id, session.title || "", function (value) {
        session.title = value;
        titleNode.setAttribute("title", value);
      });
    });
    var main = el("span", { class: "row-main" },
      titleNode,
      meta);
    return el("a", {
      class: "row" + (session.id === activeID ? " active" : "")
        + (session.archived ? " archived" : "")
        + (session.source === "meta" ? " row-meta" : ""),
      href: "/s/" + encodeURIComponent(session.id),
      "data-link": "1",
      "data-id": session.id,
      "data-state": state
    },
      el("span", { class: "dot " + state, title: SESSION_STATE_LABELS[state] || "\u5df2\u7ed3\u675f" }),
      main,
      archiveRowControl(session));
  }

  /* The sidebar row is the other place the name appears. Renaming in the header
   * updates it in place instead of refetching the list: the list is a derived
   * view, and one rename does not justify a request. */
  /* The list is fetched separately from the record, so a rename can land before
   * the rows exist: the new name is remembered and applied when they arrive. */
  var renamedTitles = {};

  function syncSidebarTitle(sessionID, title) {
    if (!title) { return; }
    renamedTitles[sessionID] = title;
    if (!sidebar) { return; }
    var row = sidebar.querySelector('.row[data-id="' + sessionID + '"]');
    if (!row) { return; }
    var node = row.querySelector(".title");
    if (!node) { return; }
    node.textContent = title;
    node.setAttribute("title", title);
  }

  /* The row shows the server's title. A session created moments ago has none
   * until its first turn is recorded, and the list is fetched once per page, so
   * the row keeps reading "（未命名）" until a reload. That first input is what
   * the server turns into the title, so write it into the row as it is sent. */
  function titleFromInput(text) {
    var s = String(text || "").replace(/\n/g, " ").replace(/^\s+|\s+$/g, "");
    var runes = Array.from(s);
    return runes.length <= 60 ? s : runes.slice(0, 60).join("") + "\u2026";
  }

  function setSidebarTitle(sessionID, input) {
    if (!sidebar || !sessionID) { return; }
    var row = sidebar.querySelector('.row[data-id="' + sessionID + '"]');
    if (!row) { return; }
    var node = row.querySelector(".title");
    /* Only a row the server has not named yet: a later input must not replace
     * the title the first one produced. */
    if (!node || node.textContent !== "(\u672a\u547d\u540d)") { return; }
    var title = titleFromInput(input);
    if (!title) { return; }
    node.textContent = title;
    node.setAttribute("title", title);
  }

  /* Archiving writes a marker beside the transcript, so the row only has to
   * move between the list and the collapsed section. The list is derived from
   * files, and refetching it for one row would drop the search term. */
  var sidebarRows = null;
  var sidebarArchive = null;
  var sidebarArchiveRows = null;
  var sidebarArchiveCount = null;

  function archiveRowControl(session) {
    var label = session.archived ? "\u53d6\u6d88\u5f52\u6863" : "\u5f52\u6863";
    /* The icon follows the action, not the place the row sits in: a row inside
       the archive list used to wear the archive icon, which reads as "archive
       this" and leaves no way back out. */
    var control = el("span", { class: "row-archive", role: "button", tabindex: "0",
      title: label, "aria-label": label }, icon(session.archived ? "unarchive" : "archive", true));
    function fire(event) {
      event.preventDefault();
      event.stopPropagation();
      setArchived(session, !session.archived);
    }
    control.addEventListener("click", fire);
    control.addEventListener("keydown", function (event) {
      if (event.key === "Enter" || event.key === " ") { fire(event); }
    });
    return control;
  }

  function setArchived(session, archived) {
    apiFetch("/api/sessions/archive", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ session_id: session.id, archived: archived })
    })
      .then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      })
      .then(function () {
        session.archived = archived;
        // Archiving ends a conversation's work: it neither needs a stream nor
        // deserves one of the six slots.
        if (archived) { forgetSession(session.id); }
        placeRow(session);
        updateArchiveCount();
      })
      .catch(function (error) {
        if (error && error.unauthorized) { return; }
        say("\u5f52\u6863\u5931\u8d25\uff1a" + error.message);
      });
  }

  function placeRow(session) {
    if (!sidebar) { return; }
    var target = session.archived ? sidebarArchiveRows : sidebarRows;
    if (!target) { return; }
    var old = sidebar.querySelector('.row[data-id="' + session.id + '"]');
    var active = old && old.classList.contains("active");
    var row = sessionRow(session, active ? session.id : "");
    // A row can arrive already running: the list is the first thing that knows.
    if (row.getAttribute("data-state") === "running") { scheduleRowPoll(); }
    if (session.archived) { target.appendChild(row); }
    else { target.insertBefore(row, target.firstChild); }
    if (old) { old.parentNode.removeChild(old); }
  }

  /* A session's state in the list comes from the server when the list loads and
   * from the event stream afterwards. Refetching the list on every turn would
   * drop the search term and reorder rows under the reader's cursor, so the row
   * is updated where it stands. */
  function applyRowState(sessionID, state) {
    var session = sessionIndex[sessionID];
    if (session) { session.state = state; }
    // Something is running: keep watching the list until nothing is.
    if (state === "running") { scheduleRowPoll(); }
    if (!sidebar) { return; }
    var row = sidebar.querySelector('.row[data-id="' + sessionID + '"]');
    if (!row) { return; }
    row.setAttribute("data-state", state);
    var dot = row.querySelector(".dot");
    if (dot) {
      dot.className = "dot " + state;
      dot.title = SESSION_STATE_LABELS[state] || "\u5df2\u7ed3\u675f";
    }
    var badge = row.querySelector(".row-state");
    if (!badge) { return; }
    if (SESSION_STATE_LABELS[state]) {
      badge.className = "row-state " + state;
      badge.textContent = SESSION_STATE_LABELS[state];
    } else {
      badge.parentNode.removeChild(badge);
    }
  }

  /* A conversation that is running somewhere else still has to show it here:
   * the row is the only place a reader can watch work they are not looking at.
   * Switching sessions closes that session's stream, so without this the badge
   * froze at whatever it said when they left — the turn finished, failed or
   * stopped, and the row kept claiming it was running.
   *
   * It asks the list instead of opening a stream per idle conversation: one
   * request every few seconds while something is running, and none at all once
   * nothing is. */
  var ROW_POLL_MS = 3000;
  var rowPollTimer = 0;

  /* Anything still running in the rail is reason enough to keep asking. Called
   * after the list is painted and after a single row is added, because those are
   * the two ways a running row can appear. */
  function syncRowPollFromSidebar() {
    if (!sidebar) { return; }
    if (sidebar.querySelector('.row[data-state="running"]')) { scheduleRowPoll(); }
  }

  function scheduleRowPoll() {
    if (rowPollTimer || document.visibilityState === "hidden") { return; }
    rowPollTimer = setTimeout(pollRowStates, ROW_POLL_MS);
  }

  function stopRowPoll() {
    if (!rowPollTimer) { return; }
    clearTimeout(rowPollTimer);
    rowPollTimer = 0;
  }

  /* ---------- watching sessions nobody is looking at ----------
   * Switching sessions closes the stream, so a row for a conversation that is
   * still working would freeze at whatever it said when the reader left. The
   * sidebar is the only place work they are not reading can be watched, so the
   * sessions they have opened keep a stream of their own — the most recent few,
   * not every session they have ever touched: each stream costs a channel sized
   * for that transcript, and a tab left open would accumulate them all day.
   *
   * One stream per row is the point: it turns the three-second poll into a
   * fallback for rows that are not watched, instead of the only source of
   * truth. */
  var WATCH_LIMIT = 6;
  var QUICK_POLL_MS = 800;
  var watchedOrder = [];
  var watchStops = {};
  var quickPollTimer = 0;

  function rememberSession(id) {
    if (!id) { return; }
    watchedOrder = watchedOrder.filter(function (item) { return item !== id; });
    watchedOrder.push(id);
    while (watchedOrder.length > WATCH_LIMIT) {
      stopWatching(watchedOrder.shift());
    }
    syncWatches();
  }

  function stopWatching(id) {
    var stop = watchStops[id];
    if (!stop) { return; }
    delete watchStops[id];
    stop();
  }

  function forgetSession(id) {
    watchedOrder = watchedOrder.filter(function (item) { return item !== id; });
    stopWatching(id);
  }

  function syncWatches() {
    var activeID = currentSessionID();
    watchedOrder.forEach(function (id) {
      var session = sessionIndex[id];
      // The session on screen has the rendering stream; a second one would just
      // repeat it. An archived or vanished session is not worth a connection.
      if (id === activeID || !session || session.archived) { stopWatching(id); return; }
      if (watchStops[id]) { return; }
      watchOne(id);
    });
  }

  function watchOne(id) {
    var session = sessionIndex[id] || {};
    watchStops[id] = subscribeLive(id, session.latest_seq || 0, function (event) {
      var type = String((event && event.type) || "");
      // A turn starting is the one transition the event itself states exactly.
      if (type.indexOf("turn.started") >= 0) { applyRowState(id, "running"); return; }
      // Everything else — finished, failed, waiting for a person — is what the
      // list derives from the whole log. Ask it now rather than at the next
      // poll, and keep one source of truth for what the badge says.
      scheduleQuickPoll();
    }, function () {
      // A stream that dropped is not an error here: the poll still covers the
      // row, and the next list request corrects it.
      delete watchStops[id];
    });
  }

  function scheduleQuickPoll() {
    if (quickPollTimer) { return; }
    quickPollTimer = setTimeout(function () {
      quickPollTimer = 0;
      pollRowStates();
    }, QUICK_POLL_MS);
  }

  function pollRowStates() {
    rowPollTimer = 0;
    if (!sidebar) { return; }
    apiFetch("/api/sessions")
      .then(function (response) {
        if (!response.ok) { throw new Error("HTTP " + response.status); }
        return response.json();
      })
      .then(function (data) {
        var running = false;
        (data.sessions || []).forEach(function (row) {
          var known = sessionIndex[row.id];
          var state = row.state || "done";
          // Only the change matters: rows that did not move keep their DOM.
          if (!known || known.state !== state) { applyRowState(row.id, state); }
          if (state === "running") { running = true; }
        });
        if (running) { scheduleRowPoll(); }
      })
      .catch(function () { scheduleRowPoll(); });
  }

  document.addEventListener("visibilitychange", function () {
    if (document.visibilityState === "hidden") {
      stopRowPoll();
      return;
    }
    // Coming back to a tab that was watching something: ask once now rather than
    // waiting out the interval that was cleared.
    if (Object.keys(sessionIndex).some(function (id) { return sessionIndex[id].state === "running"; })) {
      pollRowStates();
    }
  });

  /* A session this page created has no row until the list is refetched. Its
   * first turn is when the reader expects to see it, so the row is built from
   * what the stream already said and refined when the list next lands. */
  function ensureSessionRow(sessionID) {
    if (!sidebar || !sessionID) { return; }
    if (sidebar.querySelector('.row[data-id="' + sessionID + '"]')) { return; }
    var session = sessionIndex[sessionID] || {
      id: sessionID,
      title: "",
      state: "running",
      turns: 0,
      tokens: 0,
      updated_at: new Date().toISOString()
    };
    sessionIndex[sessionID] = session;
    placeRow(session);
  }

  function updateArchiveCount() {
    if (!sidebarArchive || !sidebarArchiveRows || !sidebarArchiveCount) { return; }
    var count = sidebarArchiveRows.querySelectorAll(".row").length;
    sidebarArchiveCount.textContent = String(count);
    sidebarArchive.classList.toggle("hidden", count === 0);
    if (count === 0) {
      sidebarArchiveRows.classList.add("hidden");
      var toggle = sidebarArchive.querySelector(".archive-toggle");
      if (toggle) { toggle.setAttribute("aria-expanded", "false"); }
    }
  }

  function applySidebarFilter(rows, keyword) {
    var needle = String(keyword || "").trim().toLowerCase();
    Array.prototype.forEach.call(rows.querySelectorAll(".row"), function (row) {
      var haystack = (row.textContent + " " + (row.getAttribute("data-id") || "")).toLowerCase();
      var hit = needle === "" || haystack.indexOf(needle) >= 0;
      row.classList.toggle("hidden", !hit);
    });
  }

  function updateSidebarActive(activeID) {
    if (!sidebar) { return; }
    Array.prototype.forEach.call(sidebar.querySelectorAll(".row"), function (row) {
      var isActive = row.getAttribute("href") === "/s/" + encodeURIComponent(activeID);
      row.classList.toggle("active", isActive);
    });
  }

  /* The configuration entry sits at the bottom, away from the list it does not
   * act on: it opens the server's own settings, not a session. */
  /* The build this page was served from, asked for once and kept. A source
   * build reports dev/unknown, which would make a working page look like an
   * unconfigured install, so only a named build earns the row. */
  var serveVersion = "";
  function loadServeVersion(slot) {
    apiFetch("/api/health").then(function (response) {
      return response.ok ? response.json() : null;
    }).then(function (body) {
      var version = String((body && body.version) || "").trim();
      var lowered = version.toLowerCase();
      if (!version || lowered === "dev" || lowered === "unknown") { return; }
      serveVersion = "v" + version;
      slot.textContent = serveVersion;
      slot.classList.remove("hidden");
    }).catch(function () {
      // The footer is worth nothing when the answer does not arrive.
    });
  }

  /* ---------- preview panel: the shell's third column ---------- */
  /* Opened by a target rather than by a route, so switching views leaves it
   * alone: only #app is repainted. This stage renders the chrome — header, drag
   * handle, empty state — and no viewer. Content arrives with the read protocol
   * (meta / slice / raw) in the next step. */
  var PREVIEW_WIDTH_KEY = "heron.preview.width";
  // open is the reader's intent, not the panel's visibility: it survives a
  // session switch so a panel closed in A does not come back in B.
  var previewState = { target: null, opener: null, open: null,
    cleanup: null, codeText: "", imageSeq: null };
  var previewPagehideBound = false;

  function previewPanel() { return document.getElementById("preview"); }

  function previewWidth() {
    try {
      var saved = parseInt(window.localStorage.getItem(PREVIEW_WIDTH_KEY) || "", 10);
      if (saved > 0) { return saved; }
    } catch (error) { /* storage disabled */ }
    return 392;
  }

  function setPreviewWidth(px) {
    var clamped = Math.max(320, Math.min(px, Math.round(window.innerWidth * 0.7)));
    document.documentElement.style.setProperty("--preview-w", clamped + "px");
    try { window.localStorage.setItem(PREVIEW_WIDTH_KEY, String(clamped)); } catch (error) { /* ignore */ }
  }

  function previewBaseName(path) {
    var parts = String(path || "").split("/").filter(Boolean);
    return parts.length ? parts[parts.length - 1] : String(path || "");
  }

  function previewAction(name, label, onClick, extra) {
    var button = el("button", { type: "button", class: "iconbtn" + (extra ? " " + extra : ""),
      title: label, "aria-label": label }, icon(name, true));
    if (onClick) { button.addEventListener("click", onClick); } else { button.disabled = true; }
    return button;
  }

  /* Re-read what the panel is showing: the file's first window, or the
   * directory list. The label says 重新读取 rather than 刷新 because nothing is
   * cached — it repeats the request. */
  function previewReload() {
    if (previewState.target && previewState.target.path) {
      openPreview(previewState.target, { focus: false });
      return;
    }
    var root = previewState.root ? previewState.root.path : ".";
    loadPreviewDir(previewState.dir || root);
  }

  /* The bytes come back through apiFetch because the token lives in a header: a
   * plain navigation to the raw URL would arrive without it. Hence blob + a
   * temporary anchor rather than setting location. */
  function previewDownload(path) {
    apiFetch("/api/preview/raw?path=" + encodeURIComponent(path)).then(function (response) {
      if (!response.ok) {
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      }
      return response.blob();
    }).then(function (blob) {
      var url = URL.createObjectURL(blob);
      var link = el("a", { href: url, download: previewBaseName(path) });
      document.body.appendChild(link);
      link.click();
      link.remove();
      setTimeout(function () { URL.revokeObjectURL(url); }, 4000);
    }).catch(function (error) {
      var body = document.querySelector("#preview .p-body");
      if (body) {
        body.appendChild(el("div", { class: "p-error" },
          "\u4e0b\u8f7d\u5931\u8d25\uff1a" + (error.message || error)));
      }
    });
  }

  function previewHead(target) {
    var path = target.path || "";
    /* copyText() writes "已复制" into its button when given one, which would
     * erase an icon-only control. The feedback here is the label in the title
     * plus a colour flash, so the mark survives the copy. */
    var copyButton = previewAction("copy", "\u590d\u5236\u8def\u5f84", path ? function () {
      copyText(path);
      copyButton.classList.add("is-copied");
      copyButton.title = "\u5df2\u590d\u5236";
      setTimeout(function () {
        copyButton.classList.remove("is-copied");
        copyButton.title = "\u590d\u5236\u8def\u5f84";
      }, 1200);
    } : null);
    return el("div", { class: "p-head" },
      icon(target.kind === "folder" ? "folder" : (target.kind === "image" ? "image" : "file")),
      el("div", { class: "p-titles" },
        el("span", { class: "fname", title: path || "\u672a\u6253\u5f00\u6587\u4ef6" },
          target.name || (path ? previewBaseName(path) : "\u672a\u6253\u5f00\u6587\u4ef6")),
        path ? el("span", { class: "fpath", title: path }, path) : null),
      el("div", { class: "p-actions" },
        previewState.root ? previewAction("folder", "\u56de\u5230\u76ee\u5f55", function () {
          loadPreviewDir(previewState.dir || previewState.root.path);
        }) : null,
        copyButton,
        previewAction("refresh", "\u91cd\u65b0\u8bfb\u53d6", previewReload),
        path ? previewAction("download", "\u4e0b\u8f7d\u8fd9\u4e2a\u6587\u4ef6", function () {
          previewDownload(path);
        }) : null,
        previewAction("close", "\u5173\u95ed\u9762\u677f\uff08Esc\uff09", function () { closePreview(); }, "p-close")));
  }

  /* The body is one window of the file, not the file: the answer carries its own
   * position, so "more" is the next request rather than a bigger one. */
  function previewBody(target) {
    var body = el("div", { class: "p-body" });
    /* A file view says where it came from. The folder mark in the header is the
     * only other way back, and an icon with no label is a guess. */
    if (previewState.dir) {
      var back = el("button", { type: "button", class: "p-crumb", title: "\u56de\u5230 " + previewState.dir },
        icon("back", true), el("span", { class: "nm" }, previewDirName(previewState.dir)));
      back.addEventListener("click", function () { loadPreviewDir(previewState.dir); });
      body.appendChild(back);
    }
    var holder = el("div", { class: "p-body-inner" },
      el("div", { class: "p-loading" }, "\u8bfb\u53d6\u4e2d\u2026"));
    body.appendChild(holder);
    loadPreviewInto(holder, target, 1);
    return body;
  }

  /* The panel with nothing open. A transcript may never mention a path — a
   * question, an error, an approval — and the reader still wants to look at a
   * file. This is where a path can be named without one. */
  /* The panel walks a tree instead of asking for a path: nobody remembers the
   * shape of a directory they have not seen, and a typed path is a guess the
   * reader has to verify by failing. */
  /* The panel belongs to the conversation it was opened in. One shared key made
   * A's directory show up while reading B, and coming back to A found B's — so
   * the place is stored per session, and a session that never opened the panel
   * opens without it. */
  var PREVIEW_PLACE_PREFIX = "heron.preview.place:";

  /* The id comes from the address bar, not from the module's active session:
   * route() restores the panel before it renders the record, so the active
   * session still names the conversation the reader just left. */
  function previewSessionFromPath() {
    var match = location.pathname.match(/^\/s\/(.+)$/);
    return match ? decodeURIComponent(match[1]) : "";
  }

  function previewPlaceKey() {
    var sid = previewSessionFromPath();
    return sid ? PREVIEW_PLACE_PREFIX + sid : "";
  }

  function previewPlace() {
    var key = previewPlaceKey();
    if (!key) { return null; }
    try {
      return JSON.parse(window.localStorage.getItem(key) || "null");
    } catch (error) {
      return null;
    }
  }

  var PREVIEW_CLOSED_PREFIX = "heron.preview.closed:";

  function previewClosedKey() {
    var sid = previewSessionFromPath();
    return sid ? PREVIEW_CLOSED_PREFIX + sid : "";
  }

  /* "What the panel showed" and "is it open" are two different facts. The place
   * outlives a close — the 文件 button goes back to it — while the open state must
   * not: a refresh resets the module and would otherwise read the remembered file
   * as a reason to show it again. */
  function previewWasClosed() {
    var key = previewClosedKey();
    if (!key) { return false; }
    try {
      return window.localStorage.getItem(key) === "1";
    } catch (error) {
      return false;
    }
  }

  function rememberPreviewClosed(closed) {
    var key = previewClosedKey();
    if (!key) { return; }
    try {
      window.localStorage.setItem(key, closed ? "1" : "0");
    } catch (error) { /* storage disabled */ }
  }

  function rememberPreviewPlace(place) {
    var key = previewPlaceKey();
    if (!key) { return; }
    try {
      window.localStorage.setItem(key, JSON.stringify(place));
    } catch (error) { /* storage disabled */ }
  }

  function previewDirName(dir) {
    var value = String(dir || "");
    // The workspace root is spelled "." in every request; as a title it reads
    // like a placeholder, so the root's own name stands in for it.
    if (value === "." || value === "" || value === "/") {
      return (previewState.root && previewState.root.name) || "/";
    }
    var parts = value.split("/").filter(Boolean);
    return parts.length ? parts[parts.length - 1] : "/";
  }

  function previewJoin(dir, name) {
    if (/^\//.test(dir)) { return dir.replace(/\/+$/, "") + "/" + name; }
    if (dir === "." || dir === "") { return name; }
    return dir.replace(/\/+$/, "") + "/" + name;
  }

  function previewParent(dir) {
    var root = previewState.root ? previewState.root.path : ".";
    if (dir === root) { return root; }
    var trimmed = String(dir).replace(/\/+$/, "");
    var cut = trimmed.lastIndexOf("/");
    if (cut <= 0) { return root; }
    var parent = trimmed.slice(0, cut);
    return parent || root;
  }

  /* A link wins over memory (it names a place explicitly); otherwise the
   * session's own place decides, and a session without one opens no panel. */
  function restorePreviewPanel(wantedPreview, wantedDir) {
    if (wantedPreview) {
      openPreview({ kind: "file", path: wantedPreview, name: previewBaseName(wantedPreview) },
        { focus: false });
      return;
    }
    if (wantedDir) {
      openPreviewBrowser(wantedDir);
      return;
    }
    /* Closing the panel is a decision about this conversation, and it outranks
     * what the panel last showed: reopening it on the next visit made "关闭" mean
     * "hide until I come back", which is not what closing means. The remembered
     * place still drives the 文件 button (openPreviewBrowser), which is a request
     * to look at something — the opposite of closing. */
    if (previewState.open === false || previewWasClosed()) {
      closePreview(true);
      return;
    }
    var place = previewPlace();
    if (place && place.file) {
      // The crumb line needs to know which directory the file came from, and
      // that is part of what the session remembered.
      previewState.dir = place.dir || "";
      openPreview({ kind: "file", path: place.file, name: previewBaseName(place.file) },
        { focus: false });
      return;
    }
    if (place && place.dir) {
      openPreviewBrowser(place.dir);
      return;
    }
    /* No memory for this conversation. If the reader left the panel open, it
     * stays open at the root — a session they have not used yet is not a reason
     * for the panel to vanish. If they closed it, closed is what they meant and
     * it stays closed across the switch. */
    if (previewState.open === true) {
      if (!previewState.root) { previewState.root = { name: "workspace", path: "." }; }
      loadPreviewDir(previewState.root.path, { rememberPlace: false });
      return;
    }
    closePreview(true);
  }

  function openPreviewBrowser(initialDir, options) {
    var panel = previewPanel();
    if (!panel) { return; }
    if (!previewPagehideBound) {
      /* A reload is the one exit that does not pass through closePreview, so the
       * list offset is saved here too — bound once, on the first open. */
      previewPagehideBound = true;
      window.addEventListener("pagehide", saveCurrentListScroll);
    }
    previewState.target = null;
    previewState.opener = document.activeElement;
    previewState.open = true;
    rememberPreviewClosed(false);
    panel.hidden = false;
    setPreviewWidth(previewWidth());
    apiFetch("/api/preview/roots").then(function (response) {
      return response.ok ? response.json() : { roots: [] };
    }).then(function (data) {
      var roots = (data && data.roots) || [];
      var place = previewPlace();
      // The panel walks the workspace itself. The other granted roots stay
      // reachable through paths a reply names; there is no picker, so a
      // remembered place must not strand the reader in one of them.
      var root = roots[0] || { name: "workspace", path: "." };
      previewState.root = root;
      var dir = initialDir || (place && place.root === root.path && place.dir ? place.dir : root.path);
      /* The panel is not only a directory browser: a reader who left it on a file
       * expects that file back, not the directory it lives in. */
      if (!initialDir && place && place.root === root.path && place.file) {
        openPreview({
          path: place.file,
          kind: "file",
          name: previewBaseName(place.file),
        }, { focus: false });
        return;
      }
      loadPreviewDir(dir, options);
    }).catch(function (error) {
      clear(panel);
      panel.appendChild(previewHandle());
      panel.appendChild(previewHead({ kind: "file", name: "", path: "" }));
      panel.appendChild(el("div", { class: "p-body" },
        el("div", { class: "p-error" }, "\u65e0\u6cd5\u8bfb\u53d6\u76ee\u5f55\uff1a" + (error.message || error))));
    });
  }

  function loadPreviewDir(dir, options) {
    var panel = previewPanel();
    /* Every navigation rebuilds the list, so the offset of the one being left is
     * saved first: a scroll followed by a click within the debounce window would
     * otherwise be lost, and a directory read back from the "up" button would
     * start at the top. */
    var previousList = panel ? panel.querySelector(".p-list") : null;
    if (previousList && previousList.dataset.dir) {
      savePreviewPosition(previewListPlace(previousList.dataset.dir), { scroll: previousList.scrollTop });
    }
    clear(panel);
    panel.appendChild(previewHandle());
    panel.appendChild(previewHead({ kind: "folder", name: previewDirName(dir), path: dir }));
    var body = el("div", { class: "p-body" });
    var list = el("div", { class: "p-list" }, el("div", { class: "p-loading" }, "\u8bfb\u53d6\u4e2d\u2026"));
    /* Saving inside the click handler is too late: focusing the row scrolls the
     * list to bring it into view, so scrollTop has already changed by then.
     * mousedown runs before that default action. */
    list.addEventListener("mousedown", saveCurrentListScroll, true);
    body.appendChild(list);
    panel.appendChild(body);
    /* Only a navigation the reader made belongs in the address. A panel that
     * opened because another session had one must not leave a parameter behind,
     * or a refresh opens a panel that was never asked for. */
    if (!options || options.rememberPlace !== false) {
      syncPreviewURL("", dir);
    } else {
      syncPreviewURL("", "");
    }
    apiFetch("/api/preview/list?path=" + encodeURIComponent(dir)).then(function (response) {
      if (!response.ok) {
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      }
      return response.json();
    }).then(function (data) {
      clear(list);
      renderDirRows(list, data);
      previewState.dir = data.path || dir;
      var restore = trackListScroll(list, previewState.dir);
      if (restore) { list.scrollTop = restore; }
      if (!options || options.rememberPlace !== false) {
        rememberPreviewPlace({
          root: previewState.root ? previewState.root.path : ".",
          dir: previewState.dir,
          file: "",
        });
      }
    }).catch(function (error) {
      var root = previewState.root ? previewState.root.path : ".";
      if (dir !== root) {
        // A remembered or link-supplied directory can go stale; the root is the
        // one place a browse is guaranteed to land.
        loadPreviewDir(root);
        return;
      }
      clear(list);
      list.appendChild(el("div", { class: "p-error" }, "\u65e0\u6cd5\u8bfb\u53d6\uff1a" + (error.message || error)));
    });
  }

  function renderDirRows(list, data) {
    var dir = data.path || ".";
    var root = previewState.root ? previewState.root.path : ".";
    if (dir !== root && dir !== ".") {
      var up = el("button", { type: "button", class: "p-row p-up" },
        icon("back", true), el("span", { class: "nm" }, "\u4e0a\u4e00\u7ea7"));
      up.addEventListener("click", function () { loadPreviewDir(previewParent(dir)); });
      list.appendChild(up);
    }
    var entries = data.entries || [];
    if (!entries.length) {
      list.appendChild(el("div", { class: "p-loading" }, "\uff08\u7a7a\u76ee\u5f55\uff09"));
      return;
    }
    var dirForJoin = dir;
    previewState.imageSeq = {
      dir: dir,
      paths: entries.filter(function (entry) { return entry.kind === "image"; })
        .map(function (entry) { return previewJoin(dirForJoin, entry.name); })
    };
    entries.forEach(function (entry) {
      var row = el("button", { type: "button", class: "p-row" + (entry.dir ? " dir" : "") },
        icon(entry.dir ? "folder" : "file", true),
        el("span", { class: "nm" }, entry.name),
        entry.dir ? null : el("span", { class: "sz" }, humanSize(entry.size)));
      row.addEventListener("click", function () {
        var child = previewJoin(dir, entry.name);
        if (entry.dir) {
          loadPreviewDir(child);
          return;
        }
        openPreview({ kind: "file", path: child, name: entry.name });
      });
      list.appendChild(row);
    });
  }

  /* ---------- position memory ---------- */
  var PREVIEW_POS_PREFIX = "heron.preview.pos:";
  var PREVIEW_POS_LIMIT = 30;

  function previewPositions() {
    var key = previewSessionFromPath();
    if (!key) { return {}; }
    try {
      return JSON.parse(window.localStorage.getItem(PREVIEW_POS_PREFIX + key) || "{}") || {};
    } catch (error) {
      return {};
    }
  }

  function previewPosition(path) {
    return previewPositions()[path] || null;
  }

  function savePreviewPosition(path, value) {
    var key = previewSessionFromPath();
    if (!key || !path) { return; }
    var all = previewPositions();
    all[path] = Object.assign({}, all[path] || {}, { at: Date.now() }, value || {});
    var names = Object.keys(all);
    if (names.length > PREVIEW_POS_LIMIT) {
      names.sort(function (a, b) { return (all[a].at || 0) - (all[b].at || 0); });
      names.slice(0, names.length - PREVIEW_POS_LIMIT).forEach(function (name) { delete all[name]; });
    }
    try {
      window.localStorage.setItem(PREVIEW_POS_PREFIX + key, JSON.stringify(all));
    } catch (error) { /* storage disabled */ }
  }

  /* A directory keeps its own offset, separated from a file's line by a prefix:
   * "a/b" and "list:a/b" are different places even though both are paths. */
  function previewListPlace(dir) {
    return "list:" + String(dir || ".");
  }

  /* trackListScroll records which directory a list belongs to and returns the
   * offset to restore once the rows are rendered.
   *
   * The offset is saved at the moments the list is about to disappear — a
   * navigation, a close, or the page going away — rather than from a scroll
   * listener. A debounced listener outlives the node it belongs to: a navigation
   * detaches the list, a detached node reports scrollTop 0, and that zero then
   * overwrites the offset the navigation had just saved. */
  function trackListScroll(list, dir) {
    list.dataset.dir = dir;
    var saved = previewPosition(previewListPlace(dir));
    return saved && typeof saved.scroll === "number" ? saved.scroll : 0;
  }

  function saveCurrentListScroll() {
    var panel = previewPanel();
    var list = panel ? panel.querySelector(".p-list") : null;
    if (list && list.dataset.dir) {
      savePreviewPosition(previewListPlace(list.dataset.dir), { scroll: list.scrollTop });
    }
  }

  function previewDirOf(path) {
    var value = String(path || "");
    var cut = value.lastIndexOf("/");
    if (cut <= 0) { return "."; }
    return value.slice(0, cut);
  }

  /* ---------- text size ---------- */
  /* One number for the whole panel, remembered across sessions: how large code
   * should be depends on the reader's screen, not on which file is open. */
  var PREVIEW_FONT_KEY = "heron.preview.font";
  var PREVIEW_FONT_DEFAULT = window.matchMedia && window.matchMedia("(pointer: coarse)").matches ? 14 : 13;
  var PREVIEW_FONT_MIN = 11;
  var PREVIEW_FONT_MAX = 19;

  function previewFontSize() {
    try {
      var saved = parseInt(window.localStorage.getItem(PREVIEW_FONT_KEY) || "", 10);
      if (saved >= PREVIEW_FONT_MIN && saved <= PREVIEW_FONT_MAX) { return saved; }
    } catch (error) { /* storage disabled */ }
    return PREVIEW_FONT_DEFAULT;
  }

  function applyPreviewFont(size) {
    var clamped = Math.max(PREVIEW_FONT_MIN, Math.min(PREVIEW_FONT_MAX, size));
    document.documentElement.style.setProperty("--preview-code-size", clamped + "px");
    try {
      window.localStorage.setItem(PREVIEW_FONT_KEY, String(clamped));
    } catch (error) { /* storage disabled */ }
    var label = document.querySelector(".p-fontsize");
    if (label) { label.textContent = String(clamped); }
  }

  function previewFontControls() {
    var group = el("span", { class: "p-font" });
    var smaller = el("button", { type: "button", class: "p-fontstep",
      title: "\u7f29\u5c0f\u5b57\u53f7\uff08Ctrl+-\uff09" }, "A\u2212");
    var value = el("span", { class: "p-fontsize", title: "\u4ee3\u7801\u5b57\u53f7" },
      String(previewFontSize()));
    var larger = el("button", { type: "button", class: "p-fontstep",
      title: "\u653e\u5927\u5b57\u53f7\uff08Ctrl++\uff09" }, "A+");
    smaller.addEventListener("click", function () { applyPreviewFont(previewFontSize() - 1); });
    larger.addEventListener("click", function () { applyPreviewFont(previewFontSize() + 1); });
    group.appendChild(smaller);
    group.appendChild(value);
    group.appendChild(larger);
    return group;
  }

  /* ---------- display formatting ---------- */
  /* A layout is a view: the server never writes, and the toggle is remembered
   * per file because a reader who wants minified JSON expanded wants it again
   * next time, and one who wants exact bytes wants those. */
  function previewFormatDefault(path) {
    return /\.json$/i.test(String(path || ""));
  }

  function previewFormatEnabled(path) {
    var place = previewPosition(path);
    if (place && typeof place.format === "boolean") { return place.format; }
    return previewFormatDefault(path);
  }

  function previewFormatToggle(target, active, reason) {
    var button = el("button", { type: "button", class: "p-more" },
      active ? "\u539f\u59cb" : "\u683c\u5f0f\u5316");
    button.title = active ? "\u6309\u6587\u4ef6\u539f\u6837\u663e\u793a" : "\u6309\u9605\u8bfb\u7248\u5f0f\u663e\u793a\uff08\u4e0d\u4fee\u6539\u6587\u4ef6\uff09";
    if (reason) { button.title = reason; }
    button.addEventListener("click", function () {
      savePreviewPosition(target.path, { format: !active });
      openPreview(previewState.target, { focus: false });
    });
    return button;
  }

  /* ---------- highlighting ---------- */
  var PREVIEW_LANG = {
    go: "go", js: "javascript", mjs: "javascript", cjs: "javascript", jsx: "javascript",
    ts: "typescript", tsx: "typescript", json: "json", yaml: "yaml", yml: "yaml",
    toml: "ini", ini: "ini", md: "markdown", markdown: "markdown",
    sh: "bash", bash: "bash", zsh: "bash", css: "css", scss: "scss",
    html: "xml", htm: "xml", xml: "xml", svg: "xml", vue: "xml",
    py: "python", rb: "ruby", rs: "rust", java: "java", kt: "kotlin",
    swift: "swift", php: "php", sql: "sql", c: "c", h: "c",
    cc: "cpp", cpp: "cpp", hpp: "cpp"
  };

  function previewLanguage(path) {
    var name = String(path || "").toLowerCase();
    var cut = name.lastIndexOf(".");
    if (cut < 0) { return ""; }
    return PREVIEW_LANG[name.slice(cut + 1)] || "";
  }

  /* Highlighted once per window and never split per line: a block comment or a
   * template string produces spans that cross lines, and a per-line split would
   * leave them open and paint the rest of the file in one colour. The gutter is
   * a separate column for exactly this reason. */
  function previewHighlight(text, path) {
    var language = previewLanguage(path);
    if (!window.hljs || !language || !text) { return ""; }
    try {
      return window.hljs.highlight(text, { language: language, ignoreIllegals: true }).value;
    } catch (error) {
      return "";
    }
  }

  /* ---------- viewers ---------- */
  function previewCodeLineHeight(scroll) {
    var pre = scroll.querySelector(".p-pre");
    if (!pre) { return 20; }
    var value = parseFloat(window.getComputedStyle(pre).lineHeight);
    return value > 0 ? value : 20;
  }

  function mountCodeView(host, target, data) {
    previewState.codeText = data.content || "";
    renderCodeWindow(host, target, data, "initial");
    var scroll = host.querySelector(".p-code");
    if (scroll) { trackCodeScroll(scroll, target, data); }
    return null;
  }

  function renderCodeWindow(host, target, data, mode) {
    var previous = host.querySelector(".p-code");
    var keep = previous ? previous.scrollTop : 0;
    clear(host);

    var scroll = el("div", { class: "p-code" });
    var gutter = el("div", { class: "p-gutter", "aria-hidden": "true" });
    var pre = el("pre", { class: "p-pre" });
    var code = el("code", null);
    var text = String(data.content || "");
    var lines = text.split("\n");
    // A trailing newline terminates the last line; it does not open another.
    if (lines.length && lines[lines.length - 1] === "") { lines.pop(); }
    // The gutter is one <pre> of numbers, not one element per line: row heights
    // and a fractionally tall line-height disagree by a subpixel per line, and
    // over four hundred lines that is visible drift. Same font, same line
    // height, same advance — always aligned, at any size.
    var numbers = [];
    lines.forEach(function (_, index) {
      numbers.push(String(data.line_start + index));
    });
    gutter.textContent = numbers.join("\n");
    var html = previewHighlight(text, target.path);
    if (html) { code.innerHTML = html; } else { code.textContent = text; }
    pre.appendChild(code);
    scroll.appendChild(gutter);
    scroll.appendChild(pre);
    host.appendChild(scroll);
    if (!lines.length) { host.appendChild(el("div", { class: "p-loading" }, "\uff08\u7a7a\u6587\u4ef6\uff09")); }
    host.appendChild(buildCodeFooter(host, target, data));

    if (mode === "initial" && !restoreCodeScroll(scroll, target, data)) {
      scroll.scrollTop = keep;
    } else if (mode !== "initial") {
      scroll.scrollTop = keep;
    }
  }

  function buildCodeFooter(host, target, data) {
    var foot = el("div", { class: "p-foot" });
    foot.appendChild(el("span", { class: "pos" },
      "\u884c " + data.line_start + "\u2013" + data.line_end + " / " + data.total_lines));
    foot.appendChild(el("span", { class: "size" }, humanSize(data.total_bytes)));
    foot.appendChild(previewFontControls());
    if (data.formatted) {
      foot.appendChild(el("span", { class: "p-badge" },
        "\u5df2\u683c\u5f0f\u5316 \u00b7 \u539f\u59cb " + data.source_lines + " \u884c"));
      foot.appendChild(previewFormatToggle(target, true));
    } else if (data.format_available) {
      foot.appendChild(previewFormatToggle(target, false, data.format_error));
    }
    if (data.line_end < data.total_lines) {
      var more = el("button", { type: "button", class: "p-more" }, "\u7ee7\u7eed\u8bfb\u53d6");
      more.addEventListener("click", function () {
        more.disabled = true;
        appendCodeWindow(host, target, data);
      });
      foot.appendChild(more);
    }
    return foot;
  }

  function appendCodeWindow(host, target, data) {
    var scroll = host.querySelector(".p-code");
    var keep = scroll ? scroll.scrollTop : 0;
    apiFetch("/api/preview?path=" + encodeURIComponent(target.path) +
      "&line_start=" + (data.line_end + 1)).then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    }).then(function (next) {
      previewState.codeText = (previewState.codeText || "") + (next.content || "");
      renderCodeWindow(host, target, {
        content: previewState.codeText,
        line_start: 1,
        line_end: next.line_end,
        total_lines: next.total_lines,
        total_bytes: next.total_bytes,
        truncated: next.truncated
      }, "append");
      var after = host.querySelector(".p-code");
      if (after) { after.scrollTop = keep; }
    }).catch(function (error) {
      host.appendChild(el("div", { class: "p-error" },
        "\u65e0\u6cd5\u8bfb\u53d6\uff1a" + (error.message || error)));
    });
  }

  function restoreCodeScroll(scroll, target, data) {
    var place = previewPosition(target.path);
    if (!place || !place.line) { return false; }
    // A file that changed size has different line numbers; the remembered one
    // would point at the wrong place, so it is dropped rather than trusted.
    if (place.size && data.total_bytes && place.size !== data.total_bytes) { return false; }
    if (place.line <= data.line_start || place.line > data.line_end) { return false; }
    scroll.scrollTop = (place.line - data.line_start) * previewCodeLineHeight(scroll);
    return true;
  }

  function trackCodeScroll(scroll, target, data) {
    var timer = null;
    scroll.addEventListener("scroll", function () {
      if (timer) { return; }
      timer = setTimeout(function () {
        timer = null;
        var line = data.line_start + Math.round(scroll.scrollTop / previewCodeLineHeight(scroll));
        savePreviewPosition(target.path, { line: line, size: data.total_bytes });
      }, 250);
    }, { passive: true });
  }

  function mountBinaryView(host, target) {
    clear(host);
    host.appendChild(el("div", { class: "p-empty" },
      icon("file"),
      el("div", { class: "h" }, "\u8fd9\u662f\u4e8c\u8fdb\u5236\u6587\u4ef6"),
      el("div", { class: "d" }, "\u9762\u677f\u53ea\u6e32\u67d3\u6587\u672c\uff1b\u7528\u5934\u90e8\u7684\u4e0b\u8f7d\u6309\u94ae\u53d6\u539f\u6587\u4ef6\u3002"),
      el("code", null, target.path)));
    return null;
  }

  function ensureImageSequence(target) {
    var dir = previewDirOf(target.path);
    if (previewState.imageSeq && previewState.imageSeq.dir === dir) { return Promise.resolve(); }
    return apiFetch("/api/preview/list?path=" + encodeURIComponent(dir)).then(function (response) {
      return response.ok ? response.json() : { entries: [] };
    }).then(function (data) {
      var base = data.path || dir;
      var paths = (data.entries || []).filter(function (entry) {
        return entry.kind === "image";
      }).map(function (entry) {
        return previewJoin(base, entry.name);
      });
      if (paths.indexOf(target.path) < 0) { paths.push(target.path); }
      previewState.imageSeq = { dir: base, paths: paths };
    }).catch(function () {
      previewState.imageSeq = { dir: dir, paths: [target.path] };
    });
  }

  /* The picture alone, over everything, closed by click or Esc.
   *
   * The panel keeps its own steps (← / →) and its own size toggle; this is only
   * "show me this one, big". One viewer at a time: a second double-click replaces
   * the first rather than stacking overlays. */
  function openPhotoViewer(url, name, width, height) {
    var existing = document.querySelector(".photo-viewer");
    if (existing) { existing.remove(); }

    var meta = name;
    if (width && height) { meta = name + "  " + width + " \u00d7 " + height; }
    var viewer = el("div", { class: "photo-viewer", role: "dialog", "aria-modal": "true",
      title: "\u5173\u95ed\uff08Esc\uff09" },
      el("img", { src: url, alt: name }),
      el("div", { class: "photo-meta" }, meta));

    function close() {
      viewer.remove();
      document.removeEventListener("keydown", onKey, true);
    }
    /* Capture, so Esc closes the picture and not the panel behind it. */
    function onKey(event) {
      if (event.key !== "Escape") { return; }
      event.preventDefault();
      event.stopPropagation();
      close();
    }
    viewer.addEventListener("click", close);
    document.addEventListener("keydown", onKey, true);
    document.body.appendChild(viewer);
  }

  /* One image at a time, with its neighbours in the same directory. The step
   * wraps: the last image leads back to the first, because a directory of
   * screenshots is a set to leaf through, not a list with two dead ends. */
  function mountImageView(host, target) {
    clear(host);
    var images = (previewState.imageSeq && previewState.imageSeq.paths) || [target.path];
    var index = images.indexOf(target.path);
    if (index < 0) { index = 0; }
    var cache = {};

    var bar = el("div", { class: "p-imgbar" });
    var back = el("button", { type: "button", class: "p-imgstep", title: "\u4e0a\u4e00\u5f20\uff08\u2190\uff09" },
      icon("back", true));
    var counter = el("span", { class: "p-imgcount" });
    var size = el("span", { class: "p-imgsize" });
    var forward = el("button", { type: "button", class: "p-imgstep next", title: "\u4e0b\u4e00\u5f20\uff08\u2192\uff09" },
      icon("back", true));
    /* Full screen is a deliberate choice, not what a click on the image means.
     * Typing on an image is how a reader asks for 1:1; lifting it out of the
     * panel is a different intent and gets a control of its own. */
    var expand = el("button", { type: "button", class: "p-imgstep", title: "\u5168\u5c4f\u67e5\u770b" },
      icon("external", true));
    expand.addEventListener("click", function () {
      var picture = stage.querySelector(".p-img");
      if (!picture) { return; }
      openPhotoViewer(picture.src, picture.alt || "", picture.naturalWidth, picture.naturalHeight);
    });
    var stage = el("div", { class: "p-stage" });
    bar.appendChild(back);
    bar.appendChild(counter);
    bar.appendChild(size);
    bar.appendChild(forward);
    bar.appendChild(expand);
    host.appendChild(bar);
    host.appendChild(stage);

    function loadImage(path) {
      if (!cache[path]) {
        cache[path] = apiFetch("/api/preview/raw?path=" + encodeURIComponent(path)).then(function (response) {
          if (!response.ok) { throw new Error("HTTP " + response.status); }
          return response.blob();
        }).then(function (blob) {
          return URL.createObjectURL(blob);
        });
      }
      return cache[path];
    }

    function show(path) {
      clear(stage);
      stage.appendChild(el("div", { class: "p-loading" }, "\u8bfb\u53d6\u4e2d\u2026"));
      loadImage(path).then(function (url) {
        clear(stage);
        var image = el("img", { src: url, alt: previewBaseName(path), class: "p-img" });
        // A 64px icon in an 800px panel looks like a broken image until its size
        // is stated; the label and the frame say "this is the whole picture".
        image.addEventListener("load", function () {
          size.textContent = image.naturalWidth + " \u00d7 " + image.naturalHeight;
        });
        image.addEventListener("click", function () { stage.classList.toggle("actual"); });
        stage.appendChild(image);
      }).catch(function (error) {
        clear(stage);
        stage.appendChild(el("div", { class: "p-empty" },
          icon("image"),
          el("div", { class: "h" }, "\u8fd9\u4e2a\u683c\u5f0f\u6d4f\u89c8\u5668\u6253\u4e0d\u5f00"),
          el("div", { class: "d" }, "\u7528\u4e0b\u8f7d\u6309\u94ae\u53d6\u539f\u6587\u4ef6\u3002"),
          el("code", null, error.message || String(error))));
      });
    }

    function preload(offset) {
      if (images.length < 2) { return; }
      var path = images[(offset + images.length) % images.length];
      if (!cache[path]) { loadImage(path).then(null, function () { /* the step will report it */ }); }
    }

    function paint() {
      var path = images[index];
      counter.textContent = (index + 1) + " / " + images.length;
      show(path);
      savePreviewPosition(path, { index: index, dir: previewDirOf(path) });
      preload(index - 1);
      preload(index + 1);
    }

    function step(delta) {
      if (images.length < 2) { return; }
      index = (index + delta + images.length) % images.length;
      paint();
    }

    back.addEventListener("click", function () { step(-1); });
    forward.addEventListener("click", function () { step(1); });

    function onKey(event) {
      if (!previewPanel() || previewPanel().hidden) { return; }
      if (event.key === "ArrowLeft") { event.preventDefault(); step(-1); }
      if (event.key === "ArrowRight") { event.preventDefault(); step(1); }
    }
    document.addEventListener("keydown", onKey);
    paint();

    return function cleanup() {
      document.removeEventListener("keydown", onKey);
      Object.keys(cache).forEach(function (path) {
        cache[path].then(function (url) { URL.revokeObjectURL(url); }, function () { /* never loaded */ });
      });
    };
  }

  var PREVIEW_VIEWERS = {
    text: mountCodeView,
    binary: mountBinaryView,
    image: mountImageView
  };

  function loadPreviewInto(host, target, lineStart) {
    var query = "/api/preview?path=" + encodeURIComponent(target.path) +
      (lineStart > 1 ? "&line_start=" + lineStart : "") +
      (previewFormatEnabled(target.path) ? "&format=1" : "");
    apiFetch(query).then(function (response) {
      if (!response.ok) {
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      }
      return response.json();
    }).then(function (data) {
      if (data.kind === "image") {
        return ensureImageSequence(target).then(function () {
          mountPreview(data.kind, host, target, data);
        });
      }
      mountPreview(data.kind, host, target, data);
      return null;
    }).catch(function (error) {
      clear(host);
      host.appendChild(el("div", { class: "p-error" },
        "\u65e0\u6cd5\u8bfb\u53d6\uff1a" + (error.message || error)));
    });
  }

  function mountPreview(kind, host, target, data) {
    var viewer = PREVIEW_VIEWERS[kind] || PREVIEW_VIEWERS.text;
    // The previous viewer may hold a blob URL, a key listener or a timer; the
    // contract is that it hands back a cleanup and the panel calls it.
    if (typeof previewState.cleanup === "function") {
      previewState.cleanup();
      previewState.cleanup = null;
    }
    previewState.cleanup = viewer(host, target, data) || null;
  }

  function previewHandle() {
    var grip = el("div", { class: "grip", role: "separator", "aria-orientation": "vertical",
      "aria-label": "\u8c03\u6574\u9762\u677f\u5bbd\u5ea6", tabindex: "0" });
    grip.addEventListener("pointerdown", function (event) {
      event.preventDefault();
      var startX = event.clientX;
      var startWidth = previewPanel().getBoundingClientRect().width;
      function move(moveEvent) { setPreviewWidth(startWidth + (startX - moveEvent.clientX)); }
      function up() {
        window.removeEventListener("pointermove", move);
        window.removeEventListener("pointerup", up);
      }
      window.addEventListener("pointermove", move);
      window.addEventListener("pointerup", up);
    });
    grip.addEventListener("keydown", function (event) {
      if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") { return; }
      event.preventDefault();
      setPreviewWidth(previewPanel().getBoundingClientRect().width +
        (event.key === "ArrowLeft" ? 16 : -16));
    });
    return grip;
  }

  function openPreview(target, options) {
    var panel = previewPanel();
    if (!panel || !target || !target.path) { return; }
    previewState.target = target;
    previewState.opener = document.activeElement;
    previewState.open = true;
    rememberPreviewClosed(false);
    clear(panel);
    panel.appendChild(previewHandle());
    panel.appendChild(previewHead(target));
    panel.appendChild(previewBody(target));
    panel.hidden = false;
    setPreviewWidth(previewWidth());
    syncPreviewURL(target.path, "");
    /* A file remembers the directory it came from as well: reopening should land
     * on the file itself, and that directory is the fallback when the file is
     * gone by the next open. */
    previewState.dir = previewDirOf(target.path);
    rememberPreviewPlace({
      root: previewState.root ? previewState.root.path : ".",
      dir: previewState.dir,
      file: target.path,
    });
    // Focus moves in only when a person opened the panel. A link that arrives
    // with ?preview= must not pull the caret out of the transcript.
    if (!options || options.focus !== false) {
      var close = panel.querySelector(".p-close");
      if (close) { close.focus(); }
    }
  }

  function closePreview(silent) {
    var panel = previewPanel();
    if (!panel || panel.hidden) { return; }
    var openDir = previewState.dir;
    var openTarget = previewState.target;
    var openList = panel.querySelector(".p-list");
    if (openList && openList.dataset.dir) {
      savePreviewPosition(previewListPlace(openList.dataset.dir), { scroll: openList.scrollTop });
    }
    previewState.target = null;
    if (typeof previewState.cleanup === "function") {
      previewState.cleanup();
      previewState.cleanup = null;
    }
    previewState.codeText = "";
    if (silent !== true) {
      previewState.open = false;
      rememberPreviewClosed(true);
    }
    panel.hidden = true;
    clear(panel);
    syncPreviewURL("", "");
    /* Closing the panel is not a request to forget where the reader was: the next
     * open lands on the same file, or in the same directory when that is what was
     * open. A silent close is a route change — the place belongs to the session
     * being left, whose own key already holds it. */
    if (!silent && (openDir || openTarget)) {
      rememberPreviewPlace({
        root: previewState.root ? previewState.root.path : ".",
        dir: openDir || "",
        file: openTarget && openTarget.path ? openTarget.path : "",
      });
    }
    previewState.dir = "";
    previewState.root = null;
    panel.style.transform = "";
    if (!silent && previewState.opener && document.contains(previewState.opener)) {
      previewState.opener.focus();
    }
    previewState.opener = null;
  }

  /* The open file is part of the address, so a refresh or a pasted link lands on
   * the same thing. replaceState rather than pushState: every click on a path
   * would otherwise leave an entry, and the back button would stop meaning "the
   * page before this one". */
  function previewURLParam() {
    return new URLSearchParams(location.search).get("preview") || "";
  }

  /* Two parameters, not one: a file and a directory are different places to
   * come back to. With a single parameter, browsing away from a file left its
   * path in the address, so a refresh reopened the file the reader had already
   * left instead of the directory they were looking at. */
  function syncPreviewURL(path, dir) {
    var url = new URL(location.href);
    if (path) { url.searchParams.set("preview", path); } else { url.searchParams.delete("preview"); }
    if (dir) { url.searchParams.set("files", dir); } else { url.searchParams.delete("files"); }
    history.replaceState(null, "", url.pathname + url.search);
  }

  // Esc closes the panel from anywhere: it covers the window on a narrow screen,
  // and a control that traps the reader without a key to leave is a trap. It
  // keys off visibility rather than the open target, because a directory has no
  // target and Esc must still leave it.
  document.addEventListener("keydown", function (event) {
    var panel = previewPanel();
    var open = panel && !panel.hidden;
    if (event.key === "Escape") {
      if (open) { closePreview(); }
      return;
    }
    if (!open || !(event.metaKey || event.ctrlKey)) { return; }
    if (event.key === "=" || event.key === "+") {
      event.preventDefault();
      applyPreviewFont(previewFontSize() + 1);
    } else if (event.key === "-") {
      event.preventDefault();
      applyPreviewFont(previewFontSize() - 1);
    }
  });

  function renderSidebarFoot() {
    var version = el("span", { class: "ver hidden" });
    if (serveVersion) {
      version.textContent = serveVersion;
      version.classList.remove("hidden");
    } else {
      loadServeVersion(version);
    }
    var entry = el("a", { class: "side-foot-link", href: "/config", "data-link": "1" },
      icon("settings", true), "\u914d\u7f6e", version);
    // The entry doubles as the page's close: on the config page itself a second
    // click goes back to the list instead of re-navigating to the same page.
    entry.addEventListener("click", function (event) {
      if (location.pathname !== "/config") { return; }
      event.preventDefault();
      event.stopPropagation();
      navigate("/");
    });
    return el("div", { class: "side-foot" }, entry);
  }

  /* The entry's own highlight, kept apart from renderSidebarFoot so switching
   * between a session and the settings page can update it without rebuilding
   * the list — the same reason the rows get updateSidebarActive. */
  function updateSidebarFoot() {
    if (!sidebar) { return; }
    var entry = sidebar.querySelector(".side-foot-link");
    if (entry) { entry.classList.toggle("active", location.pathname === "/config"); }
  }

  /* Collapse control.
   *
   * It lives outside the sidebar so it stays reachable while the sidebar is
   * gone; it is positioned against the sidebar's edge, half way down, where the
   * eye looks for it. The state is remembered: collapsing is a preference about
   * the page, not about one visit. */
  var SIDEBAR_COLLAPSED_KEY = "heron.sidebar.collapsed";

  function sidebarCollapsedPreference() {
    try { return window.localStorage.getItem(SIDEBAR_COLLAPSED_KEY) === "1"; } catch (error) { return false; }
  }

  function applySidebarCollapsed(collapsed) {
    if (!shell) { return; }
    shell.classList.toggle("side-collapsed", collapsed);
    var button = shell.querySelector(".side-toggle");
    if (button) {
      button.setAttribute("aria-expanded", collapsed ? "false" : "true");
      button.title = collapsed ? "\u5c55\u5f00\u4fa7\u680f" : "\u6536\u8d77\u4fa7\u680f";
    }
  }

  function renderSidebarToggle() {
    if (!shell || shell.querySelector(".side-toggle")) { return; }
    var button = el("button", { type: "button", class: "side-toggle", "aria-label": "\u6536\u8d77\u4fa7\u680f" },
      el("span", { class: "chev" }));
    button.addEventListener("click", function () {
      var collapsed = !shell.classList.contains("side-collapsed");
      applySidebarCollapsed(collapsed);
      try { window.localStorage.setItem(SIDEBAR_COLLAPSED_KEY, collapsed ? "1" : "0"); } catch (error) { /* storage disabled */ }
    });
    shell.insertBefore(button, app);
    applySidebarCollapsed(sidebarCollapsedPreference());
  }

  /* Rebuilds the list from the server. Only used when a row's state can have
   * changed underneath it: the highlight alone (renderSidebar on navigation) is
   * enough for switching sessions, not for showing that a turn finished. */
  function refreshSidebar() {
    if (!sidebar || !sidebarReady) { return; }
    sidebarReady = false;
    renderSidebar(currentSessionID() || activeSessionID);
  }

  function renderSidebar(activeID) {
    if (!sidebar) { return; }
    sidebar.classList.remove("hidden");
    if (shell) { shell.classList.remove("logged-out"); }

    // Switching sessions only moves the highlight; re-fetching the list on
    // every click would make the sidebar flicker and drop the search term.
    if (sidebarReady) {
      updateSidebarActive(activeID);
      updateSidebarFoot();
      return;
    }

    /* Built off to the side and swapped in one go: clearing first left the rail
       blank for a frame every time the list was rebuilt from the server. */
    var staging = el("div");
    var search = el("input", {
      class: "side-search",
      type: "search",
      placeholder: "\u641c\u7d22\u4f1a\u8bdd",
      value: sidebarSearch
    });
    // The name is the page's anchor and takes the full width; the two controls
    // that act on the list below share the next row.
    // The mark is the app icon itself, cropped to the bird: the tab and the rail
    // then carry the same identity, and the wordmark gains the one thing a
    // text-only lockup cannot have — a shape to recognise before reading.
    staging.appendChild(el("div", { class: "side-brand" },
      el("a", { class: "side-title", href: "/", "data-link": "1" },
        el("img", { class: "wm-mark", src: "/static/brand-mark.png", alt: "", width: "22", height: "22" }),
        el("span", { class: "wm" }, "heron-"),
        el("span", { class: "wm-tail" }, "ai"))));
    // A field with no mark reads as a line of text until the reader clicks it;
    // the mark is what says "you can type here" from across the rail.
    var searchField = el("div", { class: "side-search-wrap" }, icon("search", true), search);
    staging.appendChild(el("div", { class: "side-actions" }, renderNewSession(), searchField));
    var rows = el("div", { class: "rows side-rows" });
    staging.appendChild(rows);
    /* Archived sessions sit below the list, collapsed. The count stays visible
     * while it is closed: a section that looks identical empty and full would
     * have to be opened to learn whether anything is in it. */
    var archiveToggle = el("a", { class: "archive-toggle", href: "#", role: "button",
      "aria-expanded": "false" },
      el("span", null, "\u5df2\u5f52\u6863"),
      el("span", { class: "archive-count" }, "0"),
      icon("back", true));
    var archiveRows = el("div", { class: "rows archive-rows hidden" });
    var archive = el("div", { class: "side-archive hidden" }, archiveToggle, archiveRows);
    staging.appendChild(archive);
    staging.appendChild(renderSidebarFoot());
    /* One swap, not a clear followed by five appends across a frame. */
    clear(sidebar);
    while (staging.firstChild) { sidebar.appendChild(staging.firstChild); }
    sidebarRows = rows;
    sidebarArchive = archive;
    sidebarArchiveRows = archiveRows;
    sidebarArchiveCount = archive.querySelector(".archive-count");
    archiveToggle.addEventListener("click", function (event) {
      event.preventDefault();
      var open = archiveRows.classList.contains("hidden");
      archiveRows.classList.toggle("hidden", !open);
      archiveToggle.setAttribute("aria-expanded", open ? "true" : "false");
    });
    updateSidebarFoot();

    search.addEventListener("input", function () {
      sidebarSearch = search.value;
      applySidebarFilter(rows, sidebarSearch);
      applySidebarFilter(archiveRows, sidebarSearch);
    });

    apiFetch("/api/sessions")
      .then(function (response) {
        if (!response.ok) { throw new Error("HTTP " + response.status); }
        return response.json();
      })
      .then(function (payload) {
        var sessions = payload.sessions || [];
        rememberSessions(sessions);
        sidebarReady = true;
        /* The composer was rendered before the list arrived, so it could not
         * know this is the meta conversation. Now it can. */
        if (currentSessionID() && isMetaSession(currentSessionID())) {
          syncAskComposer(!!document.querySelector(".ask-card"));
        }
        if (sessions.length === 0) {
          /* A workspace with no conversations gets the meta one for free: it is
           * the room a reader can always ask in, and creating it here means the
           * next load shows it in the list. It does not navigate — the welcome
           * page stays the first thing a new workspace shows. */
          ensureMetaSession();
          rows.appendChild(el("div", { class: "empty" },
            "\u8fd8\u6ca1\u6709\u4f1a\u8bdd\u3002\u70b9\u4e0a\u9762\u7684\u300c\u65b0\u5efa\u4f1a\u8bdd\u300d\u5f00\u59cb\u7b2c\u4e00\u4e2a\u3002"));
          return;
        }
        sessions.forEach(function (session) {
          (session.archived ? archiveRows : rows).appendChild(sessionRow(session, activeID));
        });
        applySidebarFilter(rows, sidebarSearch);
        applySidebarFilter(archiveRows, sidebarSearch);
        updateArchiveCount();
        syncWatches();
        syncRowPollFromSidebar();
      })
      .catch(function (error) {
        if (error && error.unauthorized) { return; }
        rows.appendChild(el("div", { class: "empty" },
          "\u8bfb\u53d6\u4f1a\u8bdd\u5217\u8868\u5931\u8d25\uff1a" + error.message));
      });
  }

  function renderWelcome() {
    clear(app);
    setRecordView(false);
    app.appendChild(el("div", { class: "welcome" },
      el("img", { class: "welcome-mark", src: "/static/brand-mark.png", alt: "" }),
      el("h1", null, "heron-ai"),
      el("p", null, "\u4ece\u5de6\u4fa7\u9009\u4e00\u4e2a\u4f1a\u8bdd\uff0c\u6216\u65b0\u5efa\u4e00\u4e2a\u3002"),
      el("p", { class: "welcome-hint" }, "\u56de\u8f66\u53d1\u9001 \u00b7 Shift+\u56de\u8f66\u6362\u884c")));
  }

  /* ---------- config ---------- */
  /* What this server is actually running, and the little of it that can be
   * changed from here. Edits go to .agents/settings.json through
   * PATCH /api/config; those values are read when the runtime is built, so the
   * page says "restart to apply" instead of pretending they are live. */
  var CONFIG_LABELS = {
    max_team_turns: "\u5355\u8f6e\u6700\u5927 team \u56de\u5408",
    max_calls_per_team_turn: "\u5355 team \u56de\u5408\u6700\u5927 call",
    max_agent_rounds: "\u5355\u8f6e\u6700\u5927 agent \u6b65\u6570",
    max_parallel_teams: "\u5e76\u884c team \u4e0a\u9650",
    max_parallel_calls: "\u5e76\u884c call \u4e0a\u9650",
    max_coordinate_retries: "\u56de\u9000\u534f\u8c03\u6b21\u6570\u4e0a\u9650",
    max_parallel_tools: "\u5e76\u884c\u5de5\u5177\u4e0a\u9650",
    max_active_team_sessions: "\u5e76\u5b58 team \u5b9e\u4f8b\u4e0a\u9650",
    max_task_context_depth: "\u4efb\u52a1\u5d4c\u5957\u5c42\u6570",
    level: "\u7ea7\u522b",
    output: "\u8f93\u51fa",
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
  var CONFIG_FIELD_ORDER = {
    runtime: ["max_team_turns", "max_calls_per_team_turn", "max_agent_rounds",
      "max_parallel_teams", "max_parallel_calls", "max_coordinate_retries",
      "max_parallel_tools", "max_active_team_sessions", "max_task_context_depth"],
    logging: ["level", "output", "dir", "max_file_size", "max_backups", "retention_days"],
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
  var DEFINITION_LABELS = {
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
    "loop.max_parallel_tools": "并行工具上限",
    "loop.max_repeated_reads": "重复读取上限",
    "loop.tool_execution": "工具执行方式",
    "loop.stuck_action": "无进展处理",
    context: "上下文",
    "context.max_tool_output_chars": "单次工具输出上限",
    "context.recent_message_groups": "保留最近消息组",
    "context.compaction_threshold": "压缩触发比例",
    "context.target_ratio": "压缩目标比例",
    "context.output_reserve_ratio": "输出预留比例",
    budget: "预算",
    "budget.max_model_rounds": "模型调用上限",
    "budget.max_tool_calls": "工具调用上限",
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
  var DEFINITION_HINTS = {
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
    "loop.max_parallel_tools": "同一轮里并行执行的工具数量上限",
    "loop.max_repeated_reads": "同一个文件连续读取的容忍次数，超过判定为无进展",
    "loop.stuck_action": "检测到没有进展时的动作：ask_user 会停下来问",
    "context.max_tool_output_chars": "单次工具结果进入上下文的字符上限，超出会被截断",
    "context.recent_message_groups": "压缩后保留的最近对话组数",
    "budget.max_model_rounds": "整个任务累计的模型调用次数上限",
    "budget.max_tool_calls": "整个任务累计的工具调用次数上限",
    "budget.max_file_changes": "整个任务累计可改动的文件数上限",
    "hitl.enabled": "开启后关键动作需要人工批准才继续",
    state: "可选的状态扩展：跨回合保留结构化状态",
    workspace: "该层的工作区根与只读扩展目录"
  };

  var PERMISSION_CHOICES = [
    ["allow", "\u5141\u8bb8"],
    ["ask", "\u8be2\u95ee"],
    ["deny", "\u62d2\u7edd"]
  ];

  // Which fields are numbers. The edit form cannot infer this from a value the
  // file does not set yet: an unset budget would render as a text box and be
  // sent back as a string.
  var CONFIG_NUMBER_FIELDS = {
    runtime: ["max_team_turns", "max_calls_per_team_turn", "max_agent_rounds",
      "max_parallel_teams", "max_parallel_calls", "max_coordinate_retries",
      "max_parallel_tools", "max_active_team_sessions", "max_task_context_depth"],
    logging: ["max_backups", "retention_days"],
    repl: ["timeout_ms", "max_steps", "max_output_bytes", "catalog_budget"]
  };

  function isNumberField(group, key) {
    var fields = CONFIG_NUMBER_FIELDS[group];
    return Boolean(fields && fields.indexOf(key) >= 0);
  }

  var configState = { data: null, editing: false, envDrafts: [], drafts: {}, notice: "", tab: "global" };

  function renderConfig() {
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

  function configCard(title, content) {
    return el("section", { class: "config-card" }, el("h2", null, title), content);
  }

  /* Rows are a definition list, not a table: every value is one line of text
   * and labels are short, so there is nothing to align across columns. */
  function configRows(pairs) {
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

  function sectionValues(section) {
    return (section && section.values) || {};
  }

  function sectionExplicit(section) {
    var set = {};
    ((section && section.explicit) || []).forEach(function (key) { set[key] = true; });
    return set;
  }

  function orderedFields(group, values, includeMissing) {
    var order = CONFIG_FIELD_ORDER[group];
    if (!order) { return Object.keys(values || {}); }
    if (includeMissing) { return order.slice(); }
    return order.filter(function (key) { return values && values[key] !== undefined; });
  }

  function formatConfigValue(value) {
    if (value === true) { return "\u5f00\u542f"; }
    if (value === false) { return "\u5173\u95ed"; }
    if (value === null || value === undefined || value === "") { return "\u2014"; }
    return String(value);
  }

  /* A value the file does not set is shown with its default and a marker: the
   * difference between "this workspace chose 200" and "200 is the fallback" is
   * the first thing a reader needs from this page. */
  function configValueRows(group, values, explicit) {
    var list = el("dl", { class: "config-rows" });
    // Every field the section can hold is listed: a reader has to see that
    // logging.output exists and is unset, not just the keys someone happened to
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
  function rememberDrafts(container) {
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
  function confirmTabSwitch() {
    if (!configState.drafts || !Object.keys(configState.drafts).length) { return Promise.resolve(true); }
    return confirmAction({
      title: "有未保存的改动",
      body: "切换标签页会保留草稿，但要回到「保存」才生效。继续？",
      okLabel: "继续"
    });
  }

  function draftValue(path) {
    if (!configState.drafts) { return undefined; }
    return configState.drafts[path];
  }

  function configEditInput(path, value, numeric) {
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

  function configEditRows(group, values, explicit, prefix) {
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

  function configPermissionRows(values, explicit) {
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
  function assignConfigPath(target, path, value) {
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
  function configToolbar(container) {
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

  function showConfigNotice(text) {
    configState.notice = text || "";
    var notice = document.querySelector(".config-notice");
    if (notice) { notice.textContent = configState.notice; }
  }

  /* The REPL block and the bash phrases the gate refuses. Both halves live in
   * the tools section, so both are edited here. */
  function configToolsCard(tools) {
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
  function describeWebEndpoint(endpoint) {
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

  function configWebCard(web) {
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

  function configMCPCard(servers) {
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
  function configAssetsCard(assets) {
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
  function configEnvCard(config) {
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

  function saveConfig(container) {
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
          method: "POST",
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
  function submitAgentModels(updates) {
    var written = [];
    return updates.reduce(function (chain, item) {
      return chain.then(function () {
        return apiFetch("/api/agents/model", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(item)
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
  function shortRepoPath(file) {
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
  var THEME_KEY = "heron.theme";
  var THEME_CHOICES = [
    { key: "system", label: "\u8ddf\u968f\u7cfb\u7edf" },
    { key: "light", label: "\u6d45\u8272" },
    { key: "dark", label: "\u6df1\u8272" }
  ];

  function themePreference() {
    try {
      var stored = localStorage.getItem(THEME_KEY);
      if (stored === "light" || stored === "dark" || stored === "system") { return stored; }
    } catch (error) { /* storage disabled: follow the system for this session */ }
    return "system";
  }

  function prefersDark() {
    return Boolean(window.matchMedia) && window.matchMedia("(prefers-color-scheme: dark)").matches;
  }

  function applyTheme(preference) {
    var dark = preference === "dark" || (preference === "system" && prefersDark());
    document.documentElement.setAttribute("data-theme", dark ? "dark" : "light");
  }

  function setTheme(preference) {
    try { localStorage.setItem(THEME_KEY, preference); } catch (error) { /* storage disabled */ }
    applyTheme(preference);
  }

  // "Follow the system" has to keep following it after the page is open.
  function watchSystemTheme() {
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
  var SCALE_KEY = "heron.scale";
  var SCALE_CHOICES = [
    { key: "1", label: "\u6807\u51c6" },
    { key: "1.08", label: "\u5927" },
    { key: "1.16", label: "\u66f4\u5927" }
  ];

  function scalePreference() {
    try {
      var stored = localStorage.getItem(SCALE_KEY);
      var known = SCALE_CHOICES.some(function (choice) { return choice.key === stored; });
      if (known) { return stored; }
    } catch (error) { /* storage disabled: the default size for this session */ }
    return "1";
  }

  function applyScale(scale) {
    document.documentElement.style.setProperty("--fs-scale", scale);
  }

  function setScale(scale) {
    try { localStorage.setItem(SCALE_KEY, scale); } catch (error) { /* storage disabled */ }
    applyScale(scale);
  }

  /* Every per-browser choice on this page is one of a few named options: they
   * differ in what they store, not in how they are picked. */
  function segmentedControl(choices, current, onPick) {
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

  function appearanceCard() {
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

  var CONFIG_TABS = [
    { key: "global", label: "\u5168\u5c40" },
    { key: "team", label: "Team" },
    { key: "agent", label: "Agent" }
  ];

  /* The page is split by where the configuration lives, not by what it looks
   * like: settings.json governs the whole workspace, teams/*.yml is one layer,
   * agents/AGENT.md is another. Stacking all three in one scroll made the reader
   * hunt for the level they came for. */
  function paintConfig(container) {
    clear(container);
    var config = configState.data || {};
    container.appendChild(configToolbar(container));
    container.appendChild(configTabBar(container, config));

    var panel = el("div", { class: "config-panel" });
    container.appendChild(panel);
    if (configState.tab === "team") { paintTeamTab(panel, config); return; }
    if (configState.tab === "agent") { paintAgentTab(panel, config); return; }
    paintGlobalTab(panel, config);
  }

  function configTabBar(container, config) {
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
  function buildLabel(version, commit) {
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
  function workdirLabel(path) {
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
  function modelCombo(attrs, current, available, groups, onPick) {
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

  function defaultModelSelect(config) {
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
        // when it still applies, otherwise fall back to "follow the file".
        var next = effortField(
          { "data-default-effort": "1", "data-before": effort }, effort, "effort:default",
          reasoningProfileOf(config, name));
        cell.replaceChild(next, field);
        field = next;
      }));
    cell.appendChild(field);
    return cell;
  }

  function modelCard(config) {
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
  var DROP_LABELS = {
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
  var TYPE_LABELS = {
    chat: "\u5bf9\u8bdd",
    embedding: "\u5411\u91cf",
    image: "\u56fe\u7247",
    video: "\u89c6\u9891",
    decision: "\u51b3\u7b56",
    realtime: "\u5b9e\u65f6\u8bed\u97f3",
    transcription: "\u8bed\u97f3\u8f6c\u5199"
  };

  /* The wire protocol each family needs, in the same words the engine uses. */
  var FAMILY_LABELS = {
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
  function discoverySection(config) {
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

  function discoveryProvider(snapshot) {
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

  var SUPPORTED_FAMILIES = { "chat-completions": true, messages: true, responses: true, "": true };

  var SOURCE_LABELS = {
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
  function formatCatalogCost(cost) {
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
  function formatPrice(value) {
    if (typeof value !== "number") { return "?"; }
    var text = value.toFixed(3).replace(/0+$/, "").replace(/\.$/, "");
    return text === "" ? "0" : text;
  }

  /* A catalog row shows the two attributes that decide most drops, so a reader
   * can see why an entry was not registered without reading the filter config. */
  /* catalogRow states three things per entry: what kind of model it is, which
   * protocol would call it, and whether this engine can call that protocol at all.
   * A list of ids alone cannot explain why one of them is selectable. */
  function catalogUsable(entry) {
    return (!entry.type || entry.type === "chat") && Boolean(SUPPORTED_FAMILIES[entry.api_family]);
  }

  function catalogRow(entry) {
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
  function modelProfileRow(profile) {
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

  function modelProfileTooltip(profile) {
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

  function formatTokenCount(value) {
    var number = Number(value) || 0;
    if (number >= 1000000) { return (number / 1000000) + "M"; }
    if (number >= 1000) { return Math.round(number / 1000) + "K"; }
    return String(number);
  }

  /* agentModelHint turns the agent's model name into the registry entry behind
   * it, so hovering the model on an agent card explains that model too. */
  function agentModelHint(config, modelName) {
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
  function toolsCard(config) {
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
  function capabilityNames(config, type) {
    var names = [];
    ((config.model || {}).discovery || []).forEach(function (snapshot) {
      (snapshot.catalog || []).forEach(function (entry) {
        if (entry && entry.type === type && entry.id) { names.push(entry.id); }
      });
    });
    return names.sort();
  }

  function paintGlobalTab(container, config) {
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
    container.appendChild(configCard("\u6743\u9650", configPermissionRows(
      sectionValues(permissions), sectionExplicit(permissions))));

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

  function paintTeamTab(container, config) {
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
  function teamCard(team) {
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
  function paintAgentTab(container, config) {
    var agents = config.agents || [];
    if (!agents.length) {
      container.appendChild(configCard("agent \u5b9a\u4e49",
        el("div", { class: "muted" },
          "\u6ca1\u6709\u8bfb\u5230 agent \u5b9a\u4e49\uff1a\u670d\u52a1\u672a\u6302\u8f7d definitions\uff0c\u6216 .agents/agents \u4e3a\u7a7a\u3002")));
      return;
    }
    agents.forEach(function (agent) { container.appendChild(agentCard(agent, config)); });
  }

  function agentCard(agent, config) {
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
  function modelSourceText(agent) {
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
  function agentModelEditor(agent, config) {
    return agentModelSelect(agent, config);
  }

  function refreshConfig() {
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
  function modelOriginsOf(config) {
    var origins = {};
    ((config && config.model && config.model.profiles) || []).forEach(function (profile) {
      if (profile && profile.name) { origins[profile.name] = profile.origin || ""; }
    });
    return origins;
  }

  /* Thinking effort is a property of the model call, not of the text it returns:
   * the same model answers differently at low and high, and until now the page
   * only let a reader pick the model. "跟随默认" leaves whatever the file says;
   * the other options write model.reasoning.effort. */
  var EFFORT_LABELS = {
    "": "\u8ddf\u968f\u6587\u4ef6",
    minimal: "\u6781\u5c0f",
    low: "\u4f4e",
    medium: "\u4e2d",
    high: "\u9ad8",
    off: "\u5173\u95ed"
  };

  /* Which efforts exist is a property of the model, not of this page: a model
   * that reasons in three levels does not have a fourth, and an opus-class model
   * cannot be told to stop reasoning at all. So the picker asks the registry what
   * the selected model accepts, and follows when the model changes. */
  function reasoningProfileOf(config, name) {
    var list = (config && config.model && config.model.profiles) || [];
    for (var i = 0; i < list.length; i += 1) {
      if (list[i] && list[i].name === name) { return list[i]; }
    }
    return null;
  }

  function effortOptionsFor(profile) {
    if (profile && profile.supportsReasoning === false) {
      return { options: [], disabled: true, hint: "\u8be5\u6a21\u578b\u4e0d\u652f\u6301\u601d\u8003" };
    }
    var declared = (profile && profile.reasoning_efforts) || [];
    var values = declared.length ? declared.slice() : ["low", "medium", "high"];
    var options = [{ value: "", label: EFFORT_LABELS[""] }];
    values.forEach(function (value) {
      options.push({ value: value, label: EFFORT_LABELS[value] || value });
    });
    if (!(profile && profile.onlyReasoning)) {
      options.push({ value: "off", label: EFFORT_LABELS.off });
    }
    return { options: options, disabled: false, hint: "" };
  }

  function effortAllowed(profile, value) {
    var spec = effortOptionsFor(profile);
    if (spec.disabled) { return value === ""; }
    for (var i = 0; i < spec.options.length; i += 1) {
      if (spec.options[i].value === (value || "")) { return true; }
    }
    return false;
  }

  function effortOf(holder) {
    var reasoning = (holder || {}).reasoning || {};
    if (reasoning.effort) { return String(reasoning.effort); }
    if (String(reasoning.type || "").toLowerCase() === "none") { return "off"; }
    return "";
  }

  function effortField(attrs, current, draftKey, profile) {
    var draft = draftKey ? draftValue(draftKey) : undefined;
    var selected = draft === undefined ? current : draft;
    if (!effortAllowed(profile, selected)) { selected = ""; }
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

  function agentModelSelect(agent, config) {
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
  function flattenInto(object, prefix, rows, skip) {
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
  function foldAttrs() {
    return configState.editing
      ? { class: "config-fold", open: true }
      : { class: "config-fold" };
  }

  /* The summary at the top of the card already says model / tools / skills /
   * rules. Repeating them in the fold made the reader compare two lists to be
   * sure they agreed — and they always did. What is left is ordered by what the
   * agent *is* (persona) rather than by config key, then the budgets and
   * switches in a stable order. */
  var AGENT_FOLD_SKIP = ["name", "model_source", "body", "model", "tools", "skills", "rules"];
  var AGENT_FOLD_FIRST = ["persona.role", "persona.goal", "persona.backstory"];

  function orderDefinitionRows(rows, first) {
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

  function configDefinitionRows(rows) {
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

  function formatDefinitionValue(value) {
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
  function nameSummary(values) {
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

  /* ---------- record ---------- */
  /* The heading of a conversation is the question that started it. The product
   * name and the session id used to sit here and said nothing a reader needed:
   * the sidebar already names the workspace, and the id is in the address bar. */
  function sessionHeading(record) {
    // The server names the conversation from the whole timeline. The record is
    // paged from the newest turn, so deriving it here would title the page with
    // the latest question and change it as older turns load.
    var given = String((record && record.session && record.session.title) || "").trim();
    if (given) { return given; }
    var events = (record && record.events) || [];
    // A name someone typed wins over the one derived from the first message, and
    // the last one wins over earlier ones: renaming twice must keep the second.
    var named = "";
    for (var index = 0; index < events.length; index += 1) {
      var named_event = events[index];
      if (named_event.type !== "session.updated" && named_event.type !== "session.created") { continue; }
      var namedPayload = (named_event.payload && named_event.payload.session) || {};
      var candidate = String(namedPayload.title || "").trim();
      if (candidate) { named = candidate; }
    }
    if (named) { return named; }

    for (var index = 0; index < events.length; index++) {
      if (events[index].type !== "session.turn.started") { continue; }
      var payload = events[index].payload || {};
      var input = payload.input || (payload.turn && payload.turn.input) || "";
      var text = String(input).replace(/\s+/g, " ").trim();
      if (text) { return text; }
    }
    return "";
  }

  /* The record endpoint answers one page of turns at a time. A page carries the
   * newest turns, each folded down to its question and answer when it is too
   * large to send whole; a reader walks back with before=<oldest_first_seq>,
   * which is a turn boundary rather than an event count. */
  function fetchRecordPage(sessionID, query) {
    var path = "/api/sessions/" + encodeURIComponent(sessionID) + "/record";
    if (query) { path += "?" + query; }
    return apiFetch(path).then(function (response) {
      if (response.status === 404) { throw new Error("\u4f1a\u8bdd\u4e0d\u5b58\u5728"); }
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    });
  }

  /* Per session, not per response: a refresh returns only the newest page and
   * replaces the record it was drawn from, so the cursor has to outlive it. */
  var historyWindows = {};

  function rememberHistory(sessionID, page, direction) {
    var known = historyWindows[sessionID] || {};
    var responsePage = page.page || {};
    var oldest = responsePage.oldest_first_seq || oldestSeqOf(page.events);
    var state = {
      oldestSeq: known.oldestSeq ? Math.min(known.oldestSeq, oldest || known.oldestSeq) : oldest,
      hasMoreBefore: typeof known.hasMoreBefore === "boolean"
        ? known.hasMoreBefore
        : responsePage.has_more_before === true
    };
    if (direction === "older") {
      state.oldestSeq = oldest || known.oldestSeq;
      state.hasMoreBefore = responsePage.has_more_before === true;
    }
    historyWindows[sessionID] = state;
    page.history = state;
    /* The open record reads its cursor from its own history, so a walk back has
     * to move it too: leaving it behind asks for the same page again. */
    if (currentRecord && recordSessionID(currentRecord) === sessionID) {
      currentRecord.history = state;
    }
  }

  /* mergeRecordEvents folds a walked-back page into the open record. Pages meet
   * at a sequence boundary the client already holds, and a duplicated event
   * would double a turn. */
  function mergeRecordEvents(page) {
    if (!currentRecord) { return; }
    var seen = {};
    var merged = [];
    (page.events || []).concat(currentRecord.events || []).forEach(function (event) {
      if (!event || typeof event.seq !== "number" || seen[event.seq]) { return; }
      seen[event.seq] = true;
      merged.push(event);
    });
    merged.sort(function (a, b) { return a.seq - b.seq; });
    currentRecord.events = merged;
    currentRecord.turns = mergeTurnPages(currentRecord.turns, page.turns);
  }

  function fetchRecord(sessionID) {
    return fetchRecordPage(sessionID, "limit_turns=" + HISTORY_PAGE_TURNS)
      .then(function (record) {
        rememberHistory(sessionID, record, "tail");
        return record;
      });
  }

  /* How many events one delta request may carry. The server caps it too; asking
   * for a page keeps a session that grew a lot from arriving in one piece. */
  var RECORD_DELTA_LIMIT = 500;

  /* fetchRecordDelta asks for what was appended after latest_seq. The record is
   * already in memory on a return visit, so re-downloading it byte for byte is
   * the one cost this page can avoid entirely. */
  function fetchRecordDelta(sessionID, afterSeq) {
    return fetchRecordPage(sessionID, "after_seq=" + afterSeq + "&limit=" + RECORD_DELTA_LIMIT);
  }

  /* lastSeqOfEvents is the highest sequence the page holds, which is where the
   * next delta request resumes from. */
  function lastSeqOfEvents(events, fallback) {
    var last = fallback || 0;
    (events || []).forEach(function (event) {
      if (event && typeof event.seq === "number" && event.seq > last) { last = event.seq; }
    });
    return last;
  }

  /* applyRecordDelta folds a delta into the open record. Turn boundaries the
   * page already holds stay: a new turn arrives as events, which is what the
   * chat is drawn from.
   *
   * A truncated answer stops short of latest_seq, so the cursor stops at the
   * last event actually merged: moving it to latest_seq would skip the events
   * the server left out, and every later catch-up would start past them. */
  function applyRecordDelta(sessionID, delta, after) {
    if (!currentRecord || recordSessionID(currentRecord) !== sessionID) { return false; }
    if (!delta || typeof delta.latest_seq !== "number") { return false; }
    var before = typeof after === "number" ? after : (currentRecord.latest_seq || 0);
    mergeRecordEvents(delta);
    ["session", "nodes", "facts", "pending_input", "pending_approval", "recallable_turn_id"]
      .forEach(function (key) {
        if (Object.prototype.hasOwnProperty.call(delta, key)) { currentRecord[key] = delta[key]; }
      });
    if (delta.truncated > 0) {
      currentRecord.latest_seq = lastSeqOfEvents(currentRecord.events, before);
    } else {
      currentRecord.latest_seq = delta.latest_seq;
    }
    return currentRecord.latest_seq !== before;
  }

  /* drainRecordDelta keeps asking until the server stops truncating. A long
   * catch-up is bounded by pages, not by one response. */
  function drainRecordDelta(sessionID, afterSeq) {
    function step(after, changed) {
      return fetchRecordDelta(sessionID, after).then(function (delta) {
        var applied = applyRecordDelta(sessionID, delta, after);
        changed = changed || applied;
        var next = currentRecord && currentRecord.latest_seq ? currentRecord.latest_seq : after;
        if (delta && delta.truncated > 0 && applied && next > after) {
          return step(next, changed);
        }
        return changed;
      });
    }
    return step(afterSeq || 0, false);
  }

  /* mergeTurnPages keeps the boundary data of turns loaded from earlier pages:
   * a refresh returns only the newest page, and a turn without its boundary
   * data loses the count of what it left folded. */
  function mergeTurnPages(previous, incoming) {
    var seen = {};
    var merged = [];
    (previous || []).concat(incoming || []).forEach(function (turn) {
      if (!turn || !turn.id || seen[turn.id]) { return; }
      seen[turn.id] = true;
      merged.push(turn);
    });
    return merged;
  }

  /* One folded turn's process, whole. The endpoint pages too, and a turn longer
   * than one page is walked the same way a record used to be. */
  var TURN_EVENT_PAGE = 200;

  function loadTurnEvents(sessionID, turnID) {
    function load(events, afterSeq) {
      var query = "/api/sessions/" + encodeURIComponent(sessionID) + "/turns/" +
        encodeURIComponent(turnID) + "/events?limit=" + TURN_EVENT_PAGE;
      if (afterSeq > 0) { query += "&after_seq=" + afterSeq; }
      return apiFetch(query).then(function (response) {
        if (!response.ok) { throw new Error("HTTP " + response.status); }
        return response.json();
      }).then(function (page) {
        var merged = events.concat(page.events || []);
        var next = afterSeq;
        merged.forEach(function (event) {
          if (typeof event.seq === "number" && event.seq > next) { next = event.seq; }
        });
        if (!page.truncated || next <= afterSeq) { return merged; }
        return load(merged, next);
      });
    }
    return load([], 0);
  }

  function recordSessionID(record) {
    var session = record && record.session;
    if (session && session.id) { return session.id; }
    return typeof session === "string" ? session : "";
  }

  /* A refresh that failed leaves the view as it was and says so above it: the
   * alternative is showing yesterday's events as if they were today's. */
  function syncRefreshNotice(text) {
    var note = app.querySelector(".refresh-note");
    if (!text) {
      if (note) { note.remove(); }
      return;
    }
    if (!note) {
      note = el("div", { class: "error-box refresh-note" });
      var modes = app.querySelector(".modes");
      if (modes) { app.insertBefore(note, modes); }
    }
    note.textContent = text;
  }

  /* Switching views re-reads the open session. The page used to be frozen at
   * the moment it opened, so a turn that finished elsewhere — another browser,
   * the CLI, a scheduled wake-up — only appeared after a reload. Only the open
   * session is read here: the list and the other sessions are left alone, and
   * one request per session is kept in flight so clicking through the tabs asks
   * once. */
  var recordRefresh = null;

  function refreshRecord(sessionID) {
    if (!sessionID) { return null; }
    if (recordRefresh && recordRefresh.sessionID === sessionID) { return recordRefresh.promise; }
    var entry = { sessionID: sessionID };
    entry.promise = fetchRecord(sessionID)
      .then(function (record) {
        if (recordRefresh === entry) { recordRefresh = null; }
        applyRecord(record);
      })
      .catch(function (error) {
        if (recordRefresh === entry) { recordRefresh = null; }
        if (error && error.unauthorized) { return; }
        syncRefreshNotice("\u5237\u65b0\u5931\u8d25\uff1a" + error.message);
      });
    recordRefresh = entry;
    return entry.promise;
  }

  function applyRecord(record) {
    var body = document.getElementById("record-body");
    if (!body) { return; }
    // The answer can belong to a session the user has already left.
    var open = recordSessionID(currentRecord);
    if (open && recordSessionID(record) !== open) { return; }
    /* The snapshot comes from disk and can lag the stream by a moment. Events
     * already on the page beyond it are newer than anything the server could
     * return, so they are kept rather than dropped. lastSeqOf is the fallback
     * for a server that does not send latest_seq: without it the whole page
     * would look newer than the snapshot and every event would double up. */
    var latest = Math.max(record.latest_seq || 0, lastSeqOf(record));
    var previous = (currentRecord && currentRecord.events) || [];
    /* A response is the newest page. Anything below its cursor was walked back
     * to by the reader and is not in it. The cursor is the server's turn
     * boundary: the page's own events start above it, session-level ones below. */
    var pageOldest = (record.page && record.page.oldest_first_seq) || oldestSeqOf(record.events) || 0;
    var walkedBack = pageOldest ? previous.filter(function (event) {
      return typeof event.seq === "number" && event.seq < pageOldest;
    }) : [];
    var newer = previous.filter(function (event) {
      return typeof event.seq === "number" && event.seq > latest;
    });
    record.events = walkedBack.concat(record.events || []).concat(newer);
    var loadedWindow = (currentRecord && currentRecord.history) || record.history;
    if (loadedWindow) {
      record.history = {
        // The merged list, not this page: the walk back continues from the
        // oldest turn on screen, which may have come from an earlier page.
        oldestSeq: oldestSeqOf(record.events) || pageOldest || loadedWindow.oldestSeq,
        hasMoreBefore: loadedWindow.hasMoreBefore
      };
    }
    record.turns = mergeTurnPages(currentRecord && currentRecord.turns, record.turns);

    currentRecord = record;
    indexCallAgents(record, topologyState);
    resetRunState(record);
    syncRefreshNotice("");

    var heading = sessionHeading(record);
    var title = app.querySelector(".top .session-title");
    if (title && heading) {
      title.textContent = heading;
      title.title = heading;
    }
    showMode(body, currentMode);
  }

  /* The header counters are computed from the record when the page loads. A
   * turn in flight adds events that snapshot predates, so without this the four
   * numbers stood still until a reload. */
  var headerStats = null;

  function bumpHeaderStat(key, delta) {
    if (!headerStats || !delta) { return; }
    headerStats.values[key] = (headerStats.values[key] || 0) + delta;
    var value = headerStats.values[key];
    var node = headerStats.nodes[key];
    // A total the header does not show has no node; only an open card does.
    if (node) {
      node.querySelector("b").textContent =
        key === "input" || key === "output" ? tokenCount(value) : String(value);
    }
    if (headerStats.refresh) { headerStats.refresh(); }
  }

  /* What this page already built for a conversation: the accumulated record
   * (walked-back pages included), the topology it was drawn with, and where the
   * reader was looking.
   *
   * Coming back to a conversation lands where it was left — same scroll
   * position, same history depth. A reload is the deliberate exception: it
   * starts from memory again and draws the newest page, because reloading is the
   * reader asking for the current state rather than for their place in it.
   *
   * The request behind a restore exists only to notice new events. It never
   * replaces what is on screen with the server's newest page, because that page
   * is ten turns and the reader may have walked back two hundred. */
  var recordCache = {};
  var RECORD_CACHE_LIMIT = 8;
  // A conversation deep enough to rebuild slowly is not worth restoring: the
  // point of the cache is to avoid a wait, and replaying thousands of nodes
  // would trade a network wait for a paint one.
  var RECORD_CACHE_EVENTS = 2000;

  /* The session the address bar points at. Deliberately not currentSessionID:
   * that name is also used further down this file for "the session the open
   * record belongs to, or a ?session= parameter", and a check that has to
   * follow the URL cannot share it. */
  function sessionInPath() {
    var match = location.pathname.match(/^\/s\/(.+)$/);
    return match ? decodeURIComponent(match[1]) : "";
  }

  /* Called before the pane is replaced, so "where the reader was" is read from
   * the layout that is about to go away. */
  function stashRecordView() {
    if (!currentRecord) { return; }
    var id = recordSessionID(currentRecord);
    if (!id) { return; }
    if ((currentRecord.events || []).length > RECORD_CACHE_EVENTS) {
      delete recordCache[id];
      return;
    }
    var pane = recordPane();
    var scrollTop = 0;
    var atBottom = true;
    if (pane) {
      scrollTop = pane.scrollTop;
      atBottom = (pane.scrollHeight - pane.scrollTop - pane.clientHeight) < 160;
    }
    recordCache[id] = {
      record: currentRecord,
      topology: topologyState,
      seq: lastSeqOf(currentRecord),
      scrollTop: scrollTop,
      atBottom: atBottom
    };
    var ids = Object.keys(recordCache);
    while (ids.length > RECORD_CACHE_LIMIT) {
      var oldest = ids.shift();
      if (oldest !== id) { delete recordCache[oldest]; }
    }
  }

  function restoreRecordView(entry) {
    var pane = recordPane();
    if (!pane) { return; }
    if (entry.atBottom) {
      // Reading at the bottom means following the conversation: stay there.
      chatFollow = true;
      scrollRecordToBottom();
      return;
    }
    // Scrolling up is the reader saying "I am reading this part": the new
    // messages below must not pull the view away from it.
    chatFollow = false;
    pane.scrollTop = entry.scrollTop;
  }

  /* reloadRecord drops the cached copy and asks for the record again.
   *
   * A recall removes turns, and the delta path (after_seq=...) can only describe
   * what was appended — a deletion is invisible to it. Redrawing from the cache
   * therefore repainted the conversation that no longer exists, which is why the
   * recalled turn stayed on screen until a refresh forced a full load. */
  function reloadRecord(sessionID) {
    delete recordCache[sessionID];
    return fetchRecord(sessionID).then(function (record) {
      paintRecord(sessionID, record, null);
      return record;
    });
  }

  function renderRecord(sessionID) {
    var cached = recordCache[sessionID];
    if (cached) {
      // paintRecord merges against currentRecord, so handing it the stored copy
      // is what keeps the walked-back pages on screen after a switch.
      currentRecord = cached.record;
      paintRecord(sessionID, cached.record, cached.topology);
      restoreRecordView(cached);
      /* The conversation is already on screen, so ask for what was appended
       * instead of for the conversation: `seq` is where the stored copy ends,
       * and the delta either confirms it or patches it. */
      var after = cached.seq || 0;
      if (after > 0) {
        drainRecordDelta(sessionID, after)
          .then(function (changed) {
            if (!changed) { return; }
            var pane = recordPane();
            var fromBottom = 0;
            var atBottom = true;
            if (pane) {
              fromBottom = pane.scrollHeight - pane.scrollTop;
              atBottom = (fromBottom - pane.clientHeight) < 160;
            }
            paintRecord(sessionID, currentRecord, cached.topology || null);
            if (pane && !atBottom) {
              pane.scrollTop = Math.max(0, pane.scrollHeight - fromBottom);
            }
          })
          .catch(function () { /* the stored copy is the conversation */ });
        return;
      }
    } else {
      currentRecord = null;
      /* What is on screen stays until the conversation arrives. Clearing first and
       * painting a skeleton made every switch blink twice: the old page went, the
       * skeleton appeared, then the conversation replaced it. A line at the top
       * says the click landed without taking the page away. */
      app.classList.add("record-loading");
      /* The rail says the same thing at the same time: the click landed, and the
         list is still the one the reader was looking at. */
      if (sidebar) { sidebar.classList.add("side-loading"); }
    }

    fetchRecord(sessionID)
      .then(function (record) {
        /* The topology request is optional: an older server answers 404/501 and
         * the board falls back to the event-derived view it used before. */
        return apiFetch("/api/topology?session_id=" + encodeURIComponent(sessionID))
          .then(function (response) {
            return response.ok ? response.json() : null;
          })
          .catch(function () { return null; })
          .then(function (topology) {
            // The reader moved on: this answer belongs to a page that is no
            // longer the one on screen.
            if (sessionInPath() !== sessionID) { return; }
            if (cached && lastSeqOf(record) === cached.seq) {
              // Nothing arrived. Recording the fresh topology is all this round
              // is worth; the pane stays exactly as the reader left it.
              cached.topology = topology;
              return;
            }
            // New events: redraw, keeping the reader's distance from the bottom
            // so a turn landing below does not yank the view.
            var pane = recordPane();
            var fromBottom = 0;
            var atBottom = true;
            if (pane) {
              fromBottom = pane.scrollHeight - pane.scrollTop;
              atBottom = (fromBottom - pane.clientHeight) < 160;
            }
            paintRecord(sessionID, record, topology);
            if (pane && !atBottom) {
              pane.scrollTop = Math.max(0, pane.scrollHeight - fromBottom);
            }
          });
      })
      .catch(function (error) {
        if (error && error.unauthorized) { return; }
        // A stale copy is still the conversation the reader opened; replacing it
        // with an error message would be the worse outcome.
        if (cached) { return; }
        fail("\u8bfb\u53d6\u4f1a\u8bdd\u8bb0\u5f55\u5931\u8d25\uff1a" + error.message);
      });
  }

  /* A skeleton rather than a spinner: the shape of what is coming is known — a
   * question, then an answer — and blocking out that shape tells the reader more
   * than a turning circle, which only says "wait". The bars breathe in place so
   * the pane looks busy without anything moving across the page. */

  /* Renaming is an edit of one word, not a dialog: the title turns into an input
   * in place, Enter saves, Escape gives up. The name is stored as an event, so
   * the sidebar and the header read it back from the record instead of from a
   * value the page has to keep in sync. */
  function startTitleEdit(host, sessionID, current, onSaved) {
    if (host.querySelector(".title-input")) { return; }
    var input = el("input", { class: "title-input", type: "text", value: current,
      maxlength: "120", spellcheck: "false" });
    var done = false;
    function finish(save) {
      if (done) { return; }
      done = true;
      var value = input.value.trim();
      if (!save || value === current) {
        host.textContent = current;
        return;
      }
      host.textContent = value || current;
      apiFetch("/api/sessions/title", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ session_id: sessionID, title: value })
      }).then(function (response) {
        if (!response.ok) {
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        }
        if (onSaved) { onSaved(value); }
      }).catch(function (error) {
        host.textContent = current;
        var note = el("span", { class: "title-error" }, "\u91cd\u547d\u540d\u5931\u8d25\uff1a" + (error.message || error));
        host.appendChild(note);
        setTimeout(function () { if (note.parentNode) { note.remove(); } }, 4000);
      });
    }
    input.addEventListener("keydown", function (event) {
      if (event.key === "Enter") { event.preventDefault(); finish(true); }
      if (event.key === "Escape") { event.preventDefault(); finish(false); }
    });
    input.addEventListener("blur", function () { finish(true); });
    host.textContent = "";
    host.appendChild(input);
    input.focus();
    input.select();
  }

  /* ---------- interrupted execution ---------- */
  /* A restart can leave a turn with no ending event: the page then shows a step
   * "running" that nobody is running, and the only control it offers is "stop",
   * which writes cancelled over the very state that could be resumed. The runtime
   * knows the difference; asking it once per session is what turns a stuck screen
   * into a choice. */
  /* Keyed by session: an array means "this many executions are unfinished", null
   * means "asked, nothing to recover". */
  var interruptedCache = {};

  /* Asking once is not enough: paintRecord clears the page and rebuilds it, and a
   * banner inserted by an earlier render goes with the old DOM. Every render
   * re-applies the cached answer instead of re-asking. */
  function checkInterrupted(sessionID) {
    if (!sessionID) { return; }
    var cached = interruptedCache[sessionID];
    if (cached === null) { return; }
    if (cached) {
      applyInterruptedState();
      return;
    }
    apiFetch("/api/recovery/status?session_id=" + encodeURIComponent(sessionID))
      .then(function (response) { return response.ok ? response.json() : null; })
      .then(function (status) {
        var interrupted = (status && status.interrupted) || [];
        if (status && typeof status.running === "boolean") { runningCache[sessionID] = status.running; }
        interruptedCache[sessionID] = interrupted.length ? interrupted : null;
        /* The record folds every started turn without a terminal as "running", and a
         * process that was killed mid-turn leaves exactly that behind — forever, since
         * no later event closes it. The runtime knows whether anything is actually
         * running, so an explicit "no" clears the stale stop button whether or not
         * there is also something to recover: a session can be both "nothing running"
         * and "the last turn never finished". */
        if (status && status.running === false) { clearStaleTurnState(); }
        if (interrupted.length) { applyInterruptedState(); }
      })
      .catch(function () { interruptedCache[sessionID] = null; });
  }

  function currentInterrupted() {
    var id = activeSessionID || currentSessionID();
    return (id && interruptedCache[id]) || null;
  }

  /* The one line the composer shows instead of "正在执行…": what stopped, and the
   * two things a reader can do about it. The buttons themselves live in the
   * composer, so repeating them in a banner would be the same choice twice. */
  function interruptedHint(interrupted) {
    var first = (interrupted || [])[0] || {};
    var when = first.started_at ? relativeTime(first.started_at) : "";
    return "\u6267\u884c\u88ab\u4e2d\u65ad" + (when ? "\uff08" + when + "\uff09" : "");
  }

  /* The composer and the header answer "is anything running here" from the event
   * stream, and a turn that was interrupted left its started event behind — so
   * both keep saying "running" forever. This is the one place that knows the
   * difference, and it rewrites the two labels the reader acts on. */
  /* Used when the runtime says no turn is running: the fold can only say "started,
   * no terminal", which after a crash stays true forever. */
  function clearStaleTurnState() {
    if (!document.querySelector(".composer")) { return; }
    activeTurns = 0;
    document.body.classList.remove("turn-active");
    var status = document.querySelector(".composer-status");
    if (status && status.dataset.turnHint) {
      status.textContent = "";
      delete status.dataset.turnHint;
    }
  }

  function applyInterruptedState() {
    var interrupted = currentInterrupted();
    var on = !!interrupted;
    document.body.classList.toggle("turn-interrupted", on);
    var pill = document.querySelector(".live-pill");
    if (pill) { pill.textContent = on ? "\u5df2\u4e2d\u65ad" : "\u6267\u884c\u4e2d"; }
    if (!on) { return; }
    var status = document.querySelector(".composer-status");
    if (status) {
      status.textContent = interruptedHint(interrupted);
      status.dataset.turnHint = "1";
    }
  }

  /* "Undo the turn and send again" is only a way out when the turn can actually
   * be undone. A turn that never finished — the process stopped in the middle of
   * a tool call — has no recall control: recall refuses unfinished turns, and the
   * retry refuses them too. Pointing at an undo that is not there leaves the
   * reader with nothing to do, so the advice depends on which case this is. */
  function resumeAdvice() {
    if (currentRecord && currentRecord.recallable_turn_id) {
      return "\u8bf7\u5148\u64a4\u9500\u8fd9\u4e00\u8f6e\uff0c\u518d\u91cd\u65b0\u53d1\u9001\u6d88\u606f\u3002";
    }
    return "\u8fd9\u4e00\u8f6e\u6ca1\u6709\u6536\u5c3e\uff0c\u4e5f\u65e0\u6cd5\u64a4\u9500\uff1b\u76f4\u63a5\u53d1\u4e00\u6761\u65b0\u6d88\u606f\u4f1a\u5f00\u59cb\u65b0\u7684\u4e00\u8f6e\u3002";
  }

  function requestResume(sessionID, interrupted, onError) {
    var first = (interrupted || [])[0] || {};
    /* Retry takes one target and the server refuses when several executions are
     * unfinished, so retrying the first of them would act on a turn the reader
     * did not pick. */
    if ((interrupted || []).length > 1) {
      onError("\u6709 " + interrupted.length +
        " \u5904\u672a\u5b8c\u6210\u7684\u6267\u884c\uff0c\u65e0\u6cd5\u4e00\u952e\u7ee7\u7eed\u3002" + resumeAdvice());
      return;
    }
    /* safe_to_retry=false means the turn contains a command or webhook whose
     * replay policy forbids re-running it. Sending the request anyway buys a
     * refusal the reader cannot act on, so the reason is paired with the one
     * path that works: undo the turn, then send the message again. */
    if (first.safe_to_retry === false) {
      onError("\u8fd9\u4e00\u8f6e\u65e0\u6cd5\u91cd\u8bd5\uff1a" +
        (first.retry_reason || "\u542b\u6709\u4e0d\u53ef\u91cd\u653e\u7684\u547d\u4ee4\u6216\u56de\u8c03") +
        "\u3002" + resumeAdvice());
      return;
    }
    apiFetch("/api/recovery?session_id=" + encodeURIComponent(sessionID), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        action: "retry",
        target_turn_id: first.team_turn_id || first.call_turn_id || first.flow_turn_id || "",
        allow_side_effect_replay: true,
      }),
    }).then(function (response) {
      if (!response.ok) {
        return response.text().then(function (body) {
          throw new Error((body || "").trim() || ("HTTP " + response.status));
        });
      }
      location.reload();
    }).catch(function (error) { onError("\u7ee7\u7eed\u5931\u8d25\uff1a" + (error.message || error)); });
  }

  function paintRecord(sessionID, record, topology) {
    activeSessionID = sessionID;
    currentRecord = record;
    // Kept for the delta path: returning to this session paints from memory and
    // needs the board it was drawn with.
    record.topology = topology || null;
    checkInterrupted(sessionID);
    topologyState = topology || null;
    indexCallAgents(record, topologyState);
    resetRunState(record);
    // A conversation with nothing in it renders the same chrome as one with
    // history: same header, same counters at zero, no messages. Saying "新会话"
    // and putting the caret in the box is what makes the arrival visible.
    var empty = isEmptyRecord(record);
    var heading = sessionHeading(record);
    app.classList.remove("record-loading");
    if (sidebar) { sidebar.classList.remove("side-loading"); }
    clear(app);
    setRecordView(true);
    var titleNode = el("h1", { class: "session-title", title: heading }, heading);
    function beginRename() {
      startTitleEdit(titleNode, sessionID, sessionHeading(record), function (value) {
        titleNode.title = value;
        syncSidebarTitle(sessionID, value);
      });
    }
    titleNode.addEventListener("dblclick", beginRename);
    var rename = el("button", { type: "button", class: "session-rename",
      title: "\u91cd\u547d\u540d", "aria-label": "\u91cd\u547d\u540d" }, icon("pencil", true));
    rename.addEventListener("click", beginRename);
    // The pencil belongs to the title, not to the counters: it sits with the text
    // it edits, and only takes width when the header is hovered.
    var titleRow = el("div", { class: "title-row" }, titleNode, rename);
    var top = el("div", { class: "top" },
      /* Narrow screens have no sidebar beside the transcript, so the way back to
         the list belongs to the transcript's own header. */
      el("a", { class: "back-link back-left", href: "/", "data-link": "1", "aria-label": "返回会话列表" },
        icon("back", true)),
      titleRow);
    if (empty) { top.appendChild(el("span", { class: "badge-new" }, "\u65b0\u4f1a\u8bdd")); }
    /* Session totals sit in the header because they answer the question the
     * reader brings to a long conversation ("how much did this cost") without
     * switching to 概览. They are reads of facts the record already carries. */
    var facts = record.facts || {};
    var stats = el("div", { class: "stats" });
    /* The header carries the two numbers a reader checks while reading — what went
     * in, what came back. The rest of the session's totals are one click away in
     * a card: a title, a file button and a back link already share this row, and
     * four more counters pushed the title into an ellipsis on a phone. */
    var statNodes = {};
    function statItem(key, label, value, tag) {
      var node = el(tag || "span", { class: "stat", "data-stat": key },
        el("span", { class: "stat-label" }, label), el("b", null, value));
      statNodes[key] = node;
      return node;
    }
    var statsToggle = el("button", { type: "button", class: "stats-toggle",
      "aria-expanded": "false", "aria-haspopup": "dialog",
      title: "\u4f1a\u8bdd\u7528\u91cf\uff1a\u70b9\u5f00\u770b\u5168\u90e8" },
      statItem("input", "\u8f93\u5165", tokenCount(facts.input_tokens || 0)),
      statItem("output", "\u8f93\u51fa", tokenCount(facts.output_tokens || 0)),
      icon("caret", true));
    stats.appendChild(statsToggle);
    headerStats = {
      root: stats,
      nodes: statNodes,
      /* A running turn keeps a card that is already open in step with the header;
         a closed card is rebuilt when it opens. */
      refresh: function () { if (statsOpen) { fillStatsPop(); } },
      values: {
        turns: facts.turns || 0,
        input: facts.input_tokens || 0,
        output: facts.output_tokens || 0,
        tools: facts.tool_calls || 0
      }
    };
    // Painted by CSS off body.turn-active: the stream owns that class, so the
    // indicator cannot disagree with the turn it describes.
    //
    // Named live-pill, not live: a running turn carries `turn live`, and a global
    // `.live` rule reached it too — the whole turn became an inline-flex row a
    // third of the column wide.
    stats.appendChild(el("span", { class: "live-pill" }, "\u6267\u884c\u4e2d"));
    top.appendChild(stats);
    /* The panel opens from a path in the transcript, and nothing else on the
     * page says it exists — so the reader who never clicks a path never learns
     * there is a place to read files. This is that place. */
    var panelToggle = el("button", { type: "button", class: "top-action",
      title: "\u5728\u53f3\u4fa7\u6253\u5f00\u6587\u4ef6\u9762\u677f" },
      icon("file", true), "\u6587\u4ef6");
    panelToggle.addEventListener("click", function () { openPreviewBrowser(); });
    top.appendChild(panelToggle);
    app.appendChild(top);

    /* Everything the header no longer shows: a popover, not a row. Opening it must
       not move the tabs or the transcript, and it must close as easily as it
       opened. Turns and tool calls stay counted here even while collapsed. */
    var statsPop = el("div", { class: "stats-pop hidden", role: "dialog",
      "aria-label": "\u4f1a\u8bdd\u7528\u91cf" });
    function fillStatsPop() {
      clear(statsPop);
      function row(label, value) {
        statsPop.appendChild(el("span", { class: "pop-row" },
          el("span", { class: "pop-label" }, label), el("b", null, value)));
      }
      var values = headerStats.values;
      row("\u56de\u5408", String(values.turns || 0));
      row("\u8f93\u5165", tokenCount(values.input || 0));
      row("\u8f93\u51fa", tokenCount(values.output || 0));
      row("\u5de5\u5177", String(values.tools || 0));
      row("\u7f13\u5b58\u547d\u4e2d", cacheRate(facts.cache_hit_tokens, facts.cache_miss_tokens, facts.input_tokens) || "\u2014");
      row("\u547d\u4e2d / \u672a\u547d\u4e2d",
        tokenCount(facts.cache_hit_tokens || 0) + " / " + tokenCount(facts.cache_miss_tokens || 0));
    }
    stats.appendChild(statsPop);
    var statsOpen = false;
    function setStatsPop(open) {
      statsOpen = open;
      statsToggle.setAttribute("aria-expanded", open ? "true" : "false");
      if (open) { fillStatsPop(); }
      statsPop.classList.toggle("hidden", !open);
      if (open) {
        document.addEventListener("mousedown", onStatsOutside, true);
        document.addEventListener("keydown", onStatsKey, true);
        return;
      }
      document.removeEventListener("mousedown", onStatsOutside, true);
      document.removeEventListener("keydown", onStatsKey, true);
    }
    function onStatsOutside(event) {
      if (statsPop.contains(event.target) || statsToggle.contains(event.target)) { return; }
      setStatsPop(false);
    }
    function onStatsKey(event) {
      if (event.key !== "Escape") { return; }
      setStatsPop(false);
      statsToggle.focus();
    }
    statsToggle.addEventListener("click", function () { setStatsPop(!statsOpen); });

    app.appendChild(el("div", { class: "modes" },
      el("div", { class: "seg", role: "tablist", "aria-label": "\u89c6\u56fe" },
        modeButton("chat", "\u5bf9\u8bdd", true),
        modeButton("overview", "概览", false),
        modeButton("run", "\u8fd0\u884c", false),
        modeButton("waterfall", "\u65f6\u5e8f", false),
        modeButton("tree", "\u7ed3\u6784", false),
        modeButton("raw", "\u539f\u59cb", false))));

    var body = el("div", { id: "record-body" });
    app.appendChild(body);
    showMode(body, "chat");

    /* Switching views re-renders the transcript and builds a fresh slot: drop the
     * previous one so the same question cannot stack up twice above the input. */
    var staleSlot = app.querySelector(".ask-slot");
    if (staleSlot) { staleSlot.remove(); }
    if (askSlot) { app.appendChild(askSlot); }
    app.appendChild(renderComposer(sessionID));
    // The stream subscribed while the transcript rendered: paint the running
    // state onto the composer that only exists now.
    syncTurnChrome();
    if (empty) { focusComposer(); }

    /* A conversation is read from its newest message, so opening one lands at
     * the bottom. The button is the way back after scrolling up into history. */
    var jump = el("button", { type: "button", class: "scroll-bottom", title: "\u5230\u4f1a\u8bdd\u5e95\u90e8" },
      el("span", { class: "chev" }));
    jump.addEventListener("click", function () {
      chatFollow = true;
      jump.classList.remove("has-new");
      scrollRecordToBottom();
    });
    function syncJump() {
      var distance = body.scrollHeight - body.scrollTop - body.clientHeight;
      jump.classList.toggle("hidden", distance < 160);
    }
    body.addEventListener("scroll", function () {
      chatFollow = chatAtBottom(body);
      if (chatFollow) { jump.classList.remove("has-new"); }
      syncJump();
    });
    app.appendChild(jump);

    if (currentMode === "chat" || scrollToBottom) {
      scrollToBottom = false;
      scrollRecordToBottom();
      syncJump();
    }
  }

  function modeButton(mode, label, pressed) {
    var button = el("button", {
      type: "button",
      "data-mode": mode,
      role: "tab",
      "aria-selected": pressed ? "true" : "false"
    }, label);
    button.addEventListener("click", function () {
      // Switching views must show the view's beginning: keeping the previous
      // scroll offset lands the new view half-way through (or past its end).
      selectMode(mode);
      // The view is drawn from what the page already has, then the open session
      // is re-read and the view redrawn from the answer: the tab switch is what
      // makes a turn finished elsewhere visible, without reloading the page.
      refreshRecord(recordSessionID(currentRecord));
    });
    return button;
  }

  /* One way to change view.
   *
   * There used to be two: the tab handler set aria-selected and reset scroll, the
   * timeline's jump set aria-pressed and did neither, so a jump left 概览 looking
   * selected while 原始 was on screen.
   */
  function selectMode(mode) {
    Array.prototype.forEach.call(document.querySelectorAll(".seg button"), function (button) {
      button.setAttribute("aria-selected", button.getAttribute("data-mode") === mode ? "true" : "false");
    });
    showMode(document.getElementById("record-body"), mode);
    var pane = recordPane();
    if (pane) { pane.scrollTop = 0; }
  }

  function showMode(body, mode) {
    if (!body || !currentRecord) { return; }
    currentMode = mode;
    stopSessionStream();
    clear(body);
    /* Every view but the transcript draws the turns that are loaded. Saying so
     * keeps a waterfall of the last ten turns from reading like a session that
     * only had ten. */
    if (mode !== "chat" && (currentRecord.history || {}).hasMoreBefore) {
      body.appendChild(historyWindowNote());
    }
    if (mode === "overview") {
      // The strip is navigation, not a statistic, but it is about the session as
      // a whole: it sat above every view before, taking height from the
      // transcript on all of them. Here it sits next to the numbers it indexes.
      body.appendChild(timeline(currentRecord));
      body.appendChild(kpiStrip(currentRecord));
      return;
    }
    if (mode === "run") {
      body.appendChild(renderRunners());
      return;
    }
    if (mode === "waterfall") {
      body.appendChild(renderWaterfall(currentRecord));
      return;
    }
    if (mode === "tree") {
      body.appendChild(renderTree(currentRecord));
      return;
    }
    if (mode === "raw") {
      body.appendChild(renderRaw(currentRecord));
      return;
    }
    body.appendChild(renderChat(currentRecord));
    attachSessionStream(body);
  }

  /* The strip that says the current view holds the newest turns, not all of
   * them. Only the transcript can walk back: the other views read one loaded
   * window and would otherwise look complete. */
  function historyWindowNote() {
    return el("div", { class: "history-note muted" },
      "\u5f53\u524d\u663e\u793a\u6700\u8fd1 " + HISTORY_PAGE_TURNS +
      " \u4e2a\u56de\u5408\u3002\u5728\u5bf9\u8bdd\u89c6\u56fe\u5411\u4e0a\u6eda\u52a8\u53ef\u52a0\u8f7d\u66f4\u65e9\u7684\u56de\u5408\u3002");
  }

  /* ---------- kpi ---------- */
  /* Session totals, minus what every turn header already shows.
   *
   * 模型 and 缓存命中 used to be listed here too, but each turn's header carries
   * both — repeating them in the summary made the summary look like a stat sheet
   * nobody needed. What is left is what the headers do not answer: how long the
   * session took, and which calls it spent that time in.
   */
  function kpiStrip(record) {
    var facts = record.facts || {};
    var events = record.events || [];
    var span = sessionSpan(events);
    var slowest = slowestCalls(events, 3);

    var tools = String(facts.tool_calls || 0);
    if (facts.tool_failures) { tools += " \u00b7 " + facts.tool_failures + " \u5931\u8d25"; }

    var items = [
      // User turns, not flow turns: one question makes the engine run extra
      // internal turns (a dispatch, a continuation after a tool), and counting
      // those made a single question look like four.
      ["\u56de\u5408", String(facts.turns || 0), facts.internal_turns ? "+" + facts.internal_turns + " \u6267\u884c\u8f6e" : ""],
      ["\u5de5\u5177\u8c03\u7528", tools],
      ["\u603b\u8017\u65f6", span || "\u2014"],
      ["Token \u5165 / \u51fa", tokenCount(facts.input_tokens) + " / " + tokenCount(facts.output_tokens)],
      ["\u6700\u6162\u5de5\u5177\u8c03\u7528", slowest.length
        ? slowest.map(function (call) { return call.name + " " + call.took; }).join(" \u00b7 ")
        : "\u2014", "", "v-list"]
    ];
    var strip = el("div", { class: "kpi" });
    items.forEach(function (item) {
      strip.appendChild(el("div", null,
        el("div", { class: "k" }, item[0]),
        el("div", { class: "v" + (item[3] ? " " + item[3] : "") },
          String(item[1]),
          item[2] ? el("span", { class: "v-note",
            title: "\u672c\u6b21\u4f1a\u8bdd\u7684\u5185\u90e8\u56de\u5408\uff1a\u6d3e\u7ed9\u4e0b\u6e38 team \u7684\u90a3\u4e00\u8f6e\uff0c\u4ee5\u53ca\u5de5\u5177\u7ed3\u679c\u56de\u6765\u540e\u7684\u7eed\u8dd1" },
            " " + item[2]) : null)));
    });
    return strip;
  }

  function sessionSpan(events) {
    if (!events.length) { return ""; }
    var first = Date.parse((events[0] || {}).created_at || "");
    var last = Date.parse((events[events.length - 1] || {}).created_at || "");
    if (isNaN(first) || isNaN(last) || last < first) { return ""; }
    return elapsed((events[0] || {}).created_at || "", (events[events.length - 1] || {}).created_at || "");
  }

  /* The three calls that ate the session. Paired by tool_call_id: a call that
   * never completed has no duration and is not guessed at. */
  function slowestCalls(events, limit) {
    var started = {};
    var calls = [];
    events.forEach(function (event) {
      var payload = event.payload || {};
      if (event.type === "session.tool_call.started") {
        started[payload.tool_call_id] = { at: event.created_at || "", name: payload.tool_name || "tool" };
        return;
      }
      if (event.type !== "session.tool_call.completed" && event.type !== "session.tool_call.failed") { return; }
      var from = started[payload.tool_call_id];
      if (!from) { return; }
      var took = elapsed(from.at, event.created_at || "");
      if (took) { calls.push({ name: from.name, took: took, ms: Date.parse(event.created_at || "") - Date.parse(from.at) }); }
    });
    calls.sort(function (a, b) { return b.ms - a.ms; });
    return calls.slice(0, limit);
  }

  /* ---------- timeline ---------- */
  /* The event strip: what the session is made of, in order.
   *
   * One row was not enough to navigate by: a 130-event session squeezed into
   * 736px gives each event about five pixels — you can click, but you cannot aim.
   * The strip is one row per user turn, and a segment's width is the time it
   * covered rather than an equal share, so a four-second tool call is visibly
   * wider than a millisecond event and the wide stretches are the waits.
   *
   * Clicking a segment opens the event in place (see eventDetail); that panel
   * links to 原始 for the full table.
   */
  function timeline(record) {
    var events = record.events || [];
    var wrap = el("div", { class: "timeline" });
    var detail = el("div", { class: "event-detail-slot" });
    var selected = null;

    function segmentFor(event, span) {
      var node = el("i", {
        class: eventClass(event),
        style: "flex:" + span,
        title: "#" + event.seq + " " + event.type + "  " + clock(event.created_at || "")
      });
      node.addEventListener("click", function () {
        if (selected) { selected.classList.remove("sel"); }
        selected = node;
        node.classList.add("sel");
        clear(detail);
        detail.appendChild(eventDetail(record, event));
      });
      return node;
    }

    // One row per question: a long session becomes something to scan, not a
    // hairline of indistinguishable pixels.
    var lanes = [];
    events.forEach(function (event) {
      if (event.type === "session.turn.started" || lanes.length === 0) {
        lanes.push({ events: [] });
      }
      lanes[lanes.length - 1].events.push(event);
    });

    lanes.forEach(function (lane, index) {
      var first = lane.events[0];
      var last = lane.events[lane.events.length - 1];
      var row = el("div", { class: "lane" },
        el("span", { class: "lane-name" }, "\u56de\u5408 " + (index + 1)));
      var bar = el("div", { class: "bar" });
      lane.events.forEach(function (event, position) {
        // Width from the gap to the next event: what this one occupied in time.
        var next = lane.events[position + 1];
        var from = Date.parse(event.created_at || "");
        var to = next ? Date.parse(next.created_at || "") : NaN;
        var span = (!isNaN(from) && !isNaN(to) && to > from) ? Math.max(1, Math.round((to - from) / 100)) : 1;
        bar.appendChild(segmentFor(event, span));
      });
      row.appendChild(bar);
      row.appendChild(el("span", { class: "lane-span" }, elapsed(first.created_at || "", last.created_at || "")));
      wrap.appendChild(row);
    });

    var counts = {};
    events.forEach(function (event) {
      var key = eventClass(event);
      counts[key] = (counts[key] || 0) + 1;
    });
    wrap.appendChild(el("div", { class: "legend" },
      legendItem("mm-user", "\u7528\u6237", counts["mm-user"]),
      legendItem("mm-step", "\u6b65\u9aa4", counts["mm-step"]),
      legendItem("mm-tool", "\u5de5\u5177", counts["mm-tool"]),
      legendItem("mm-compact", "\u538b\u7f29", counts["mm-compact"]),
      legendItem("mm-error", "\u9519\u8bef", counts["mm-error"]),
      legendItem("mm-wakeup", "\u5b9a\u65f6\u68c0\u67e5", counts["mm-wakeup"])));
    wrap.appendChild(detail);
    return wrap;
  }

  /* One event, shown in place: the same four fields 原始 lists, without the
   * table's filter and without leaving the summary. */
  function eventDetail(record, event) {
    var payload = event.payload || {};
    var link = el("button", { type: "button", class: "event-detail-link" },
      "\u5728\u300c\u539f\u59cb\u300d\u4e2d\u67e5\u770b");
    link.addEventListener("click", function () {
      selectMode("raw");
      var row = document.getElementById("ev-" + event.seq);
      if (row && row.scrollIntoView) { row.scrollIntoView({ block: "center" }); }
    });
    return el("div", { class: "event-detail" },
      el("div", { class: "event-detail-head" },
        el("span", { class: "seq" }, "#" + event.seq),
        el("span", { class: "type" }, event.type),
        el("span", { class: "when" }, clock(event.created_at || "")),
        link),
      el("pre", null, JSON.stringify(payload, null, 2)));
  }

  function legendItem(cls, label, count) {
    var text = typeof count === "number" ? label + " \u00b7 " + count : label;
    return el("span", null, el("b", { class: cls }), text);
  }

  /* ---------- composer ---------- */
  /* The page was read-only; this sends a turn into the session already on
   * screen: POST /api/sessions/{id}/events with {input, attachments}.
   *
   * That call answers 202 as soon as the message is accepted, so the composer
   * frees immediately — a dispatching turn runs for minutes, and the events
   * describing it arrive on the session stream, not on this response. Whether
   * a turn is still running is shown by the stop button, which the stream
   * drives (markTurnActive), not by the composer's sending state.
   */
  var MAX_ATTACHMENT_BYTES = 8 * 1024 * 1024;
  var scrollToBottom = false;

  function attachmentKind(mime) {
    if (!mime) { return "file"; }
    if (mime.indexOf("image/") === 0) { return "image"; }
    if (mime.indexOf("audio/") === 0) { return "audio"; }
    if (mime.indexOf("video/") === 0) { return "video"; }
    return "file";
  }

  function humanSize(bytes) {
    if (!bytes) { return "0B"; }
    if (bytes < 1024) { return bytes + "B"; }
    if (bytes < 1024 * 1024) { return Math.round(bytes / 1024) + "KB"; }
    if (bytes < 1024 * 1024 * 1024) {
      return (bytes / 1024 / 1024).toFixed(1).replace(/\.0$/, "") + "MB";
    }
    return (bytes / 1024 / 1024 / 1024).toFixed(1).replace(/\.0$/, "") + "GB";
  }

  function readBase64(file) {
    return new Promise(function (resolve, reject) {
      var reader = new FileReader();
      reader.onload = function () {
        var result = String(reader.result || "");
        var comma = result.indexOf(",");
        resolve(comma >= 0 ? result.slice(comma + 1) : result);
      };
      reader.onerror = function () { reject(reader.error || new Error("\u8bfb\u53d6\u5931\u8d25")); };
      reader.readAsDataURL(file);
    });
  }

  /* A draft outlives the page. The text is in this browser already, so keeping
   * it costs nothing and losing it costs the whole question: a reload, a closed
   * tab, or a send that never reached the server all leave the box empty on a
   * page that has no other copy. Cleared only when a send is accepted — the one
   * event that means the text is now somewhere else. */
  var DRAFT_PREFIX = "heron.draft.";

  function readDraft(sessionID) {
    try { return window.localStorage.getItem(DRAFT_PREFIX + sessionID) || ""; } catch (error) { return ""; }
  }

  function writeDraft(sessionID, text) {
    try {
      if (text) { window.localStorage.setItem(DRAFT_PREFIX + sessionID, text); }
      else { window.localStorage.removeItem(DRAFT_PREFIX + sessionID); }
    } catch (error) { /* storage disabled: the draft lives in memory only */ }
  }

  function renderComposer(sessionID) {
    var pending = [];
    var busy = false;
    /* In a meta conversation the correspondent is fixed: every message leaves
     * with "@meta", and the @ picker would only offer addresses this
     * conversation will drop. */
    var metaSession = isMetaSession(sessionID);

    var chips = el("div", { class: "chips" });
    var input = el("textarea", {
      class: "composer-input",
      rows: "1",
      // The question card may already be on screen: the composer is rendered
      // after the transcript, so it asks the DOM rather than the other way round.
      placeholder: metaSession
        ? META_COMPOSER_PLACEHOLDER
        : (document.querySelector(".ask-card") ? ASK_PLACEHOLDER : COMPOSER_PLACEHOLDER)
    });
    var filePicker = el("input", { type: "file", multiple: "multiple", class: "composer-file" });
    var attachButton = el("button", { type: "button", class: "composer-attach" }, icon("paperclip", true), "\u9644\u4ef6");
    var sendButton = el("button", { type: "button", class: "composer-send" }, "\u53d1\u9001");
    var stopButton = el("button", { type: "button", class: "composer-stop" }, "\u505c\u6b62");
    /* Shown instead of 停止 when the runtime says this turn has no runner: the
     * action a reader wants from a dead turn is "resume", not "stop". */
    var resumeButton = el("button", { type: "button", class: "composer-resume" }, "\u7ee7\u7eed");
    var status = el("span", { class: "composer-status" }, "");

    /* While the input is a bare "@prefix", offer the Team names this Flow binds.
       The names come from the runtime snapshot, so the list cannot drift from
       what the engine would accept; picking one just writes the prefix and the
       person keeps typing the message. */
    var targetHints = el("div", { class: "composer-targets", hidden: "hidden" });

    var box = el("div", { class: "composer" },
      chips,
      targetHints,
      input,
      el("div", { class: "composer-bar" },
        attachButton,
        filePicker,
        status,
        sendButton,
        resumeButton,
        stopButton));

    resumeButton.addEventListener("click", function () {
      var interrupted = currentInterrupted();
      if (!interrupted) { return; }
      resumeButton.disabled = true;
      status.textContent = "\u6b63\u5728\u7ee7\u7eed\u4e0a\u6b21\u4e2d\u65ad\u7684\u6267\u884c\u2026";
      status.dataset.turnHint = "1";
      requestResume(sessionID, interrupted, function (message) {
        resumeButton.disabled = false;
        status.textContent = message;
        status.dataset.turnHint = "1";
      });
    });

    function refreshChips() {
      clear(chips);
      chips.style.display = pending.length ? "" : "none";
      pending.forEach(function (item, index) {
        var remove = el("button", { type: "button", class: "chip-x", title: "\u79fb\u9664", "aria-label": "\u79fb\u9664" }, icon("close", true));
        remove.addEventListener("click", function () {
          pending.splice(index, 1);
          refreshChips();
        });
        chips.appendChild(el("span", { class: "chip" },
          el("span", { class: "chip-kind" }, item.kind),
          el("span", { class: "chip-name" }, item.name),
          el("span", { class: "chip-size" }, humanSize(item.size_bytes)),
          remove));
      });
    }

    function addFiles(files) {
      if (!files || !files.length) { return; }
      Array.prototype.forEach.call(files, function (file) {
        if (file.size > MAX_ATTACHMENT_BYTES) {
          status.textContent = "\u300c" + file.name + "\u300d \u8d85\u8fc7 " + humanSize(MAX_ATTACHMENT_BYTES) + "\uff0c\u672a\u6dfb\u52a0\u3002";
          return;
        }
        /* Whether a file reaches the provider depends on which content blocks
         * that provider builds, so a text file may work under one and not
         * another — that answer is only known at the request, and the send path
         * already puts the chips back when it fails. Audio and video are the
         * exception: no request builder has a branch for them, so those fail
         * whatever the model is. Refusing them here costs nothing usable. */
        var kind = attachmentKind(file.type);
        if (kind === "audio" || kind === "video") {
          status.textContent = "\u300c" + file.name + "\u300d \u65e0\u6cd5\u643a\u5e26\uff1a\u5f53\u524d\u53ea\u652f\u6301\u56fe\u7247\u4e0e\u6587\u6863\u3002";
          return;
        }
        readBase64(file).then(function (data) {
          pending.push({
            name: file.name || "pasted",
            mime_type: file.type || "application/octet-stream",
            kind: kind,
            size_bytes: file.size || 0,
            data_base64: data
          });
          refreshChips();
        }).catch(function (error) {
          status.textContent = "\u8bfb\u53d6\u300c" + file.name + "\u300d\u5931\u8d25\uff1a" + error.message;
        });
      });
    }

    // Sending only disables the composer. Whether a turn is running is shown by
    // the stop button, which the session stream drives (see markTurnActive):
    // an accepted message frees the composer at once, while the turn it started
    // may still be running.
    function setBusy(value, text) {
      busy = value;
      box.classList.toggle("busy", value);
      input.disabled = value;
      attachButton.disabled = value;
      /* Disabled, not hidden: a message sent while a turn runs steers that turn,
         and hiding the button also took away the auto margin that kept the row's
         buttons on the right. */
      sendButton.disabled = value;
      status.textContent = text || "";
    }

    function autosize() {
      input.style.height = "auto";
      input.style.height = Math.min(input.scrollHeight || 0, 180) + "px";
    }

    /* Team names are fetched once and kept: the Flow does not change while the
     * composer is open, and a request per keystroke would be a lot of chatter for
     * a list that is almost always the same. */
    var teamNames = null;
    var teamNamesRequest = null;

    function loadTeamNames() {
      if (teamNames) { return Promise.resolve(teamNames); }
      if (teamNamesRequest) { return teamNamesRequest; }
      teamNamesRequest = apiFetch("/api/config")
        .then(function (response) { return response.ok ? response.json() : null; })
        .then(function (config) {
          /* A non-2xx answer is not the same as "this Flow binds no Teams":
             caching the empty list is what left the hints dead until reload. */
          if (!config) { teamNamesRequest = null; return []; }
          /* The names "@" accepts are the Flow's binding names, which live under
           * flow.teams — config.teams lists Team definitions, whose ids are a
           * different word for the same thing and not what the runtime resolves. */
          var bindings = (config.flow || {}).teams || [];
          teamNames = bindings.map(function (team) { return team.name; }).filter(Boolean);
          return teamNames;
        })
        .catch(function () {
          teamNamesRequest = null;
          return [];
        });
      return teamNamesRequest;
    }

    /* The @-token under the caret, anywhere in the box.
     *
     * Naming a Team used to require the whole input to be a bare "@prefix", so
     * the list vanished as soon as anything else was typed: a Team could not be
     * named after the message it was about. A token is the run of characters
     * from the last whitespace to the caret, starting with "@". */
    function targetToken() {
      if (isMetaSession(sessionID)) { return null; }
      var caret = input.selectionStart;
      if (caret === null || caret === undefined) { caret = input.value.length; }
      var before = input.value.slice(0, caret);
      var match = /(^|\s)@([^\s]*)$/.exec(before);
      if (!match) { return null; }
      return { start: caret - match[2].length - 1, end: caret, prefix: match[2] };
    }

    function refreshTargets() {
      var token = targetToken();
      if (!token) { targetHints.hidden = true; clear(targetHints); return; }
      loadTeamNames().then(function (names) {
        var now = targetToken();
        /* The person kept typing while the list was being fetched: what is about
         * to be drawn belongs to a token that no longer sits at the caret. */
        if (!now || now.start !== token.start || now.end !== token.end) { return; }
        var matches = names.filter(function (name) { return name.indexOf(now.prefix) === 0; });
        clear(targetHints);
        targetHints.hidden = matches.length === 0;
        matches.forEach(function (name) {
          var pick = el("button", { type: "button", class: "composer-target" }, "@" + name);
          pick.addEventListener("click", function () {
            /* Replace the token where it stands, not the whole box: the text
               around it is the message the reader already wrote. */
            var at = targetToken() || token;
            var value = input.value;
            var caret = at.start + name.length + 2;
            input.value = value.slice(0, at.start) + "@" + name + " " + value.slice(at.end);
            targetHints.hidden = true;
            autosize();
            input.focus();
            input.setSelectionRange(caret, caret);
          });
          targetHints.appendChild(pick);
        });
      });
    }

    /* Bumped on every send and on every stop. A POST that answers after the
     * reader already stopped (or started another turn) must not touch the UI. */
    var runToken = 0;

    function submit() {
      if (busy) { return; }
      var typed = input.value;
      var value = typed.trim();
      if (!value && pending.length === 0) { return; }
      /* The first message turns a blank session into a named one. Everything the
       * header shows — the title, the turn counter, the running state — is
       * derived from the record, and the record on screen still says "no turns
       * yet"; only the sidebar row was patched here, which is why the row named
       * the conversation while the header above it stayed empty. */
      var wasBlank = !!app.querySelector(".chat .empty");
      var payload = { input: value };
      /* The runtime takes the start binding from the request, so the message the
       * reader typed is what the transcript shows — no "@meta " prefix to read
       * past, and a leftover "@lead" cannot address anyone else. */
      if (isMetaSession(sessionID)) { payload.team = "meta"; }
      if (pending.length) { payload.attachments = pending.slice(); }

      var token = ++runToken;

      setSidebarTitle(sessionID, value);

      input.value = "";
      autosize();
      // The text stays in storage until the POST is accepted: a send that fails
      // and a reload in between both have to leave it somewhere, and the input
      // box is emptied the moment the turn starts.
      writeDraft(sessionID, typed);
      targetHints.hidden = true;
      // Kept aside so a rejected send puts the files back with the text. The
      // chips used to clear before the POST and stay cleared, which made a
      // failure cost the reader everything they had attached.
      var sentAttachments = pending.slice();
      pending = [];
      refreshChips();
      setBusy(true, "\u5df2\u53d1\u9001\uff0c\u6b63\u5728\u6267\u884c\u2026");
      chatFollow = true;
      scrollRecordToBottom();

      /* 202 means accepted, not done. The body says *where* it was accepted:
       * `steered` means the turn that is running already has the message and
       * will read it before its next decision, `queued` alone means the next
       * turn will. Showing the difference is the point — otherwise the message
       * leaves the composer and nothing visible happens for minutes. */
      apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/events", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload)
      })
        .then(function (response) {
          if (response.ok) { return response.json(); }
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        })
        .then(function (accepted) {
          // Accepted, so the text is no longer a draft: keeping it would put the
          // message that just started a turn back in the box on the next redraw.
          // Done before the token check: a stop() in between bumps the token and
          // the redraw it triggers would otherwise re-fill this very message.
          // Compared against the stored text so a draft typed after the stop is
          // left alone.
          if (readDraft(sessionID) === typed) { writeDraft(sessionID, ""); }
          if (token !== runToken) { return; }
          var hint = "";
          if (accepted && accepted.steered) {
            hint = "\u5df2\u63d2\u5165\u5f53\u524d\u8f6e\u6b21";
          } else if (accepted && accepted.queued) {
            hint = "\u5df2\u6392\u961f\uff1a\u5f53\u524d\u8f6e\u7ed3\u675f\u540e\u6267\u884c\u3002";
          }
          setBusy(false, hint);
          // Accepted but not yet running: keep the stop button where it is until
          // this turn's own event lands.
          if (!document.body.classList.contains("turn-active")) { markSendPending(); }
          // A blank page has no title, no counters and no run state to update in
          // place: re-read the record once now that the first turn exists.
          if (wasBlank) { refreshRecord(sessionID); }
          // A message is an answer too: leaving the card armed would invite a
          // second answer to the same question.
          Array.prototype.forEach.call(document.querySelectorAll(".ask-card"), function (card) {
            if (!card.classList.contains("ask-sent")) { markAskAnswered(); }
          });
        })
        .catch(function (error) {
          if (error && error.unauthorized) { return; }
          if (token !== runToken) { return; }
          // The send did not land, so the text goes back where it came from
          // instead of only into the error line — and so do the attachments,
          // which are the part the reader cannot retype.
          input.value = typed;
          autosize();
          pending = sentAttachments;
          refreshChips();
          /* The refusal is a state, not a bad request: the message will land
           * once the unfinished turn is dealt with, so name the two ways to
           * deal with it instead of quoting the runtime error. */
          var refusal = "\u53d1\u9001\u5931\u8d25\uff1a" + error.message;
          if (String(error.message || "").indexOf("unfinished execution") >= 0) {
            refusal = "\u4e0a\u4e00\u8f6e\u6ca1\u6709\u6536\u5c3e\uff1a\u5148\u64a4\u9500\u90a3\u4e00\u8f6e\u518d\u91cd\u65b0\u53d1\u9001\uff0c\u6216\u70b9\u300c\u7ee7\u7eed\u300d\u91cd\u653e\u8fd9\u4e00\u8f6e\u3002";
          }
          setBusy(false, refusal);
        });
    }

    /* Stopping is two things, and only the first one is fully ours to do:
     * drop the client stream, and ask the server to cancel the session. The
     * server marks the session cancelled; whether the in-flight model call dies
     * with it depends on ctx propagation inside the runtime, which this page
     * cannot see. So the copy says "停止" and reports what the server answered,
     * rather than claiming the work definitely ended. */
    var stopping = false;

    function stop() {
      // The button is shown by CSS from the same class, so a click that arrives
      // here is a click on a visible button. The guard that used to sit here
      // tested that class instead, which made the handler depend on a style rule
      // nothing guaranteed — and the listener itself was missing, so the button
      // did nothing at all. `stopping` is the real duplicate-click guard.
      if (stopping) { return; }
      stopping = true;
      runToken += 1;
      setBusy(false, "\u6b63\u5728\u8bf7\u6c42\u505c\u6b62\u2026");
      apiFetch("/api/cancel?session_id=" + encodeURIComponent(sessionID), { method: "POST" })
        .then(function (response) {
          if (response.ok) { return response.json(); }
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        })
        .then(function () {
          stopping = false;
          /* Stopping is not a reload. Rebuilding the page dropped the reader's
             scroll position and every fold they had opened; the turn is marked
             stopped where it stands, and its own terminal event still arrives to
             fill in the real outcome. */
          settleStoppedTurns();
          setBusy(false, "\u5df2\u8bf7\u6c42\u505c\u6b62");
        })
        .catch(function (error) {
          stopping = false;
          if (error && error.unauthorized) { return; }
          setBusy(false, "\u505c\u6b62\u5931\u8d25\uff1a" + error.message);
        });
    }

    input.addEventListener("keydown", function (event) {
      // isComposing: an Enter that confirms an IME candidate must not send.
      if (event.key === "Enter" && !event.shiftKey && !event.isComposing) {
        event.preventDefault();
        submit();
      }
    });
    input.addEventListener("input", function () {
      autosize();
      refreshTargets();
      writeDraft(sessionID, input.value);
    });
    sendButton.addEventListener("click", submit);
    stopButton.addEventListener("click", stop);
    attachButton.addEventListener("click", function () { filePicker.click(); });
    filePicker.addEventListener("change", function () {
      addFiles(filePicker.files);
      filePicker.value = "";
    });
    box.addEventListener("paste", function (event) {
      var files = (event.clipboardData && event.clipboardData.files) || [];
      if (!files.length) { return; } // plain text keeps the browser default
      event.preventDefault();
      addFiles(files);
    });
    box.addEventListener("dragover", function (event) {
      event.preventDefault();
      box.classList.add("dragging");
    });
    box.addEventListener("dragleave", function () { box.classList.remove("dragging"); });
    box.addEventListener("drop", function (event) {
      event.preventDefault();
      box.classList.remove("dragging");
      if (event.dataTransfer && event.dataTransfer.files) { addFiles(event.dataTransfer.files); }
    });

    refreshChips();
    // The draft is put back after the box is in the document: the textarea has
    // no measurable height before that, so sizing it here would collapse it.
    var draft = readDraft(sessionID);
    if (draft) {
      input.value = draft;
      window.requestAnimationFrame(autosize);
    }
    return box;
  }

  /* ---------- live run ---------- */
  /* Sending a turn used to mean staring at a disabled button for minutes: the
   * POST answers only when the whole flow turn is done. This subscribes to the
   * session event stream first, then posts, so the transcript grows while the
   * turn runs — tool calls, team dispatches and agent messages appear as they
   * are written.
   *
   * The stream is read with fetch + ReadableStream rather than EventSource:
   * EventSource cannot send the Authorization header, and this endpoint is
   * behind the bearer token.
   */
  function lastSeqOf(record) {
    var max = 0;
    ((record && record.events) || []).forEach(function (event) {
      if (event.seq > max) { max = event.seq; }
    });
    return max;
  }

  /* The first sequence of the turns a loaded page holds. Session-level events
   * (created, renamed) ride along on every page with a sequence far below its
   * turns, so counting them would send every walk back to the beginning of the
   * conversation. A page with no turn at all falls back to its lowest seq. */
  function oldestSeqOf(events) {
    var oldest = 0;
    var anySeq = 0;
    (events || []).forEach(function (event) {
      if (typeof event.seq !== "number") { return; }
      if (!anySeq || event.seq < anySeq) { anySeq = event.seq; }
      if (!event.flow_turn_id) { return; }
      if (!oldest || event.seq < oldest) { oldest = event.seq; }
    });
    return oldest || anySeq;
  }

  function subscribeLive(sessionID, lastSeq, onEvent, onError) {
    var controller = new AbortController();
    var stopped = false;
    apiFetch("/api/stream?session_id=" + encodeURIComponent(sessionID) + "&follow=1", {
      headers: { "Last-Event-ID": String(lastSeq || 0) },
      signal: controller.signal
    })
      .then(function (response) {
        if (!response.ok || !response.body) { throw new Error("HTTP " + response.status); }
        var reader = response.body.getReader();
        var decoder = new TextDecoder();
        var buffer = "";
        function parseFrame(frame) {
          var payload = [];
          frame.split("\n").forEach(function (line) {
            if (line.indexOf("data:") === 0) { payload.push(line.slice(5).trim()); }
          });
          if (!payload.length) { return; } // id-only or `event: task` frames
          try { onEvent(JSON.parse(payload.join("\n"))); } catch (error) { /* skip malformed */ }
        }
        function pump() {
          return reader.read().then(function (chunk) {
            if (chunk.done) { return; }
            buffer += decoder.decode(chunk.value, { stream: true });
            var index;
            while ((index = buffer.indexOf("\n\n")) >= 0) {
              var frame = buffer.slice(0, index);
              buffer = buffer.slice(index + 2);
              parseFrame(frame);
            }
            return pump();
          });
        }
        return pump();
      })
      .catch(function (error) {
        if (stopped) { return; }
        if (error && error.unauthorized) { return; }
        if (error && error.name === "AbortError") { return; }
        onError(error);
      });
    return function () { stopped = true; controller.abort(); };
  }

  /* One flow turn, built event by event. Mirrors renderTurn's markup so a live
   * turn and the same turn replayed from history look alike. */
  /* The "this is a new conversation" line is drawn only while there are no turns.
   * Turns arrive later over the stream, not through a redraw, so the hint has to
   * be dropped by whoever appends the first one — otherwise it sits above the
   * conversation the reader just started. */
  function dropEmptyHint() {
    var hint = app.querySelector(".chat > .empty");
    if (hint) { hint.remove(); }
  }

  function createLiveTurn(flowTurnID) {
    var view = {
      id: flowTurnID,
      box: el("div", { class: "turn live", "data-turn": flowTurnID }),
      head: el("div", { class: "turn-status" }),
      tags: el("span", { class: "tags" }),
      timing: el("span", { class: "turn-span" }, "\u6267\u884c\u4e2d"),
      body: el("div", null),
      tools: {},
      toolStarts: {},
      spans: {},
      lastSeqOfCall: {},
      lastText: "",
      startedAt: "",
      endedAt: "",
      reply: "",
      error: "",
      runningTools: []
    };
    /* The turn id is engine bookkeeping; cards replayed from the record label
     * themselves by origin instead. Keep the id in the tooltip only. */
    /* The status line closes the turn instead of opening it: the conversation
       follows its newest content, so a line at the top spends the whole run
       scrolled out of view. */
    view.head.appendChild(view.tags);
    view.head.appendChild(view.timing);
    view.box.appendChild(view.body);
    view.box.appendChild(view.head);
    view.run = toolRun(view.body, { live: true });

    /* What is running right now, in the turn header. The header otherwise says
       only that the turn is executing; the reader has to open folds to find out
       whether it is waiting on a model or on a command. */
    view.now = el("span", { class: "turn-now", hidden: "hidden" });
    view.head.appendChild(view.now);

    /* How long a call has been running. Past an hour the number stops describing
       work and starts describing a record with no end in it, which is a thing to
       say plainly rather than as 52337m28s. */
    function runningTook(startISO) {
      var start = new Date(startISO).getTime();
      if (isNaN(start)) { return ""; }
      if (Date.now() - start > 3600000) { return "1 \u5c0f\u65f6\u4ee5\u4e0a"; }
      return elapsed(startISO, new Date().toISOString());
    }

    view.refreshNow = function () {
      if (!view.runningTools.length) {
        view.now.hidden = true;
        view.now.textContent = "";
        return;
      }
      var latest = view.runningTools[view.runningTools.length - 1];
      var took = runningTook(latest.start);
      var detail = [latest.name, latest.arg].filter(Boolean).join(" ");
      var many = view.runningTools.length > 1 ? view.runningTools.length + " \u4e2a\u5728\u8dd1 \u00b7 " : "";
      view.now.hidden = false;
      view.now.textContent = many + detail + (took ? " \u00b7 \u5df2 " + took : "");
    };

    /* How long the turn has been running, next to how it ended. A finished turn
       shows its duration; without the same number while it runs, "执行中" says
       only that something is happening, not whether it is still moving. */
    var timingTimer = 0;
    function paintTiming() {
      var start = new Date(view.startedAt).getTime();
      var now = Date.now();
      if (isNaN(start) || now < start) {
        view.timing.textContent = "\u6267\u884c\u4e2d";
        return;
      }
      /* Past an hour the number stops being a duration and starts being a
         suspicion: a turn whose process died keeps its started event and never
         gets a terminal one, and "已 53525m" would present that as work in
         progress. */
      view.timing.textContent = now - start > 3600000
        ? "\u6267\u884c\u4e2d \u00b7 \u5df2 1 \u5c0f\u65f6\u4ee5\u4e0a"
        : "\u6267\u884c\u4e2d \u00b7 \u5df2 " + elapsed(view.startedAt, new Date(now).toISOString());
      view.refreshNow();
    }
    view.startTiming = function () {
      paintTiming();
      if (timingTimer) { return; }
      timingTimer = setInterval(function () {
        // A rebuild drops the view without finishing it, so the timer has to
        // notice its node is gone rather than paint forever.
        if (!view.box.isConnected) { view.stopTiming(); return; }
        paintTiming();
      }, 1000);
    };
    view.stopTiming = function () {
      if (timingTimer) { clearInterval(timingTimer); timingTimer = 0; }
    };

    view.push = function (event) {
      var payload = event.payload || {};
      var call = event.call_turn_id || "";

      if (event.type === "session.turn.started") {
        view.startedAt = event.created_at || "";
        view.startTiming();
        if (payload.input || turnAttachments(payload).length) {
          var liveMessage = el("div", { class: "msg from-user" },
            el("div", { class: "who" }, "\u4f60", stamp(event.created_at)),
            el("div", { class: "body" }, payload.input || ""));
          var liveAttachments = turnAttachments(payload);
          if (liveAttachments.length) { liveMessage.appendChild(attachmentChips(liveAttachments)); }
          view.body.appendChild(liveMessage);
        }
        return;
      }

      /* A message the user sent while this turn was running. It belongs inside
       * the turn, at the point it was taken: the answer below is replying to it
       * too, and a reader who cannot see it would think the turn changed its
       * mind on its own. */
      if (event.type === "session.user_input.injected") {
        view.run.segment();
        view.body.appendChild(el("div", { class: "msg from-user" },
          el("div", { class: "who" }, "\u4f60\uff08\u63d2\u8bdd\uff09", stamp(event.created_at)),
          el("div", { class: "body" }, payload.input || "")));
        return;
      }

      if (event.type === "session.agent_turn.started" && call) {
        view.spans[call] = { start: event.created_at || "", end: "" };
        return;
      }
      if (event.type === "session.agent_turn.completed" && call) {
        if (!view.spans[call]) { view.spans[call] = { start: "", end: "" }; }
        view.spans[call].end = event.created_at || "";
        return;
      }

      if (event.type === "session.team_turn.started") {
        var team = (payload.team_turn && payload.team_turn.team_id) || event.team_id || "";
        var teamID = (payload.team_turn && payload.team_turn.id) || "";
        // Calls belong to the Team that made them: a second dispatch while the
        // first is still working must not be folded in with it.
        view.run.setTeam(team);
        var row = el("div", { class: "step team-step", "data-team-turn": teamID },
          el("span", { class: "step-kind" }, "\u6d3e\u53d1"),
          el("span", { class: "step-target" }, team || "team"),
          stamp(event.created_at),
          el("span", { class: "step-state" }, "\u8fd0\u884c\u4e2d"));
        view.body.appendChild(row);
        view["team_" + teamID] = row;
        return;
      }
      if (event.type === "session.team_turn.ended") {
        // The terminal event carries the finished turn under team_result.turn.
        var doneTurn = (payload.team_result || {}).turn || {};
        var doneID = doneTurn.id || event.team_turn_id || "";
        var doneRow = view["team_" + doneID];
        if (doneRow) {
          var state = doneRow.querySelector(".step-state");
          if (state) { state.textContent = "\u5b8c\u6210"; }
          var took = elapsed(doneTurn.started_at || "", event.created_at || "");
          if (took) { doneRow.appendChild(el("span", { class: "took" }, took)); }
        }
        return;
      }

      if (event.type === "session.agent.model_response") {
        var reply = modelReply(payload);
        var liveThought = reasoningText(payload);
        if (liveThought) {
          view.run.segment();
          view.body.appendChild(thinkingText(liveThought));
        }
        // A reasoning model answers with thinking plus a tool call and no text;
        // returning here would drop the thinking that explains the call.
        if (!reply.body) { return; }
        // The tools that follow this message are what it led to; keeping them
        // out of the fold above is what makes the message readable as a step.
        view.run.segment();
        view.lastText = reply.body;
        view.lastSeqOfCall[call] = event.seq;
        var body = el("div", { class: "body markdown" }, renderMarkdown(reply.body));
        if (reply.raw) {
          body.appendChild(el("details", { class: "raw-reply" },
            el("summary", null, "\u539f\u59cb\u8f93\u51fa"),
            el("pre", null, reply.raw)));
        }
        var speaker = speakerLabel(event);
        /* Marked as a step while the turn runs: the model says things on the
           way to the answer, and at this point the page cannot tell the reader
           which of them will turn out to be the answer. `finish` promotes the
           last one. */
        var who = el("div", { class: "who" },
          multiTeam() && speaker.team ? el("span", { class: "who-team" }, speaker.team + " / ") : null,
          speaker.agent || "\u52a9\u624b",
          stamp(event.created_at),
          el("span", { class: "interim-tag" }, "\u8fc7\u7a0b"));
        var message = el("div", { class: "msg from-agent interim" }, who, body,
          messageCopyButton(reply.body));
        view.body.appendChild(message);
        return;
      }

      if (event.type === "session.tool_call.started") {
        var key = payload.tool_call_id || ("seq-" + event.seq);
        var tool = buildTool(payload);
        tool.classList.add("running");
        /* Kept closed while it runs. An open row rewrote its own height on every
           chunk of the call it was showing, and a turn with several calls spent
           the whole run jumping; the header line names what is running instead. */
        view.tools[key] = view.run.add(tool, payload, event);
        view.toolStarts[key] = event.created_at || "";
        view.runningTools.push({
          id: key,
          name: payload.tool_name || "tool",
          arg: toolSummary(payload.tool_name, payload.arguments || {}),
          start: event.created_at || ""
        });
        view.refreshNow();
        return;
      }
      if (event.type === "session.tool_call.completed" || event.type === "session.tool_call.failed") {
        var target = view.tools[payload.tool_call_id || ""];
        if (!target) { return; }
        var doneKey = payload.tool_call_id || "";
        target.classList.remove("running");
        var label = target.querySelector(".state");
        /* How long this call took: the start is the event that opened it, so the
           number is the call's own, not the turn's. */
        var callTook = elapsed(view.toolStarts[doneKey] || "", event.created_at || "");
        if (label) {
          label.textContent = (event.type === "session.tool_call.failed" ? "\u5931\u8d25" : "\u6210\u529f") +
            (callTook ? " \u00b7 " + callTook : "");
        }
        view.runningTools = view.runningTools.filter(function (item) { return item.id !== doneKey; });
        view.refreshNow();
        var pre = target.querySelector("pre.out");
        if (pre) {
          pre.textContent = event.type === "session.tool_call.failed"
            ? (payload.error || "")
            : (typeof payload.content === "string" ? payload.content : JSON.stringify(payload.content || "", null, 2));
        }
        if (event.type === "session.tool_call.failed") {
          target.classList.add("failed");
          /* A failure is the one row worth opening without being asked: its
             output is the reason the turn is about to go wrong. */
          target.open = true;
          view.run.failure();
        }
        return;
      }

      // An approval request is a turn that stopped to ask a human. It is a step
      // like a Team dispatch, and the answer is a second field, not a new turn.
      if (event.type === "session.approval.requested") {
        var approval = payload.approval || {};
        var approvalRow = el("div", { class: "step approval-step", "data-request": approval.request_id || "" },
          el("span", { class: "step-kind" }, "\u5ba1\u6279"),
          el("span", { class: "step-target" }, approval.tool_name || "tool"),
          stamp(event.created_at),
          el("span", { class: "step-state" }, "\u7b49\u5f85\u5ba1\u6279"));
        view["approval:" + (approval.request_id || approval.tool_call_id || "")] = approvalRow;
        view.body.appendChild(approvalRow);
        return;
      }
      if (event.type === "session.approval.resolved") {
        var decision = payload.approval || {};
        var pendingRow = view["approval:" + (decision.request_id || "")];
        if (!pendingRow) { return; }
        var pendingState = pendingRow.querySelector(".step-state");
        if (pendingState) { pendingState.textContent = decision.approved ? "\u5df2\u6279\u51c6" : "\u5df2\u62d2\u7edd"; }
        if (decision.reason) { pendingRow.appendChild(el("span", { class: "took" }, decision.reason)); }
        return;
      }
    };

    view.finish = function (event) {
      var payload = event.payload || {};
      view.stopTiming();
      // Nothing is running any more, so the header stops naming a current call.
      view.runningTools = [];
      view.refreshNow();
      view.endedAt = event.created_at || "";
      var total = elapsed(view.startedAt, view.endedAt);
      view.timing.textContent = total ? "完成 \u00b7 " + total : "完成";
      view.origin = payload.origin || "";
      view.reply = payload.reply || "";
      view.error = payload.error || "";
      view.intermediate = payload.intermediate === true;
      if (payload.limit) {
        view.body.appendChild(el("div", { class: "error-box" },
          "\u9650\u5236 " + payload.limit.name + " \u89e6\u53d1\uff08\u9608\u503c " + payload.limit.value +
          "\uff0c\u5b9e\u9645 " + payload.limit.observed + "\uff09"));
      } else if (view.error && payload.stop_reason !== "cancelled") {
        /* A cancelled turn carries the reason "turn cancelled", which is the
           outcome the person asked for, not a failure to report in red. The
           outcome line already says 结束：已取消. */
        view.body.appendChild(el("div", { class: "error-box" }, view.error));
      } else if (view.reply && view.reply.trim() !== view.lastText.trim()) {
        view.body.appendChild(el("div", { class: "msg from-agent" },
          el("div", { class: "who" }, "\u56de\u5408\u7b54\u590d", stamp(event.created_at)),
          el("div", { class: "body markdown" }, renderMarkdown(view.reply))));
      }
      if (view.intermediate) { view.tags.appendChild(tag("\u4e2d\u95f4\u56de\u5408")); }
      if (view.origin === "wakeup") { view.tags.appendChild(tag("\u5b9a\u65f6\u68c0\u67e5", "warn")); }
      // Same four fields the static renderer reads off the same event: the
      // deliveries a Team sent the user, where the reply came from, and how the
      // turn ended.
      renderDeliveries(view.body, payload.deliveries);
      renderContributors(view.body, payload.contributors);
      renderTurnOutcome(view.body, payload.stop_reason, payload.awaiting);
      /* Whatever the agent said last is the answer; everything before it was a
         step and gets folded below. Only the answer loses its 过程 mark. */
      var interimAnswers = view.body.querySelectorAll(".msg.from-agent.interim");
      if (interimAnswers.length) {
        var answer = interimAnswers[interimAnswers.length - 1];
        answer.classList.remove("interim");
        var interimTag = answer.querySelector(".interim-tag");
        if (interimTag) { interimTag.remove(); }
      }
      foldProcess(view.body);
      // Durations land once the call actually has an end; until then the
      // per-message slot stays empty rather than guessing.
      Object.keys(view.spans).forEach(function (callID) {
        var span = view.spans[callID];
        var took = elapsed(span.start, span.end);
        if (!took) { return; }
        var slot = view.body.querySelector('.took-slot[data-call="' + callID + '"]');
        if (slot) { slot.textContent = took; }
      });
      var total = elapsed(view.startedAt, view.endedAt);
      view.timing.textContent = total;
      view.timing.title = "";
      view.box.classList.remove("live");
    };

    /* The closing frame can be missed — the stream may drop right after the
     * turn ends. The POST already told us the turn is over, so settle rather
     * than leave a turn pulsing "运行中…" forever. */
    view.settle = function () {
      view.box.classList.remove("live");
      if (view.timing.textContent === "\u8fd0\u884c\u4e2d\u2026") { view.timing.textContent = ""; }
    };

    return view;
  }

  /* The transcript follows the session while the page is open.
   *
   * Subscribing only for the duration of one POST covers the turn the reader
   * sent and nothing else: a dispatched team comes back minutes later, and a
   * scheduled wake-up has no request behind it at all, so those turns landed in
   * the log with the page showing nothing new until a reload. */
  var sessionStream = null;

  /* Live views for turns the record still had open when it was read. renderChat
   * builds them from the record; attachSessionStream takes them over and keeps
   * appending, so a turn that was already running keeps growing on screen. */
  var liveTurnViews = {};

  /* A turn is active from its started event to its terminal one. The stop
   * button follows this rather than the composer's sending state: a message
   * that was accepted but whose turn is still running must keep 停止 available. */
  var activeTurns = 0;
  /* What the runtime last said about "is anything running here", keyed by
   * session. The event fold cannot answer it: a turn whose process died keeps its
   * started event and never gets a terminal one, so the fold calls it running
   * forever. Rendering happens more than once (tab switches, stream reconnects),
   * and each render re-primes that count — so the answer has to outlive the
   * render, not just correct it once. */
  var runningCache = {};
  var RUNNING_HINT = "\u6b63\u5728\u6267\u884c\u2026";

  /* The stop button and the running hint follow the turn, not the composer's
   * sending state: an accepted message frees the composer at once, while the
   * turn it started may run for minutes. */
  /* A flow turn ends exactly once, through session.turn.ended: stop_reason
   * says how, awaiting says who it is waiting for. There is no second name to
   * remember. */
  function isTurnEndType(type) {
    return type === "session.turn.ended";
  }

  /* Does the record still hold a turn open?
   *
   * The events decide, not the session status: status is written when a turn
   * starts and rewritten when it ends, so a process killed mid-turn leaves it
   * "running" for good — and with the status as the source, the stop button then
   * never goes away. The events are what the runtime folds anyway: a turn is
   * active from its started event until its terminal one. */
  /* Which turns the record still has open: started, no terminal event. They are
   * the ones whose later events describe work the page has not drawn yet. */
  function openTurnIds(events) {
    var open = {};
    (events || []).forEach(function (event) {
      if (!event || !event.type) { return; }
      var id = event.flow_turn_id;
      if (!id) { return; }
      if (event.type === "session.turn.started") { open[id] = true; return; }
      if (isTurnEndType(event.type)) { delete open[id]; }
    });
    return open;
  }

  function turnsOpenIn(events) {
    return Object.keys(openTurnIds(events)).length > 0;
  }

  /* Marks whatever is still painted as running as stopped, without touching the
   * rest of the transcript. */
  function settleStoppedTurns() {
    Array.prototype.forEach.call(document.querySelectorAll(".turn.live"), function (turn) {
      turn.classList.remove("live");
      var status = turn.querySelector(".turn-status");
      if (!status) { return; }
      var span = status.querySelector(".turn-span");
      if (span) { span.textContent = "\u5df2\u8bf7\u6c42\u505c\u6b62"; }
      var now = status.querySelector(".turn-now");
      if (now) { now.hidden = true; now.textContent = ""; }
    });
    activeTurns = 0;
    clearSendPending();
    syncTurnChrome();
  }

  function markTurnActive(delta) {
    activeTurns = Math.max(0, activeTurns + delta);
    /* The turn's own event has arrived, so the page no longer has to stand in
       for it. */
    if (delta > 0) { clearSendPending(); }
    syncTurnChrome();
  }

  /* Paints the running state onto the chrome.
   *
   * Split out from markTurnActive because of the render order: the record view
   * renders the transcript (and subscribes the stream) before the composer
   * exists, so the first markTurnActive has no status line to write to. The
   * composer render calls this again. */
  /* A send is accepted before the turn it starts has an event: between the 202
   * and the first streamed frame the page would show no button at all, then swap
   * send for stop — the row flickered twice per message. Treating the accepted
   * send as "running" keeps one state until the turn's own event takes over. */
  var pendingSend = false;
  var pendingSendTimer = 0;

  function markSendPending() {
    pendingSend = true;
    window.clearTimeout(pendingSendTimer);
    pendingSendTimer = window.setTimeout(function () { pendingSend = false; syncTurnChrome(); }, 15000);
    syncTurnChrome();
  }

  function clearSendPending() {
    if (!pendingSend) { return; }
    pendingSend = false;
    window.clearTimeout(pendingSendTimer);
  }

  function syncTurnChrome() {
    /* A stale fold must not outvote the runtime: if it says nothing is running,
     * nothing is, whatever the record still holds open. */
    if (activeSessionID && runningCache[activeSessionID] === false) { activeTurns = 0; }
    var active = activeTurns > 0 || pendingSend;
    document.body.classList.toggle("turn-active", active);
    // The hint shares the status line with attachment and send errors, so only
    // clear the text this function wrote.
    var status = document.querySelector(".composer-status");
    if (!status) { return; }
    if (active) {
      status.textContent = RUNNING_HINT;
      status.dataset.turnHint = "1";
    } else if (status.dataset.turnHint) {
      status.textContent = "";
      delete status.dataset.turnHint;
    }
    applyInterruptedState();
  }

  function stopSessionStream() {
    if (sessionStream) { sessionStream.stop(); sessionStream = null; }
  }

  function attachSessionStream(body) {
    stopSessionStream();
    if (!body || !currentRecord) { return; }
    // record.session carries {id, status}; keep accepting a bare string in case
    // an older record is replayed.
    var sessionID = currentRecord.session;
    var sessionStatus = "";
    if (sessionID && sessionID.id) {
      sessionStatus = sessionID.status || "";
      sessionID = sessionID.id;
    }
    var container = body.querySelector(".chat");
    if (!sessionID || !container) { return; }

    // Opening a conversation puts it in the watch set: when the reader moves on,
    // this one keeps a stream of its own so its row stays honest.
    rememberSession(sessionID);

    var known = {};   // flow turns already rendered from the record
    groupByTurn(currentRecord.events || []).forEach(function (turn) { known[turn.id] = true; });
    // Rebuilding the stream re-derives the counter from the record. Without
    // this reset, switching views back and forth would stack counts and leave
    // the stop button on after the turn ended.
    activeTurns = 0;
    document.body.classList.remove("turn-active");
    // A turn that was already running when the page loaded will not emit
    // another started event — its started is in the record — so the counter is
    // primed from the record. A terminal session status still wins in the other
    // direction: it means the session is over, whatever the fold holds open
    // (Cancel, for one, returns before the terminal event is written).
    var sessionOver = sessionStatus === "completed" || sessionStatus === "failed" ||
      sessionStatus === "cancelled" || sessionStatus === "idle";
    var openIds = Object.keys(openTurnIds(currentRecord.events || []));
    if (!sessionOver) { openIds.forEach(function () { markTurnActive(1); }); }
    // Turns the record left open already have a live view; the ones that end
    // later are created here.
    var turns = liveTurnViews;
    liveTurnViews = {};
    var lastSeq = Math.max(currentRecord.latest_seq || 0, lastSeqOf(currentRecord));
    var stopped = false;
    var stopFn = null;
    var retry = 1000;
    /* A hidden tab holds its stream open while nobody is reading it: the
     * follower heartbeats, the server keeps replaying into the connection, and
     * a shutdown has to wait for it. Parking after a grace period releases the
     * connection; resuming reconnects from lastSeq, so nothing is missed. */
    var HIDDEN_PARK_MS = 30000;
    var hiddenTimer = 0;
    var parked = false;

    var settled = {};
    function isTerminalTurn(type) { return isTurnEndType(type); }
    function settleTurn(id) {
      if (settled[id]) { return; }
      settled[id] = true;
      markTurnActive(-1);
      // The list is not refetched for this, so the row's state has to settle
      // here: a session that finished keeping its "running" badge is the state
      // the reader complains about, and the stream is the only source that knows.
      applyRowState(sessionID, "done");
    }

    function turnFor(id) {
      if (!turns[id]) {
        turns[id] = createLiveTurn(id);
        container.appendChild(turns[id].box);
        // First turn of a conversation: the hint that says there is none has to
        // go, or it stays above the message the reader just sent.
        dropEmptyHint();
      }
      return turns[id];
    }

    function onEvent(event) {
      if (!event || !event.type) { return; }
      retry = 1000;
      /* The header totals are frozen at the record snapshot; fold in what the
       * stream adds from here on, same sources the snapshot is computed from. */
      if (event.type === "session.turn.started") {
        var startedOrigin = ((event.payload || {}).turn || {}).origin || "user";
        if (startedOrigin === "" || startedOrigin === "user") { bumpHeaderStat("turns", 1); }
      } else if (event.type === "session.agent.model_response") {
        var liveUsage = (event.payload || {}).usage || {};
        bumpHeaderStat("input", liveUsage.prompt_tokens || 0);
        bumpHeaderStat("output", liveUsage.completion_tokens || 0);
      } else if (event.type === "session.tool_call.started") {
        bumpHeaderStat("tools", 1);
      }
      if (typeof event.seq === "number" && event.seq > lastSeq) { lastSeq = event.seq; }
      /* Keep the loaded record in step: switching mode re-renders from it, and
       * resuming the stream uses its last seq. */
      if (currentRecord) { (currentRecord.events = currentRecord.events || []).push(event); }

      // A pause request arrives mid-stream; the card has to appear now.
      if (currentRecord && (event.type === "session.agent_turn.idle" ||
          event.type === "session.approval.requested" ||
          event.type === "session.approval.resolved" ||
          event.type === "session.turn.started")) {
        // The snapshot the record was fetched with is now behind the stream:
        // keeping it would redraw an answered question. Derive from the events,
        // which already include this one.
        currentRecord.pending_input = null;
        currentRecord.pending_approval = null;
        if (!askSlot) {
          askSlot = el("div", { class: "ask-slot" });
          var composerBox = document.querySelector(".composer");
          if (composerBox && composerBox.parentElement) {
            composerBox.parentElement.insertBefore(askSlot, composerBox);
          }
        }
        renderAskInto(askSlot, currentRecord);
      }

      /* The sidebar's rows carry each conversation's state ("等待确认" among
       * them). Those states live only in the list response, so a resolution or a
       * finished turn left the row describing the moment before it happened —
       * until a reload. */
      if (event.type === "session.approval.resolved" || event.type === "session.approval.requested" ||
          event.type === "session.turn.ended" || event.type === "session.team_turn.ended") {
        refreshSidebar();
      }

      /* A recall changes which turns exist, so the page redraws from the record
       * instead of patching what is on screen: removing one turn by hand would
       * leave the pagination cursor and the per-turn indexes describing a
       * conversation that no longer exists. */
      if (event.type === "session.turn.recalled") {
        reloadRecord(sessionID).catch(function () {
          /* The next event or refresh retries; nothing to show here. */
        });
        return;
      }

      /* The turn starting now is the newest one, so the control the previous
       * turn was showing has nothing left to take back. */
      if (event.type === "session.turn.started") {
        recallEpoch += 1;
        markRecallable("");
      }

      var id = event.flow_turn_id;
      /* Notices that belong to no turn (session.created, mailbox enqueued and
       * claimed) used to fall back to the id "flow" and open a card of their
       * own: an empty "flow 运行中…" block above the turn that followed. */
      if (!id) { return; }
      if (known[id]) {
        var live = turns[id];
        if (!live) {
          // This turn is already on screen as a finished block of history.
          // Drawing its later events would duplicate it; the record is what the
          // page renders from. Its terminal event still has to settle the
          // counter primed from the record.
          if (isTerminalTurn(event.type)) {
            settleTurn(id);
            syncRecallable(sessionID, lastSeq);
          }
          return;
        }
        // The record was read while this turn was still running, so the page
        // holds a snapshot of it. What arrives now is the rest of the same
        // turn: append it to the view the record already produced.
        live.push(event);
        if (isTerminalTurn(event.type)) {
          settleTurn(id);
          live.finish(event);
          syncRecallable(sessionID, lastSeq);
        } else {
          applyRunEvent(event);
          refreshRunView();
        }
        followChat();
        return;
      }
      var view = turnFor(id);
      view.push(event);
      if (event.type === "session.turn.started") {
        if (activeSessionID) { runningCache[activeSessionID] = true; }
        markTurnActive(1);
        ensureSessionRow(sessionID);
        applyRowState(sessionID, "running");
      }
      if (isTerminalTurn(event.type)) {
        settleTurn(id);
        view.finish(event);
        syncRecallable(sessionID, lastSeq);
        return;
      }
      applyRunEvent(event);
      refreshRunView();
      followChat();
    }

    function connect() {
      if (stopped || parked) { return; }
      // One stream at a time: a retry timer that fired before the tab was
      // parked would otherwise land a second connection next to the resumed one.
      if (stopFn) { stopFn(); }
      stopFn = subscribeLive(sessionID, lastSeq, onEvent, function () {
        if (stopped || parked) { return; }
        setTimeout(function () {
          if (stopped || parked) { return; }
          retry = Math.min(retry * 2, 15000);
          connect();
        }, retry);
      });
    }

    function parkStream() {
      if (stopped || parked) { return; }
      parked = true;
      if (stopFn) { stopFn(); stopFn = null; }
    }

    function resumeStream() {
      if (stopped || !parked) { return; }
      parked = false;
      retry = 1000;
      connect();
    }

    function onVisibilityChange() {
      if (document.visibilityState === "hidden") {
        if (parked || hiddenTimer) { return; }
        hiddenTimer = setTimeout(function () { hiddenTimer = 0; parkStream(); }, HIDDEN_PARK_MS);
        return;
      }
      if (hiddenTimer) { clearTimeout(hiddenTimer); hiddenTimer = 0; }
      resumeStream();
    }
    document.addEventListener("visibilitychange", onVisibilityChange);
    connect();

    sessionStream = {
      stop: function () {
        stopped = true;
        document.removeEventListener("visibilitychange", onVisibilityChange);
        if (hiddenTimer) { clearTimeout(hiddenTimer); hiddenTimer = 0; }
        if (stopFn) { stopFn(); }
      }
    };
  }

  /* ---------- chat ---------- */
  /* Turns per history page. The server decides how much of each turn to send;
   * this is how many questions one request asks for. */
  var HISTORY_PAGE_TURNS = 10;

  /* ---------- pause requests ---------- */
  /* The page selects sessions by click, not by URL, so the id has to be kept
   * while a record is on screen: the streaming path redraws the card after the
   * URL has stopped mentioning it. */
  var activeSessionID = "";
  var askSlot = null;

  function currentSessionID() {
    if (activeSessionID) { return activeSessionID; }
    var match = /[?&]session=([^&]+)/.exec(window.location.search || "");
    return match ? decodeURIComponent(match[1]) : "";
  }

  /* A turn that stopped to ask leaves its request where the server answers it
   * (pending_input), or in the checkpoint for sessions recorded before that
   * field existed. The text of the question also appears in the reply, but only
   * this structure says what is answerable, so the card is never built by
   * parsing a reply. */
  function pendingRequest(record) {
    if (record && record.pending_input) { return record.pending_input; }
    var events = (record && record.events) || [];
    var latest = null;
    var answered = false;
    events.forEach(function (event) {
      if (event.type === "session.agent_turn.idle") {
        var call = (event.payload && event.payload.call_result) || {};
        var checkpoint = call.checkpoint || {};
        if (call.status === "waiting_input" && checkpoint.pending_input) {
          latest = { seq: event.seq, pending: checkpoint.pending_input };
          answered = false;
        }
        return;
      }
      if (latest && event.type === "session.turn.started" && event.seq > latest.seq) {
        answered = true;
      }
    });
    return latest && !answered ? latest.pending : null;
  }

  /* An answer travels as an ordinary message: the tool is a pause request, not a
   * form endpoint, so the next turn reads it the way it reads any other input. */
  function pendingCard(record) {
    var pending = pendingRequest(record);
    if (!pending) { return null; }
    var sessionID = (record && record.session && record.session.id) || currentSessionID();
    if (!sessionID) { return null; }

    var wrap = el("div", { class: "ask-card" });
    if (pending.header) { wrap.appendChild(el("div", { class: "ask-header" }, pending.header)); }
    wrap.appendChild(el("div", { class: "ask-question" }, pending.question || ""));

    var answer = {};
    var body = el("div", { class: "ask-body" });

    (pending.fields || []).forEach(function (field) {
      var name = field.name;
      var id = "ask-" + name;
      var label = el("label", { class: "ask-field", for: id },
        el("span", { class: "ask-label" }, name + (field.required ? " *" : "")));
      if (field.description) { label.appendChild(el("span", { class: "ask-hint" }, field.description)); }

      var type = field.type || "string";
      var control;
      if (type === "enum") {
        control = el("select", { id: id, class: "ask-input" },
          el("option", { value: "" }, "\u8bf7\u9009\u62e9"),
          (field.options || []).map(function (option) {
            return el("option", { value: option }, option);
          }));
        control.value = field.default || "";
        control.addEventListener("change", function () { answer[name] = control.value; });
      } else if (type === "boolean") {
        control = el("input", { id: id, type: "checkbox", class: "ask-check" });
        control.checked = field.default === "true";
        control.addEventListener("change", function () { answer[name] = control.checked ? "true" : "false"; });
      } else {
        control = el("input", {
          id: id,
          class: "ask-input",
          type: type === "number" ? "number" : "text",
          value: field.default || ""
        });
        control.addEventListener("input", function () { answer[name] = control.value; });
      }
      if (field.default) {
        answer[name] = type === "boolean" ? (field.default === "true" ? "true" : "false") : field.default;
      }
      label.appendChild(control);
      body.appendChild(label);
    });

    var options = pending.options || [];
    if (options.length) {
      var multi = !!pending.multi_select;
      var picked = [];
      answer.__options = picked;
      options.forEach(function (option) {
        var button = el("button", { type: "button", class: "ask-option", "data-value": option },
          el("span", { class: "ask-option-mark" }, option.charAt(0).toUpperCase()),
          el("span", null, option));
        button.addEventListener("click", function () {
          if (multi) {
            var at = picked.indexOf(option);
            if (at >= 0) { picked.splice(at, 1); } else { picked.push(option); }
            button.setAttribute("aria-pressed", at >= 0 ? "false" : "true");
          } else {
            picked.length = 0;
            picked.push(option);
            Array.prototype.forEach.call(body.querySelectorAll(".ask-option"), function (other) {
              other.setAttribute("aria-pressed", other === button ? "true" : "false");
            });
          }
        });
        body.appendChild(button);
      });
      if (multi) { body.appendChild(el("div", { class: "ask-hint" }, "\u53ef\u591a\u9009")); }
    }
    wrap.appendChild(body);

    var status = el("div", { class: "ask-status" });
    var submit = el("button", { type: "button", class: "ask-submit" }, "\u63d0\u4ea4");
    submit.addEventListener("click", function () {
      var lines = [];
      var pickedOptions = answer.__options || [];
      if (pickedOptions.length) { lines.push(pickedOptions.join("\u3001")); }
      Object.keys(answer).forEach(function (name) {
        if (name.indexOf("__") === 0) { return; }
        var value = answer[name];
        if (value === "" || value === undefined) { return; }
        lines.push(name + ": " + value);
      });
      if (!lines.length) {
        status.textContent = "\u5148\u9009\u4e00\u9879\u6216\u586b\u4e00\u4e2a\u503c\u3002";
        return;
      }
      submit.disabled = true;
      status.textContent = "\u63d0\u4ea4\u4e2d\u2026";
      apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/events", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ input: lines.join("\n") })
      })
        .then(function (response) {
          if (response.ok) { return response.json(); }
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        })
        .then(function () {
          status.textContent = "\u5df2\u63d0\u4ea4";
          wrap.classList.add("ask-done");
          Array.prototype.forEach.call(wrap.querySelectorAll("button, input, select"), function (control) {
            control.disabled = true;
          });
        })
        .catch(function (error) {
          submit.disabled = false;
          status.textContent = "\u63d0\u4ea4\u5931\u8d25\uff1a" + (error.message || error);
        });
    });
    /* Status first, buttons last: the status carries `margin-right: auto`, which
       only pushes the buttons to the right when it sits before them. */
    wrap.appendChild(el("div", { class: "ask-actions" }, status, submit));
    return wrap;
  }

  /* An approval is the other way a turn stops for a person. The request carries
   * the tool call, so the card shows what would run — not just "waiting". */
  /* The record the page loaded carries pending_approval, but an approval that
   * arrives while the page is open only exists as an event. Deriving it from the
   * events the same way the server does is what lets the card appear without a
   * reload. */
  function pendingApprovalOf(record) {
    if (record && record.pending_approval) { return record.pending_approval; }
    var events = (record && record.events) || [];
    var found = null;
    var at = 0;
    events.forEach(function (event) {
      var seq = typeof event.seq === "number" ? event.seq : 0;
      if (event.type === "session.approval.requested") {
        var approval = (event.payload && event.payload.approval) || null;
        if (approval) { found = approval; at = seq; }
        return;
      }
      if (event.type === "session.approval.resolved" || event.type === "session.turn.started") {
        if (seq >= at) { found = null; }
      }
    });
    return found;
  }

  /* The engine phrases these reasons in English; the page speaks Chinese. Only
     the engine's own fixed phrasings are translated — anything else is shown as
     it came rather than mangled. */
  function approvalReasonText(reason) {
    var text = String(reason || "").trim();
    var match = /^shell command runs "(.+)", which this engine always asks about \(paused at step (\d+): (\S+)\)$/.exec(text);
    if (match) {
      return "命令包含 " + match[1] + "，引擎默认先询问（第 " + match[2] + " 步：" + match[3] + "）";
    }
    return text;
  }

  function approvalCard(record) {
    var approval = pendingApprovalOf(record);
    if (!approval) { return null; }
    var sessionID = (record.session && record.session.id) || currentSessionID();
    if (!sessionID) { return null; }

    var wrap = el("div", { class: "ask-card ask-approval" });
    wrap.appendChild(el("div", { class: "ask-header" }, "\u9700\u8981\u4f60\u6279\u51c6"));
    if (approval.reason) {
      wrap.appendChild(el("div", { class: "ask-question" }, approvalReasonText(approval.reason)));
    }
    if (approval.tool_name) {
      wrap.appendChild(el("div", { class: "ask-tool" },
        el("code", null, approval.tool_name),
        approval.channel ? el("span", { class: "ask-hint" }, " \u00b7 " + approval.channel) : null));
    }
    var args = approval.arguments;
    if (args && Object.keys(args).length) {
      wrap.appendChild(el("pre", { class: "ask-args" }, JSON.stringify(args, null, 2)));
    } else if (!approval.reason) {
      wrap.appendChild(el("div", { class: "ask-hint" }, "\u6ca1\u6709\u53c2\u6570\u9700\u8981\u5ba1\u67e5\u3002"));
    }

    var status = el("div", { class: "ask-status" });
    var approve = el("button", { type: "button", class: "ask-approve" }, "\u6279\u51c6");
    var deny = el("button", { type: "button", class: "ask-deny" }, "\u62d2\u7edd");
    function submit(approved) {
      approve.disabled = true;
      deny.disabled = true;
      status.textContent = "\u63d0\u4ea4\u4e2d\u2026";
      // The decision belongs to a session: the endpoint takes it from the query
      // string, and sending it in the body too keeps the two ends agreeing.
      apiFetch("/api/approvals?session_id=" + encodeURIComponent(sessionID), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          request_id: approval.request_id,
          session_id: sessionID,
          approved: approved,
          channel: "web"
        })
      })
        .then(function (response) {
          if (response.ok) { return response.json(); }
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        })
        .then(function () {
          status.textContent = approved ? "\u5df2\u6279\u51c6\uff0c\u7ee7\u7eed\u6267\u884c\u3002" : "\u5df2\u62d2\u7edd\u3002";
          wrap.classList.add("ask-done");
          markApprovalStep(approval.request_id, approved);
        })
        .catch(function (error) {
          approve.disabled = false;
          deny.disabled = false;
          status.textContent = "\u63d0\u4ea4\u5931\u8d25\uff1a" + (error.message || error);
        });
    }
    approve.addEventListener("click", function () { submit(true); });
    deny.addEventListener("click", function () { submit(false); });
    wrap.appendChild(el("div", { class: "ask-actions" }, status, approve, deny));
    return wrap;
  }

  /* The step row inside the turn says "等待审批" until the decision arrives as an
   event. The decision is known here first; waiting for that event left an
   answered approval still reading as pending. */
  function markApprovalStep(requestID, approved) {
    if (!requestID) { return; }
    var rows = document.querySelectorAll('.approval-step[data-request="' + requestID + '"]');
    Array.prototype.forEach.call(rows, function (row) {
      var state = row.querySelector(".step-state");
      if (state) { state.textContent = approved ? "\u5df2\u6279\u51c6" : "\u5df2\u62d2\u7edd"; }
      row.classList.toggle("approved", Boolean(approved));
      row.classList.toggle("denied", !approved);
    });
  }

  /* Redrawn from the event list, not only on first paint: a question can arrive
   * while the page is open, and asking the person to reload before they can
   * answer is not an option. */
  function renderAskInto(slot, record) {
    if (!slot) { return; }
    clear(slot);
    var ask = pendingCard(record);
    if (ask) { slot.appendChild(ask); }
    var approval = approvalCard(record);
    if (approval) { slot.appendChild(approval); }
    syncAskComposer(Boolean(ask || approval));
  }

  var COMPOSER_PLACEHOLDER = "\u53d1\u6d88\u606f\u7ed9\u8fd9\u4e2a\u4f1a\u8bdd\uff0c\u53ef\u7c98\u8d34\u56fe\u7247\u6216\u62d6\u5165\u6587\u4ef6\u3002";
  var ASK_PLACEHOLDER = "\u4e5f\u53ef\u4ee5\u76f4\u63a5\u7528\u6587\u5b57\u56de\u7b54\u4e0a\u9762\u7684\u95ee\u9898";
  var META_COMPOSER_PLACEHOLDER = "\u8fd9\u4e2a\u4f1a\u8bdd\u53ea\u548c meta \u5bf9\u8bdd\uff1a\u63cf\u8ff0\u914d\u7f6e\u3001\u4e3a\u4ec0\u4e48\u8fd9\u6837\u8dd1\u3001\u600e\u4e48\u66f4\u7a33\u3002\u4e0d\u7528\u5199 @meta\u3002";

  /* The question card and the composer both send a message: the form is a
   * structured way to answer, the composer a free-text one. Saying so is the
   * difference between two competing inputs and one input with a shortcut. */
  function syncAskComposer(hasAsk) {
    var input = app.querySelector(".composer-input");
    if (!input) { return; }
    /* A meta conversation says what it is for, whether or not a question card is
     * on screen: its composer addresses one correspondent. */
    if (isMetaSession(currentSessionID())) {
      input.placeholder = META_COMPOSER_PLACEHOLDER;
      return;
    }
    input.placeholder = hasAsk ? ASK_PLACEHOLDER : COMPOSER_PLACEHOLDER;
  }

  /* Answering in the composer closes the form's loop: the card stays visible so
   * the question is still readable, but it no longer looks like it is waiting for
   * a submit that will never come. */
  function markAskAnswered() {
    Array.prototype.forEach.call(document.querySelectorAll(".ask-card:not(.ask-done)"), function (card) {
      card.classList.add("ask-done");
      Array.prototype.forEach.call(card.querySelectorAll("button, input, select, textarea"), function (control) {
        control.disabled = true;
      });
      var status = card.querySelector(".ask-status");
      if (status) { status.textContent = "\u5df2\u7528\u6587\u5b57\u56de\u7b54\uff0c\u8868\u5355\u5df2\u6536\u8d77\u3002"; }
    });
    syncAskComposer(false);
  }

  function renderChat(record) {
    var wrap = el("div", { class: "chat" });
    var turns = groupByTurn(record.events || []);
    var turnPages = {};
    (record.turns || []).forEach(function (pageTurn) { turnPages[pageTurn.id] = pageTurn; });
    fillTurnUsage(turns, record.turn_usage);
    // A turn the record still has open is drawn as a live one and handed to the
    // stream, so the events that follow it are appended instead of dropped.
    var open = openTurnIds(record.events || []);
    liveTurnViews = {};
    if (turns.length === 0) {
      wrap.appendChild(el("div", { class: "empty" }, "\u65b0\u4f1a\u8bdd\uff0c\u8f93\u5165\u7b2c\u4e00\u53e5\u5f00\u59cb\u3002"));
      // The slot exists before the first turn does: a question can be the very
      // first thing that comes back.
      askSlot = el("div", { class: "ask-slot" });
      return wrap;
    }

    /* Older turns are not in memory: a walk back asks the server for the page
     * that ends before the oldest turn already on screen. The bar sits at the
     * top and loads that page as soon as it comes into view. */
    var loadingOlder = false;
    var older = null;
    var observer = null;

    function historyState() {
      return (currentRecord && currentRecord.history) || record.history || {};
    }

    function hasOlder() {
      return !!historyState().hasMoreBefore;
    }

    function paintOlderBar() {
      if (older) { older.remove(); older = null; }
      if (!hasOlder()) {
        if (observer) { observer.disconnect(); observer = null; }
        return;
      }
      older = el("button", { type: "button", class: "load-older" },
        "\u52a0\u8f7d\u66f4\u65e9\u7684 " + HISTORY_PAGE_TURNS + " \u4e2a\u56de\u5408");
      older.addEventListener("click", loadOlder);
      wrap.insertBefore(older, wrap.firstChild);
      watchOlderBar();
    }

    /* Observing the bar rather than listening to scroll: the pane this lives in
     * changes with the layout (chat, record, narrow), and an intersection is
     * the same question in all of them. */
    function watchOlderBar() {
      if (typeof IntersectionObserver !== "function") { return; }
      if (observer) { observer.disconnect(); }
      observer = new IntersectionObserver(function (entries) {
        entries.forEach(function (entry) { if (entry.isIntersecting) { loadOlder(); } });
      }, { rootMargin: "200px 0px 0px 0px" });
      observer.observe(older);
    }

    function loadOlder() {
      if (loadingOlder || !hasOlder() || !older) { return; }
      var sessionID = recordSessionID(currentRecord) || recordSessionID(record);
      var before = historyState().oldestSeq || oldestSeqOf((currentRecord && currentRecord.events) || record.events);
      if (!sessionID || !before) { return; }
      loadingOlder = true;
      var label = older.textContent;
      older.textContent = "\u52a0\u8f7d\u4e2d\u2026";
      older.disabled = true;

      fetchRecordPage(sessionID, "limit_turns=" + HISTORY_PAGE_TURNS + "&before=" + before)
        .then(function (page) {
          var pane = recordPane();
          var keepFromBottom = pane ? pane.scrollHeight - pane.scrollTop : 0;
          var olderTurns = groupByTurn(page.events || []);
          fillTurnUsage(olderTurns, page.turn_usage);
          var olderPages = {};
          (page.turns || []).forEach(function (item) { olderPages[item.id] = item; });
          mergeRecordEvents(page);
          rememberHistory(sessionID, page, "older");
          var fragment = document.createDocumentFragment();
          olderTurns.forEach(function (turn) {
            fragment.appendChild(renderTurn(turn, olderPages[turn.id]));
          });
          wrap.insertBefore(fragment, wrap.firstChild);
          // Inserting above the viewport must not move what the reader is looking at.
          if (pane) { pane.scrollTop = pane.scrollHeight - keepFromBottom; }
        })
        .catch(function (error) {
          if (error && error.unauthorized) { return; }
          syncRefreshNotice("\u8bfb\u53d6\u66f4\u65e9\u7684\u56de\u5408\u5931\u8d25\uff1a" + error.message);
        })
        .then(function () {
          loadingOlder = false;
          paintOlderBar();
          if (older) { older.textContent = label; }
        });
    }

    paintOlderBar();

    turns.forEach(function (turn) {
      if (open[turn.id]) {
        var live = createLiveTurn(turn.id);
        /* Replaying a record is not the same as watching it happen: the calls it
           already finished are history and stay folded, while the one still in
           flight is opened. */
        live.replaying = true;
        turn.events.forEach(function (past) { live.push(past); });
        live.replaying = false;
        liveTurnViews[turn.id] = live;
        wrap.appendChild(live.box);
        dropEmptyHint();
        return;
      }
      wrap.appendChild(renderTurn(turn, turnPages[turn.id]));
      dropEmptyHint();
    });
    /* A folded turn is the record keeping its response small, not a question to
       the reader: the process is one request away, so fetch it as the page
       renders. The control stays until that request lands, and stays put if it
       fails. */
    Array.prototype.forEach.call(wrap.querySelectorAll(".turn-expand"), function (bar) {
      if (bar.expandNow) { bar.expandNow(); }
    });
    /* The slot is not part of the transcript. A card placed after the last turn
     * moves as the conversation grows — the same question would appear at a
     * different height every time — so the caller puts it directly above the
     * composer, where a person is already looking when a turn stops to ask. */
    askSlot = el("div", { class: "ask-slot" });
    renderAskInto(askSlot, record);
    return wrap;
  }

  /* A folded turn arrives without its agent events, so the sum the transcript
   * would do itself comes up empty. The page carries what each turn spent, keyed
   * by turn id; fill it in only where the events had nothing to say. */
  function fillTurnUsage(turns, index) {
    if (!index) { return; }
    turns.forEach(function (turn) {
      var extra = index[turn.id];
      if (!extra) { return; }
      if (!turn.promptTokens && !turn.completionTokens && extra.usage) {
        turn.promptTokens = extra.usage.prompt_tokens || 0;
        turn.completionTokens = extra.usage.completion_tokens || 0;
        turn.cacheHitTokens = extra.usage.cache_hit_tokens || 0;
        turn.cacheMissTokens = extra.usage.cache_miss_tokens || 0;
      }
      if (!turn.models.length && extra.models) { turn.models = extra.models; }
    });
  }

  function groupByTurn(events) {
    var order = [];
    var map = {};
    events.forEach(function (event) {
      // Session-level events (created/updated) belong to no turn. Showing them
      // as an empty turn would add a blank block with no way to act on it.
      if (!event.flow_turn_id) { return; }
      var key = event.flow_turn_id;
      if (!map[key]) {
        map[key] = {
          id: key, events: [], input: "", origin: "", reply: "",
          error: "", intermediate: false, limit: null, startedAt: "", endedAt: "",
          models: [], promptTokens: 0, completionTokens: 0,
          cacheHitTokens: 0, cacheMissTokens: 0, attachments: [],
          deliveries: [], contributors: [], stopReason: "", awaiting: ""
        };
        order.push(map[key]);
      }
      var turn = map[key];
      turn.events.push(event);
      var payload = event.payload || {};
      if (event.type === "session.agent.model_response") {
        var usage = payload.usage || {};
        if (payload.model && turn.models.indexOf(payload.model) < 0) { turn.models.push(payload.model); }
        turn.promptTokens += usage.prompt_tokens || 0;
        turn.completionTokens += usage.completion_tokens || 0;
        // 同一件事有两种字段名（OpenAI 兼容 prompt_cache_hit_tokens / Anthropic 兼容
        // cache_read_input_tokens），而且有网关一次请求两个都发。取较大值，不相加，
        // 否则命中率会翻倍。
        turn.cacheHitTokens += Math.max(usage.prompt_cache_hit_tokens || 0, usage.cache_read_input_tokens || 0);
        turn.cacheMissTokens += usage.prompt_cache_miss_tokens || 0;
      }
      if (event.type === "session.turn.started") {
        if (payload.input) { turn.input = payload.input; }
        turn.attachments = turnAttachments(payload);
        turn.startedAt = event.created_at || turn.startedAt;
      }
      if (event.type === "session.turn.ended") {
        turn.origin = payload.origin || turn.origin;
        turn.reply = payload.reply || turn.reply;
        turn.error = payload.error || turn.error;
        turn.intermediate = payload.intermediate === true;
        if (payload.limit) { turn.limit = payload.limit; }
        // The terminal event carries four more fields this page renders: who
        // contributed to the reply, the messages a Team delivered to the user,
        // how the turn ended and who it waits for.
        if (payload.contributors) { turn.contributors = payload.contributors; }
        if (payload.deliveries) { turn.deliveries = payload.deliveries; }
        turn.stopReason = payload.stop_reason || turn.stopReason;
        turn.awaiting = payload.awaiting || turn.awaiting;
        turn.endedAt = event.created_at || turn.endedAt;
      }
    });
    return order;
  }

  /* How a turn ended, and who it is waiting for. Two fields on one event, not a
   * state to be inferred from the event's name. */
  var STOP_REASON_LABELS = {
    end_turn: "\u6b63\u5e38\u7ed3\u675f",
    max_rounds: "\u8fbe\u5230\u6b65\u6570\u4e0a\u9650",
    max_tool_calls: "\u8fbe\u5230\u5de5\u5177\u8c03\u7528\u4e0a\u9650",
    max_tokens: "\u8fbe\u5230 token \u4e0a\u9650",
    cancelled: "\u5df2\u53d6\u6d88",
    refusal: "\u6a21\u578b\u62d2\u7edd",
    failed: "\u5931\u8d25"
  };
  var AWAITING_LABELS = {
    user: "\u7b49\u5f85\u4f60\u8f93\u5165",
    tool: "\u7b49\u5f85\u5de5\u5177\u8fd4\u56de",
    approval: "\u7b49\u5f85\u5ba1\u6279"
  };

  function renderTurnOutcome(box, stopReason, awaiting) {
    var parts = [];
    if (stopReason && stopReason !== "end_turn") {
      parts.push("\u7ed3\u675f\uff1a" + (STOP_REASON_LABELS[stopReason] || stopReason));
    }
    // "等待你输入" is how every turn ends: the composer below already says the
    // page is waiting for a message, so the line only repeats it — on every turn
    // in the transcript. The other two states are worth a line because they are
    // not the default.
    if (awaiting && awaiting !== "user") {
      parts.push(AWAITING_LABELS[awaiting] || ("\u7b49\u5f85\uff1a" + awaiting));
    }
    if (!parts.length) { return; }
    box.appendChild(el("div", { class: "turn-outcome" }, parts.join(" \u00b7 ")));
  }

  /* A delivery is a message a Team sent the user, carried on the turn's
   * terminal event rather than as a reply: it has to be read as the user's own
   * message, with the Team that sent it named. */
  function renderDeliveries(box, deliveries) {
    (deliveries || []).forEach(function (delivery) {
      var text = (delivery && delivery.text) || "";
      if (!text.trim()) { return; }
      box.appendChild(el("div", { class: "msg delivery" },
        el("div", { class: "who" },
          el("span", { class: "delivery-tag" }, "\u6295\u9012"),
          delivery.team_id || "team"),
        el("div", { class: "body markdown" }, renderMarkdown(text))));
    });
  }

  /* Provenance of the closing answer: which Teams said what. Folded, because it
   * is a second reading of the reply above, not a new one. */
  function renderContributors(box, contributors) {
    /* One contributor is the Team that already signed the message above: a fold
       that opens onto a single repeated name is a fold the reader learns to
       ignore. Show it when there is more than one to compare. */
    if (!contributors || contributors.length < 2) { return; }
    var details = el("details", { class: "turn-contributors" },
      el("summary", null, "\u6765\u6e90\uff1a" + contributors.map(function (item) {
        return item.team || "team";
      }).join("\u3001")));
    contributors.forEach(function (item) {
      details.appendChild(el("div", { class: "contributor" },
        el("span", { class: "contributor-team" }, item.team || "team"),
        el("span", { class: "contributor-reply" }, item.reply || "")));
    });
    box.appendChild(details);
  }

  /* The first turn carries what the user attached, inside
   * turn.context_blocks[].parts[].media. The transcript used to show only the
   * text, so a message that was mostly a file looked like a sentence. */
  function turnAttachments(payload) {
    var turn = (payload && payload.turn) || {};
    var blocks = turn.context_blocks || [];
    var items = [];
    blocks.forEach(function (block) {
      (block.parts || []).forEach(function (part) {
        // ContentPart serialises its attachment as `source` (provider-neutral
        // wire shape); older recordings and the live-preview path use `media`.
        // Reading only one of them is why an attached image rendered as nothing.
        var media = part && (part.source || part.media);
        if (media) { items.push(media); }
      });
    });
    return items;
  }

  /* Media bytes live on disk, so the page has to fetch them. The bytes are
   * cached per storage ref: the same attachment shows up in several turns and
   * should not be downloaded again. */
  var mediaURLCache = {};

  function loadMedia(ref) {
    if (!ref) { return Promise.reject(new Error("no storage ref")); }
    if (mediaURLCache[ref]) { return Promise.resolve(mediaURLCache[ref]); }
    return apiFetch("/api/media?ref=" + encodeURIComponent(ref)).then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.blob();
    }).then(function (blob) {
      var url = URL.createObjectURL(blob);
      mediaURLCache[ref] = url;
      return url;
    });
  }

  /* mediaKindOf names the attachment's kind. Recorded parts carry media_type
   * (image/png) but no kind, so reading only `kind` labelled every image a
   * "file" and never rendered it. */
  function mediaKindOf(item) {
    var kind = item.kind || "";
    if (kind) { return kind; }
    var mime = item.media_type || item.mime_type || "";
    if (mime.indexOf("image/") === 0) { return "image"; }
    if (mime.indexOf("video/") === 0) { return "video"; }
    if (mime.indexOf("audio/") === 0) { return "audio"; }
    return "file";
  }

  /* mediaNode renders an attachment inline. It returns null for anything the
   * transcript cannot display, so the caller keeps the chip. */
  function mediaNode(item) {
    var kind = mediaKindOf(item);
    var ref = item.storage_ref || "";
    var node = null;
    if (kind === "image") {
      node = el("img", { class: "msg-media", alt: item.name || "attachment" });
    } else if (kind === "video") {
      node = el("video", { class: "msg-media", controls: "controls" });
    } else if (kind === "audio") {
      node = el("audio", { class: "msg-media", controls: "controls" });
    } else {
      return null;
    }
    if (!ref) { return null; }
    loadMedia(ref).then(function (url) {
      node.src = url;
    }).catch(function () {
      // Keep the chip: the file is gone or unreadable, and a broken <img> says
      // less than the name and size do.
      if (node.parentNode) { node.parentNode.removeChild(node); }
    });
    return node;
  }

  function attachmentChips(items) {
    var row = el("div", { class: "msg-attachments" });
    items.forEach(function (item) {
      var preview = mediaNode(item);
      if (preview) { row.appendChild(preview); }
      row.appendChild(el("span", { class: "chip" },
        el("span", { class: "chip-kind" }, mediaKindOf(item)),
        el("span", { class: "chip-name" }, item.name || "(\u672a\u547d\u540d)"),
        el("span", { class: "chip-size" }, humanSize(item.size_bytes || 0))));
    });
    return row;
  }

  /* Who said it: team_id plus the call name carried in call_turn_id
   * ("<team_turn_id>:<call name>"). One flow turn really can hold several
   * agents — a coordinator that dispatches keeps the sub-agent's turns inside
   * the same flow turn — and without this every one of them renders as the same
   * "助手".
   *
   * Agent names are only unique inside a team: `inspect` runs in both the facts
   * and repo-info teams. So the team belongs in the label, not in a tooltip
   * that needs a mouse to reveal.
   *
   * The call name is not the agent: the coding team's coding call is run by
   * code-fixer. Both layers matter — the team says where the work belongs, the
   * agent says who spoke — so the label always carries both, even when the two
   * names coincide. Dropping the team in that case left the message signed with
   * one word that named neither layer. */
  /* team + call name → the agent that runs it. Built from the record's nodes
   * and the configured topology: the first says what ran, the second also knows
   * the calls that were configured but never started. */
  var callAgents = {};

  function indexCallAgents(record, topology) {
    callAgents = {};
    function put(team, call, agent) {
      if (!team || !call || !agent) { return; }
      callAgents[team + "\u0000" + call] = agent;
    }
    ((record && record.nodes) || []).forEach(function (node) {
      if (node.kind === "call_turn" || node.kind === "agent_session") {
        put(node.team_id, node.call_id, node.agent_id);
      }
    });
    ((topology && topology.teams) || []).forEach(function (team) {
      (team.calls || []).forEach(function (call) {
        put(team.name, call.name, call.agent);
      });
    });
  }

  /* How many Teams took part in the session being read. A Flow can bind several
   * Teams and still use one of them; repeating that single name on every message
   * says nothing the reader did not already know, so the name is shown only when
   * there is more than one to tell apart. */
  var teamCountFor = { session: null, count: 0 };

  function multiTeam() {
    var sid = recordSessionID(currentRecord) || "";
    if (teamCountFor.session !== sid) {
      var seen = {};
      ((currentRecord && currentRecord.events) || []).forEach(function (event) {
        var id = (event && event.team_id) || "";
        if (id) { seen[id] = true; }
      });
      teamCountFor = { session: sid, count: Object.keys(seen).length };
    }
    return teamCountFor.count > 1;
  }

  function speakerLabel(event) {
    var call = event.call_turn_id || "";
    var index = call.lastIndexOf(":");
    var name = index >= 0 ? call.slice(index + 1) : "";
    var team = event.team_id || "";
    if (!name) { return { team: "", agent: team }; }
    return { team: team, agent: callAgents[team + "\u0000" + name] || name };
  }

  /* session.agent.model_response carries the reply twice: `reply` is what the engine
   * unwrapped for the caller, `text` is what the model literally emitted —
   * usually a JSON envelope holding reply/intent_hint/next.action/user_request.
   * Reading the envelope aloud is noise, so show `reply` and keep `text` behind
   * a fold; the envelope is the only place intent_hint and next.action survive.
   *
   * Older events have no `reply`. For those, unwrap a JSON envelope here rather
   * than printing the braces. Anything that is not an envelope passes through
   * untouched. */
  function modelReply(payload) {
    var reply = typeof payload.reply === "string" ? payload.reply.trim() : "";
    var text = typeof payload.text === "string" ? payload.text.trim() : "";
    if (reply) {
      return { body: reply, raw: text && text !== reply ? text : "" };
    }
    if (text.charAt(0) === "{") {
      try {
        var parsed = JSON.parse(text);
        if (parsed && typeof parsed.reply === "string" && parsed.reply.trim()) {
          return { body: parsed.reply.trim(), raw: text };
        }
      } catch (error) { /* not an envelope: fall through to the raw text */ }
    }
    return { body: text, raw: "" };
  }

  /* The reasoning behind an answer — the messages that thought aloud and the
   * tools they called — reads as one block once the turn is over: what a reader
   * wants first is the conclusion, and the process is one click away instead of
  /* The process of a turn — what the model thought, the tools it called, and the
   * thinking after them — folds into one block, in order, above the answer.
   *
   * One fold, not one per step: a tool round produces thinking + tools + thinking
   * + tools, and three separate folds buried the answer under three summaries.
   * Inside, the thinking stays text and adjacent tools keep their own fold, so the
   * shape is: summary → text → tools → text → tools.
   *
   * The last agent message is the answer and stays outside. A turn with nothing
   * behind its answer is not folded at all. */
  /* What the model thought before it answered. Providers already parse it
   * (reasoning_content, anthropic thinking blocks); the event carries it as
   * `reasoning`. */
  function reasoningText(payload) {
    var text = (payload && (payload.reasoning || payload.reasoning_content)) || "";
    return String(text).trim();
  }

  /* One paragraph of thinking. Not folded on its own: the fold is the whole
   * process of the turn, and a fold per paragraph turned three steps into three
   * collapsible boxes the reader has to open one by one to follow one thought. */
  function thinkingText(text) {
    /* The 思考 tag is drawn by CSS (see .think-text::before): the paragraph keeps
       the model's own words, so what is copied and what is read is the same
       string. Blank lines are the exception — the paragraph is pre-wrapped, so
       every empty line the model wrote stays an empty line, and a fold of them
       reads as gaps the text does not have. */
    return el("div", { class: "think-text" }, String(text).replace(/\n{2,}/g, "\n"));
  }

  function foldProcess(body) {
    var children = Array.prototype.slice.call(body.children);
    var lastAnswer = null;
    children.forEach(function (node) {
      if (node.classList && node.classList.contains("msg") && node.classList.contains("from-agent")) {
        lastAnswer = node;
      }
    });

    var collected = [];
    var paragraphs = 0;
    var tools = 0;
    children.forEach(function (node) {
      if (node === lastAnswer) { return; }
      if (!node.classList) { return; }
      if (node.classList.contains("think-text")) {
        collected.push(node);
        paragraphs += 1;
        return;
      }
      if (node.classList.contains("team-step")) {
        // A dispatch line is a step of the turn, not a headline: folded away with
        // the rest of the process once the turn ends, it stops repeating the
        // Team name that the message below already carries.
        collected.push(node);
        return;
      }
      if (node.classList.contains("tool-group")) {
        collected.push(node);
        // Top-level calls only: a program's inner calls are counted by the REPL
        // row they hang under, and adding them here would report one program as
        // four calls.
        tools += node.querySelectorAll(".tool-group-body > .tool").length;
        return;
      }
      if (node.classList.contains("msg") && node.classList.contains("from-agent")) {
        // An intermediate reply: the model said something before going on.
        collected.push(node);
        paragraphs += 1;
      }
    });
    if (!collected.length) { return; }

    var fold = el("details", { class: "turn-process" },
      el("summary", null, "\u601d\u8003\u8fc7\u7a0b \u00b7 " + paragraphs +
        " \u6bb5 \u00b7 " + tools + " \u6b21\u5de5\u5177"),
      el("div", { class: "turn-process-body" }));
    body.insertBefore(fold, collected[0]);
    var target = fold.querySelector(".turn-process-body");
    collected.forEach(function (item) { target.appendChild(item); });
  }

  /* Taking a turn back: the row disappears and its text returns to the composer.
   *
   * The confirmation reuses the page's existing one (window.confirm) rather than
   * inventing a dialog: this is one question with one answer, and a bespoke
   * modal would be a second interaction language for the same decision.
   *
   * What it does not undo is stated in the design and nowhere else — the reader
   * asked for the model to forget the turn, not for a rollback of the files. */
  /* A question asked before something the reader cannot undo. The page owns the
   * dialog so it can follow the theme, keep focus inside it, and answer with the
   * keyboard; window.confirm froze the page and wore the browser's own clothes.
   * Escape and the mask cancel, Enter confirms, and focus returns where it was. */
  function confirmAction(options) {
    var settings = options || {};
    return new Promise(function (resolve) {
      var previous = document.activeElement;
      var mask = el("div", { class: "confirm-mask" });
      var card = el("div", { class: "confirm-card", role: "dialog", "aria-modal": "true" });
      card.appendChild(el("div", { class: "confirm-title" }, settings.title || "确认"));
      if (settings.body) {
        card.appendChild(el("div", { class: "confirm-body" }, settings.body));
      }
      var cancel = el("button", { type: "button", class: "confirm-cancel" }, settings.cancelLabel || "取消");
      var ok = el("button", {
        type: "button",
        class: "confirm-ok" + (settings.danger ? " danger" : "")
      }, settings.okLabel || "确定");

      function close(answer) {
        document.removeEventListener("keydown", onKey, true);
        mask.remove();
        if (previous && previous.focus) { previous.focus(); }
        resolve(answer);
      }
      function onKey(event) {
        if (event.key === "Escape") { event.preventDefault(); close(false); }
        else if (event.key === "Enter") { event.preventDefault(); close(true); }
      }

      cancel.addEventListener("click", function () { close(false); });
      ok.addEventListener("click", function () { close(true); });
      mask.addEventListener("click", function (event) { if (event.target === mask) { close(false); } });
      card.appendChild(el("div", { class: "confirm-actions" }, cancel, ok));
      mask.appendChild(card);
      document.body.appendChild(mask);
      document.addEventListener("keydown", onKey, true);
      ok.focus();
    });
  }

  function recallControl(turnID, sessionID) {
    var button = el("button", {
      type: "button", class: "recall-msg", title: "\u64a4\u56de\u8fd9\u4e00\u8f6e\u5bf9\u8bdd"
    }, "\u64a4\u56de");
    var busy = false;

    function run() {
      if (busy) { return; }
      busy = true;
      button.disabled = true;
      button.textContent = "\u64a4\u56de\u4e2d\u2026";
      apiFetch("/api/sessions/recall", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ session_id: sessionID, flow_turn_id: turnID })
      })
        .then(function (response) {
          if (response.ok) { return response.json(); }
          return response.text().then(function (text) {
            throw new Error((text || "").trim() || ("HTTP " + response.status));
          });
        })
        .then(function (result) {
          /* The text goes to the draft store rather than straight into the box:
           * the redraw below rebuilds the composer, and the composer reads the
           * draft. Writing it anywhere else would be lost on the next refresh. */
          writeDraft(sessionID, (result && result.draft) || "");
          reloadRecord(sessionID).catch(function (error) {
            if (error && error.unauthorized) { return; }
            syncRefreshNotice("\u64a4\u56de\u540e\u5237\u65b0\u5931\u8d25\uff1a" + ((error && error.message) || String(error)));
          });
        })
        .catch(function (error) {
          busy = false;
          if (error && error.unauthorized) { return; }
          button.disabled = false;
          button.textContent = "\u64a4\u56de";
          syncRefreshNotice("\u64a4\u56de\u5931\u8d25\uff1a" + error.message);
        });
    }

    /* Recalling throws away the answer and puts the question back, which is not
       something to do on a stray click: the page asks first, in its own dialog. */
    button.addEventListener("click", function () {
      var typing = document.querySelector(".composer-input") &&
        document.querySelector(".composer-input").value.trim();
      confirmAction({
        title: "\u64a4\u56de\u8fd9\u4e00\u8f6e\u5bf9\u8bdd\uff1f",
        body: typing
          ? "\u6587\u5b57\u4f1a\u56de\u5230\u8f93\u5165\u6846\uff0c\u5f53\u524d\u8f93\u5165\u7684\u5185\u5bb9\u4f1a\u88ab\u66ff\u6362\u3002"
          : "\u6587\u5b57\u4f1a\u56de\u5230\u8f93\u5165\u6846\uff0c\u53ef\u4ee5\u6539\u5b8c\u518d\u53d1\u3002",
        okLabel: "\u64a4\u56de",
        danger: true
      }).then(function (ok) { if (ok) { run(); } });
    });
    return button;
  }

  /* The page keeps at most one recall control: the turn the server says can
   * still be taken back is always the latest user turn, so drawing the new one
   * is what removes the previous one. Two would offer a recall the endpoint
   * refuses with a 409. */
  function markRecallable(turnID, sessionID) {
    Array.prototype.forEach.call(document.querySelectorAll(".recall-msg"), function (node) {
      node.remove();
    });
    if (!turnID || !sessionID) { return; }
    var message = document.querySelector('.turn[data-turn="' + turnID + '"] .msg.from-user');
    if (!message) { return; }
    message.appendChild(recallControl(turnID, sessionID));
  }

  /* The stream carries no answer to "what can be taken back": it is derived from
   * the whole timeline on the server, so the page asks for it once per finished
   * turn. One event is enough — the head fields come with any page.
   *
   * Every turn that starts bumps the epoch; a response landing afterwards is
   * about a turn that is no longer the latest and must be dropped. */
  var recallEpoch = 0;

  function syncRecallable(sessionID, afterSeq) {
    if (!currentRecord || recordSessionID(currentRecord) !== sessionID) { return; }
    var epoch = recallEpoch;
    fetchRecordPage(sessionID, "after_seq=" + (afterSeq || 0) + "&limit=1")
      .then(function (head) {
        if (epoch !== recallEpoch) { return; }
        if (!currentRecord || recordSessionID(currentRecord) !== sessionID) { return; }
        currentRecord.recallable_turn_id = head.recallable_turn_id || "";
        markRecallable(currentRecord.recallable_turn_id, sessionID);
      })
      .catch(function () { /* the next turn, or a reload, asks again */ });
  }

  /* The control a folded turn owes a reader: the page kept the question and the
   * answer, and this says how much of the process is behind them. */
  /* A turn the record folded arrives as its question and its answer, plus the
   * count of what the server left out. The control that brings the process back
   * is the same fold the live renderer closes at the end of a turn — same shape,
   * same place — and the record's folding is a size decision, not a question for
   * the reader, so the process is fetched as soon as the page renders. The
   * control stays as the fallback when that request fails. */
  function turnExpandBar(box, turn, pageTurn) {
    var label = "\u5c55\u5f00\u8fd9\u4e00\u8f6e\u7684\u8fc7\u7a0b\uff08" + pageTurn.folded_events + " \u6761\u4e8b\u4ef6\uff09";
    var summary = el("summary", null, label);
    var details = el("details", { class: "turn-process turn-expand" }, summary);
    var loading = false;

    function load() {
      if (loading) { return; }
      var sessionID = recordSessionID(currentRecord);
      if (!sessionID) { return; }
      loading = true;
      summary.textContent = "\u52a0\u8f7d\u4e2d\u2026";
      loadTurnEvents(sessionID, turn.id).then(function (events) {
        var expanded = groupByTurn(events);
        if (!expanded.length) { return; }
        /* The record already knows what the turn cost; the events are the better
           source when they carry it, and the record is what keeps the numbers
           from dropping to zero when an older recording does not. */
        fillTurnUsage(expanded, currentRecord && currentRecord.turn_usage);
        /* The turn endpoint answers a whole question: the user turn plus every
         * execution turn it started. Drawing only the first group would drop
         * the process of the turns that did the work. */
        var fragment = document.createDocumentFragment();
        expanded.forEach(function (item) { fragment.appendChild(renderTurn(item, null)); });
        box.replaceWith(fragment);
      }).catch(function (error) {
        loading = false;
        details.open = false;
        summary.textContent = label;
        if (error && error.unauthorized) { return; }
        syncRefreshNotice("\u5c55\u5f00\u8fd9\u4e00\u8f6e\u5931\u8d25\uff1a" + error.message);
      });
    }

    details.addEventListener("toggle", function () { if (details.open) { load(); } });
    details.expandNow = load;
    return details;
  }

  function renderTurn(turn, pageTurn) {
    // A dispatch or resume turn has no words of the user in it: labelling it
    // with its id made one question read as four 回合. The id stays in the
    // tooltip, and the block is indented because it belongs to the turn above.
    // A dispatch turn never emits session.turn.started (it is not the entry
    // turn), so its startedAt is empty; that plus the origin tells the two
    // apart without trusting one field alone.
    var userTurn = Boolean(turn.startedAt) && (turn.origin === "user" || turn.origin === "");
    var cls = "turn";
    if (!userTurn) { cls += " exec"; }
    if (turn.origin === "wakeup") { cls += " wakeup"; }
    /* A cancelled turn carries an error string ("turn cancelled") but is not a
       failure: the person asked for it to stop. Marking it failed painted the
       whole turn in the error style and put the engine's wording in a red box. */
    if (turn.error && turn.stopReason !== "cancelled") { cls += " failed"; }
    /* The turn id stays on the block as a hook: the visible "回合" label is gone,
       and a rebuild or a paging test still has to name the turn it is looking at. */
    var box = el("div", { class: cls, "data-turn": turn.id });

    /* Per-call spans, so a message can say how long its agent actually ran.
     * session.agent_turn.started/completed carry the same call_turn_id as the messages;
     * a call that never completed (still running, or the turn was cut) simply
     * has no end and shows no duration. */
    var spans = {};
    var lastSeqOfCall = {};
    turn.events.forEach(function (event) {
      var call = event.call_turn_id || "";
      if (!call) { return; }
      if (event.type === "session.agent_turn.started") {
        spans[call] = { start: event.created_at || "", end: "" };
      }
      if (event.type === "session.agent_turn.completed") {
        if (!spans[call]) { spans[call] = { start: "", end: "" }; }
        spans[call].end = event.created_at || "";
      }
      if (event.type === "session.agent.model_response") {
        lastSeqOfCall[call] = event.seq;
      }
    });

    /* The "回合" label named nothing — every block in the transcript is a turn —
       and the labels that do say something were the only content on that line.
       Draw it only when one of them is there. */
    var headTags = [];
    if (turn.origin === "wakeup") { headTags.push(tag("定时检查", "warn")); }
    // "中间回合" is engine vocabulary for "this reply is a step, not the answer".
    // What the reader needs to know is that the work was handed on.
    if (turn.intermediate) {
      headTags.push(tag("已派发", null, "这一轮只是把活派下去，结果稍后回到这里"));
    }
    /* stop_reason is the field that says how a turn ended; matching the error
       text for "cancel" was a stand-in for it and would miss the label the day
       that wording changes. */
    if (turn.stopReason === "cancelled") {
      headTags.push(tag("\u5df2\u4e2d\u65ad", "warn"));
    }
    if (turn.limit) { headTags.push(tag("\u88ab " + turn.limit.name + " \u7ec8\u6b62", "danger")); }
    if (headTags.length) {
      var head = el("div", { class: "turn-head" });
      headTags.forEach(function (node) { head.appendChild(node); });
      box.appendChild(head);
    }
    var turnSpan = elapsed(turn.startedAt, turn.endedAt);

    /* A folded turn carries its question and its answer only. The process it
     * ran is one request away, so only the reader who wants it pays. */
    var expandBar = (pageTurn && pageTurn.folded) ? turnExpandBar(box, turn, pageTurn) : null;

    if (turn.input) {
      var userMessage = el("div", { class: "msg from-user" },
        el("div", { class: "who" },
          "\u4f60",
          stamp(turn.startedAt)),
        el("div", { class: "body" }, turn.input));
      if (turn.attachments && turn.attachments.length) {
        userMessage.appendChild(attachmentChips(turn.attachments));
      }
      /* Only the turn the server says is recallable gets the control: the rule
       * (latest, finished, not already folded into a summary) is decided there,
       * and a button that always answers 409 is worse than no button. */
      if (turn.id && currentRecord && turn.id === currentRecord.recallable_turn_id) {
        userMessage.appendChild(recallControl(turn.id, recordSessionID(currentRecord)));
      }
      box.appendChild(userMessage);
    }
    /* After the question, where the live renderer puts the fold it closes at the
       end of a turn: the process belongs between the question and the answer,
       not above the question. */
    if (expandBar) { box.appendChild(expandBar); }

    var tools = {};
    var toolStarts = {};
    var teamRows = {};
    var lastText = "";
    var run = toolRun(box);
    turn.events.forEach(function (event) {
      var payload = event.payload || {};
      // Input the user sent while this turn was running: same reason as the live
      // view — the reply below is answering it, so it has to be visible.
      if (event.type === "session.user_input.injected") {
        run.segment();
        box.appendChild(el("div", { class: "msg from-user" },
          el("div", { class: "who" }, "\u4f60\uff08\u63d2\u8bdd\uff09", stamp(event.created_at)),
          el("div", { class: "body" }, payload.input || "")));
        return;
      }
      if (event.type === "session.agent.model_response") {
        var view = modelReply(payload);
        var thought = reasoningText(payload);
        if (thought) {
          // Same boundary as a message: the tools above belong to the step that
          // came before this thought, not to it.
          run.segment();
          box.appendChild(thinkingText(thought));
        }
        if (view.body) {
          // Same boundary as the live renderer: a message ends the current tool
          // fold, so the tools below it belong to this message, not the one above.
          run.segment();
          lastText = view.body;
          var body = el("div", { class: "body markdown" }, renderMarkdown(view.body));
          if (view.raw) {
            body.appendChild(el("details", { class: "raw-reply" },
              el("summary", null, "\u539f\u59cb\u8f93\u51fa"),
              el("pre", null, view.raw)));
          }
          var speaker = speakerLabel(event);
          var who = el("div", { class: "who" },
            multiTeam() && speaker.team ? el("span", { class: "who-team" }, speaker.team + " / ") : null,
            speaker.agent || "\u52a9\u624b",
            stamp(event.created_at));
          var message = el("div", { class: "msg from-agent" }, who, body,
            messageCopyButton(view.body));
          box.appendChild(message);
        }
        return;
      }
      if (event.type === "session.tool_call.started") {
        var key = payload.tool_call_id || ("seq-" + event.seq);
        tools[key] = run.add(buildTool(payload), payload, event);
        toolStarts[key] = event.created_at || "";
        return;
      }
      if (event.type === "session.tool_call.completed" || event.type === "session.tool_call.failed") {
        var node = tools[payload.tool_call_id || ""];
        if (!node) { return; }
        var state = node.querySelector(".state");
        /* The same per-call duration the live renderer writes, taken from the
           same pair of events: a reload must not lose it. */
        var staticTook = elapsed(toolStarts[payload.tool_call_id || ""] || "", event.created_at || "");
        if (state) {
          state.textContent = (event.type === "session.tool_call.failed" ? "\u5931\u8d25" : "\u6210\u529f") +
            (staticTook ? " \u00b7 " + staticTook : "");
        }
        var pre = node.querySelector("pre.out");
        if (pre) {
          var output = event.type === "session.tool_call.failed"
            ? (payload.error || "")
            : (typeof payload.content === "string" ? payload.content : JSON.stringify(payload.content || "", null, 2));
          pre.textContent = output;
        }
        if (event.type === "session.tool_call.failed") {
          node.open = true;
          run.failure();
        }
        return;
      }
      /* The same two rows the live renderer builds, built from the same events:
       * a Team dispatch and the approval request it may raise. Without them a
       * reload dropped the dispatch line and never showed a pending approval at
       * all, even though both are in the record.
       */
      if (event.type === "session.team_turn.started") {
        var teamTurn = payload.team_turn || {};
        var teamTurnID = teamTurn.id || "";
        if (!teamTurnID) { return; }
        // Same boundary as the live renderer: a fold belongs to one Team.
        run.setTeam(teamTurn.team_id || event.team_id || "");
        var teamRow = el("div", { class: "step team-step", "data-team-turn": teamTurnID },
          el("span", { class: "step-kind" }, "\u6d3e\u53d1"),
          el("span", { class: "step-target" }, teamTurn.team_id || event.team_id || "team"),
          stamp(event.created_at),
          el("span", { class: "step-state" }, "\u8fd0\u884c\u4e2d"));
        teamRows[teamTurnID] = teamRow;
        box.appendChild(teamRow);
        return;
      }
      if (event.type === "session.team_turn.ended") {
        var endedTurn = (payload.team_result || {}).turn || {};
        var endedRow = teamRows[endedTurn.id || event.team_turn_id || ""];
        if (!endedRow) { return; }
        var endedState = endedRow.querySelector(".step-state");
        if (endedState) { endedState.textContent = "\u5b8c\u6210"; }
        var teamTook = elapsed(endedTurn.started_at || "", event.created_at || "");
        if (teamTook) { endedRow.appendChild(el("span", { class: "took" }, teamTook)); }
        return;
      }
      if (event.type === "session.approval.requested") {
        var approval = payload.approval || {};
        var approvalRow = el("div", { class: "step approval-step", "data-request": approval.request_id || "" },
          el("span", { class: "step-kind" }, "\u5ba1\u6279"),
          el("span", { class: "step-target" }, approval.tool_name || "tool"),
          stamp(event.created_at),
          el("span", { class: "step-state" }, "\u7b49\u5f85\u5ba1\u6279"));
        teamRows["approval:" + (approval.request_id || approval.tool_call_id || "")] = approvalRow;
        box.appendChild(approvalRow);
        return;
      }
      if (event.type === "session.approval.resolved") {
        var decision = payload.approval || {};
        var pendingRow = teamRows["approval:" + (decision.request_id || "")];
        if (!pendingRow) { return; }
        var pendingState = pendingRow.querySelector(".step-state");
        if (pendingState) { pendingState.textContent = decision.approved ? "\u5df2\u6279\u51c6" : "\u5df2\u62d2\u7edd"; }
        if (decision.reason) { pendingRow.appendChild(el("span", { class: "took" }, decision.reason)); }
        return;
      }
    });

    if (turn.limit) {
      box.appendChild(el("div", { class: "error-box" },
        "\u9650\u5236 " + turn.limit.name + " \u89e6\u53d1\uff08\u9608\u503c " + turn.limit.value +
        "\uff0c\u5b9e\u9645 " + turn.limit.observed + "\uff09\n" +
        "\u6700\u9891\u7e41\u7684\u8fb9\uff1a" + (turn.limit.top_pairs || []).join("\u3001") + "\n" +
        "\u6700\u8fd1\uff1a" + (turn.limit.recent || []).join(" \u2192 ")));
    } else if (turn.error && turn.stopReason !== "cancelled") {
      box.appendChild(el("div", { class: "error-box" }, turn.error));
    } else if (turn.reply && turn.reply.trim() !== lastText.trim()) {
      // The turn's reply is often the last model response restated. Rendering
      // both would show the same paragraph twice with no hint why.
      //
      // When it does differ it is the turn's closing answer — one level above
      // the individual agent messages, possibly a coordinator summary of them —
      // so it is labelled by level rather than by agent.
      box.appendChild(el("div", { class: "msg from-agent" + (turn.intermediate ? " intermediate" : "") },
        el("div", { class: "who" }, "\u56de\u5408\u7b54\u590d", stamp(turn.endedAt)),
        el("div", { class: "body markdown" }, renderMarkdown(turn.reply))));
    }
    renderDeliveries(box, turn.deliveries);
    renderContributors(box, turn.contributors);
    renderTurnOutcome(box, turn.stopReason, turn.awaiting);
    foldProcess(box);
    /* What the turn cost closes it, not opens it: the reader asks "what did this
       answer cost" after reading the answer. */
    var foot = turnFoot(turnSpan, turn);
    if (foot) { box.appendChild(foot); }
    return box;
  }

  /* turnFoot is the turn's closing line: how long it ran, which model answered,
     what it spent, and how much of that the cache covered.
   *
   * A folded turn arrives without its events; renderChat fills its numbers from
   * the page's turn_usage before this runs. An expanded turn has the events and
   * the client sums them — the two agree because both cover the same model
   * responses. */
  function turnFoot(turnSpan, turn) {
    var usage = {
      prompt: turn.promptTokens || 0, completion: turn.completionTokens || 0,
      hit: turn.cacheHitTokens || 0, miss: turn.cacheMissTokens || 0,
      models: (turn.models || []).slice()
    };

    var hasUsage = usage.prompt || usage.completion;
    if (!turnSpan && !hasUsage) { return null; }
    var foot = el("div", { class: "turn-foot" });
    if (turnSpan) { foot.appendChild(el("span", { class: "turn-span" }, turnSpan)); }
    if (!hasUsage) { return foot; }
    var title = "\u8f93\u5165 / \u8f93\u51fa token";
    var text = (usage.models.length ? usage.models.join(", ") + " \u00b7 " : "") +
      tokenCount(usage.prompt) + " / " + tokenCount(usage.completion);
    var rate = cacheRate(usage.hit, usage.miss, usage.prompt);
    if (rate) {
      title += "\uff0c\u5176\u4e2d\u7f13\u5b58\u547d\u4e2d " + tokenCount(usage.hit);
      text += " \u00b7 \u7f13\u5b58 " + rate;
    }
    foot.appendChild(el("span", { class: "turn-usage", title: title }, text));
    return foot;
  }

  /* A tool call reads better as "what did it act on" than as a JSON blob: Bash
   * wants its command, Read/Write their path, Team its description. The full
   * arguments stay available in the expanded body. */
  function toolSummary(name, args) {
    var value = args || {};
    if (typeof value === "string") { return value.slice(0, 160); }
    if (value.command) { return String(value.command).split("\n")[0].slice(0, 160); }
    if (value.file_path) { return value.file_path; }
    if (value.pattern) { return value.pattern + (value.path ? "  " + value.path : ""); }
    if (value.description) { return value.description.slice(0, 160); }
    if (value.query) { return String(value.query).slice(0, 160); }
    var json = JSON.stringify(value);
    if (!json || json === "{}") { return ""; }
    return json.slice(0, 120);
  }

  /* A file a tool touched is one click from being read. The row is a <details>,
   * so the click is stopped here: opening the preview must not also fold the
   * call the reader is looking at. */
  function toolOpenButton(call) {
    var path = String((call.arguments || {}).file_path || "").trim();
    if (!path) { return null; }
    var button = el("button", { type: "button", class: "tool-open",
      title: "\u5728\u53f3\u4fa7\u6253\u5f00", "aria-label": "\u5728\u53f3\u4fa7\u6253\u5f00 " + path },
      icon("external", true));
    button.addEventListener("click", function (event) {
      event.preventDefault();
      event.stopPropagation();
      openPreview({ kind: "file", path: path, name: previewBaseName(path) });
    });
    return button;
  }

  function buildTool(call) {
    var args = call.arguments || {};
    return el("details", { class: "tool" },
      el("summary", null,
        el("span", { class: "name" }, call.tool_name || "tool"),
        el("span", { class: "arg" }, toolSummary(call.tool_name, args)),
        el("span", { class: "calls", hidden: "hidden" }),
        el("span", { class: "state" }, "\u8fdb\u884c\u4e2d"),
        toolOpenButton(call)),
      el("div", { class: "tool-body" },
        Object.keys(args).length ? el("pre", { class: "args" }, JSON.stringify(args, null, 2)) : null,
        el("pre", { class: "out" }, ""),
        el("div", { class: "tool-children", hidden: "hidden" })));
  }

  /* A turn's tool calls, folded behind a header per message.
   *
   * A question can leave dozens of calls behind it, and one line per call turns
   * the transcript into a wall of tool rows that has to be scrolled past to
   * find the next thing the agent said. Each fold covers the calls one message
   * led to, so the reader can see which message prompted which calls.
   *
   * A fold that holds a single call still folds, and names that call on its
   * header line: a bare row among folded groups breaks the rhythm, and the
   * header would otherwise hide the only thing it holds. */
  function toolRun(parent, options) {
    var run = { group: null, body: null, cards: [], failures: 0, count: null, fails: null, team: "" };
    /* A live fold is shown while its calls run: the reader watching a turn needs
       to see the command and what it returned, not a summary line that hides
       both. A finished turn keeps the folds closed — the process is history
       there, one click away. */
    var live = Boolean(options && options.live);

    /* The REPL rows of this fold, by the program they run. An inner call names
     * the program it belongs to (`script_call_id`) and the REPL call names the
     * same program (`script_id`), so the pair is what lets one be drawn inside
     * the other. Keyed by call_turn_id as well: two agents may run the same
     * program text, and their steps must not land in each other's row.
     *
     * Kept across segment(): an inner call follows the row that issued it even
     * when a message closed the fold in between. */
    var chains = {};

    /* The REPL row a call with no matching chain still belongs to: records
     * written before the outer call carried `script_id` have only the inner
     * half of the pair. A program runs its inner calls one after another, so the
     * most recently opened REPL row of the same agent call is the parent in
     * every ordinary case. Two programs launched in the same batch are the
     * exception, and there the steps can land under the wrong one — still
     * nested, but with the wrong owner, which is the price of a record that
     * does not say. */
    var openByCall = {};

    function openKey(event) {
      return (event && event.call_turn_id) || "";
    }

    function chainKey(scriptID, event) {
      if (!scriptID) { return ""; }
      return scriptID + "|" + ((event && event.call_turn_id) || "");
    }

    function isProgram(payload) {
      return Boolean(payload && payload.script_id);
    }

    /* The tool that runs a program, and therefore owns the calls made inside it.
     * Spelled here as the fallback for records written before the outer call
     * carried `script_id`: those have the inner half of the pair only. */
    var PROGRAM_TOOL = "REPL";

    function isProgramRow(payload) {
      return isProgram(payload) || Boolean(payload && payload.tool_name === PROGRAM_TOOL);
    }

    function bumpCalls(owner) {
      var badge = owner.querySelector("summary > .calls");
      if (!badge) { return; }
      var count = owner.querySelectorAll(":scope > .tool-body > .tool-children > .tool").length;
      badge.textContent = "\u21b3 " + count;
      badge.hidden = count === 0;
    }

    function paint() {
      if (!run.group) { return; }
      /* Which team the calls belong to, while a turn runs: two Teams dispatch in
       * parallel, and an unlabelled fold of two calls cannot say which call went
       * with which. A finished turn is folded away anyway, so it keeps the short
       * label. */
      var label = (live && run.team ? run.team + " \u00b7 " : "") +
        "\u5de5\u5177\u8c03\u7528 " + run.cards.length + " \u6b21";
      // A fold that holds one call would otherwise hide the only thing it has:
      // name that call on the header line.
      if (run.cards.length === 1) {
        var name = run.cards[0].querySelector(".name");
        var arg = run.cards[0].querySelector(".arg");
        var detail = [(name && name.textContent) || "", (arg && arg.textContent) || ""]
          .join(" ").trim();
        if (detail) { label += " \u00b7 " + detail; }
      }
      run.count.textContent = label;
      run.fails.textContent = run.failures ? " \u00b7 " + run.failures + " \u5931\u8d25" : "";
    }

    /* Every call goes into a fold, even a lone one: a message followed by one
     * raw tool row and a message followed by a folded group read as two
     * different things, and the row is what breaks the rhythm of the
     * transcript.
     *
     * A call a program made belongs inside the call that ran the program, not
     * beside it: listed flat, `Bash` and `Read` read as calls the model made
     * itself, and the REPL row above them explains nothing. A call whose owner
     * is not in this fold — the record was trimmed, the fold was closed before
     * it appeared — stays at the top level rather than disappearing. */
    run.add = function (node, payload, event) {
      var inner = Boolean(payload && payload.script_call_id);
      var owner = chains[chainKey(payload && payload.script_call_id, event)];
      if (!owner && inner) { owner = openByCall[openKey(event)]; }
      var slot = owner && owner.querySelector(":scope > .tool-body > .tool-children");
      if (slot) {
        slot.hidden = false;
        slot.appendChild(node);
        bumpCalls(owner);
        return node;
      }
      if (!run.group) {
        run.count = el("span", { class: "count" });
        run.fails = el("span", { class: "fails" });
        run.group = el("details", { class: "tool-group" },
          el("summary", null, run.count, run.fails));
        run.body = el("div", { class: "tool-group-body" });
        run.group.appendChild(run.body);
        parent.appendChild(run.group);
      }
      run.body.appendChild(node);
      run.cards.push(node);
      if (isProgramRow(payload)) {
        if (isProgram(payload)) { chains[chainKey(payload.script_id, event)] = node; }
        openByCall[openKey(event)] = node;
        bumpCalls(node);
      }
      paint();
      return node;
    };

    run.failure = function () {
      run.failures += 1;
      paint();
    };

    /* A message closes the current fold: the tools after it are what that
     * message led to, and folding them together with the ones it explained
     * makes the next message look unmotivated. */
    run.segment = function () {
      run.group = null;
      run.body = null;
      run.cards = [];
      run.failures = 0;
      run.count = null;
      run.fails = null;
    };

    /* A Team change closes the fold too: two Teams dispatch in parallel, and
     * their calls landing in one fold is what turned "Read login.ts" into an
     * anonymous "工具调用 2 次" the reader cannot attribute to either. */
    run.setTeam = function (name) {
      var next = name || "";
      if (next === run.team) { return; }
      run.team = next;
      run.segment();
    };

    return run;
  }

  /* ---------- run board ---------- */
  /* Answers one question only: which teams and agents are running right now.
   * Everything else about a turn (what it said, which tools it called, how long
   * each step took) already has a view; this one is the status board. */
  var runState = { teams: [], agents: [] };

  /* The configured graph for the session being viewed, or null when the server
   * does not expose /api/topology. Events alone can only describe what ran; the
   * graph is what lets the board show the Teams that have not started yet. */
  var topologyState = null;

  function resetRunState(record) {
    runState = { teams: [], agents: [] };
    ((record && record.events) || []).forEach(applyRunEvent);
    inferDispatchParents(record);
  }

  function runEntry(group, key) {
    for (var index = 0; index < runState[group].length; index += 1) {
      if (runState[group][index].key === key) { return runState[group][index]; }
    }
    return null;
  }

  function upsertRunEntry(group, key, name, team) {
    var entry = runEntry(group, key);
    if (entry) { return entry; }
    entry = { key: key, name: name, team: team, status: "pending", startedAt: "", endedAt: "" };
    runState[group].push(entry);
    return entry;
  }

  /* The board shows entities, not history: one card per team_session and one
   * per agent_session, with the session's own status. A team that ran four
   * turns is one card, and it reads "空闲" once nothing is running. */
  function applyRunEvent(event) {
    var type = event.type || "";
    var payload = event.payload || {};

    // Matched on the middle segment, not on a prefix: every event type lives
    // under the `session.` namespace now, so a prefix test for "team_session."
    // never fires and the board renders empty.
    if (type.indexOf("team_session.") >= 0) {
      var teamSession = payload.team_session || {};
      var teamKey = teamSession.id || "";
      if (!teamKey) { return; }
      var teamEntry = upsertRunEntry("teams", teamKey, teamSession.team_id || event.team_id || "?", "");
      if (type === "session.team_session.created") {
        teamEntry.startedAt = teamSession.created_at || "";
      }
      teamEntry.status = teamSession.status || teamEntry.status;
      return;
    }

    if (type.indexOf("agent_session.") >= 0) {
      var agentSession = payload.agent_session || {};
      var agentKey = agentSession.id || "";
      if (!agentKey) { return; }
      // team_session_id reads "fs_x:default" — the tail is the team's name.
      var parts = (agentSession.team_session_id || "").split(":");
      var agentEntry = upsertRunEntry("agents", agentKey,
        agentSession.agent_id || agentSession.call_id || "?", parts[parts.length - 1] || "");
      agentEntry.teamSessionKey = agentSession.team_session_id || "";
      agentEntry.call = agentSession.call_id || agentEntry.call || "";
      if (type === "session.agent_session.created") {
        agentEntry.startedAt = agentSession.created_at || "";
      }
      agentEntry.status = agentSession.status || agentEntry.status;
    }
  }

  /* "任务从哪里指派过来": the caller of the Team tool is the dispatching team.
   * Walk the events once, remembering which team made the last Team call; the
   * team_turn that follows it was dispatched by that caller. No explicit
   * parent field exists in the events, so this is reconstruction — if the
   * engine later writes one, this can go away. */
  function inferDispatchParents(record) {
    var teamsByName = {};
    runState.teams.forEach(function (team) {
      if (!teamsByName[team.name]) { teamsByName[team.name] = team; }
    });
    var turnTeam = {};
    var events = (record && record.events) || [];
    events.forEach(function (event) {
      if (event.type === "session.team_turn.started") {
        var teamTurn = (event.payload || {}).team_turn || {};
        if (teamTurn.id) { turnTeam[teamTurn.id] = teamTurn.team_id || event.team_id || ""; }
      }
    });
    var pendingCaller = "";
    events.forEach(function (event) {
      var payload = event.payload || {};
      if (event.type === "session.tool_call.started" && payload.tool_name === "Team") {
        var callTurn = event.call_turn_id || "";
        pendingCaller = turnTeam[callTurn.split(":")[0]] || "";
        return;
      }
      if (event.type === "session.team_turn.started") {
        var teamTurn = payload.team_turn || {};
        var entity = teamsByName[teamTurn.team_id || event.team_id || ""] ||
          teamsByName[turnTeam[event.team_turn_id || teamTurn.id || ""]] || null;
        if (entity && pendingCaller && pendingCaller !== entity.name) {
          entity.parent = pendingCaller;
        }
      }
    });
  }


  /* A stable color per name, so the same team/agent keeps the same badge
   * across refreshes instead of reshuffling the palette. */
  var RUN_COLORS = ["#4c8dff", "#3fb950", "#d29922", "#a371f7", "#f778ba", "#39c5cf"];

  function colorFor(name) {
    var hash = 0;
    String(name || "").split("").forEach(function (ch) {
      hash = (hash * 31 + ch.charCodeAt(0)) >>> 0;
    });
    return RUN_COLORS[hash % RUN_COLORS.length];
  }

  function avatar(name, delay) {
    return el("span", { class: "run-avatar", style: "background:" + colorFor(name) + ";" + delay },
      (name || "?").charAt(0).toUpperCase());
  }

  /* Two sources, on purpose: /api/topology says which Teams and Calls exist
   * (the shape, whether or not anything ran), the event fold says which of them
   * is executing right now. An older server without the endpoint degrades to
   * the event view, which shows only what has already run. */
  function runnerItems() {
    var liveTeams = {};
    runState.teams.forEach(function (team) { liveTeams[team.name] = team; });
    var liveCalls = {};
    runState.agents.forEach(function (agent) {
      if (!agent.team || !agent.call) { return; }
      liveCalls[agent.team + "\u0000" + agent.call] = agent;
    });

    var visible = visibleTopologyTeams();
    if (!visible.length) {
      return { configured: false, teams: runState.teams, agents: runState.agents };
    }

    var teams = [];
    var agents = [];
    visible.forEach(function (team) {
      var live = liveTeams[team.name];
      var status = team.status || "never";
      if (live && live.status === "running") { status = "running"; }
      teams.push({
        key: "cfg:" + team.name,
        name: team.name,
        team: "",
        status: status,
        lifecycle: team.lifecycle || "",
        canActivate: team.can_activate || [],
        entry: !!team.entry,
        instances: team.instances || 0,
        runningInstances: team.running_instances || 0,
        // Type and agent travel with the call: a team is not a list of agents,
        // and the outline has to be able to say what it is made of.
        calls: (team.calls || []).map(function (call) {
          var liveCall = liveCalls[team.name + "\u0000" + call.name];
          var callStatus = (team.call_status && team.call_status[call.name]) || "never";
          if (liveCall && liveCall.status === "running") { callStatus = "running"; }
          return {
            name: call.name, type: call.type || "agent", agent: call.agent || "", status: callStatus,
            dependsOn: call.depends_on || [], responsibility: call.responsibility || ""
          };
        }),
        runningCalls: (team.calls || []).filter(function (call) {
          return (team.call_status && team.call_status[call.name]) === "running";
        }).map(function (call) { return call.name; })
      });
      (team.calls || []).forEach(function (call) {
        var liveCall = liveCalls[team.name + "\u0000" + call.name];
        var callStatus = (team.call_status && team.call_status[call.name]) || "never";
        if (liveCall && liveCall.status === "running") { callStatus = "running"; }
        agents.push({
          key: "cfg:" + team.name + ":" + call.name,
          // The Call is the row; the agent it runs is a secondary label, shown
          // only when it differs.
          name: call.agent || call.name,
          call: call.name,
          callType: call.type,
          teamSessionKey: "cfg:" + team.name,
          status: callStatus
        });
      });
    });
    return { configured: true, teams: teams, agents: agents };
  }

  /* This view answers "what is running now", not "what has run". Anything that
   * is not executing right now gets no label: a word like 空闲 or 未参与 reads as
   * a status of its own and turns a live board into a history list. */
  function runStatusLabel(status) {
    if (status === "running") { return "运行中"; }
    if (status === "failed") { return "失败"; }
    return "";
  }

  function runDot(status) {
    return el("span", { class: "run-dot " + status });
  }

  /* One box per Team, with its Calls as rows inside it.
   *
   * The box is the Team, the rows are what it runs: that containment is exactly
   * what the config says, so it is drawn with a border and a rail instead of
   * connector lines between free-floating cards. */
  /* The Run view is a picture of the Flow's own shape: Teams as nodes, a
   * `can_activate` edge between them, and the executing ones lit up.
   *
   * It deliberately says nothing about the past. A node is either running now
   * or it is not; there is no 已参与 / 未参与, because a board that answers
   * "what happened" cannot also answer "what is happening" at a glance. */
  function runGraphLayout(teams) {
    var byName = {};
    teams.forEach(function (team) { byName[team.name] = team; });

    var edges = [];
    var incoming = {};
    teams.forEach(function (team) { incoming[team.name] = 0; });
    teams.forEach(function (team) {
      (team.canActivate || []).forEach(function (target) {
        // A can_activate target that is not bound in this Flow cannot be drawn.
        if (!byName[target]) { return; }
        edges.push({ from: team.name, to: target });
        incoming[target] += 1;
      });
    });

    // Depth = longest path from a root, so a Team always sits to the right of
    // everything that can activate it. Roots are the entry Team and Teams
    // nobody activates. The pass count is bounded by the Team count, which
    // keeps a misconfigured cycle from looping forever.
    var depth = {};
    teams.forEach(function (team) {
      if (team.entry || incoming[team.name] === 0) { depth[team.name] = 0; }
    });
    for (var pass = 0; pass <= teams.length; pass++) {
      var changed = false;
      edges.forEach(function (edge) {
        var from = depth[edge.from] === undefined ? 0 : depth[edge.from];
        var candidate = Math.min(from + 1, teams.length);
        if (depth[edge.to] === undefined || depth[edge.to] < candidate) {
          depth[edge.to] = candidate;
          changed = true;
        }
      });
      if (!changed) { break; }
    }
    teams.forEach(function (team) {
      if (depth[team.name] === undefined) { depth[team.name] = 0; }
    });

    var columns = [];
    teams.forEach(function (team) {
      var column = depth[team.name];
      if (!columns[column]) { columns[column] = []; }
      columns[column].push(team);
    });

    var NODE_W = 196;
    var NODE_H = 68;
    var GAP_X = 88;
    var GAP_Y = 14;
    var tallest = 0;
    columns.forEach(function (column) { tallest = Math.max(tallest, column.length); });
    var height = Math.max(1, tallest) * NODE_H + Math.max(0, tallest - 1) * GAP_Y;
    var width = columns.length * NODE_W + Math.max(0, columns.length - 1) * GAP_X;

    var position = {};
    columns.forEach(function (column, index) {
      var columnHeight = column.length * NODE_H + Math.max(0, column.length - 1) * GAP_Y;
      var top = (height - columnHeight) / 2;
      column.forEach(function (team, row) {
        position[team.name] = {
          x: index * (NODE_W + GAP_X),
          y: top + row * (NODE_H + GAP_Y)
        };
      });
    });

    return {
      edges: edges, width: width, height: height, position: position,
      nodeW: NODE_W, nodeH: NODE_H
    };
  }

  function renderRunEdges(layout) {
    var NS = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(NS, "svg");
    svg.setAttribute("class", "run-links");
    svg.setAttribute("width", String(layout.width));
    svg.setAttribute("height", String(layout.height));
    svg.setAttribute("viewBox", "0 0 " + layout.width + " " + layout.height);

    layout.edges.forEach(function (edge) {
      var from = layout.position[edge.from];
      var to = layout.position[edge.to];
      if (!from || !to) { return; }
      var x1 = from.x + layout.nodeW;
      var y1 = from.y + layout.nodeH / 2;
      var x2 = to.x;
      var y2 = to.y + layout.nodeH / 2;
      var reach = Math.max(28, (x2 - x1) / 2);
      var path = document.createElementNS(NS, "path");
      path.setAttribute("d", "M" + x1 + " " + y1 +
        " C" + (x1 + reach) + " " + y1 + " " + (x2 - reach) + " " + y2 + " " + x2 + " " + y2);
      path.setAttribute("class", edge.active ? "run-edge active" : "run-edge");
      svg.appendChild(path);
    });
    return svg;
  }

  /* The kinds a team is made of, and what they are called on screen. `type` comes
   * from the Flow definition, so a team that declares a judge (or anything else)
   * says so instead of being flattened to "agent". */
  var RUN_KINDS = { agent: "agent", judge: "judge", tool: "tool" };

  function callKind(call) {
    var type = String((call && call.type) || "agent").toLowerCase();
    return type || "agent";
  }

  function kindLabel(kind) {
    return RUN_KINDS[kind] || kind;
  }

  /* "2 agent · 1 judge" — the outline's answer to "who does this team dispatch
   * to", without drawing every member on the board. */
  function compositionLabel(calls) {
    var counts = {};
    var order = [];
    (calls || []).forEach(function (call) {
      var kind = callKind(call);
      if (!counts[kind]) { counts[kind] = 0; order.push(kind); }
      counts[kind] += 1;
    });
    if (!order.length) { return "没有成员"; }
    return order.map(function (kind) { return counts[kind] + " " + kindLabel(kind); }).join(" · ");
  }

  /* Status and legend, on one line: what is running, and what the shapes mean. */
  function runToolbar(items, runningTeams, runningInstances) {
    var bar = el("div", { class: "run-toolbar" });
    var busy = runningTeams.length > 0;
    bar.appendChild(el("span", { class: "run-status" + (busy ? " live" : "") },
      busy
        ? "运行中 " + runningTeams.length + " 个 team" + (runningInstances > runningTeams.length
            ? " · " + runningInstances + " 个实例" : "")
        : "空闲"));

    var kinds = {};
    (items.teams || []).forEach(function (team) {
      (team.calls || []).forEach(function (call) { kinds[callKind(call)] = true; });
    });
    var legend = el("span", { class: "run-legend" },
      el("span", null, el("b", { class: "run-kind k-team" }), "team"));
    Object.keys(kinds).sort().forEach(function (kind) {
      legend.appendChild(el("span", null, el("b", { class: "run-kind k-" + kind }), kindLabel(kind)));
    });
    bar.appendChild(legend);
    return bar;
  }

  /* A Team's internal wiring: which Call waits on which.
   *
   * Drawn top-down, unlike the Flow board: calls run in time, so depth is a row
   * ("after this") and calls that do not wait for each other sit side by side —
   * which is how a parallel team reads as parallel instead of as a list.
   */
  var TEAM_NODE_W = 190;
  var TEAM_NODE_H = 58;
  var TEAM_GAP_X = 16;
  var TEAM_GAP_Y = 42;

  function teamLayout(calls) {
    var byName = {};
    calls.forEach(function (call) { byName[call.name] = call; });

    // Depth = longest chain of dependencies behind this call. Bounded by the call
    // count so a misconfigured cycle cannot loop.
    var depth = {};
    calls.forEach(function (call) { depth[call.name] = 0; });
    for (var pass = 0; pass <= calls.length; pass += 1) {
      var changed = false;
      calls.forEach(function (call) {
        (call.dependsOn || []).forEach(function (dep) {
          if (depth[dep] === undefined) { return; }
          var candidate = depth[dep] + 1;
          if (depth[call.name] < candidate) { depth[call.name] = candidate; changed = true; }
        });
      });
      if (!changed) { break; }
    }

    var rows = [];
    calls.forEach(function (call) {
      var row = depth[call.name];
      if (!rows[row]) { rows[row] = []; }
      rows[row].push(call);
    });

    var widest = 1;
    rows.forEach(function (row) { if (row) { widest = Math.max(widest, row.length); } });
    var width = widest * TEAM_NODE_W + Math.max(0, widest - 1) * TEAM_GAP_X;
    var height = rows.length * TEAM_NODE_H + Math.max(0, rows.length - 1) * TEAM_GAP_Y;

    var position = {};
    rows.forEach(function (row, index) {
      if (!row) { return; }
      var rowWidth = row.length * TEAM_NODE_W + Math.max(0, row.length - 1) * TEAM_GAP_X;
      var left = (width - rowWidth) / 2;
      row.forEach(function (call, slot) {
        position[call.name] = {
          x: left + slot * (TEAM_NODE_W + TEAM_GAP_X),
          y: index * (TEAM_NODE_H + TEAM_GAP_Y)
        };
      });
    });

    var edges = [];
    calls.forEach(function (call) {
      (call.dependsOn || []).forEach(function (dep) {
        if (byName[dep]) { edges.push({ from: dep, to: call.name }); }
      });
    });
    return { edges: edges, position: position, width: width, height: height };
  }

  /* Down-then-across: the edge leaves the bottom of the dependency and enters the
   * top of the call that waits for it. */
  function renderTeamEdges(layout) {
    var NS = "http://www.w3.org/2000/svg";
    var svg = document.createElementNS(NS, "svg");
    svg.setAttribute("class", "run-links");
    svg.setAttribute("width", String(layout.width));
    svg.setAttribute("height", String(layout.height));
    svg.setAttribute("viewBox", "0 0 " + layout.width + " " + layout.height);
    layout.edges.forEach(function (edge) {
      var from = layout.position[edge.from];
      var to = layout.position[edge.to];
      if (!from || !to) { return; }
      var x1 = from.x + TEAM_NODE_W / 2;
      var y1 = from.y + TEAM_NODE_H;
      var x2 = to.x + TEAM_NODE_W / 2;
      var y2 = to.y;
      var reach = Math.max(18, (y2 - y1) / 2);
      var path = document.createElementNS(NS, "path");
      path.setAttribute("d", "M" + x1 + " " + y1 +
        " C" + x1 + " " + (y1 + reach) + " " + x2 + " " + (y2 - reach) + " " + x2 + " " + y2);
      path.setAttribute("class", "run-edge");
      svg.appendChild(path);
    });
    return svg;
  }

  function teamGraph(team, slot) {
    var calls = team.calls || [];
    if (!calls.length) {
      slot.appendChild(el("div", { class: "muted" }, "\u8fd9\u4e2a team \u6ca1\u6709\u58f0\u660e call\u3002"));
      return;
    }
    var layout = teamLayout(calls);
    var canvas = el("div", { class: "run-canvas team-canvas",
      style: "width:" + layout.width + "px;height:" + layout.height + "px" });
    canvas.appendChild(renderTeamEdges(layout));

    calls.forEach(function (call) {
      var spot = layout.position[call.name];
      if (!spot) { return; }
      var detail = call.agent ? call.agent : (call.responsibility || "");
      canvas.appendChild(el("div", {
        class: "run-node team-node" + (call.status === "running" ? " running" : ""),
        "data-call": call.name,
        title: call.responsibility || call.name,
        style: "left:" + spot.x + "px;top:" + spot.y + "px;width:" + TEAM_NODE_W +
          "px;height:" + TEAM_NODE_H + "px"
      },
        el("div", { class: "run-node-head" },
          el("span", { class: "run-kind k-" + callKind(call) }),
          el("span", { class: "run-name" }, call.name),
          el("span", { class: "run-badge" }, kindLabel(callKind(call))),
          call.status === "running" ? el("span", { class: "run-badge run-parallel" }, "\u8fd0\u884c\u4e2d") : null),
        el("div", { class: "run-node-calls" }, detail)));
    });
    slot.appendChild(el("div", { class: "run-scroll" }, canvas));

    // Saying it out loud is the point: no edges means the engine schedules these
    // Calls together, and a picture with two unconnected boxes does not say why.
    var waiting = calls.filter(function (call) { return (call.dependsOn || []).length; });
    slot.appendChild(el("div", { class: "team-caption" },
      waiting.length
        ? "\u4f9d\u8d56\uff1a" + waiting.map(function (call) {
            return (call.dependsOn || []).join("\u3001") + " \u2192 " + call.name;
          }).join("\u00b7")
        : "\u5e76\u884c\uff1a\u8fd9 " + calls.length + " \u4e2a call \u4e92\u4e0d\u7b49\u5f85\uff0c\u5f15\u64ce\u540c\u65f6\u8c03\u5ea6"));
  }

  function showTeamDetail(slot, team) {
    clear(slot);
    var close = el("button", { type: "button", class: "run-detail-close", "aria-label": "\u5173\u95ed" }, "\u00d7");
    close.addEventListener("click", function () { clear(slot); });
    var detail = el("div", { class: "run-detail" },
      el("div", { class: "run-detail-head" },
        el("span", { class: "run-detail-name" }, team.name),
        team.lifecycle ? el("span", { class: "run-badge" }, team.lifecycle) : null,
        team.entry ? el("span", { class: "run-badge run-entry-badge" }, "\u5165\u53e3") : null,
        el("span", { class: "run-detail-count" }, compositionLabel(team.calls)),
        close),
      team.goal ? el("div", { class: "run-detail-goal" }, team.goal) : null);
    teamGraph(team, detail);
    slot.appendChild(detail);
  }

  function renderRunners() {
    var wrap = el("div", { class: "runboard" });
    var items = runnerItems();
    var runningTeams = items.teams.filter(function (team) {
      return team.status === "running";
    });
    var runningCalls = items.agents.filter(function (agent) {
      return agent.status === "running";
    }).length;
    // An isolated team can hold several instances at once: "1 个 team 在跑" would
    // hide that three tasks are executing.
    var runningInstances = items.teams.reduce(function (sum, team) {
      return sum + (team.runningInstances || 0);
    }, 0);
    if (!runningInstances) { runningInstances = runningTeams.length; }

    wrap.appendChild(runToolbar(items, runningTeams, runningInstances));

    if (!items.teams.length) {
      wrap.appendChild(el("div", { class: "empty" },
        items.configured ? "本次 Flow 没有配置 team。" : "这个会话还没有 team / agent 运行过。"));
      return wrap;
    }

    var layout = runGraphLayout(items.teams);
    // An edge is live when the Team it points at is executing: that is the
    // dispatch currently in flight.
    var runningNames = {};
    runningTeams.forEach(function (team) { runningNames[team.name] = true; });
    layout.edges.forEach(function (edge) {
      if (runningNames[edge.to]) { edge.active = true; }
    });

    var canvas = el("div", { class: "run-canvas", style: "width:" + layout.width + "px;height:" + layout.height + "px" });
    canvas.appendChild(renderRunEdges(layout));
    var detail = el("div", { class: "run-detail-slot" });

    var enterIndex = 0;
    items.teams.forEach(function (team) {
      var spot = layout.position[team.name];
      var calls = (team.calls || []).map(function (call) { return call.name; }).join(" · ");
      var running = team.status === "running";
      // The name is the label that matters; entry is drawn as a thicker rail on
      // the left of the node instead of eating the row's width.
      var meta = team.lifecycle ? [team.lifecycle] : [];

      var node = el("div", {
        class: "run-node " + team.status + (team.entry ? " entry" : ""),
        "data-run-key": "cfg:" + team.name,
        "data-team": team.name,
        "data-entry": team.entry ? "1" : "0",
        title: team.name + (team.entry ? "（入口）" : "") + (calls ? "：" + calls : ""),
        style: "left:" + spot.x + "px;top:" + spot.y + "px;width:" + layout.nodeW +
          "px;height:" + layout.nodeH + "px;animation-delay:" +
          Math.min(enterIndex++ * 25, 200) + "ms"
      },
        el("div", { class: "run-node-head" },
          runDot(team.status),
          el("span", { class: "run-name" }, team.name),
          meta.length ? el("span", { class: "run-badge" }, meta.join(" · ")) : null,
          running && team.runningInstances > 1
            ? el("span", { class: "run-badge run-parallel", title: "并发的 isolated 实例数" },
                "×" + team.runningInstances)
            : null),
        el("div", { class: "run-node-calls" },
          running && team.runningCalls && team.runningCalls.length
            ? "运行中：" + team.runningCalls.join(" · ")
            : compositionLabel(team.calls)));

      // The outline is teams; what a team is made of is one click away. A team
      // holds agents and judges and whatever else the Flow declares, and drawing
      // all of it on the board turned the picture into a paragraph.
      node.setAttribute("role", "button");
      node.setAttribute("tabindex", "0");
      node.addEventListener("click", function () { showTeamDetail(detail, team); });
      node.addEventListener("keydown", function (event) {
        if (event.key !== "Enter" && event.key !== " ") { return; }
        event.preventDefault();
        showTeamDetail(detail, team);
      });
      canvas.appendChild(node);
    });

    // A wide Flow scrolls sideways inside its own frame: the summary line above
    // it stays put, and the page itself never gets a horizontal scrollbar.
    var frame = el("div", { class: "run-scroll" }, canvas);
    wrap.appendChild(frame);
    wrap.appendChild(detail);
    return wrap;
  }

  function refreshRunView() {
    if (currentMode !== "run") { return; }
    var body = document.getElementById("record-body");
    if (!body) { return; }
    clear(body);
    body.appendChild(renderRunners());
  }

  /* ---------- waterfall ---------- */
  /* The tree shows hierarchy but not time: two teams running in parallel look
   * identical to two teams running one after another. This puts every team turn
   * and agent turn on a shared axis, so overlap is visible at a glance. */
  function collectSpans(events) {
    var spans = {};
    var order = [];

    function slot(id, label) {
      if (!spans[id]) {
        spans[id] = { id: id, label: label || "", start: "", end: "" };
        order.push(spans[id]);
      }
      if (!spans[id].label && label) { spans[id].label = label; }
      return spans[id];
    }

    events.forEach(function (event) {
      var payload = event.payload || {};
      if (event.type === "session.team_turn.started" || event.type === "session.team_turn.ended") {
        // The started event carries the turn under team_turn, the terminal one
        // under team_result.turn. Reading one field for both left every Team
        // row with no end time, so a finished turn rendered as 运行中.
        var teamTurn = event.type === "session.team_turn.started"
          ? (payload.team_turn || {})
          : ((payload.team_result || {}).turn || {});
        var teamID = teamTurn.id || "";
        if (!teamID) { return; }
        var team = teamTurn.team_id || event.team_id || "";
        var teamSlot = slot(teamID, "team " + (team || "?"));
        if (event.type === "session.team_turn.started") {
          teamSlot.start = event.created_at || teamSlot.start;
        } else {
          teamSlot.end = teamTurn.finished_at || event.created_at || teamSlot.end;
        }
        return;
      }
      if (event.type === "session.agent_turn.started" || event.type === "session.agent_turn.completed") {
        var call = event.call_turn_id || "";
        if (!call) { return; }
        var speaker = speakerLabel(event);
        var label = speaker.team ? speaker.team + " / " + speaker.agent : (speaker.agent || call);
        var callSlot = slot(call, label);
        if (event.type === "session.agent_turn.started") { callSlot.start = event.created_at || callSlot.start; }
        else { callSlot.end = event.created_at || callSlot.end; }
      }
    });

    return order;
  }

  /* Which configured Teams and Calls this session never reached.
   *
   * The timeline and the tree are built from events, so anything that has not
   * run is simply absent — the reader then cannot tell "not configured" from
   * "not reached". These rows make the difference visible. */
  /* visibleTopologyTeams keeps the bindings a person can reach by letting the
   * Flow run. A binding nothing routes to is an entrance — reachable only by
   * naming it with "@" — so it has no place in a picture of where work goes.
   * Servers before the reachable flag are treated as "everything is reachable",
   * which is what they meant. */
  function visibleTopologyTeams() {
    var teams = (topologyState && topologyState.teams) || [];
    return teams.filter(function (team) { return team.reachable !== false; });
  }

  function spanTeamName(span) {
    var label = span.label || "";
    if (label.indexOf("team ") === 0) { return label.slice(5).trim(); }
    var index = label.indexOf(" / ");
    return index > 0 ? label.slice(0, index) : "";
  }

  function missingTopologyRows() {
    var visible = visibleTopologyTeams();
    if (!visible.length) { return []; }
    var spans = collectSpans((currentRecord && currentRecord.events) || []);
    var seenTeams = {};
    spans.forEach(function (span) {
      var name = spanTeamName(span);
      if (name) { seenTeams[name] = true; }
    });
    var rows = [];
    visible.forEach(function (team) {
      if (seenTeams[team.name]) { return; }
      rows.push({ label: "team " + team.name, team: team.name });
      (team.calls || []).forEach(function (call) {
        // The row names the Call, the same word the Run view and the tree use.
        // The agent it would run is the tooltip: "check / test-runner" reads
        // like a Call named test-runner, which it is not.
        rows.push({
          label: team.name + " / " + call.name,
          title: call.agent ? call.name + " 由 " + call.agent + " 执行" : call.name,
          team: team.name
        });
      });
    });
    return rows;
  }

  function renderWaterfall(record) {
    var wrap = el("div", { class: "waterfall" });
    var spans = collectSpans((record && record.events) || []);
    var missing = missingTopologyRows();
    if (spans.length === 0 && missing.length === 0) {
      wrap.appendChild(el("div", { class: "empty" }, "\u8fd9\u4e2a\u4f1a\u8bdd\u6ca1\u6709 team / call \u65f6\u5e8f\u3002"));
      return wrap;
    }

    var starts = [];
    var ends = [];
    spans.forEach(function (span) {
      var start = new Date(span.start).getTime();
      var end = new Date(span.end || span.start).getTime();
      if (!isNaN(start)) { starts.push(start); }
      if (!isNaN(end)) { ends.push(end); }
    });
    var origin = starts.length ? Math.min.apply(null, starts) : Date.now();
    var finish = ends.length ? Math.max.apply(null, ends) : origin;
    var total = Math.max(1, finish - origin);

    if (spans.length) {
      spans.forEach(function (span) {
        var start = new Date(span.start).getTime();
        var end = new Date(span.end).getTime();
        var left = isNaN(start) ? 0 : ((start - origin) / total) * 100;
        var width = (isNaN(start) || isNaN(end)) ? 1.5 : Math.max(1.5, ((end - start) / total) * 100);
        var isTeam = span.id.indexOf(":") < 0;
        wrap.appendChild(el("div", { class: "wf-row" + (isTeam ? "" : " wf-child") },
          el("span", { class: "wf-label", title: span.id }, span.label),
          el("span", { class: "wf-track" },
            el("i", {
              class: isTeam ? "wf-team" : "wf-call",
              style: "left:" + left.toFixed(2) + "%;width:" + width.toFixed(2) + "%"
            })),
          el("span", { class: "wf-time" }, elapsed(span.start, span.end) || "\u8fd0\u884c\u4e2d")));
      });
    }

    // Configured but never reached: a dashed track and no duration, so it reads
    // as "part of the Flow, idle in this session" rather than as history.
    // Configured but never reached: a dashed track and no duration, so it reads
    // as "part of the Flow, idle in this session" rather than as history. It is
    // folded away by default: thirteen dashed rows out of twenty take more room
    // than the execution this view is actually about.
    var folded = el("details", { class: "wf-missing" },
      el("summary", null, "\u914d\u7f6e\u4e2d\u5b58\u5728\u3001\u672c\u6b21\u4f1a\u8bdd\u672a\u53c2\u4e0e\uff08" +
        missing.length + " \u9879\uff09"));
    missing.forEach(function (row) {
      folded.appendChild(el("div", { class: "wf-row missing" },
        el("span", { class: "wf-label", title: row.title || row.label }, row.label),
        el("span", { class: "wf-track missing" }),
        el("span", { class: "wf-time" }, "\u672a\u53c2\u4e0e")));
    });
    wrap.appendChild(folded);

    return wrap;
  }

  /* ---------- tree ---------- */
  function renderTree(record) {
    var wrap = el("div");
    var nodes = record.nodes || [];
    /* An agent_session hangs off its team_session, which the record does not
     * ship as a node. Left alone the row is unreachable from the roots and the
     * agent layer never renders — the tree then shows a Team with nothing but
     * its call under it. Reattach it to the call_turn that ran it, so the tree
     * reads team → call → agent. */
    var ids = {};
    nodes.forEach(function (node) { ids[node.id] = true; });
    var callTurns = {};
    nodes.forEach(function (node) {
      if (node.kind === "call_turn" && node.team_turn_id) {
        callTurns[node.team_turn_id + "\u0000" + (node.call_id || "")] = node.id;
      }
    });
    nodes = nodes.map(function (node) {
      var host = node.parent && ids[node.parent] ? "" :
        (node.kind === "agent_session"
          ? callTurns[(node.team_turn_id || "") + "\u0000" + (node.call_id || "")] || ""
          : "");
      if (!host) { return node; }
      var copy = {};
      for (var key in node) { if (Object.prototype.hasOwnProperty.call(node, key)) { copy[key] = node[key]; } }
      copy.parent = host;
      return copy;
    });
    var childrenOf = {};
    nodes.forEach(function (node) {
      var parent = node.parent || "";
      if (!childrenOf[parent]) { childrenOf[parent] = []; }
      childrenOf[parent].push(node);
    });
    Object.keys(childrenOf).forEach(function (key) {
      childrenOf[key].sort(function (a, b) { return (a.first_seq || 0) - (b.first_seq || 0); });
    });

    var roots = childrenOf[""] || [];
    var missing = missingTopologyRows();
    if (roots.length === 0 && missing.length === 0) {
      wrap.appendChild(el("div", { class: "empty" }, "\u6ca1\u6709\u6267\u884c\u6811\u3002"));
      return wrap;
    }

    var tree = el("div", { class: "tree" });
    var detail = el("div", { class: "detail", id: "node-detail" },
      el("span", { class: "muted" }, "\u70b9\u4e00\u4e2a\u8282\u70b9\u770b\u8be6\u60c5\u3002"));

    function addNode(node, depth, branch) {
      var children = childrenOf[node.id] || [];
      var row = el("div", {
        class: "tnode",
        style: "padding-left:" + (depth * 14) + "px",
        dataset: { node: node.id, parent: node.parent || "" },
        "aria-selected": "false"
      },
        el("span", { class: "branch" }, branch),
        el("span", { class: "tw" + (children.length ? "" : " leaf") }),
        el("span", null,
          // "team_turn dev-lead" says the same thing twice: the label already
          // names the Team. The kind chip stays where it adds information.
          node.kind === "team_turn" || node.kind === "call_turn"
            ? null : el("span", { class: "kind" }, node.kind),
          labelForNode(node),
          el("span", { class: "id" }, shortId(node.id))),
        el("span", { class: "time" }, nodeSpanDuration(node, record)),
        statusDot(node.status));
      tree.appendChild(row);

      row.addEventListener("click", function (event) {
        if (event.target.classList.contains("tw")) { return; }
        Array.prototype.forEach.call(tree.querySelectorAll(".tnode"), function (other) {
          other.setAttribute("aria-selected", other === row ? "true" : "false");
        });
        paintNodeDetail(detail, node, record);
      });

      var toggle = row.querySelector(".tw");
      if (children.length) {
        toggle.addEventListener("click", function (event) {
          event.stopPropagation();
          var collapsed = row.classList.toggle("collapsed");
          hideDescendants(tree, node.id, collapsed);
        });
      }

      children.forEach(function (child, index) {
        addNode(child, depth + 1, index === children.length - 1 ? "\u2514\u2500" : "\u251c\u2500");
      });
    }

    roots.forEach(function (root, index) {
      addNode(root, 0, index === roots.length - 1 ? "\u2514\u2500" : "\u251c\u2500");
    });

    wrap.appendChild(tree);

    if (missing.length) {
      var block = el("div", { class: "tree-missing" },
        el("div", { class: "muted" }, "\u914d\u7f6e\u4e2d\u5b58\u5728\u3001\u672c\u6b21\u4f1a\u8bdd\u672a\u53c2\u4e0e\uff1a"));
      var list = el("div", { class: "tree-missing-list" });
      missing.forEach(function (row) {
        list.appendChild(el("span", { class: "tree-missing-item", title: row.title || row.label }, row.label));
      });
      block.appendChild(list);
      wrap.appendChild(block);
    }

    wrap.appendChild(detail);
    return wrap;
  }

  function labelForNode(node) {
    if (node.kind === "flow_session") { return "\u4f1a\u8bdd"; }
    // A dispatched Team runs as its own flow turn. Calling both "回合" is what
    // made one question look like four; the second level is an execution turn.
    if (node.kind === "flow_turn") { return node.user_turn ? "回合" : "执行轮"; }
    if (node.kind === "team_turn") { return (node.team_id || "team"); }
    if (node.kind === "call_turn") {
      // The call names the step, the agent names who ran it. A command call has
      // no agent, so its type is the only thing there is to show; when the two
      // names coincide the type says more than the repetition would.
      var detail = node.agent_id && node.agent_id !== node.call_id
        ? node.agent_id : (node.call_type || "");
      return (node.call_id || "call") + (detail ? " \u00b7 " + detail : "");
    }
    if (node.kind === "agent_session") { return node.agent_id ? "agent " + node.agent_id : ""; }
    return "";
  }

  function hideDescendants(tree, id, hidden) {
    var queue = [id];
    while (queue.length) {
      var current = queue.shift();
      Array.prototype.forEach.call(tree.querySelectorAll(".tnode"), function (row) {
        if (row.dataset.parent !== current) { return; }
        row.style.display = hidden ? "none" : "";
        if (row.dataset.node) { queue.push(row.dataset.node); }
      });
    }
  }

  function paintNodeDetail(container, node, record) {
    clear(container);
    var events = (record.events || []).filter(function (event) {
      return event.seq >= node.first_seq && event.seq <= node.last_seq;
    });

    // What this node actually cost and produced. Clicking a Team used to give a
    // list of event types, which answers "what happened" but not "was it
    // expensive" — the two questions a reader opens this panel for.
    var models = {};
    var usage = { prompt: 0, completion: 0 };
    var toolCalls = 0;
    var toolFailures = 0;
    var records = [];
    events.forEach(function (event) {
      var payload = event.payload || {};
      if (event.type === "session.agent.model_response") {
        if (payload.model) { models[payload.model] = true; }
        var used = payload.usage || {};
        usage.prompt += used.prompt_tokens || 0;
        usage.completion += used.completion_tokens || 0;
      }
      if (event.type === "session.tool_call.started") { toolCalls++; }
      if (event.type === "session.tool_call.failed") { toolFailures++; }
      if (event.type === "session.record.published") {
        var record_ = payload.record || {};
        if (record_.name) { records.push(record_.name); }
      }
    });

    var summary = el("div", { class: "node-metrics" });
    function metric(key, value) {
      if (!value) { return; }
      summary.appendChild(el("div", null,
        el("span", { class: "k" }, key),
        el("span", { class: "v" }, String(value))));
    }
    metric("模型", Object.keys(models).join(", "));
    metric("Token 入 / 出", usage.prompt || usage.completion
      ? tokenCount(usage.prompt) + " / " + tokenCount(usage.completion) : "");
    metric("工具调用", toolCalls
      ? toolCalls + (toolFailures ? " · " + toolFailures + " 失败" : "") : "");
    metric("产出 record", records.join(", "));
    metric("事件", events.length + " 条");
    container.appendChild(summary);

    var list = el("dl");

    function add(key, value) {
      if (value === null || value === undefined || value === "" || value === 0) { return; }
      list.appendChild(el("dt", null, key));
      list.appendChild(el("dd", null, String(value)));
    }

    add("\u7c7b\u578b", node.kind);
    add("id", node.id);
    add("\u72b6\u6001", node.status);
    add("\u4e8b\u4ef6\u533a\u95f4", "seq " + node.first_seq + " \u2013 " + node.last_seq);
    add("\u8017\u65f6", nodeSpanDuration(node, record));
    add("Team", node.team_id);
    add("Call", node.call_id);
    add("Call \u7c7b\u578b", node.call_type);
    add("Agent", node.agent_id);
    add("attempt", node.attempt);
    container.appendChild(list);

    // The tree can be taller than the pane; reveal the panel the click filled.
    if (container.scrollIntoView) { container.scrollIntoView({ block: "nearest" }); }


    container.appendChild(el("div", { class: "faint" },
      "该节点事件（" + events.length + " 条）"));

    var table = el("table", { class: "raw" });
    var tbody = el("tbody");
    events.forEach(function (event) {
      tbody.appendChild(el("tr", null,
        el("td", { class: "seq" }, String(event.seq)),
        el("td", { class: "type" }, event.type),
        el("td", { class: "sum" }, eventSummary(event))));
    });
    table.appendChild(tbody);
    container.appendChild(table);
  }

  /* ---------- raw ---------- */
  function renderRaw(record) {
    var events = record.events || [];

    // 136 events is normal for one question: scanning them for the failed tool
    // call or the record publish is the actual work here, so the type filter and
    // a per-event copy sit above the table rather than behind a menu.
    var filter = el("input", {
      class: "raw-filter",
      type: "search",
      placeholder: "按 type 过滤，例如 tool_call / record / model_response"
    });
    var count = el("span", { class: "raw-count" });
    var bar = el("div", { class: "raw-bar" }, filter, count);

    var table = el("table", { class: "raw" },
      el("thead", null, el("tr", null,
        el("th", null, "seq"),
        el("th", null, "时间"),
        el("th", null, "type"),
        el("th", null, "摘要"))));
    var tbody = el("tbody");
    var rows = [];

    events.forEach(function (event) {
      var payload = event.payload || {};
      var copy = el("button", { type: "button", class: "copy-payload", title: "复制 payload JSON" }, "复制");
      copy.addEventListener("click", function () { copyText(JSON.stringify(payload, null, 2), copy); });
      var row = el("tr", { id: "ev-" + event.seq },
        el("td", { class: "seq" }, String(event.seq)),
        el("td", { class: "sum" }, clock(event.created_at)),
        el("td", { class: "type" }, event.type),
        el("td", { class: "sum" },
          eventSummary(event),
          copy,
          el("details", null,
            el("summary", null, "payload"),
            el("pre", null, JSON.stringify(payload, null, 2)))));
      rows.push({ row: row, type: event.type });
      tbody.appendChild(row);
    });
    table.appendChild(tbody);

    function applyFilter() {
      var query = String(filter.value || "").trim().toLowerCase();
      var shown = 0;
      rows.forEach(function (entry) {
        var hit = !query || entry.type.toLowerCase().indexOf(query) >= 0;
        entry.row.classList.toggle("hidden", !hit);
        if (hit) { shown++; }
      });
      count.textContent = shown + " / " + rows.length + " 条";
      return shown;
    }
    filter.addEventListener("input", applyFilter);
    applyFilter();

    var wrap = el("div", { class: "raw-view" }, bar, table);
    if (rows.length === 0) {
      wrap.appendChild(el("div", { class: "empty" }, "这个会话没有事件。"));
    }
    return wrap;
  }

  /* ---------- touch gestures and the software keyboard ---------- */
  function bindPreviewSwipe() {
    var panel = previewPanel();
    if (!panel) { return; }
    var startY = 0;
    var pulled = 0;
    var tracking = false;
    panel.addEventListener("touchstart", function (event) {
      if (!isNarrow() || event.touches.length !== 1) { return; }
      var scroller = event.target.closest ? event.target.closest(".p-list, .p-code") : null;
      // Pulling down inside a scrolled list means scrolling it, not closing.
      if (scroller && scroller.scrollTop > 0) { return; }
      tracking = true;
      startY = event.touches[0].clientY;
      pulled = 0;
    }, { passive: true });
    panel.addEventListener("touchmove", function (event) {
      if (!tracking) { return; }
      pulled = event.touches[0].clientY - startY;
      if (pulled > 0) { panel.style.transform = "translateY(" + Math.round(pulled * 0.5) + "px)"; }
    }, { passive: true });
    panel.addEventListener("touchend", function () {
      if (!tracking) { return; }
      tracking = false;
      panel.style.transform = "";
      var distance = pulled;
      pulled = 0;
      if (distance > 120) { closePreview(); }
    });
    panel.addEventListener("touchcancel", function () {
      tracking = false;
      pulled = 0;
      panel.style.transform = "";
    });
  }

  // The visual viewport is the only place the software keyboard shows up: 100vh
  // does not move for it on iOS, so a bottom-anchored field ends up behind it.
  function watchKeyboard() {
    var vv = window.visualViewport;
    if (!vv) { return; }
    function sync() {
      var covered = Math.max(0, window.innerHeight - vv.height - vv.offsetTop);
      document.documentElement.style.setProperty("--kb-h", Math.round(covered) + "px");
    }
    vv.addEventListener("resize", sync);
    vv.addEventListener("scroll", sync);
    sync();
  }

  function watchComposerFocus() {
    document.addEventListener("focusin", function (event) {
      var target = event.target;
      if (!isNarrow() || !target || !target.classList) { return; }
      if (!target.classList.contains("composer-input")) { return; }
      scrollRecordToBottom();
    });
  }

  applyTheme(themePreference());
  watchSystemTheme();
  applyScale(scalePreference());
  renderSidebarToggle();
  applyPreviewFont(previewFontSize());
  bindPreviewSwipe();
  watchKeyboard();
  watchComposerFocus();
  route();
})();
