/* The Team-session layer of a record.
 *
 * A question is answered by several Team sessions: the entry Team receives it,
 * dispatches the work, and is woken again when results come back. The record
 * has always carried those sessions (`team_session_id` on every event) but the
 * transcript used to draw one flat list of turns, so the reader saw "why is a
 * second analyze running" without being able to tell it apart from the first.
 *
 * This module owns the shape that answers that: which session produced each
 * turn, how the sessions nest, and what one line per session should say. It
 * renders the tree and the progress list; the turn bodies stay in turns.js.
 */
import { el, tag } from "../core/dom.js";
import { elapsed } from "../core/format.js";

export var STATUS_LABELS = {
  running: "\u8fdb\u884c\u4e2d",
  completed: "\u5b8c\u6210",
  failed: "\u5931\u8d25",
  closed: "\u5df2\u5173\u95ed",
  cancelled: "\u5df2\u4e2d\u65ad",
  interrupted: "\u5df2\u4e2d\u65ad"
};

/* indexSessions folds the per-event session id into one row per session.
 *
 * A session record is written again on every dispatch, so the first dispatch
 * edge is kept (who started the instance) and the highest dispatch count is
 * kept (how many times it ran). Records written before the instance id existed
 * fall back to the Team: the row still says who did the work, it just cannot
 * say which instance. */
/* teamTurnIndex maps a Team turn to the session it ran in.
 *
 * Only the flow layer writes `team_session_id`; the agent layer (tool calls,
 * model responses) names the Team turn and leaves the session out. Resolving
 * through the turn is what keeps one session from being drawn twice: once as
 * the session that published a record, once as an anonymous Team. */
/* verdictOf reads the conclusion a report carries, when it carries one: a
 * review says confirmed and how many concerns block, a skeptic says how many of
 * its concerns are severe. Those numbers decide what the reader does next. */
function verdictOf(record) {
  var data = (record && record.data) || {};
  if (typeof data.verdict === "string" && data.verdict) {
    if (typeof data.blocking_concerns === "number") {
      return data.verdict + " \u00b7 " + (data.blocking_concerns ? data.blocking_concerns + " blocking" : "\u4e0d\u963b\u585e");
    }
    return data.verdict;
  }
  if (typeof data.high_severity_concerns === "number") {
    return data.high_severity_concerns + " high";
  }
  return "";
}

function firstLine(text) {
  var line = String(text || "").trim().split("\n")[0] || "";
  return line.length > 120 ? line.slice(0, 120) : line;
}

export function teamTurnIndex(events) {
  var index = {};
  events.forEach(function (event) {
    if (event && event.team_turn_id && event.team_session_id) {
      index[event.team_turn_id] = event.team_session_id;
    }
  });
  return index;
}

export function sessionOfEvent(event, turnIndex) {
  if (!event) { return ""; }
  if (event.team_session_id) { return event.team_session_id; }
  if (event.team_turn_id && turnIndex[event.team_turn_id]) { return turnIndex[event.team_turn_id]; }
  var call = event.call_turn_id || "";
  var cut = call.lastIndexOf(":");
  if (cut > 0 && turnIndex[call.slice(0, cut)]) { return turnIndex[call.slice(0, cut)]; }
  if (event.team_id) { return "team:" + event.team_id; }
  return "";
}

export function indexSessions(events) {
  var sessions = {};
  var order = [];
  var turnIndex = teamTurnIndex(events);
  // team turn -> the flow turn it runs in, so a flow turn that ended closes the
  // team turns it opened: a turn that ended without its team turn's own end
  // event is finished, not still running.
  var turnFlow = {};

  function entry(id, team) {
    if (!sessions[id]) {
      sessions[id] = {
        id: id, team: team || "", instance: 0, taskKey: "", lifecycle: "",
        dispatchCount: 0, dispatchedBy: "", status: "", failed: false,
        firstSeq: null, lastSeq: null, startedAt: "", endedAt: "",
        tools: 0, failures: 0, products: [], verdict: "", error: "", activeTurns: {}
      };
      order.push(sessions[id]);
    }
    return sessions[id];
  }

  events.forEach(function (event) {
    if (!event) { return; }
    /* A flow turn that ended closes the team turns it opened; the event itself
     * belongs to no session, so this runs before the session lookup. */
    if (event.type === "session.turn.ended" && event.flow_turn_id) {
      Object.keys(turnFlow).forEach(function (teamTurn) {
        if (turnFlow[teamTurn].flow !== event.flow_turn_id) { return; }
        var owner = sessions[turnFlow[teamTurn].session];
        if (owner) { delete owner.activeTurns[teamTurn]; }
      });
      return;
    }
    var id = sessionOfEvent(event, turnIndex);
    if (!id) { return; }
    var row = entry(id, event.team_id || "");
    if (row.firstSeq === null) { row.firstSeq = event.seq; row.startedAt = event.created_at || ""; }
    row.lastSeq = event.seq;
    if (event.created_at) { row.endedAt = event.created_at; }

    var payload = event.payload || {};
    if (event.type === "session.team_session.created") {
      var session = payload.team_session || {};
      if (session.team_id && !row.team) { row.team = session.team_id; }
      if (session.session_seq) { row.instance = session.session_seq; }
      if (session.task_key) { row.taskKey = session.task_key; }
      if (session.lifecycle) { row.lifecycle = session.lifecycle; }
      if (session.dispatch_count > row.dispatchCount) { row.dispatchCount = session.dispatch_count; }
      var dispatched = session.dispatched_by || {};
      if (!row.dispatchedBy && dispatched.team_session_id) { row.dispatchedBy = dispatched.team_session_id; }
      if (session.status) { row.status = session.status; }
    }
    if (event.type === "session.team_session.updated") {
      var updated = payload.team_session || {};
      if (updated.status) { row.status = updated.status; }
    }
    if (event.type === "session.team_turn.started" && event.team_turn_id) {
      row.activeTurns[event.team_turn_id] = true;
      turnFlow[event.team_turn_id] = { session: id, flow: event.flow_turn_id || "" };
    }
    if (event.type === "session.team_turn.ended" && event.team_turn_id) {
      delete row.activeTurns[event.team_turn_id];
    }
    if (event.type === "session.tool_call.started") { row.tools += 1; }
    if (event.type === "session.tool_call.failed") {
      row.failures += 1;
      if (!row.error) { row.error = firstLine(payload.error || ""); }
    }
    if (event.type === "session.record.published") {
      var record = payload.record || {};
      if (record.name && row.products.indexOf(record.name) < 0) { row.products.push(record.name); }
      if (!row.verdict) { row.verdict = verdictOf(record); }
    }
  });

  order.forEach(function (row) {
    if (!row.instance && row.id.indexOf(":") >= 0) {
      var tail = row.id.slice(row.id.lastIndexOf(":") + 1);
      if (/^\d+$/.test(tail)) { row.instance = parseInt(tail, 10); }
    }
    /* A turn that started and has not ended is what "running" means; a record
     * that never wrote the status update still has to read as running. */
    if (Object.keys(row.activeTurns).length) { row.status = "running"; }
    row.failed = row.status === "failed";
  });
  return { rows: order, byID: sessions };
}

/* depthOf numbers the dispatch chain: an entry Team has no dispatcher, the
 * Team it dispatched is one level in, and so on. A cycle cannot happen in a
 * real record, but an interrupted write can leave one behind, so the walk
 * stops at the first id it has already seen. */
export function depthOf(sessions, id) {
  var depth = 0;
  var seen = {};
  var current = id;
  while (current && sessions[current] && !seen[current]) {
    seen[current] = true;
    var parent = sessions[current].dispatchedBy;
    if (!parent || !sessions[parent]) { break; }
    depth += 1;
    current = parent;
  }
  return depth;
}

/* sessionsByTurn maps a FlowTurn to the sessions that produced events in it.
 * A turn can hold two: a dispatch and the reply that came back in the same
 * turn. The first is the one the block is labelled with.
 *
 * Records written before the instance id existed carry only the Team; the row
 * still says who did the work, under the same key indexSessions uses. */
export function sessionsByTurn(events) {
  var map = {};
  var turnIndex = teamTurnIndex(events);
  events.forEach(function (event) {
    if (!event || !event.flow_turn_id) { return; }
    var id = sessionOfEvent(event, turnIndex);
    if (!id) { return; }
    var list = map[event.flow_turn_id] || (map[event.flow_turn_id] = []);
    if (list.indexOf(id) < 0) { list.push(id); }
  });
  return map;
}

/* questionGroups splits turns into one group per question.
 *
 * The parent link comes from the server's node projection: a flow turn node's
 * parent is the turn that caused it (a dispatch, a resume), so walking up ends
 * at the turn the user asked. A turn whose cause is not known is its own
 * group, which is what an older record without causes falls back to. */
export function questionGroups(turns, nodes) {
  var causes = {};
  var turnIDs = {};
  turns.forEach(function (turn) { turnIDs[turn.id] = true; });
  (nodes || []).forEach(function (node) {
    if (node.kind !== "flow_turn") { return; }
    if (node.parent && turnIDs[node.parent]) { causes[node.id] = node.parent; }
  });

  function rootOf(id) {
    var seen = {};
    var current = id;
    while (causes[current] && !seen[current]) {
      seen[current] = true;
      current = causes[current];
    }
    return current;
  }

  var groups = [];
  var byRoot = {};
  turns.forEach(function (turn) {
    var root = rootOf(turn.id);
    if (!byRoot[root]) {
      byRoot[root] = { root: root, turns: [] };
      groups.push(byRoot[root]);
    }
    byRoot[root].turns.push(turn);
  });
  return groups;
}

/* markRedelivered finds turns that only repeat a record the same consumer
 * already delivered.
 *
 * The engine hands the same record to the same consumer twice on occasion
 * (`session.record.consumed` twice for one id and one consumer). The second turn
 * re-answers from it, so the transcript showed one conclusion twice, slightly
 * reworded. The first delivery is the one that counts; later ones are marked so
 * their text is not printed a second time.
 *
 * Two Teams reading the same record is not a redelivery: it is the fan-out the
 * record exists for, so the key includes the consumer. */
export function markRedelivered(turns) {
  var consumed = {};
  turns.forEach(function (turn) {
    var keys = [];
    turn.events.forEach(function (event) {
      if (event.type !== "session.record.consumed") { return; }
      var payload = event.payload || {};
      var record = payload.record || {};
      var id = record.record_id || "";
      if (!id) { return; }
      var consumer = payload.consumer_team || event.team_id || event.team_session_id || "";
      var key = consumer + "\u0000" + id;
      if (keys.indexOf(key) < 0) { keys.push(key); }
    });
    turn.consumed = keys;
  });

  var firstOwner = {};
  var duplicates = {};
  turns.forEach(function (turn) {
    turn.consumed.forEach(function (key) {
      if (!firstOwner[key]) { firstOwner[key] = turn; return; }
      if (firstOwner[key] !== turn) { duplicates[turn.id] = firstOwner[key].id; }
    });
  });
  return duplicates;
}

/* The Team a turn's record was delivered to, from the consumption it made. */
function consumerOf(turn) {
  var consumers = [];
  (turn.consumed || []).forEach(function (key) {
    var cut = key.indexOf("\u0000");
    var consumer = cut > 0 ? key.slice(0, cut) : key;
    if (consumer && consumers.indexOf(consumer) < 0) { consumers.push(consumer); }
  });
  return consumers.join("\u3001");
}

/* progressAndAnswer decides what a reader sees before expanding anything.
 *
 * The last finished turn that was not a hand-off carries the answer. Every
 * intermediate turn ("handed it on, result follows") is progress, and a
 * progress turn that only repeats the answer is dropped in favour of the
 * answer itself. The classification reads `intermediate` first and falls back
 * to position: the flag is written by the engine and has been observed on both
 * the wrong side of the line. */
export function progressAndAnswer(turns, redelivered) {
  var ordered = turns.slice().sort(function (a, b) { return a.firstSeq - b.firstSeq; });
  var answer = null;
  ordered.forEach(function (turn) {
    if (!turn.reply || !String(turn.reply).trim()) { return; }
    if (turn.intermediate) { return; }
    answer = turn;
  });
  if (!answer) {
    ordered.forEach(function (turn) {
      if (turn.reply && String(turn.reply).trim()) { answer = turn; }
    });
  }
  /* A turn that only re-answers a record another turn already delivered is not
   * the answer: the first delivery is, and the later one is what the reader was
   * seeing twice. Only the origin can be the answer when it has words of its
   * own; otherwise the later turn stands. */
  if (answer && redelivered && redelivered[answer.id]) {
    var origin = null;
    ordered.forEach(function (turn) {
      if (turn.id === redelivered[answer.id]) { origin = turn; }
    });
    if (origin && origin.reply && String(origin.reply).trim()) { answer = origin; }
  }

  var progress = [];
  var dropped = [];
  ordered.forEach(function (turn) {
    if (turn === answer) { return; }
    if (!turn.reply || !String(turn.reply).trim()) { return; }
    /* Any turn that re-answers a record its consumer already delivered is a
     * repeat, whether or not it is the one holding the answer: printing it as
     * progress is the second copy the reader was seeing. The line keeps when it
     * arrived and who received it, which is what makes the trace actionable. */
    if (redelivered && redelivered[turn.id]) {
      dropped.push({ time: turn.endedAt || turn.startedAt, consumer: consumerOf(turn) });
      return;
    }
    progress.push({ time: turn.endedAt || turn.startedAt, text: turn.reply });
  });
  return { answer: answer, progress: progress, dropped: dropped };
}

/* groupStats is the one line above the tree: how long the question took, how
 * many sessions worked on it, and what it cost. */
export function groupStats(turns) {
  var started = "";
  var ended = "";
  var tokens = 0;
  var tools = 0;
  var failures = 0;
  turns.forEach(function (turn) {
    if (turn.startedAt && (!started || turn.startedAt < started)) { started = turn.startedAt; }
    if (turn.endedAt && (!ended || turn.endedAt > ended)) { ended = turn.endedAt; }
    tokens += (turn.promptTokens || 0) + (turn.completionTokens || 0);
    turn.events.forEach(function (event) {
      if (event.type === "session.tool_call.started") { tools += 1; }
      if (event.type === "session.tool_call.failed") { failures += 1; }
    });
  });
  return {
    started: started, ended: ended, tokens: tokens, tools: tools, failures: failures,
    duration: elapsed(started, ended)
  };
}

/* rowsFor turns the sessions of one group into tree rows, keeping the order the
 * sessions first appeared in.
 *
 * The page's own list wins when it has one: a folded turn sends its sessions
 * with the page but not the events they came from, so deriving from events
 * would draw an empty tree exactly when the turn is large. */
export function rowsFor(groupSessions, pageSessions, sessionsByID) {
  if (pageSessions && pageSessions.length) {
    return pageSessions.map(function (row) {
      return {
        id: row.id, team: row.team, instance: row.instance || 0,
        taskKey: row.task_key || "", lifecycle: row.lifecycle || "",
        dispatchCount: row.dispatch_count || 0,
        dispatchedBy: row.dispatched_by || "", status: row.status || "",
        failed: row.failed === true || row.status === "failed",
        durationMS: row.duration_ms || 0, startedAt: row.started_at || "",
        tools: row.tool_calls || 0, failures: row.tool_failures || 0,
        products: row.products || [], verdict: row.verdict || "", error: row.error || "",
        depth: depthOf(sessionsByID, row.id)
      };
    });
  }
  return groupSessions.map(function (row) {
    return {
      id: row.id, team: row.team, instance: row.instance,
      taskKey: row.taskKey, lifecycle: row.lifecycle,
      dispatchCount: row.dispatchCount, dispatchedBy: row.dispatchedBy,
      status: row.status, failed: row.failed, startedAt: row.startedAt || "",
      durationMS: durationMSOf(row), tools: row.tools, failures: row.failures,
      products: row.products, verdict: row.verdict, error: row.error,
      depth: depthOf(sessionsByID, row.id)
    };
  });
}

function durationMSOf(row) {
  if (!row.startedAt || !row.endedAt) { return 0; }
  var start = Date.parse(row.startedAt);
  var end = Date.parse(row.endedAt);
  if (isNaN(start) || isNaN(end) || end < start) { return 0; }
  return end - start;
}

export function instanceLabel(row) {
  var team = row.team || "team";
  return row.instance ? team + " #" + row.instance : team;
}

function durationText(ms) {
  if (!ms || ms < 1000) { return ""; }
  var seconds = Math.round(ms / 1000);
  if (seconds < 60) { return seconds + "s"; }
  var minutes = Math.floor(seconds / 60);
  var rest = seconds % 60;
  if (minutes < 60) { return minutes + "m" + (rest ? rest + "s" : ""); }
  return Math.floor(minutes / 60) + "h" + (minutes % 60 ? (minutes % 60) + "m" : ""); }

/* renderTree draws one line per session: who it is, how it ended, how long it
 * ran, and what it produced. Nothing here is a model sentence: every field is
 * a structured one, so the line cannot disagree with the events below it. */
export function renderTree(rows, options) {
  var settings = options || {};
  var list = el("ol", { class: "ts-tree" });
  rows.forEach(function (row) {
    var line = el("summary", { class: "ts-row" + (row.depth ? " ts-depth-" + Math.min(row.depth, 4) : "") });
    line.appendChild(el("span", { class: "ts-name" }, instanceLabel(row)));
    var state = row.failed ? "\u2717 " + (STATUS_LABELS[row.status] || "\u5931\u8d25")
      : (row.status === "running" ? "\u25cf \u8fdb\u884c\u4e2d" : "\u2713 " + (STATUS_LABELS[row.status] || "\u5b8c\u6210"));
    line.appendChild(el("span", { class: "ts-state" + (row.failed ? " bad" : "") }, state));
    if (row.status === "running" && row.startedAt) {
      line.appendChild(el("span", { class: "ts-took ts-running", "data-started": row.startedAt }, durationText(row.durationMS)));
    } else {
      var took = durationText(row.durationMS);
      if (took) { line.appendChild(el("span", { class: "ts-took" }, took)); }
    }
    if (row.dispatchCount > 1) {
      line.appendChild(tag("\u00d7" + row.dispatchCount, "warn", "\u540c\u4e00\u4f1a\u8bdd\u88ab\u6d3e\u53d1 " + row.dispatchCount + " \u6b21"));
    }
    if (row.taskKey) { line.appendChild(el("span", { class: "ts-task" }, row.taskKey)); }
    if (row.products && row.products.length) {
      line.appendChild(el("span", { class: "ts-products" }, row.products.join("\u3001")));
    }
    if (row.verdict) {
      line.appendChild(tag(row.verdict, row.failed ? "warn" : null, "\u4ea7\u7269\u91cc\u7684\u7ed3\u8bba"));
    }
    if (row.failed && row.error) {
      line.appendChild(el("span", { class: "ts-error" }, row.error));
    }
    if (row.tools) {
      line.appendChild(el("span", { class: "ts-tools" }, row.tools + " \u6b21\u5de5\u5177" +
        (row.failures ? " \u00b7 " + row.failures + " \u5931\u8d25" : "")));
    }

    /* A row is a disclosure, not a label: what the session did — its turns,
     * calls and thinking — is one click away on the row itself instead of only
     * behind one fold for the whole question. The body is built on the first
     * open so a page of finished sessions pays nothing for the folds nobody
     * opens. */
    var node = el("details", { class: "ts-node", "data-session": row.id }, line);
    if (settings.body) {
      var built = false;
      node.addEventListener("toggle", function () {
        if (!node.open || built) { return; }
        built = true;
        var content = settings.body(row);
        if (content) { node.appendChild(content); }
      });
    } else {
      node.className = "ts-node ts-leaf";
    }
    list.appendChild(el("li", { class: "ts-item" }, node));
  });
  return list;
}

/* A running row's clock ticks without waiting for the next event: a session
 * that has been quiet for a minute still has to look alive. One interval for
 * the page, started only while a running row exists. */
var tickTimer = 0;
export function tickRunning(root) {
  var rows = (root || document).querySelectorAll(".ts-running");
  Array.prototype.forEach.call(rows, function (node) {
    var started = Date.parse(node.getAttribute("data-started"));
    if (isNaN(started)) { return; }
    node.textContent = durationText(Date.now() - started);
  });
  if (rows.length && !tickTimer) {
    tickTimer = setInterval(function () { tickRunning(); }, 1000);
  }
  if (!rows.length && tickTimer) {
    clearInterval(tickTimer);
    tickTimer = 0;
  }
}
