/* The preview panel: file, image, code and binary viewers, the positions it
 * remembers, and the font controls that only affect it. */
import { clear, el, icon, link, text } from "../core/dom.js";
import { copyText, renderMarkdown } from "../core/render.js";
import { LANGUAGE_BY_EXT, highlightCode, languageForPath } from "../core/code.js";
import { apiFetch } from "../core/api.js";
import { humanSize } from "./composer.js";
import { syncTaskRail } from "./tasks.js";

/* ---------- preview panel: the shell's third column ---------- */
/* Opened by a target rather than by a route, so switching views leaves it
 * alone: only #app is repainted. This stage renders the chrome — header, drag
 * handle, empty state — and no viewer. Content arrives with the read protocol
 * (meta / slice / raw) in the next step. */
export var PREVIEW_WIDTH_KEY = "heron.preview.width";
// open is the reader's intent, not the panel's visibility: it survives a
// session switch so a panel closed in A does not come back in B.
export var previewState = { target: null, opener: null, open: null,
  cleanup: null, codeText: "", fileSeq: null };
export var previewPagehideBound = false;

export function previewPanel() { return document.getElementById("preview"); }

export function previewWidth() {
  try {
    var saved = parseInt(window.localStorage.getItem(PREVIEW_WIDTH_KEY) || "", 10);
    if (saved > 0) { return saved; }
  } catch (error) { /* storage disabled */ }
  return 392;
}

export function setPreviewWidth(px) {
  var clamped = Math.max(320, Math.min(px, Math.round(window.innerWidth * 0.7)));
  document.documentElement.style.setProperty("--preview-w", clamped + "px");
  try { window.localStorage.setItem(PREVIEW_WIDTH_KEY, String(clamped)); } catch (error) { /* ignore */ }
}

export function previewBaseName(path) {
  var parts = String(path || "").split("/").filter(Boolean);
  return parts.length ? parts[parts.length - 1] : String(path || "");
}

export function previewAction(name, label, onClick, extra) {
  var button = el("button", { type: "button", class: "iconbtn" + (extra ? " " + extra : ""),
    title: label, "aria-label": label }, icon(name, true));
  if (onClick) { button.addEventListener("click", onClick); } else { button.disabled = true; }
  return button;
}

/* Re-read what the panel is showing: the file's first window, or the
 * directory list. The label says 重新读取 rather than 刷新 because nothing is
 * cached — it repeats the request. */
export function previewReload() {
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
export function previewDownload(path) {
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

export function previewHead(target) {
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
  var stepButtons = path && target.kind !== "folder" ? [
    previewAction("back", "\u4e0a\u4e00\u4efd\uff08\u2190\uff09", function () { previewStep(-1); }, "p-step-prev"),
    previewAction("back", "\u4e0b\u4e00\u4efd\uff08\u2192\uff09", function () { previewStep(1); }, "p-step-next"),
  ] : null;
  return el("div", { class: "p-head" },
    icon(target.kind === "folder" ? "folder" : (target.kind === "image" ? "image" : "file")),
    el("div", { class: "p-titles" },
      el("span", { class: "fname", title: path || "\u672a\u6253\u5f00\u6587\u4ef6" },
        target.name || (path ? previewBaseName(path) : "\u672a\u6253\u5f00\u6587\u4ef6")),
      path ? el("span", { class: "fpath", title: path }, path) : null),
    el("div", { class: "p-actions" },
      stepButtons,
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

function refreshPreviewHead(target) {
  var panel = previewPanel();
  var head = panel ? panel.querySelector(".p-head") : null;
  if (!head) { return; }
  head.replaceWith(previewHead(target));
}

/* The body is one window of the file, not the file: the answer carries its own
 * position, so "more" is the next request rather than a bigger one. */
export function previewBody(target) {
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
export var PREVIEW_PLACE_PREFIX = "heron.preview.place:";

/* The id comes from the address bar, not from the module's active session:
 * route() restores the panel before it renders the record, so the active
 * session still names the conversation the reader just left. */
export function previewSessionFromPath() {
  var match = location.pathname.match(/^\/s\/(.+)$/);
  return match ? decodeURIComponent(match[1]) : "";
}

export function previewPlaceKey() {
  var sid = previewSessionFromPath();
  return sid ? PREVIEW_PLACE_PREFIX + sid : "";
}

export function previewPlace() {
  var key = previewPlaceKey();
  if (!key) { return null; }
  try {
    return JSON.parse(window.localStorage.getItem(key) || "null");
  } catch (error) {
    return null;
  }
}

export var PREVIEW_CLOSED_PREFIX = "heron.preview.closed:";

export function previewClosedKey() {
  var sid = previewSessionFromPath();
  return sid ? PREVIEW_CLOSED_PREFIX + sid : "";
}

/* "What the panel showed" and "is it open" are two different facts. The place
 * outlives a close — the 文件 button goes back to it — while the open state must
 * not: a refresh resets the module and would otherwise read the remembered file
 * as a reason to show it again. */
export function previewWasClosed() {
  var key = previewClosedKey();
  if (!key) { return false; }
  try {
    return window.localStorage.getItem(key) === "1";
  } catch (error) {
    return false;
  }
}

export function rememberPreviewClosed(closed) {
  var key = previewClosedKey();
  if (!key) { return; }
  try {
    window.localStorage.setItem(key, closed ? "1" : "0");
  } catch (error) { /* storage disabled */ }
}

export function rememberPreviewPlace(place) {
  var key = previewPlaceKey();
  if (!key) { return; }
  try {
    window.localStorage.setItem(key, JSON.stringify(place));
  } catch (error) { /* storage disabled */ }
}

export function previewDirName(dir) {
  var value = String(dir || "");
  // The workspace root is spelled "." in every request; as a title it reads
  // like a placeholder, so the root's own name stands in for it.
  if (value === "." || value === "" || value === "/") {
    return (previewState.root && previewState.root.name) || "/";
  }
  var parts = value.split("/").filter(Boolean);
  return parts.length ? parts[parts.length - 1] : "/";
}

export function previewJoin(dir, name) {
  if (/^\//.test(dir)) { return dir.replace(/\/+$/, "") + "/" + name; }
  if (dir === "." || dir === "") { return name; }
  return dir.replace(/\/+$/, "") + "/" + name;
}

export function previewParent(dir) {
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
export function restorePreviewPanel(wantedPreview, wantedDir) {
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

export function openPreviewBrowser(initialDir, options) {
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
  syncTaskRail();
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

export function loadPreviewDir(dir, options) {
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

export function renderDirRows(list, data) {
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
  // The list order is what "next" means when a reader steps through a folder:
  // every file in it, whatever its viewer.
  previewState.fileSeq = {
    dir: dirForJoin,
    files: entries.filter(function (entry) { return !entry.dir; })
      .map(function (entry) {
        return { path: previewJoin(dirForJoin, entry.name), kind: entry.kind || "text" };
      })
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
      openPreview({ kind: entry.kind || "text", path: child, name: entry.name });
    });
    list.appendChild(row);
  });
}

/* ---------- position memory ---------- */
export var PREVIEW_POS_PREFIX = "heron.preview.pos:";
export var PREVIEW_POS_LIMIT = 30;

export function previewPositions() {
  var key = previewSessionFromPath();
  if (!key) { return {}; }
  try {
    return JSON.parse(window.localStorage.getItem(PREVIEW_POS_PREFIX + key) || "{}") || {};
  } catch (error) {
    return {};
  }
}

export function previewPosition(path) {
  return previewPositions()[path] || null;
}

export function savePreviewPosition(path, value) {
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
export function previewListPlace(dir) {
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
export function trackListScroll(list, dir) {
  list.dataset.dir = dir;
  var saved = previewPosition(previewListPlace(dir));
  return saved && typeof saved.scroll === "number" ? saved.scroll : 0;
}

export function saveCurrentListScroll() {
  var panel = previewPanel();
  var list = panel ? panel.querySelector(".p-list") : null;
  if (list && list.dataset.dir) {
    savePreviewPosition(previewListPlace(list.dataset.dir), { scroll: list.scrollTop });
  }
}

export function previewDirOf(path) {
  var value = String(path || "");
  var cut = value.lastIndexOf("/");
  if (cut <= 0) { return "."; }
  return value.slice(0, cut);
}

/* ---------- text size ---------- */
/* One number for the whole panel, remembered across sessions: how large code
 * should be depends on the reader's screen, not on which file is open. */
export var PREVIEW_FONT_KEY = "heron.preview.font";
export var PREVIEW_FONT_DEFAULT = window.matchMedia && window.matchMedia("(pointer: coarse)").matches ? 14 : 13;
export var PREVIEW_FONT_MIN = 11;
export var PREVIEW_FONT_MAX = 19;

export function previewFontSize() {
  try {
    var saved = parseInt(window.localStorage.getItem(PREVIEW_FONT_KEY) || "", 10);
    if (saved >= PREVIEW_FONT_MIN && saved <= PREVIEW_FONT_MAX) { return saved; }
  } catch (error) { /* storage disabled */ }
  return PREVIEW_FONT_DEFAULT;
}

export function applyPreviewFont(size) {
  var clamped = Math.max(PREVIEW_FONT_MIN, Math.min(PREVIEW_FONT_MAX, size));
  document.documentElement.style.setProperty("--preview-code-size", clamped + "px");
  try {
    window.localStorage.setItem(PREVIEW_FONT_KEY, String(clamped));
  } catch (error) { /* storage disabled */ }
  var label = document.querySelector(".p-fontsize");
  if (label) { label.textContent = String(clamped); }
}

export function previewFontControls() {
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
export function previewFormatDefault(path) {
  return /\.json$/i.test(String(path || ""));
}

export function previewFormatEnabled(path) {
  var place = previewPosition(path);
  if (place && typeof place.format === "boolean") { return place.format; }
  return previewFormatDefault(path);
}

export function previewFormatToggle(target, active, reason) {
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

/* ---------- reading mode ---------- */
/* Markdown, HTML and SVG have a reading layout besides their source: markdown
 * rendered, HTML in a sandboxed frame, SVG as a picture. The reading layout is
 * the default because the file exists to be read; the choice is remembered per
 * file the same way the display format is. */
export var PREVIEW_READ_EXT = /\.(md|markdown|html|htm|svg)$/i;

export function previewReadDefault(path) {
  return PREVIEW_READ_EXT.test(String(path || ""));
}

export function previewReadEnabled(path) {
  var place = previewPosition(path);
  if (place && typeof place.read === "boolean") { return place.read; }
  return previewReadDefault(path);
}

export function previewReadToggle(target, active, reason) {
  var button = el("button", { type: "button", class: "p-more" },
    active ? "\u6e90\u7801" : "\u9605\u8bfb");
  button.title = active ? "\u6309\u6587\u4ef6\u6e90\u7801\u663e\u793a" : "\u6309\u53ef\u9605\u8bfb\u7248\u5f0f\u663e\u793a\uff08\u4e0d\u4fee\u6539\u6587\u4ef6\uff09";
  if (reason) {
    // A refused layout stays refused on the same file, so the control says
    // why instead of inviting a click that changes nothing.
    button.title = reason;
    button.disabled = true;
  }
  button.addEventListener("click", function () {
    savePreviewPosition(target.path, { read: !active });
    openPreview(previewState.target, { focus: false });
  });
  return button;
}

export var PREVIEW_READ_KIND = {
  md: "markdown", markdown: "markdown", html: "html", htm: "html", svg: "svg"
};

export function previewReadKind(path) {
  var match = String(path || "").toLowerCase().match(/\.([a-z0-9]+)$/);
  return (match && PREVIEW_READ_KIND[match[1]]) || "";
}

/* ---------- highlighting ---------- */
export var PREVIEW_LANG = LANGUAGE_BY_EXT;

export function previewLanguage(path) {
  return languageForPath(path);
}

/* Highlighted once per window and never split per line: a block comment or a
 * template string produces spans that cross lines, and a per-line split would
 * leave them open and paint the rest of the file in one colour. The gutter is
 * a separate column for exactly this reason. */
export function previewHighlight(text, path) {
  var language = previewLanguage(path);
  if (!window.hljs || !language || !text) { return ""; }
  return highlightCode(text, language);
}

/* ---------- viewers ---------- */
export function previewCodeLineHeight(scroll) {
  var pre = scroll.querySelector(".p-pre");
  if (!pre) { return 20; }
  var value = parseFloat(window.getComputedStyle(pre).lineHeight);
  return value > 0 ? value : 20;
}

export function mountCodeView(host, target, data) {
  previewState.codeText = data.content || "";
  renderCodeWindow(host, target, data, "initial");
  var scroll = host.querySelector(".p-code");
  if (scroll) { trackCodeScroll(scroll, target, data); }
  return null;
}

export function renderCodeWindow(host, target, data, mode) {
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

export function buildCodeFooter(host, target, data) {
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
  } else if (data.read_available) {
    foot.appendChild(previewReadToggle(target, false, data.read_error));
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

export function appendCodeWindow(host, target, data) {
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
      truncated: next.truncated,
      read_available: next.read_available,
      read_error: next.read_error
    }, "append");
    var after = host.querySelector(".p-code");
    if (after) { after.scrollTop = keep; }
  }).catch(function (error) {
    host.appendChild(el("div", { class: "p-error" },
      "\u65e0\u6cd5\u8bfb\u53d6\uff1a" + (error.message || error)));
  });
}

export function restoreCodeScroll(scroll, target, data) {
  var place = previewPosition(target.path);
  if (!place || !place.line) { return false; }
  // A file that changed size has different line numbers; the remembered one
  // would point at the wrong place, so it is dropped rather than trusted.
  if (place.size && data.total_bytes && place.size !== data.total_bytes) { return false; }
  if (place.line <= data.line_start || place.line > data.line_end) { return false; }
  scroll.scrollTop = (place.line - data.line_start) * previewCodeLineHeight(scroll);
  return true;
}

export function trackCodeScroll(scroll, target, data) {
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

/* ---------- reading viewers ---------- */
/* A reading layout consumes the whole document and returns the cleanup for
 * whatever it borrowed (a blob URL); the source window stays the viewer for
 * every file without one. */
export function mountReadView(host, target, data) {
  clear(host);
  var kind = previewReadKind(target.path);
  var cleanup = null;
  if (kind === "markdown") { cleanup = mountMarkdownDocument(host, data); }
  else if (kind === "html") { cleanup = mountHtmlDocument(host, data); }
  else { cleanup = mountSvgDocument(host, target, data); }
  host.appendChild(buildReadFooter(target, data, kind));
  return cleanup;
}

export function mountMarkdownDocument(host, data) {
  host.appendChild(el("div", { class: "p-read p-md" },
    renderMarkdown(String(data.content || ""))));
  return null;
}

/* HTML renders in a sandboxed frame built from the file's own text. The sandbox
 * attribute must never gain allow-scripts or allow-same-origin: a workspace
 * file would then run as this page. Relative resources do not resolve because
 * the document has no base URL to resolve them against. */
export function mountHtmlDocument(host, data) {
  var url = URL.createObjectURL(new Blob([String(data.content || "")], { type: "text/html;charset=utf-8" }));
  var frame = el("iframe", { class: "p-frame", sandbox: "", referrerpolicy: "no-referrer" });
  frame.src = url;
  host.appendChild(el("div", { class: "p-read p-html" }, frame));
  return function cleanup() { URL.revokeObjectURL(url); };
}

/* An SVG as an image: the browser draws it without running scripts, and it
 * fits the panel the same way a screenshot does. */
export function mountSvgDocument(host, target, data) {
  var url = URL.createObjectURL(new Blob([String(data.content || "")], { type: "image/svg+xml;charset=utf-8" }));
  var stage = el("div", { class: "p-stage" });
  var image = el("img", { src: url, alt: previewBaseName(target.path), class: "p-img" });
  image.addEventListener("click", function () { stage.classList.toggle("actual"); });
  stage.appendChild(image);
  host.appendChild(stage);
  return function cleanup() { URL.revokeObjectURL(url); };
}

export function buildReadFooter(target, data, kind) {
  var foot = el("div", { class: "p-foot" });
  var badge = el("span", { class: "p-badge" },
    kind === "html" ? "\u5df2\u6e32\u67d3 \u00b7 \u811a\u672c\u5df2\u7981\u7528" : "\u5df2\u6e32\u67d3");
  if (kind === "html") {
    badge.title = "\u811a\u672c\u5df2\u7981\u7528\uff1b\u76f8\u5bf9\u8def\u5f84\u7684\u8d44\u6e90\u4e0d\u4f1a\u52a0\u8f7d";
  }
  foot.appendChild(badge);
  foot.appendChild(el("span", { class: "size" }, humanSize(data.total_bytes)));
  foot.appendChild(previewReadToggle(target, true));
  return foot;
}

export function mountBinaryView(host, target) {
  clear(host);
  host.appendChild(el("div", { class: "p-empty" },
    icon("file"),
    el("div", { class: "h" }, "\u8fd9\u662f\u4e8c\u8fdb\u5236\u6587\u4ef6"),
    el("div", { class: "d" }, "\u9762\u677f\u53ea\u6e32\u67d3\u6587\u672c\uff1b\u7528\u5934\u90e8\u7684\u4e0b\u8f7d\u6309\u94ae\u53d6\u539f\u6587\u4ef6\u3002"),
    el("code", null, target.path)));
  return null;
}

/* The files of one directory, in the order the list shows them. "Next" means
 * the next file in the folder, whatever viewer it needs: notes, screenshots
 * and markdown are one set to leaf through, so a step across kinds swaps the
 * viewer instead of stopping at the images. */
export function ensureFileSequence(target) {
  var dir = previewDirOf(target.path);
  if (previewState.fileSeq && samePath(previewState.fileSeq.dir, dir)) {
    return Promise.resolve(previewState.fileSeq);
  }
  return apiFetch("/api/preview/list?path=" + encodeURIComponent(dir)).then(function (response) {
    return response.ok ? response.json() : { entries: [] };
  }).then(function (data) {
    var base = data.path || dir;
    var files = (data.entries || []).filter(function (entry) { return !entry.dir; })
      .map(function (entry) {
        return { path: previewJoin(base, entry.name), kind: entry.kind || "text" };
      });
    if (!files.some(function (file) { return samePath(file.path, target.path); })) {
      files.push({ path: target.path, kind: target.kind || "text" });
    }
    previewState.fileSeq = { dir: base, files: files };
    return previewState.fileSeq;
  }).catch(function () {
    previewState.fileSeq = {
      dir: dir,
      files: [{ path: target.path, kind: target.kind || "text" }]
    };
    return previewState.fileSeq;
  });
}

/* previewStep opens the file one place before or after the one on screen. The
 * sequence wraps like the image album it grew out of: a folder is a set to leaf
 * through, not a list with two dead ends. */
export function previewStep(delta) {
  var target = previewState.target;
  if (!target || !target.path || target.kind === "folder") { return; }
  ensureFileSequence(target).then(function (seq) {
    var files = seq.files || [];
    if (files.length < 2) { return; }
    var index = -1;
    files.forEach(function (file, at) { if (samePath(file.path, target.path)) { index = at; } });
    if (index < 0) { return; }
    var next = files[(index + delta + files.length) % files.length];
    if (samePath(next.path, target.path)) { return; }
    openPreview({ kind: next.kind, path: next.path, name: previewBaseName(next.path) });
  });
}

/* Left/right step through the folder while the panel shows a file. The guard
 * keeps typing in the composer from moving the panel. */
function onPreviewStepKey(event) {
  if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") { return; }
  var panel = previewPanel();
  if (!panel || panel.hidden) { return; }
  var target = previewState.target;
  if (!target || !target.path || target.kind === "folder") { return; }
  var active = document.activeElement;
  if (active && (active.tagName === "INPUT" || active.tagName === "TEXTAREA" || active.isContentEditable)) {
    return;
  }
  event.preventDefault();
  previewStep(event.key === "ArrowLeft" ? -1 : 1);
}
document.addEventListener("keydown", onPreviewStepKey);

// A path arrives spelled more than one way: a list names "shots/a.png" while
// a reply links "./shots/a.png", and both reach the same file.
function samePath(a, b) {
  function normalize(value) {
    return String(value || "").replace(/^\.\//, "").replace(/\/+/g, "/");
  }
  return normalize(a) === normalize(b);
}

/* The picture alone, over everything, closed by click or Esc.
 *
 * Its neighbours in the same directory sit one step away: the panel's steps
 * already say a folder of screenshots is a set to leaf through, and lifting a
 * picture out of the panel is not a reason to lose that. Stepping here moves
 * the panel to the same picture, so the address and the panel never disagree
 * with the one being shown. One viewer at a time: a second open replaces the
 * first rather than stacking overlays. */
var activePhotoViewer = null;

export function closePhotoViewer() {
  if (typeof activePhotoViewer === "function") {
    var close = activePhotoViewer;
    activePhotoViewer = null;
    close();
  }
}

export function openPhotoViewer(view) {
  closePhotoViewer();
  var paths = view.paths && view.paths.length ? view.paths : [view.path];
  var index = typeof view.index === "number" && view.index >= 0 && view.index < paths.length
    ? view.index : 0;

  var picture = el("img", { alt: "" });
  var meta = el("div", { class: "photo-meta" });
  var counter = el("span", { class: "photo-count" });
  var prev = el("button", { type: "button", class: "photo-step prev",
    title: "\u4e0a\u4e00\u5f20\uff08\u2190\uff09", "aria-label": "\u4e0a\u4e00\u5f20" }, icon("back", true));
  var next = el("button", { type: "button", class: "photo-step next",
    title: "\u4e0b\u4e00\u5f20\uff08\u2192\uff09", "aria-label": "\u4e0b\u4e00\u5f20" }, icon("back", true));
  var sequence = paths.length > 1;
  if (!sequence) {
    prev.hidden = true;
    next.hidden = true;
  }
  var viewer = el("div", { class: "photo-viewer", role: "dialog", "aria-modal": "true",
    title: "\u5173\u95ed\uff08Esc\uff09" },
    el("div", { class: "photo-stage" }, prev, picture, next),
    el("div", { class: "photo-caption" }, meta, counter));
  var closed = false;
  var shown = 0;
  // The overlay owns the blobs it shows: stepping moves the panel too, and the
  // panel's viewer revokes its own URLs on the way out.
  var cache = {};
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

  function show() {
    var path = paths[index];
    var name = previewBaseName(path);
    var ticket = ++shown;
    meta.textContent = name;
    counter.textContent = sequence ? (index + 1) + " / " + paths.length : "";
    picture.alt = name;
    loadImage(path).then(function (url) {
      if (closed || ticket !== shown) { return; }
      // The size is read off the decoded picture: a file's header is not what
      // the browser draws when it sniffs something else.
      picture.onload = function () {
        if (picture.naturalWidth && picture.naturalHeight) {
          meta.textContent = name + "  " + picture.naturalWidth + " \u00d7 " + picture.naturalHeight;
        }
      };
      picture.src = url;
    }).catch(function (error) {
      if (closed || ticket !== shown) { return; }
      picture.removeAttribute("src");
      meta.textContent = name + "\uff1a" + (error.message || error);
    });
  }

  function step(delta) {
    if (paths.length < 2) { return; }
    index = (index + delta + paths.length) % paths.length;
    show();
    if (view.onIndex) { view.onIndex(index); }
  }

  function close() {
    if (closed) { return; }
    closed = true;
    viewer.remove();
    document.removeEventListener("keydown", onKey, true);
    if (activePhotoViewer === close) { activePhotoViewer = null; }
    Object.keys(cache).forEach(function (path) {
      cache[path].then(function (url) { URL.revokeObjectURL(url); }, function () { /* never loaded */ });
    });
  }
  /* Capture, so Esc closes the picture and the arrows step the album, rather
   * than the panel behind it acting on the same key. */
  function onKey(event) {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      close();
    } else if (event.key === "ArrowLeft") {
      event.preventDefault();
      event.stopPropagation();
      step(-1);
    } else if (event.key === "ArrowRight") {
      event.preventDefault();
      event.stopPropagation();
      step(1);
    }
  }
  prev.addEventListener("click", function (event) { event.stopPropagation(); step(-1); });
  next.addEventListener("click", function (event) { event.stopPropagation(); step(1); });
  viewer.addEventListener("click", close);
  document.addEventListener("keydown", onKey, true);
  document.body.appendChild(viewer);
  activePhotoViewer = close;
  show();
}

/* One image at a time. Stepping belongs to the panel (previewStep) and walks
 * every file in the folder, so the neighbours are not necessarily pictures;
 * double-click still opens the album of the folder's pictures. */
export function mountImageView(host, target) {
  clear(host);
  var files = (previewState.fileSeq && previewState.fileSeq.files) || [];
  var all = files.length ? files.map(function (file) { return file.path; }) : [target.path];
  var images = files.filter(function (file) { return file.kind === "image"; })
    .map(function (file) { return file.path; });
  if (!images.some(function (path) { return samePath(path, target.path); })) { images.push(target.path); }
  var at = 0;
  all.forEach(function (path, index) {
    if (samePath(path, target.path)) { at = index; }
  });
  var imageAt = 0;
  images.forEach(function (path, index) {
    if (samePath(path, target.path)) { imageAt = index; }
  });
  var cache = {};

  var bar = el("div", { class: "p-imgbar" });
  var back = el("button", { type: "button", class: "p-imgstep", title: "\u4e0a\u4e00\u4efd\uff08\u2190\uff09" },
    icon("back", true));
  var counter = el("span", { class: "p-imgcount" }, (at + 1) + " / " + all.length);
  var size = el("span", { class: "p-imgsize" });
  var forward = el("button", { type: "button", class: "p-imgstep next", title: "\u4e0b\u4e00\u4efd\uff08\u2192\uff09" },
    icon("back", true));
  var stage = el("div", { class: "p-stage" });
  bar.appendChild(back);
  bar.appendChild(counter);
  bar.appendChild(size);
  bar.appendChild(forward);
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

  function show() {
    clear(stage);
    stage.appendChild(el("div", { class: "p-loading" }, "\u8bfb\u53d6\u4e2d\u2026"));
    loadImage(target.path).then(function (url) {
      clear(stage);
      var image = el("img", { src: url, alt: previewBaseName(target.path), class: "p-img" });
      // A 64px icon in an 800px panel looks like a broken image until its size
      // is stated; the label and the frame say "this is the whole picture".
      image.addEventListener("load", function () {
        size.textContent = image.naturalWidth + " \u00d7 " + image.naturalHeight;
      });
      image.addEventListener("click", function () { stage.classList.toggle("actual"); });
      // Double-click lifts the picture out of the panel; a single click stays
      // inside it as the 1:1 toggle.
      image.addEventListener("dblclick", function (event) {
        event.preventDefault();
        openPhotoViewer({
          paths: images,
          index: imageAt,
          onIndex: function (next) {
            var path = images[next];
            openPreview({ kind: "image", path: path, name: previewBaseName(path) });
          }
        });
      });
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

  back.addEventListener("click", function () { previewStep(-1); });
  forward.addEventListener("click", function () { previewStep(1); });
  show();

  return function cleanup() {
    // Stepping inside the full-screen album moves the panel to the same
    // picture; that navigation must not close the overlay it came from. Any
    // other exit from an image view closes it.
    var next = previewState.target;
    if (!next || next.kind !== "image") { closePhotoViewer(); }
    // The viewer borrows these blob URLs: leaving them revoked under an open
    // overlay would turn the picture into a broken icon.
    Object.keys(cache).forEach(function (path) {
      cache[path].then(function (url) { URL.revokeObjectURL(url); }, function () { /* never loaded */ });
    });
  };
}

export var PREVIEW_VIEWERS = {
  text: mountCodeView,
  binary: mountBinaryView,
  image: mountImageView
};

export function loadPreviewInto(host, target, lineStart) {
  var query = "/api/preview?path=" + encodeURIComponent(target.path) +
    (previewReadEnabled(target.path) ? "&mode=read" :
      (lineStart > 1 ? "&line_start=" + lineStart : "") +
      (previewFormatEnabled(target.path) ? "&format=1" : ""));
  apiFetch(query).then(function (response) {
    if (!response.ok) {
      return response.text().then(function (text) {
        throw new Error((text || "").trim() || ("HTTP " + response.status));
      });
    }
    return response.json();
  }).then(function (data) {
    return ensureFileSequence(target).then(function (seq) {
      // The listing knows how the folder spells this file. Adopting that
      // spelling keeps the address and the header in the same form a step
      // through the folder will use.
      var canonical = target.path;
      var previousKind = target.kind;
      (seq.files || []).forEach(function (file) {
        if (samePath(file.path, target.path)) { canonical = file.path; }
      });
      var changed = canonical !== target.path || (data.kind && data.kind !== previousKind);
      target.path = canonical;
      if (data.kind) { target.kind = data.kind; }
      if (changed) {
        previewState.target = target;
        syncPreviewURL(canonical, "");
        rememberPreviewPlace({
          root: previewState.root ? previewState.root.path : ".",
          dir: previewState.dir,
          file: canonical
        });
        refreshPreviewHead(target);
      }
      mountPreview(data.kind, host, target, data);
    });
  }).catch(function (error) {
    clear(host);
    host.appendChild(el("div", { class: "p-error" },
      "\u65e0\u6cd5\u8bfb\u53d6\uff1a" + (error.message || error)));
  });
}

export function mountPreview(kind, host, target, data) {
  var viewer = data && data.reading ? mountReadView : (PREVIEW_VIEWERS[kind] || PREVIEW_VIEWERS.text);
  // The previous viewer may hold a blob URL, a key listener or a timer; the
  // contract is that it hands back a cleanup and the panel calls it.
  if (typeof previewState.cleanup === "function") {
    previewState.cleanup();
    previewState.cleanup = null;
  }
  previewState.cleanup = viewer(host, target, data) || null;
}

export function previewHandle() {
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

export function openPreview(target, options) {
  var panel = previewPanel();
  if (!panel || !target || !target.path) { return; }
  previewState.target = target;
  previewState.opener = document.activeElement;
  previewState.open = true;
  rememberPreviewClosed(false);
  /* The directory is part of what the body draws (the crumb back to it), so it
   * has to name the file being opened before the body is built — reading the
   * previous directory left the crumb naming the folder the panel had been
   * browsing instead of the one the file lives in. */
  previewState.dir = previewDirOf(target.path);
  clear(panel);
  panel.appendChild(previewHandle());
  panel.appendChild(previewHead(target));
  panel.appendChild(previewBody(target));
  panel.hidden = false;
  setPreviewWidth(previewWidth());
  syncTaskRail();
  syncPreviewURL(target.path, "");
  /* A file remembers the directory it came from as well: reopening should land
   * on the file itself, and that directory is the fallback when the file is
   * gone by the next open. */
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

export function closePreview(silent) {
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
  syncTaskRail();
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
  previewState.fileSeq = null;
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
export function previewURLParam() {
  return new URLSearchParams(location.search).get("preview") || "";
}

/* Two parameters, not one: a file and a directory are different places to
 * come back to. With a single parameter, browsing away from a file left its
 * path in the address, so a refresh reopened the file the reader had already
 * left instead of the directory they were looking at. */
export function syncPreviewURL(path, dir) {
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
