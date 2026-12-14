/* The page's DOM builders, shared by every view module.
 *
 * Everything that reaches the DOM goes through el()/text(): the content
 * includes model output, and this page sits in front of an agent that can run
 * commands, so innerHTML is never used.
 */
export function text(value) {
  return document.createTextNode(value === null || value === undefined ? "" : String(value));
}

export function el(tag, attrs) {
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

export function appendChild(node, child) {
  if (child === null || child === undefined || child === false) { return; }
  if (Array.isArray(child)) {
    child.forEach(function (item) { appendChild(node, item); });
    return;
  }
  node.appendChild(typeof child === "string" || typeof child === "number" ? text(child) : child);
}

export function clear(node) {
  while (node.firstChild) { node.removeChild(node.firstChild); }
}

/* One icon set for the page. The <symbol> definitions live in index.html and
 * this is the only builder: every mark here is drawn from the same 16-unit
 * grid with the same 1.6 stroke, and inherits the button's colour, so weight
 * and baseline cannot drift the way they did when the marks were characters. */
var SVG_NS = "http://www.w3.org/2000/svg";
export function icon(name, small) {
  var node = document.createElementNS(SVG_NS, "svg");
  node.setAttribute("class", small ? "i i-sm" : "i");
  node.setAttribute("aria-hidden", "true");
  node.setAttribute("focusable", "false");
  var use = document.createElementNS(SVG_NS, "use");
  use.setAttribute("href", "#i-" + name);
  node.appendChild(use);
  return node;
}

export function link(href, label) {
  return el("a", { href: href, "data-link": "1" }, label);
}

export function tag(label, kind, title) {
  return el("span", { class: "tag" + (kind ? " " + kind : ""), title: title || "" }, label);
}
