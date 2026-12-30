/* The run board and its three alternate readings: the topology graph, the
 * waterfall, the tree and the raw event list. */
import { clear, el } from "../core/dom.js";
import { clock, elapsed, eventSummary, nodeSpanDuration, shortId, statusDot, tokenCount } from "../core/format.js";
import { copyText } from "../core/render.js";
import { apiFetch } from "../core/api.js";
import { activeSessionID, currentMode, currentRecord, topologyState } from "../core/state.js";
import { sessionRuntime } from "../core/runtime.js";
import { speakerLabel } from "./turns.js";

/* ---------- run board ---------- */
/* Answers one question only: which teams and agents are running right now.
 * Everything else about a turn (what it said, which tools it called, how long
 * each step took) already has a view; this one is the status board. */
export var runState = { teams: [], agents: [] };

/* The configured graph for the session being viewed, or null when the server
 * does not expose /api/sessions/{id}/topology. Events alone can only describe what ran; the
 * graph is what lets the board show the Teams that have not started yet. */

export function resetRunState(record, liveFromSeq) {
  runState = { teams: [], agents: [] };
  // The record is history: a Team that finished a past round has its terminal
  // event there, while the topology snapshot may rightly say that Team is
  // running another round now. Only an event newer than the record the
  // topology was read with (liveFromSeq) can retire its running state, so
  // those are marked apart.
  foldingRecord = true;
  try {
    ((record && record.events) || []).forEach(function (event) {
      foldingRecord = !(typeof liveFromSeq === "number" && (event.seq || 0) > liveFromSeq);
      applyRunEvent(event);
    });
  } finally {
    foldingRecord = false;
  }
  inferDispatchParents(record);
}

/* True while resetRunState replays the record's own events. */
var foldingRecord = false;

/* Marks an entry as last written by a live event rather than by the record. */
function markLive(entry) {
  if (entry && !foldingRecord) { entry.live = true; }
}

export function runEntry(group, key) {
  for (var index = 0; index < runState[group].length; index += 1) {
    if (runState[group][index].key === key) { return runState[group][index]; }
  }
  return null;
}

export function upsertRunEntry(group, key, name, team) {
  var entry = runEntry(group, key);
  if (entry) { return entry; }
  entry = { key: key, name: name, team: team, status: "pending", startedAt: "", endedAt: "" };
  runState[group].push(entry);
  return entry;
}

/* The board shows entities, not history: one card per team_session and one
 * per agent_session, with the session's own status. A team that ran four
 * turns is one card, and it reads "空闲" once nothing is running. */
export function applyRunEvent(event) {
  var type = event.type || "";
  var payload = event.payload || {};

  // Team turn events are the live execution witness; a Team session row may
  // be missing from a folded page, so the board has to update from them too.
  if (type === "session.team_turn.started" || type === "session.team_turn.ended") {
    var turnTeam = payload.team_turn || {};
    var turnTeamName = event.team_id || turnTeam.team_id || "";
    if (!turnTeamName) { return false; }
    var turnKey = event.team_session_id || turnTeam.team_session_id || ("turn:" + turnTeamName);
    var turnEntry = upsertRunEntry("teams", turnKey, turnTeamName, "");
    if (type === "session.team_turn.started") {
      turnEntry.status = "running";
      turnEntry.startedAt = turnTeam.started_at || event.created_at || "";
    } else {
      turnEntry.status = "idle";
      turnEntry.endedAt = event.created_at || "";
    }
    markLive(turnEntry);
    return true;
  }

  // Matched on the middle segment, not on a prefix: every event type lives
  // under the `session.` namespace now, so a prefix test for "team_session."
  // never fires and the board renders empty.
  if (type.indexOf("team_session.") >= 0) {
    var teamSession = payload.team_session || {};
    var teamKey = teamSession.id || "";
    if (!teamKey) { return false; }
    var teamEntry = upsertRunEntry("teams", teamKey, teamSession.team_id || event.team_id || "?", "");
    if (type === "session.team_session.created") {
      teamEntry.startedAt = teamSession.created_at || "";
    }
    teamEntry.status = teamSession.status || teamEntry.status;
    markLive(teamEntry);
    return true;
  }

  if (type.indexOf("agent_session.") >= 0) {
    var agentSession = payload.agent_session || {};
    var agentKey = agentSession.id || "";
    if (!agentKey) { return false; }
    // team_session_id reads "fs_x:default" for a shared Team and
    // "fs_x:default:2" for one instance of an isolated Team: the Team name is
    // the segment after the flow session, never the tail.
    var parts = (agentSession.team_session_id || "").split(":");
    var agentEntry = upsertRunEntry("agents", agentKey,
      agentSession.agent_id || agentSession.call_id || "?",
      event.team_id || (parts.length > 1 ? parts[1] : ""));
    agentEntry.teamSessionKey = agentSession.team_session_id || "";
    agentEntry.call = agentSession.call_id || agentEntry.call || "";
    if (type === "session.agent_session.created") {
      agentEntry.startedAt = agentSession.created_at || "";
    }
    agentEntry.status = agentSession.status || agentEntry.status;
    markLive(agentEntry);
    return true;
  }
  return false;
}

/* "任务从哪里指派过来": the caller of the Team tool is the dispatching team.
 * Walk the events once, remembering which team made the last Team call; the
 * team_turn that follows it was dispatched by that caller. No explicit
 * parent field exists in the events, so this is reconstruction — if the
 * engine later writes one, this can go away. */
export function inferDispatchParents(record) {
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
export var RUN_COLORS = ["#4c8dff", "#3fb950", "#d29922", "#a371f7", "#f778ba", "#39c5cf"];

export function colorFor(name) {
  var hash = 0;
  String(name || "").split("").forEach(function (ch) {
    hash = (hash * 31 + ch.charCodeAt(0)) >>> 0;
  });
  return RUN_COLORS[hash % RUN_COLORS.length];
}

export function avatar(name, delay) {
  return el("span", { class: "run-avatar", style: "background:" + colorFor(name) + ";" + delay },
    (name || "?").charAt(0).toUpperCase());
}

/* Two sources, on purpose: /api/sessions/{id}/topology says which Teams and Calls exist
 * (the shape, whether or not anything ran), the event fold says which of them
 * is executing right now. An older server without the endpoint degrades to
 * the event view, which shows only what has already run. */
export function runnerItems() {
  // Several isolated instances of one Team share its name: a live entry wins
  // over a finished one, or an idle instance that happens to come last in the
  // fold would hide the instance that is still executing.
  var liveTeams = {};
  var liveRunningTeams = {};
  var liveTeamsByName = {};
  runState.teams.forEach(function (team) {
    liveTeams[team.name] = team;
    if (team.status === "running") { liveRunningTeams[team.name] = team; }
    if (!liveTeamsByName[team.name]) { liveTeamsByName[team.name] = []; }
    liveTeamsByName[team.name].push(team);
  });
  Object.keys(liveRunningTeams).forEach(function (name) { liveTeams[name] = liveRunningTeams[name]; });

  var liveCalls = {};
  var liveRunningCalls = {};
  runState.agents.forEach(function (agent) {
    if (!agent.team || !agent.call) { return; }
    var key = agent.team + "\u0000" + agent.call;
    liveCalls[key] = agent;
    if (agent.status === "running") { liveRunningCalls[key] = agent; }
  });
  Object.keys(liveRunningCalls).forEach(function (key) { liveCalls[key] = liveRunningCalls[key]; });

  var visible = visibleTopologyTeams();
  if (!visible.length) {
    return { configured: false, teams: runState.teams, agents: runState.agents };
  }

  var teams = [];
  var agents = [];
  visible.forEach(function (team) {
    var live = liveTeams[team.name];
    var snapshotStatus = team.status || "never";
    var status = snapshotStatus;
    if (live && live.status === "running") { status = "running"; }
    // The topology snapshot is read once, when the page opens. An instance
    // that ended since then has its terminal event in the live fold, so a
    // snapshot that still says running must not outlive it: when the fold
    // knows this Team and none of its instances is running, it is not running.
    var entries = liveTeamsByName[team.name] || [];
    // Only a live event retires a snapshot reading: the record's own terminal
    // events describe a past round, not the one the snapshot is reporting.
    var liveEntries = entries.filter(function (entry) { return entry.live; });
    var foldIdle = liveEntries.length > 0 &&
      !entries.some(function (entry) { return entry.status === "running"; });
    if (foldIdle && status === "running") { status = "idle"; }
    // Call status is the merged one (topology + live fold), so the node's
    // "运行中：…" list and its instance count cannot come from a stale snapshot.
    var calls = (team.calls || []).map(function (call) {
      var liveCall = liveCalls[team.name + "\u0000" + call.name];
      var callStatus = (team.call_status && team.call_status[call.name]) || "never";
      if (liveCall && liveCall.status === "running") { callStatus = "running"; }
      // Same rule as the Team: once live events retired every instance of it,
      // a snapshot that still says this Call is running is stale.
      if (callStatus === "running" && foldIdle) {
        callStatus = (liveCall && liveCall.status) || "idle";
      }
      return {
        name: call.name, type: call.type || "agent", agent: call.agent || "", status: callStatus,
        dependsOn: call.depends_on || [], responsibility: call.responsibility || ""
      };
    });
    var runningCalls = calls.filter(function (call) {
      return call.status === "running";
    }).map(function (call) { return call.name; });
    var liveInstances = runState.teams.filter(function (entry) {
      return entry.name === team.name && entry.status === "running";
    }).length;
    teams.push({
      key: "cfg:" + team.name,
      name: team.name,
      team: "",
      status: status,
      lifecycle: team.lifecycle || "",
      canActivate: team.can_activate || [],
      entry: !!team.entry,
      instances: team.instances || 0,
      // A snapshot's running count is stale for the same reason; only a Team
      // that is running now keeps its count.
      runningInstances: status === "running"
        ? Math.max(team.running_instances || 0, liveInstances)
        : (snapshotStatus === "running" ? 0 : (team.running_instances || 0)),
      calls: calls,
      runningCalls: runningCalls
    });
    calls.forEach(function (call) {
      agents.push({
        key: "cfg:" + team.name + ":" + call.name,
        // The Call is the row; the agent it runs is a secondary label, shown
        // only when it differs.
        name: call.agent || call.name,
        call: call.name,
        callType: call.type,
        teamSessionKey: "cfg:" + team.name,
        status: call.status
      });
    });
  });
  return { configured: true, teams: teams, agents: agents };
}

/* This view answers "what is running now", not "what has run". Anything that
 * is not executing right now gets no label: a word like 空闲 or 未参与 reads as
 * a status of its own and turns a live board into a history list. */
export function runStatusLabel(status) {
  if (status === "running") { return "运行中"; }
  if (status === "failed") { return "失败"; }
  return "";
}

export function runDot(status) {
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
export function runGraphLayout(teams) {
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

export function renderRunEdges(layout) {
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
export var RUN_KINDS = { agent: "agent", judge: "judge", tool: "tool" };

export function callKind(call) {
  var type = String((call && call.type) || "agent").toLowerCase();
  return type || "agent";
}

export function kindLabel(kind) {
  return RUN_KINDS[kind] || kind;
}

function lifecycleLabel(lifecycle) {
  if (lifecycle === "shared") { return "共享"; }
  if (lifecycle === "isolated") { return "独立"; }
  return lifecycle;
}

/* The node's accessible name carries what the badge-less body no longer spells
 * out: which Calls are executing and whether the Team is shared or isolated. */
function runNodeTitle(team, runningCalls) {
  var calls = (team.calls || []).map(function (call) { return call.name; }).join(" · ");
  var body = team.status === "running" && runningCalls && runningCalls.length
    ? "运行中 " + runningCalls.join(" · ")
    : calls;
  var lifecycle = team.lifecycle ? lifecycleLabel(team.lifecycle) : "";
  return team.name + (lifecycle ? " · " + lifecycle : "") + (body ? "：" + body : "");
}

/* "2 agent · 1 judge" — the outline's answer to "who does this team dispatch
 * to", without drawing every member on the board. */
export function compositionLabel(calls) {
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
export function runToolbar(items, runningTeams, runningInstances, sessionState) {
  var bar = el("div", { class: "run-toolbar" });
  var busy = runningTeams.length > 0;
  // With no Team executing, the session may still be waiting on a person or
  // finishing work outside a Team turn; say what the rest of the page says.
  var live = busy || sessionState === "running";
  var statusText = busy
    ? "运行中 " + runningTeams.length + " 个 team" + (runningInstances > runningTeams.length
        ? " · " + runningInstances + " 个实例" : "")
    : sessionState === "waiting" ? "等待确认"
    : sessionState === "running" ? "执行中" : "";
  if (statusText) {
    bar.appendChild(el("span", { class: "run-status" + (live ? " live" : "") }, statusText));
  }

  var kinds = {};
  (items.teams || []).forEach(function (team) {
    (team.calls || []).forEach(function (call) { kinds[callKind(call)] = true; });
  });
  var kindList = Object.keys(kinds).sort();
  if (!kindList.length) { return bar; }
  var legend = el("span", { class: "run-legend" });
  kindList.forEach(function (kind) {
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
export var TEAM_NODE_W = 190;
export var TEAM_NODE_H = 58;
export var TEAM_GAP_X = 16;
export var TEAM_GAP_Y = 42;

export function teamLayout(calls) {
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
export function renderTeamEdges(layout) {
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

export function teamGraph(team, slot) {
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
    var kind = kindLabel(callKind(call));
    canvas.appendChild(el("div", {
      class: "run-node team-node" + (call.status === "running" ? " running" : ""),
      "data-call": call.name,
      title: call.responsibility || call.name,
      style: "left:" + spot.x + "px;top:" + spot.y + "px;width:" + TEAM_NODE_W +
        "px;height:" + TEAM_NODE_H + "px"
    },
      el("div", { class: "run-node-head" },
        el("span", { class: "run-kind k-" + callKind(call), title: kind, "aria-label": kind }),
        el("span", { class: "run-name" }, call.name),
        call.status === "running" ? el("span", { class: "run-badge run-parallel" }, "\u8fd0\u884c\u4e2d") : null),
      el("div", { class: "run-node-calls" }, detail)));
  });
  slot.appendChild(el("div", { class: "run-scroll" }, canvas));

  // Saying it out loud is the point: no edges means the engine schedules these
  // Calls together, and a picture with two unconnected boxes does not say why.
  // Edges already draw the dependencies, so only the parallel case is named.
  var waiting = calls.filter(function (call) { return (call.dependsOn || []).length; });
  if (!waiting.length) {
    slot.appendChild(el("div", { class: "team-caption" },
      "\u5e76\u884c\uff1a\u8fd9 " + calls.length + " \u4e2a call \u4e92\u4e0d\u7b49\u5f85\uff0c\u5f15\u64ce\u540c\u65f6\u8c03\u5ea6"));
  }
}

export function showTeamDetail(slot, team) {
  clear(slot);
  var close = el("button", { type: "button", class: "run-detail-close", "aria-label": "\u5173\u95ed" }, "\u00d7");
  close.addEventListener("click", function () { clear(slot); });
  var detail = el("div", { class: "run-detail" },
    el("div", { class: "run-detail-head" },
      el("span", { class: "run-detail-name" }, team.name),
      team.lifecycle ? el("span", { class: "run-badge" }, lifecycleLabel(team.lifecycle)) : null,
      team.entry ? el("span", { class: "run-badge run-entry-badge" }, "\u5165\u53e3") : null,
      close),
    team.goal ? el("div", { class: "run-detail-goal" }, team.goal) : null);
  teamGraph(team, detail);
  slot.appendChild(detail);
}

export function renderRunners() {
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

  wrap.appendChild(runToolbar(items, runningTeams, runningInstances,
    activeSessionID ? sessionRuntime(activeSessionID) : ""));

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
    var running = team.status === "running";
    // The name is the label that matters; entry is drawn as a thicker rail on
    // the left of the node instead of eating the row's width.
    var title = runNodeTitle(team, team.runningCalls);

    var node = el("div", {
      class: "run-node " + team.status + (team.entry ? " entry" : ""),
      "data-run-key": "cfg:" + team.name,
      "data-team": team.name,
      "data-entry": team.entry ? "1" : "0",
      title: title,
      "aria-label": title,
      style: "left:" + spot.x + "px;top:" + spot.y + "px;width:" + layout.nodeW +
        "px;height:" + layout.nodeH + "px;animation-delay:" +
        Math.min(enterIndex++ * 25, 200) + "ms"
    },
      el("div", { class: "run-node-head" },
        runDot(team.status),
        el("span", { class: "run-name" }, team.name),
        running && team.runningInstances > 1
          ? el("span", { class: "run-badge run-parallel", title: "并发的 isolated 实例数" },
              "×" + team.runningInstances)
          : null),
      el("div", { class: "run-node-calls" },
        running && team.runningCalls && team.runningCalls.length
          ? team.runningCalls.join(" · ")
          : compositionLabel(team.calls)));

    // The outline is teams; what a team is made of is one click away. A team
    // holds agents and judges and whatever else the Flow declares, and drawing
    // all of it on the board turned the picture into a paragraph.
    node.setAttribute("role", "button");
    node.setAttribute("tabindex", "0");
    // The node is reused across refreshes, so the handler reads the Team it
    // was last painted with instead of closing over the first render's copy.
    node.runTeam = team;
    node.addEventListener("click", function () { showTeamDetail(detail, node.runTeam); });
    node.addEventListener("keydown", function (event) {
      if (event.key !== "Enter" && event.key !== " ") { return; }
      event.preventDefault();
      showTeamDetail(detail, node.runTeam);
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

/* Repaints one already-drawn node from the latest Team reading. The node
 * itself stays in place: replacing it would replay the enter animation and
 * reset the detail slot on every streamed event. */
function paintRunNode(node, team, layout) {
  var spot = layout.position[team.name];
  var running = team.status === "running";
  node.runTeam = team;
  if (spot) {
    node.style.left = spot.x + "px";
    node.style.top = spot.y + "px";
    node.style.width = layout.nodeW + "px";
    node.style.height = layout.nodeH + "px";
  }
  var nextClass = "run-node " + team.status + (team.entry ? " entry" : "");
  if (node.className !== nextClass) { node.className = nextClass; }
  var title = runNodeTitle(team, team.runningCalls);
  node.setAttribute("title", title);
  node.setAttribute("aria-label", title);

  var dot = node.querySelector(".run-dot");
  if (dot) {
    var nextDot = "run-dot " + team.status;
    if (dot.className !== nextDot) { dot.className = nextDot; }
  }
  var body = node.querySelector(".run-node-calls");
  if (body) {
    body.textContent = running && team.runningCalls && team.runningCalls.length
      ? team.runningCalls.join(" · ")
      : compositionLabel(team.calls);
  }
  var badge = node.querySelector(".run-parallel");
  var wanted = running && team.runningInstances > 1 ? "×" + team.runningInstances : "";
  if (!wanted) {
    if (badge) { badge.remove(); }
    return;
  }
  if (badge) {
    badge.textContent = wanted;
    return;
  }
  var head = node.querySelector(".run-node-head");
  if (head) {
    head.appendChild(el("span", { class: "run-badge run-parallel", title: "并发的 isolated 实例数" }, wanted));
  }
}

/* Patches the board that is already on screen. Returns false when the shape
 * changed (a Team or an edge appeared or vanished), which needs a full redraw. */
function patchRunView(body) {
  var wrap = body.querySelector(".runboard");
  if (!wrap) { return false; }
  var canvas = wrap.querySelector(".run-canvas");
  var svg = wrap.querySelector(".run-links");
  if (!canvas || !svg) { return false; }
  var items = runnerItems();
  // Without a topology the board lists event entries by name, which need not be
  // unique: let the full redraw handle that shape.
  if (!items.configured || !items.teams.length) { return false; }
  var layout = runGraphLayout(items.teams);

  var nodes = {};
  var nodeList = canvas.querySelectorAll(".run-node");
  if (nodeList.length !== items.teams.length) { return false; }
  Array.prototype.forEach.call(nodeList, function (node) {
    nodes[node.getAttribute("data-run-key")] = node;
  });
  for (var index = 0; index < items.teams.length; index += 1) {
    if (!nodes["cfg:" + items.teams[index].name]) { return false; }
  }
  var drawable = layout.edges.filter(function (edge) {
    return layout.position[edge.from] && layout.position[edge.to];
  });
  var paths = svg.querySelectorAll(".run-edge");
  if (paths.length !== drawable.length) { return false; }

  var runningTeams = items.teams.filter(function (team) { return team.status === "running"; });
  var runningInstances = items.teams.reduce(function (sum, team) {
    return sum + (team.runningInstances || 0);
  }, 0);
  if (!runningInstances) { runningInstances = runningTeams.length; }

  var toolbar = wrap.querySelector(".run-toolbar");
  if (toolbar) {
    toolbar.replaceWith(runToolbar(items, runningTeams, runningInstances,
      activeSessionID ? sessionRuntime(activeSessionID) : ""));
  }
  canvas.style.width = layout.width + "px";
  canvas.style.height = layout.height + "px";
  var runningNames = {};
  runningTeams.forEach(function (team) { runningNames[team.name] = true; });
  drawable.forEach(function (edge, edgeIndex) {
    var nextClass = runningNames[edge.to] ? "run-edge active" : "run-edge";
    if (paths[edgeIndex].getAttribute("class") !== nextClass) {
      paths[edgeIndex].setAttribute("class", nextClass);
    }
  });
  items.teams.forEach(function (team) {
    paintRunNode(nodes["cfg:" + team.name], team, layout);
  });
  // The detail slot names a Team from the previous reading; it is dropped for
  // the same reason a redraw dropped it.
  var detail = wrap.querySelector(".run-detail-slot");
  if (detail) { clear(detail); }
  return true;
}

export function refreshRunView() {
  if (currentMode !== "run") { return; }
  var body = document.getElementById("record-body");
  if (!body) { return; }
  if (patchRunView(body)) { return; }
  clear(body);
  body.appendChild(renderRunners());
}

/* ---------- waterfall ---------- */
/* The tree shows hierarchy but not time: two teams running in parallel look
 * identical to two teams running one after another. This puts every team turn
 * and agent turn on a shared axis, so overlap is visible at a glance. */
export function collectSpans(events) {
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

/* A folded question ships its calls with the page and leaves their events
 * behind: the timeline reads the calls then, so a big session still has a
 * timeline instead of only the "never reached" list.
 *
 * A call names its Team turn in the id (`<team_turn>:<call>`), which is the
 * row the event path keys a Team bar on, so both sources draw the same shape. */
export function collectCallSpans(turns) {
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

  (turns || []).forEach(function (turn) {
    (turn.calls || []).forEach(function (call) {
      var id = call.id || "";
      if (!id) { return; }
      var team = call.team || "?";
      var cut = id.lastIndexOf(":");
      var teamTurn = cut > 0 ? id.slice(0, cut) : id;
      var start = call.started_at || "";
      var end = "";
      if (start && call.duration_ms > 0) {
        var startMS = Date.parse(start);
        if (!isNaN(startMS)) { end = new Date(startMS + call.duration_ms).toISOString(); }
      }
      /* A call that finished without a duration is still finished: marking it
       * running would say the work is going on when it is over. */
      var status = call.status || "";
      var finished = status !== "" && status !== "running";
      if (finished && !end) { end = start; }

      var teamSlot = slot(teamTurn, "team " + team);
      if (start && (!teamSlot.start || start < teamSlot.start)) { teamSlot.start = start; }
      if (end && (!teamSlot.end || end > teamSlot.end)) { teamSlot.end = end; }

      var callSlot = slot(id, team + " / " + (call.call_id || call.call_type || "call"));
      if (start && (!callSlot.start || start < callSlot.start)) { callSlot.start = start; }
      if (end && (!callSlot.end || end > callSlot.end)) { callSlot.end = end; }
      if (!finished) {
        callSlot.running = true;
        teamSlot.running = true;
      }
    });
  });

  return order;
}

/* recordSpans prefers the events — they carry every call the page loaded — and
 * fills in the calls whose events the page folded away. */
export function recordSpans(record) {
  var listed = collectSpans((record && record.events) || []);
  var seen = {};
  listed.forEach(function (span) { seen[span.id] = true; });
  collectCallSpans((record && record.turns) || []).forEach(function (span) {
    if (seen[span.id]) { return; }
    seen[span.id] = true;
    listed.push(span);
  });
  return listed;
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
export function visibleTopologyTeams() {
  var teams = (topologyState && topologyState.teams) || [];
  return teams.filter(function (team) { return team.reachable !== false; });
}

export function spanTeamName(span) {
  var label = span.label || "";
  if (label.indexOf("team ") === 0) { return label.slice(5).trim(); }
  var index = label.indexOf(" / ");
  return index > 0 ? label.slice(0, index) : "";
}

export function missingTopologyRows() {
  var visible = visibleTopologyTeams();
  if (!visible.length) { return []; }
  var spans = recordSpans(currentRecord);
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

export function renderWaterfall(record) {
  var wrap = el("div", { class: "waterfall" });
  var spans = recordSpans(record);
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
        el("span", { class: "wf-time" },
          elapsed(span.start, span.end) || (span.running ? "\u8fd0\u884c\u4e2d" : "\u2014"))));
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
export function renderTree(record) {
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

export function labelForNode(node) {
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

export function hideDescendants(tree, id, hidden) {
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

export function paintNodeDetail(container, node, record) {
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

/* loadFullPayload asks for one event's payload body: the record endpoint's
 * single-event page with fields=blob, which skips both the summary projection
 * and the 256KB cap. */
function loadFullPayload(event) {
  var sessionID = activeSessionID ||
    (currentRecord && currentRecord.session && (currentRecord.session.id || currentRecord.session)) || "";
  if (!sessionID) { return Promise.reject(new Error("session id is missing")); }
  /* One page after the event's own sequence: the record returns what was
   * appended after after_seq, so asking from seq-1 makes the event the first
   * candidate. The page holds one event because blob mode expands the body
   * inside this response's decode budget. */
  var path = "/api/sessions/" + encodeURIComponent(sessionID) + "/record?after_seq=" +
    Math.max(0, (event.seq || 1) - 1) + "&limit=1&fields=blob";
  return apiFetch(path).then(function (response) {
    if (!response.ok) { throw new Error("HTTP " + response.status); }
    return response.json();
  }).then(function (payload) {
    var events = (payload && payload.events) || [];
    var found = null;
    for (var i = 0; i < events.length; i += 1) {
      if (events[i] && events[i].seq === event.seq) { found = events[i]; break; }
    }
    if (!found) { throw new Error("没有拿到该事件"); }
    return found.payload || {};
  });
}

/* ---------- raw ---------- */
/* The raw view is rebuilt from scratch on every repaint (a session refresh
 * replaces the whole pane), so the filter text cannot live in the input alone:
 * it is kept here and put back into the fresh input of the same session. */
var rawFilter = { sessionID: "", query: "" };

export function renderRaw(record) {
  var events = record.events || [];
  if (rawFilter.sessionID !== activeSessionID) {
    rawFilter = { sessionID: activeSessionID, query: "" };
  }

  // 136 events is normal for one question: scanning them for the failed tool
  // call or the record publish is the actual work here, so the type filter and
  // a per-event copy sit above the table rather than behind a menu.
  var filter = el("input", {
    class: "raw-filter",
    type: "search",
    placeholder: "按 type 过滤，例如 tool_call / record / model_response",
    value: rawFilter.query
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
    var body = el("pre", null, JSON.stringify(payload, null, 2));
    var omitted = (event.omitted && event.omitted.length) ? event.omitted : (payload.omitted || []);
    var detailChildren = [el("summary", null, "payload"), body];
    if (omitted && omitted.length) {
      /* The summary projection left these fields out; they travel only when a
       * reader asks for the payload body (fields=blob). */
      var full = el("button", { type: "button", class: "payload-full" }, "查看完整 payload");
      full.addEventListener("click", function () {
        full.disabled = true;
        full.textContent = "加载中…";
        loadFullPayload(event).then(function (fullPayload) {
          body.textContent = JSON.stringify(fullPayload, null, 2);
          full.textContent = "已加载完整 payload";
        }).catch(function (error) {
          full.disabled = false;
          full.textContent = "加载失败：" + ((error && error.message) || String(error));
        });
      });
      detailChildren.push(el("div", { class: "payload-omitted" },
        "未下发字段：" + omitted.join(", "), full));
    }
    var row = el("tr", { id: "ev-" + event.seq },
      el("td", { class: "seq" }, String(event.seq)),
      el("td", { class: "sum" }, clock(event.created_at)),
      el("td", { class: "type" }, event.type),
      el("td", { class: "sum" },
        eventSummary(event),
        copy,
        el("details", null, detailChildren)));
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
  filter.addEventListener("input", function () {
    rawFilter.query = filter.value;
    applyFilter();
  });
  applyFilter();

  var wrap = el("div", { class: "raw-view" }, bar, table);
  if (rows.length === 0) {
    wrap.appendChild(el("div", { class: "empty" }, "这个会话没有事件。"));
  }
  return wrap;
}
