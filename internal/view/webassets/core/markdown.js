/* The small markdown renderer: headings, lists, fenced code, quotes, tables,
 * rules, and inline code/bold/italic/strikethrough/links. Enough for what
 * models actually emit, small enough to read in review.
 *
 * It builds DOM nodes and never touches innerHTML. The input is model output,
 * and the model sits in front of an agent that can run commands — HTML in the
 * text is shown as text, not parsed.
 *
 * Opening a path or an image belongs to the preview panel and to the API, so
 * those arrive as dependencies: this module only decides what the reader
 * clicked.
 */
import { renderMermaid } from "./mermaid.js";

export function createMarkdown(deps) {
  var el = deps.el;
  var text = deps.text;
  var icon = deps.icon;
  var apiFetch = deps.apiFetch;
  var openPreview = deps.openPreview;
  var openPreviewBrowser = deps.openPreviewBrowser;
  var previewBaseName = deps.previewBaseName;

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
        var fenced = code.join("\n");
        var diagram = /^mermaid$/i.test(lang) ? renderMermaid(fenced) : null;
        root.appendChild(diagram ? mermaidBlock(fenced, diagram) : codeBlock(fenced, lang));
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

  /* A recognised mermaid diagram keeps the code-block chrome (language label
     and copy button), so the source is still one click away. */
  function mermaidBlock(source, diagram) {
    var copy = el("button", { type: "button", class: "code-copy" }, "\u590d\u5236");
    copy.addEventListener("click", function () { copyText(source, copy); });
    return el("div", { class: "code-block md-mermaid" },
      el("div", { class: "code-head" },
        el("span", { class: "code-lang" }, "mermaid"),
        copy),
      el("div", { class: "md-mermaid-body" }, diagram));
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

  return {
    renderMarkdown: renderMarkdown,
    copyText: copyText,
    messageCopyButton: messageCopyButton
  };
}
