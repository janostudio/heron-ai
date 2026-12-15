/* Language detection and highlighting shared by fenced code blocks, tool
 * arguments and tool outputs.
 *
 * highlight.js is loaded by index.html. Its highlight() escapes every code
 * character before wrapping tokens in spans, so assigning its value is the one
 * innerHTML on the page that carries model data — the same call the preview
 * panel already makes in features/preview.js.
 */

export var LANGUAGE_BY_EXT = {
  go: "go", js: "javascript", mjs: "javascript", cjs: "javascript", jsx: "javascript",
  ts: "typescript", tsx: "typescript", json: "json", yaml: "yaml", yml: "yaml",
  toml: "ini", ini: "ini", md: "markdown", markdown: "markdown",
  sh: "bash", bash: "bash", zsh: "bash", css: "css", scss: "scss",
  html: "xml", htm: "xml", xml: "xml", svg: "xml", vue: "xml",
  py: "python", rb: "ruby", rs: "rust", java: "java", kt: "kotlin",
  swift: "swift", php: "php", sql: "sql", c: "c", h: "c",
  cc: "cpp", cpp: "cpp", hpp: "cpp"
};

export var LANGUAGE_ALIASES = {
  js: "javascript", jsx: "javascript", mjs: "javascript", cjs: "javascript",
  ts: "typescript", tsx: "typescript", sh: "bash", zsh: "bash", shell: "bash",
  yml: "yaml", jsonc: "json", md: "markdown", htm: "xml", html: "xml",
  svg: "xml", vue: "xml", toml: "ini", py: "python", rb: "ruby", rs: "rust",
  kt: "kotlin", cc: "cpp", hpp: "cpp"
};

export function languageForPath(path) {
  var name = String(path || "").toLowerCase();
  var cut = name.lastIndexOf(".");
  if (cut < 0) { return ""; }
  return LANGUAGE_BY_EXT[name.slice(cut + 1)] || "";
}

export function hasLanguage(name) {
  if (!name || !window.hljs) { return false; }
  if (typeof window.hljs.getLanguage === "function") { return Boolean(window.hljs.getLanguage(name)); }
  return true;
}

/* fenceLanguage maps a fence's info string to a registered highlighter. An
 * unknown tag returns "" so the block falls back to plain text while the
 * reader still sees what the model wrote. */
export function fenceLanguage(info) {
  var token = String(info || "").trim().split(/\s+/)[0].toLowerCase();
  if (!token) { return ""; }
  var name = LANGUAGE_ALIASES[token] || token;
  return hasLanguage(name) ? name : "";
}

export function highlightCode(text, language) {
  if (!text || !language || !window.hljs) { return ""; }
  try {
    if (!hasLanguage(language)) { return ""; }
    return window.hljs.highlight(text, { language: language, ignoreIllegals: true }).value;
  } catch (error) {
    return "";
  }
}

export function paintHighlight(node, text, language) {
  if (!node) { return; }
  while (node.firstChild) { node.removeChild(node.firstChild); }
  var html = highlightCode(text, language);
  if (html) { node.innerHTML = html; } else { node.textContent = text; }
}

/* parseJsonText returns the 2-space form when the whole text is one JSON
 * value, so a compact payload still reads line by line; anything else —
 * logs, mixed output, invalid JSON — returns null and stays untouched. */
export function parseJsonText(text) {
  var source = String(text === null || text === undefined ? "" : text);
  var trimmed = source.trim();
  if (!trimmed || (trimmed.charAt(0) !== "{" && trimmed.charAt(0) !== "[")) { return null; }
  try {
    return { pretty: JSON.stringify(JSON.parse(trimmed), null, 2) };
  } catch (error) {
    return null;
  }
}
