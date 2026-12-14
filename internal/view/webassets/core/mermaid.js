/* Minimal Mermaid flowchart renderer.
 *
 * A fenced block tagged `mermaid` is drawn as an SVG diagram instead of being
 * shown as source. Only the flowchart/graph subset is understood: the
 * direction line, node shapes, edges with optional labels, and chained edges.
 * Anything else returns null so the caller keeps the ordinary code block — an
 * unsupported diagram still shows its source rather than an empty frame.
 *
 * Like the markdown renderer it serves, this builds DOM nodes and never
 * touches innerHTML: the diagram source is model output.
 */
var SVG_NS = "http://www.w3.org/2000/svg";

var FONT_SIZE = 13;
var LINE_HEIGHT = 18;
var PAD_X = 14;
var PAD_Y = 9;
var NODE_GAP = 24;
var LAYER_GAP = 44;
var MARGIN = 10;
// A model can paste a very large graph. Laying out and painting hundreds of
// nodes would stall the message view, so a diagram past these limits falls
// back to the source block.
var MAX_NODES = 120;
var MAX_EDGES = 240;

var DIRECTIONS = { TD: true, TB: true, BT: true, LR: true, RL: true };

var SHAPE_PATTERNS = [
  { shape: "subroutine", re: /^\[\[(.*?)\]\]/ },
  { shape: "cylinder", re: /^\[\((.*?)\)\]/ },
  { shape: "circle", re: /^\(\((.*?)\)\)/ },
  { shape: "stadium", re: /^\(\[(.*?)\]\)/ },
  { shape: "hexagon", re: /^\{\{(.*?)\}\}/ },
  { shape: "round", re: /^\((.*?)\)/ },
  { shape: "rect", re: /^\[(.*?)\]/ },
  { shape: "diamond", re: /^\{(.*?)\}/ }
];

/* Edge forms, tried in this order: the arrow-with-pipe form first, then the
 * inline `-- label -->` form, then the bare strokes. Each pattern anchors at
 * the start so the parser can walk one statement left to right. */
var EDGE_PATTERNS = [
  { re: /^\s*-->\s*\|([^|]*)\|/, style: "solid", arrow: true },
  { re: /^\s*-\.->\s*\|([^|]*)\|/, style: "dotted", arrow: true },
  { re: /^\s*==>\s*\|([^|]*)\|/, style: "thick", arrow: true },
  { re: /^\s*---\s*\|([^|]*)\|/, style: "solid", arrow: false },
  { re: /^\s*--(?!>)\s*(.+?)\s*-->/, style: "solid", arrow: true },
  { re: /^\s*-\.(?![-=>])\s*(.+?)\s*\.->/, style: "dotted", arrow: true },
  { re: /^\s*==(?!>)\s*(.+?)\s*==>/, style: "thick", arrow: true },
  { re: /^\s*--(?!>)\s*(.+?)\s*---/, style: "solid", arrow: false },
  { re: /^\s*-->/, style: "solid", arrow: true },
  { re: /^\s*-\.->/, style: "dotted", arrow: true },
  { re: /^\s*==>/, style: "thick", arrow: true },
  { re: /^\s*---/, style: "solid", arrow: false },
  { re: /^\s*-\.-/, style: "dotted", arrow: false }
];

var SKIP_STATEMENT = /^(subgraph|end|direction|classDef|class|style|linkStyle|click|accTitle|accDescr)\b/;

var diagramSeq = 0;

/* Returns an <svg> element for a flowchart, or null when the source is not a
 * flowchart this renderer understands. */
export function renderMermaid(source) {
  var model = parseFlowchart(source);
  if (!model) { return null; }
  var layout = place(model);
  if (!layout) { return null; }

  var svg = svgNode("svg", {
    class: "md-mermaid-svg",
    viewBox: "0 0 " + layout.width + " " + layout.height,
    width: String(layout.width),
    height: String(layout.height),
    role: "img",
    "aria-label": "Mermaid flowchart"
  });

  diagramSeq += 1;
  var markerId = "mm-arrow-" + diagramSeq;
  var defs = svgNode("defs");
  var marker = svgNode("marker", {
    id: markerId,
    viewBox: "0 0 10 10",
    refX: "9",
    refY: "5",
    markerWidth: "8",
    markerHeight: "8",
    // Constant size: the default units scale the arrow with the stroke, which
    // turns a thick edge's arrowhead into a blot.
    markerUnits: "userSpaceOnUse",
    orient: "auto-start-reverse"
  });
  marker.appendChild(svgNode("path", { d: "M0 0L10 5L0 10z", class: "mm-arrow" }));
  defs.appendChild(marker);
  svg.appendChild(defs);

  model.edges.forEach(function (edge) {
    paintEdge(svg, edge, model, layout, markerId);
  });
  model.nodes.forEach(function (node) {
    paintNode(svg, node);
  });
  return svg;
}

/* ---------- parsing ---------- */

function parseFlowchart(source) {
  var lines = String(source === null || source === undefined ? "" : source)
    .replace(/\r\n?/g, "\n").split("\n");

  var index = 0;
  while (index < lines.length) {
    var probe = lines[index].trim();
    if (probe && probe.indexOf("%%") !== 0) { break; }
    index += 1;
  }
  if (index >= lines.length) { return null; }

  var headLine = lines[index].trim();
  var head = /^(flowchart|graph)\b\s*([A-Za-z]{2})?/.exec(headLine);
  if (!head) { return null; }
  var direction = (head[2] || "").toUpperCase();
  if (!DIRECTIONS[direction]) { direction = "TD"; }

  var model = { direction: direction, nodes: [], edges: [], byId: {} };
  function parseLine(raw) {
    var line = raw.trim();
    if (!line || line.indexOf("%%") === 0) { return true; }
    var statements = line.split(";");
    for (var s = 0; s < statements.length; s += 1) {
      if (!parseStatement(statements[s].trim(), model)) { return false; }
    }
    return true;
  }
  var complete = parseLine(headLine.slice(head[0].length));
  for (var i = index + 1; i < lines.length && complete; i += 1) {
    complete = parseLine(lines[i]);
  }
  // A diagram with a statement this parser could not read is shown as source:
  // a partial graph would silently drop nodes and links the reader asked for.
  if (!complete) { return null; }
  if (!model.nodes.length || model.nodes.length > MAX_NODES || model.edges.length > MAX_EDGES) {
    return null;
  }
  return model;
}

function parseStatement(statement, model) {
  if (!statement || SKIP_STATEMENT.test(statement)) { return true; }
  var first = parseNodeAt(statement, 0);
  if (!first) { return false; }
  registerNode(model, first);
  var current = first;
  var pos = first.next;
  while (pos < statement.length) {
    var edge = parseEdgeAt(statement, pos);
    if (!edge) { break; }
    var next = parseNodeAt(statement, edge.next);
    if (!next) { break; }
    registerNode(model, next);
    model.edges.push({
      from: current.id,
      to: next.id,
      style: edge.style,
      arrow: edge.arrow,
      label: edge.label
    });
    current = next;
    pos = next.next;
  }
  var rest = statement.slice(pos).trim();
  if (rest && rest.indexOf("%%") !== 0) { return false; }
  return true;
}

function parseNodeAt(line, pos) {
  var rest = line.slice(pos);
  var match = /^\s*([A-Za-z0-9_]+(?:[.-][A-Za-z0-9_]+)*)/.exec(rest);
  if (!match) { return null; }
  var consumed = match[0].length;
  var tail = rest.slice(consumed);
  var shape = "";
  var label = "";
  for (var i = 0; i < SHAPE_PATTERNS.length; i += 1) {
    var shapeMatch = SHAPE_PATTERNS[i].re.exec(tail);
    if (!shapeMatch) { continue; }
    shape = SHAPE_PATTERNS[i].shape;
    label = unquote(shapeMatch[1]);
    consumed += shapeMatch[0].length;
    break;
  }
  var classMatch = /^\s*:::[A-Za-z0-9_-]+/.exec(rest.slice(consumed));
  if (classMatch) { consumed += classMatch[0].length; }
  return { id: match[1], shape: shape, label: label, next: pos + consumed };
}

function parseEdgeAt(line, pos) {
  var rest = line.slice(pos);
  for (var i = 0; i < EDGE_PATTERNS.length; i += 1) {
    var match = EDGE_PATTERNS[i].re.exec(rest);
    if (!match) { continue; }
    return {
      style: EDGE_PATTERNS[i].style,
      arrow: EDGE_PATTERNS[i].arrow,
      label: match[1] ? unquote(match[1].trim()) : "",
      next: pos + match[0].length
    };
  }
  return null;
}

function registerNode(model, parsed) {
  var node = model.byId[parsed.id];
  if (!node) {
    node = { id: parsed.id, shape: parsed.shape || "rect", label: parsed.label || parsed.id };
    model.byId[parsed.id] = node;
    model.nodes.push(node);
    return node;
  }
  if (parsed.label) {
    node.label = parsed.label;
    node.shape = parsed.shape || node.shape;
  }
  return node;
}

function unquote(value) {
  var result = String(value === null || value === undefined ? "" : value).trim();
  if (result.length >= 2 &&
      ((result.charAt(0) === '"' && result.charAt(result.length - 1) === '"') ||
       (result.charAt(0) === "'" && result.charAt(result.length - 1) === "'"))) {
    result = result.slice(1, -1);
  }
  return result;
}

function labelLines(label) {
  return String(label === null || label === undefined ? "" : label)
    .split(/<br\s*\/?>|\n/i)
    .map(function (line) { return line.replace(/<[^>]*>/g, "").trim(); })
    .filter(function (line) { return line.length > 0; });
}

/* ---------- layout ---------- */

function place(model) {
  var horizontal = model.direction === "LR" || model.direction === "RL";
  var reverse = model.direction === "RL" || model.direction === "BT";
  var ranks = computeRanks(model);

  var layers = [];
  model.nodes.forEach(function (node) {
    var rank = ranks[node.id] || 0;
    if (!layers[rank]) { layers[rank] = []; }
    layers[rank].push(node);
  });
  layers = layers.filter(function (layer) { return layer && layer.length; });

  model.nodes.forEach(measureNode);

  var totalCross = 0;
  var totalMain = 0;
  layers.forEach(function (layer, layerIndex) {
    var layerCross = 0;
    var layerMain = 0;
    layer.forEach(function (node, nodeIndex) {
      layerCross += (horizontal ? node.h : node.w) + (nodeIndex ? NODE_GAP : 0);
      layerMain = Math.max(layerMain, horizontal ? node.w : node.h);
    });
    layer.main = layerMain;
    layer.cross = layerCross;
    totalCross = Math.max(totalCross, layerCross);
    totalMain += layerMain + (layerIndex ? LAYER_GAP : 0);
  });

  var width = horizontal ? totalMain : totalCross;
  var height = horizontal ? totalCross : totalMain;

  var mainPos = MARGIN;
  layers.forEach(function (layer) {
    var crossPos = MARGIN + (totalCross - layer.cross) / 2;
    layer.forEach(function (node) {
      var nodeMain = horizontal ? node.w : node.h;
      var nodeCross = horizontal ? node.h : node.w;
      var mainCoord = mainPos + (layer.main - nodeMain) / 2;
      var x = horizontal ? mainCoord : crossPos;
      var y = horizontal ? crossPos : mainCoord;
      if (reverse) {
        if (horizontal) { x = width + MARGIN * 2 - x - node.w; }
        else { y = height + MARGIN * 2 - y - node.h; }
      }
      node.x = Math.round(x);
      node.y = Math.round(y);
      node.cx = node.x + node.w / 2;
      node.cy = node.y + node.h / 2;
      crossPos += nodeCross + NODE_GAP;
    });
    mainPos += layer.main + LAYER_GAP;
  });

  // A back or same-layer edge bows out past the nodes; grow the canvas so the
  // curve and its label are not clipped.
  var canvasWidth = width + MARGIN * 2;
  var canvasHeight = height + MARGIN * 2;
  model.edges.forEach(function (edge) {
    var from = model.byId[edge.from];
    var to = model.byId[edge.to];
    if (!from || !to) { return; }
    if (from === to) {
      var loopLabel = edge.label ? estimateWidth(labelLines(edge.label).join(" ")) : 0;
      canvasWidth = Math.max(canvasWidth, from.x + from.w + 36 + loopLabel);
      return;
    }
    if (edgePoints(from, to, { horizontal: horizontal }, edge.back).direct) { return; }
    if (horizontal) {
      canvasHeight = Math.max(canvasHeight, Math.max(from.y + from.h, to.y + to.h) + 42 + 20);
    } else {
      var right = Math.max(from.x + from.w, to.x + to.w) + 42;
      var labelWidth = edge.label ? estimateWidth(labelLines(edge.label).join(" ")) : 0;
      canvasWidth = Math.max(canvasWidth, right + 10 + labelWidth);
    }
  });

  return {
    horizontal: horizontal,
    reverse: reverse,
    ranks: ranks,
    width: Math.ceil(canvasWidth),
    height: Math.ceil(canvasHeight)
  };
}

function computeRanks(model) {
  var rank = {};
  model.nodes.forEach(function (node) { rank[node.id] = 0; });

  var edges = model.edges.filter(function (edge) { return edge.from !== edge.to; });
  var adjacency = {};
  model.nodes.forEach(function (node) { adjacency[node.id] = []; });
  edges.forEach(function (edge) { adjacency[edge.from].push(edge); });

  // A cycle has no longest path; drop the back edges from the ranking so the
  // rest of the graph still gets layers and the cycle is drawn as a curved
  // link instead of stretching every node into one column.
  var state = {};
  function visit(id) {
    state[id] = 1;
    adjacency[id].forEach(function (edge) {
      if (state[edge.to] === 1) { edge.back = true; }
      else if (!state[edge.to]) { visit(edge.to); }
    });
    state[id] = 2;
  }
  model.nodes.forEach(function (node) {
    if (!state[node.id]) { visit(node.id); }
  });

  var guard = model.nodes.length;
  for (var pass = 0; pass < guard; pass += 1) {
    var changed = false;
    edges.forEach(function (edge) {
      if (edge.back) { return; }
      if (rank[edge.to] < rank[edge.from] + 1) {
        rank[edge.to] = rank[edge.from] + 1;
        changed = true;
      }
    });
    if (!changed) { break; }
  }
  return rank;
}

function measureNode(node) {
  node.lines = labelLines(node.label);
  if (!node.lines.length) { node.lines = [node.id]; }
  var widest = 0;
  node.lines.forEach(function (line) {
    widest = Math.max(widest, estimateWidth(line));
  });
  node.w = Math.max(64, Math.ceil(widest) + PAD_X * 2);
  node.h = Math.max(34, node.lines.length * LINE_HEIGHT + PAD_Y * 2);
  if (node.shape === "diamond") {
    node.w = Math.ceil(node.w * 1.45);
    node.h = Math.ceil(node.h * 1.5);
  } else if (node.shape === "circle") {
    node.w = Math.max(node.w, node.h + 16);
    node.h = node.w;
  }
}

/* Width without a canvas: CJK glyphs take about an em, latin glyphs a little
 * over half. A slightly generous estimate keeps text inside its box. */
function estimateWidth(line) {
  var width = 0;
  for (var i = 0; i < line.length; i += 1) {
    width += line.charCodeAt(i) > 0x2e7f ? FONT_SIZE : FONT_SIZE * 0.58;
  }
  return width;
}

/* ---------- painting ---------- */

function paintNode(svg, node) {
  var cx = node.x + node.w / 2;
  var cy = node.y + node.h / 2;
  var shape = node.shape;

  if (shape === "diamond") {
    svg.appendChild(svgNode("polygon", {
      class: "mm-node-shape",
      points: cx + "," + node.y + " " + (node.x + node.w) + "," + cy + " " +
        cx + "," + (node.y + node.h) + " " + node.x + "," + cy
    }));
  } else if (shape === "hexagon") {
    var inset = Math.min(node.w * 0.16, 20);
    svg.appendChild(svgNode("polygon", {
      class: "mm-node-shape",
      points: (node.x + inset) + "," + node.y + " " + (node.x + node.w - inset) + "," + node.y + " " +
        (node.x + node.w) + "," + cy + " " + (node.x + node.w - inset) + "," + (node.y + node.h) +
        " " + (node.x + inset) + "," + (node.y + node.h) + " " + node.x + "," + cy
    }));
  } else if (shape === "circle") {
    svg.appendChild(svgNode("ellipse", {
      class: "mm-node-shape",
      cx: String(cx), cy: String(cy),
      rx: String(node.w / 2), ry: String(node.h / 2)
    }));
  } else {
    var radius = shape === "stadium" ? node.h / 2 : shape === "round" ? 12 : 6;
    svg.appendChild(svgNode("rect", {
      class: "mm-node-shape",
      x: String(node.x), y: String(node.y),
      width: String(node.w), height: String(node.h),
      rx: String(radius)
    }));
    if (shape === "subroutine") {
      svg.appendChild(svgNode("path", {
        class: "mm-node-shape mm-node-rule",
        d: "M" + (node.x + 7) + " " + node.y + "V" + (node.y + node.h) +
          "M" + (node.x + node.w - 7) + " " + node.y + "V" + (node.y + node.h)
      }));
    }
  }

  var label = svgNode("text", {
    class: "mm-node-text",
    "text-anchor": "middle",
    "dominant-baseline": "central"
  });
  node.lines.forEach(function (line, index) {
    var tspan = svgNode("tspan", {
      x: String(cx),
      y: String(cy + (index - (node.lines.length - 1) / 2) * LINE_HEIGHT)
    });
    tspan.textContent = line;
    label.appendChild(tspan);
  });
  svg.appendChild(label);
}

function paintEdge(svg, edge, model, layout, markerId) {
  var from = model.byId[edge.from];
  var to = model.byId[edge.to];
  if (!from || !to) { return; }
  var path;
  var labelX;
  var labelY;
  var labelAnchor = "middle";

  if (from === to) {
    var startX = from.x + from.w;
    var startY = from.y + Math.round(from.h / 2);
    path = "M" + startX + " " + startY +
      "C" + (startX + 30) + " " + (startY - 24) + " " + (startX + 30) + " " + (startY + 24) +
      " " + startX + " " + (startY + 10);
    labelX = startX + 36;
    labelY = startY;
    labelAnchor = "start";
  } else {
    var points = edgePoints(from, to, layout, edge.back);
    if (points.direct) {
      var delta = layout.horizontal
        ? Math.max(18, Math.abs(points.endX - points.startX) * 0.45)
        : Math.max(18, Math.abs(points.endY - points.startY) * 0.45);
      if (layout.horizontal) {
        var direction = points.endX >= points.startX ? 1 : -1;
        path = "M" + points.startX + " " + points.startY +
          "C" + (points.startX + direction * delta) + " " + points.startY +
          " " + (points.endX - direction * delta) + " " + points.endY +
          " " + points.endX + " " + points.endY;
      } else {
        var vertical = points.endY >= points.startY ? 1 : -1;
        path = "M" + points.startX + " " + points.startY +
          "C" + points.startX + " " + (points.startY + vertical * delta) +
          " " + points.endX + " " + (points.endY - vertical * delta) +
          " " + points.endX + " " + points.endY;
      }
      labelX = (points.startX + points.endX) / 2;
      labelY = (points.startY + points.endY) / 2;
    } else {
      // A back edge or a same-layer link cannot go straight between the two
      // boxes without crossing the nodes in between; bow it out on one side.
      var bend = 42;
      if (layout.horizontal) {
        var low = Math.max(from.y + from.h, to.y + to.h) + bend;
        path = "M" + from.cx + " " + (from.y + from.h) +
          "C" + from.cx + " " + low + " " + to.cx + " " + low +
          " " + to.cx + " " + (to.y + to.h);
        labelX = (from.cx + to.cx) / 2;
        labelY = low - 6;
        labelAnchor = "middle";
      } else {
        var right = Math.max(from.x + from.w, to.x + to.w) + bend;
        path = "M" + (from.x + from.w) + " " + from.cy +
          "C" + right + " " + from.cy + " " + right + " " + to.cy +
          " " + (to.x + to.w) + " " + to.cy;
        labelX = right + 6;
        labelY = (from.cy + to.cy) / 2;
        labelAnchor = "start";
      }
    }
  }

  var attrs = { class: "mm-edge" + (edge.style === "solid" ? "" : " " + edge.style), d: path };
  if (edge.arrow) { attrs["marker-end"] = "url(#" + markerId + ")"; }
  svg.appendChild(svgNode("path", attrs));

  var labelText = labelLines(edge.label);
  if (labelText.length) {
    var label = svgNode("text", {
      class: "mm-edge-label",
      x: String(labelX),
      y: String(labelY),
      "text-anchor": labelAnchor,
      "dominant-baseline": "central"
    });
    label.textContent = labelText.join(" ");
    svg.appendChild(label);
  }
}

function edgePoints(from, to, layout, back) {
  if (back) { return { direct: false }; }
  if (layout.horizontal) {
    if (to.x >= from.x + from.w) {
      return { direct: true, startX: from.x + from.w, startY: from.cy, endX: to.x, endY: to.cy };
    }
    if (from.x >= to.x + to.w) {
      return { direct: true, startX: from.x, startY: from.cy, endX: to.x + to.w, endY: to.cy };
    }
  } else {
    if (to.y >= from.y + from.h) {
      return { direct: true, startX: from.cx, startY: from.y + from.h, endX: to.cx, endY: to.y };
    }
    if (from.y >= to.y + to.h) {
      return { direct: true, startX: from.cx, startY: from.y, endX: to.cx, endY: to.y + to.h };
    }
  }
  return { direct: false };
}

function svgNode(tag, attrs) {
  var node = document.createElementNS(SVG_NS, tag);
  if (attrs) {
    Object.keys(attrs).forEach(function (key) {
      if (attrs[key] === null || attrs[key] === undefined) { return; }
      node.setAttribute(key, attrs[key]);
    });
  }
  return node;
}
