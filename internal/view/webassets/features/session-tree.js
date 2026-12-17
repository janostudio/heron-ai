/* What a record says about a question: which Team session produced which
 * event, which turns belong to one question, and where the answer is.
 *
 * Nothing here draws: the transcript reads these helpers and renders calls in
 * turns.js. Keeping the reading rules apart from the DOM is what let the page
 * change shape (tree -> call stream) without re-deriving the rules. */
import { elapsed } from "../core/format.js";

/* verdictOf reads the conclusion a report carries, when it carries one: a
 * review says confirmed and how many concerns block, a skeptic says how many of
 * its concerns are severe. Those numbers decide what the reader does next. */
export function verdictOf(record) {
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

export function firstLine(text) {
  var line = String(text || "").trim().split("\n")[0] || "";
  return line.length > 120 ? line.slice(0, 120) : line;
}

/* teamTurnIndex maps a Team turn to the session it ran in.
 *
 * Only the flow layer writes `team_session_id`; the agent layer (tool calls,
 * model responses) names the Team turn and leaves the session out. Resolving
 * through the turn is what keeps one session from being drawn twice: once as
 * the session that published a record, once as an anonymous Team. */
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

/* indexSessions folds the per-event session id into one row per session.
 *
 * A session record is written again on every dispatch, so the first dispatch
 * edge is kept (who started the instance) and the highest dispatch count is
 * kept (how many times it ran). Records written before the instance id existed
 * fall back to the Team: the row still says who did the work, it just cannot
 * say which instance. */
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

/* questionGroups splits turns into one group per question.
 *
 * The parent link comes from the server's turn links: either the record's
 * `turn_parents` map or the node projection it replaces, where a flow turn
 * node's parent is the turn that caused it (a dispatch, a resume). Walking up
 * ends at the turn the user asked. A turn whose cause is not known is its own
 * group, which is what an older record without causes falls back to. */
export function questionGroups(turns, turnParentsOrNodes) {
  var causes = {};
  var turnIDs = {};
  turns.forEach(function (turn) { turnIDs[turn.id] = true; });
  function link(child, parent) {
    if (child && parent && turnIDs[parent]) { causes[child] = parent; }
  }
  if (Array.isArray(turnParentsOrNodes)) {
    (turnParentsOrNodes || []).forEach(function (node) {
      if (node.kind !== "flow_turn") { return; }
      link(node.id, node.parent);
    });
  } else {
    var parents = turnParentsOrNodes || {};
    Object.keys(parents).forEach(function (id) { link(id, parents[id]); });
  }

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

/* groupStats is the one line above the stream: how long the question took,
 * how many tools it ran, and what it cost. */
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
      /* A program's inner calls are counted by the row they hang under, not
       * here: counting them would report one program as four calls. */
      if ((event.payload || {}).script_call_id) { return; }
      if (event.type === "session.tool_call.started") { tools += 1; }
      if (event.type === "session.tool_call.failed") { failures += 1; }
    });
  });
  return {
    started: started, ended: ended, tokens: tokens, tools: tools, failures: failures,
    duration: elapsed(started, ended)
  };
}
