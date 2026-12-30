/* The running turn: one stream per open conversation, the frames it turns into
 * DOM, and the page chrome the stream keeps in step. */
import { el } from "../core/dom.js";

import { activeSessionID, activeTaskKey, activeTurns, askSlot, currentRecord, recallEpoch, setActiveTurns, setAskSlot, setRecallEpoch, setTopologyState } from "../core/state.js";
import { followChat } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { applyRunEvent, refreshRunView } from "./board.js";
import { bumpHeaderStat, currentInterrupted, interruptedHint, markLiveCacheReported, refreshRecord, reloadRecord, retryFailedRecord } from "./record.js";
import { scheduleTaskRailRefresh } from "./tasks.js";
import { applyRowState, ensureSessionRow, noteSessionSeq, scheduleQuickPoll } from "./sidebar.js";
import { groupByTurn, markRecallable, refreshLiveGroups, renderAskInto, resolvePendingUserMessageForEvent, syncRecallable } from "./turns.js";
import { app } from "../core/refs.js";
import { onSessionRuntimeChange, sessionRuntime, setSessionRuntime } from "../core/runtime.js";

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
export function lastSeqOf(record) {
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
export function oldestSeqOf(events) {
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

/* The server writes a \`: ping\` comment frame every 15s on a followed stream.
 * A connection that dies half-open (the network dropped, a proxy cut the
 * socket) never errors and never ends, so the page sat on a dead stream with
 * no reconnect behind it. The threshold is well above the heartbeat and
 * compared against the clock, not counted in ticks: a hidden tab throttles its
 * timers, and a tick count would declare a live stream dead on return. */
export var STREAM_STALE_MS = 40000;
export var STREAM_WATCHDOG_MS = 5000;

export function subscribeSSE(path, lastSeq, onEvent, onError, onEnd, onActivity) {
  var controller = new AbortController();
  var stopped = false;
  var timedOut = false;
  var lastFrameAt = Date.now();
  var watchdog = 0;
  function stopWatchdog() {
    if (!watchdog) { return; }
    clearInterval(watchdog);
    watchdog = 0;
  }
  function touch() {
    lastFrameAt = Date.now();
    if (!stopped && onActivity) { onActivity(); }
  }
  watchdog = setInterval(function () {
    if (stopped || timedOut) { return; }
    if (Date.now() - lastFrameAt <= STREAM_STALE_MS) { return; }
    /* Abort the fetch, then report the timeout straight to onError: the catch
     * below treats stopped and AbortError as a deliberate close and would
     * swallow it, leaving the stream dead with no reconnect. */
    timedOut = true;
    stopWatchdog();
    controller.abort();
    if (onError) { onError(new Error("stream timeout")); }
  }, STREAM_WATCHDOG_MS);
  var init = { signal: controller.signal };
  if (lastSeq !== null && lastSeq !== undefined) {
    init.headers = { "Last-Event-ID": String(lastSeq) };
  }
  apiFetch(path, init)
    .then(function (response) {
      if (!response.ok || !response.body) {
        var error = new Error("HTTP " + response.status);
        error.status = response.status;
        throw error;
      }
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
          /* Any byte counts as life, not only a complete event frame: the
           * heartbeat is a \`: ping\` comment and has no data line. */
          touch();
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
      return pump().then(function () {
        stopWatchdog();
        if (!stopped && !timedOut && onEnd) { onEnd(); }
      });
    })
    .catch(function (error) {
      stopWatchdog();
      if (stopped || timedOut) { return; }
      if (error && error.unauthorized) { return; }
      if (error && error.name === "AbortError") { return; }
      if (onError) { onError(error); }
    });
  return function () { stopped = true; stopWatchdog(); controller.abort(); };
}

export function subscribeLive(sessionID, lastSeq, onEvent, onError, onEnd, onActivity) {
  return subscribeSSE("/api/sessions/" + encodeURIComponent(sessionID) + "/stream?follow=1",
    lastSeq || 0, onEvent, onError, onEnd, onActivity);
}

/* The "this is a new conversation" line is drawn only while there are no turns.
 * Turns arrive later over the stream, not through a redraw, so the hint has to
 * be dropped by whoever appends the first one — otherwise it sits above the
 * conversation the reader just started. */
export function dropEmptyHint() {
  var hint = app.querySelector(".chat > .empty");
  if (hint) { hint.remove(); }
}

/* The transcript follows the session while the page is open.
 *
 * Subscribing only for the duration of one POST covers the turn the reader
 * sent and nothing else: a dispatched team comes back minutes later, and a
 * scheduled wake-up has no request behind it at all, so those turns landed in
 * the log with the page showing nothing new until a reload. */
export var sessionStream = null;

/* A turn is active from its started event to its terminal one. The stop
 * button follows this rather than the composer's sending state: a message
 * that was accepted but whose turn is still running must keep 停止 available. */
export var openTeamTurns = {};
export var RUNNING_HINT = "\u6b63\u5728\u6267\u884c\u2026";

/* The stop button and the running hint follow the turn, not the composer's
 * sending state: an accepted message frees the composer at once, while the
 * turn it started may run for minutes. */
/* A flow turn ends exactly once, through session.turn.ended: stop_reason
 * says how, awaiting says who it is waiting for. There is no second name to
 * remember. */
export function isTurnEndType(type) {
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
export function openTurnIds(events) {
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

export function turnsOpenIn(events) {
  return Object.keys(openTurnIds(events)).length > 0;
}

/* Background Team rounds run outside a user FlowTurn: a dispatched Team starts
 * its own team_turn.started and ends it later, without a session.turn.started.
 * Counting those open turns is what lets the composer and the page agree that
 * a Team is still executing. */
export function teamTurnKey(event) {
  if (!event) { return ""; }
  if (event.team_turn_id) { return event.team_turn_id; }
  if (event.flow_turn_id) { return event.flow_turn_id + ":" + (event.team_id || ""); }
  return "";
}

export function openTeamTurnIds(events) {
  var open = {};
  (events || []).forEach(function (event) {
    if (!event || !event.type) { return; }
    var key = teamTurnKey(event);
    if (!key) { return; }
    if (event.type === "session.team_turn.started") { open[key] = true; return; }
    if (event.type === "session.team_turn.ended") { delete open[key]; }
  });
  return open;
}

export function teamTurnsOpen() {
  return Object.keys(openTeamTurns).length > 0;
}

export function clearOpenTeamTurns() {
  openTeamTurns = {};
}

/* Marks whatever is still painted as running as stopped, without touching the
 * rest of the transcript. */
export function settleStoppedTurns() {
  Array.prototype.forEach.call(document.querySelectorAll(".cs-state.run"), function (node) {
    node.textContent = "\u5df2\u8bf7\u6c42\u505c\u6b62";
    node.classList.remove("run");
    node.classList.add("warn");
  });
  Array.prototype.forEach.call(document.querySelectorAll(".cs-running"), function (node) {
    node.classList.remove("cs-running");
    node.removeAttribute("data-started");
  });
  openTeamTurns = {};
  setActiveTurns(0);
  if (activeSessionID) { setSessionRuntime(activeSessionID, "done"); }
  syncTurnChrome();
}

export function markTurnActive(delta) {
  setActiveTurns(Math.max(0, activeTurns + delta));
  /* The turn's own event has arrived, so the page no longer has to stand in
     for it. */
  if (delta > 0 && activeSessionID) { setSessionRuntime(activeSessionID, "running"); }
  syncTurnChrome();
}

export function markSendPending() {
  if (activeSessionID) { setSessionRuntime(activeSessionID, "running"); }
  syncTurnChrome();
}

/* Paints sessionRuntime(activeSessionID) onto the page chrome: the classes the
 * stylesheet switches on, the status pill text and the composer status line. */
export function syncTurnChrome() {
  var state = activeSessionID ? (sessionRuntime(activeSessionID) || "done") : "done";
  var active = state === "running";
  document.body.classList.toggle("turn-active", active);
  document.body.classList.toggle("turn-waiting", state === "waiting");
  document.body.classList.toggle("turn-interrupted", state === "interrupted");
  var pill = document.querySelector(".live-pill");
  if (pill) {
    pill.textContent = state === "interrupted" ? "\u5df2\u4e2d\u65ad"
      : state === "waiting" ? "\u7b49\u5f85\u786e\u8ba4" : "\u6267\u884c\u4e2d";
  }
  // The hint shares the status line with attachment and send errors, so only
  // clear the text this function wrote.
  var status = document.querySelector(".composer-status");
  if (!status) { return; }
  if (active) {
    status.textContent = RUNNING_HINT;
    status.dataset.turnHint = "1";
  } else if (state === "waiting") {
    status.textContent = "\u7b49\u5f85\u786e\u8ba4\u2026";
    status.dataset.turnHint = "1";
  } else if (state === "interrupted") {
    var interrupted = currentInterrupted();
    status.textContent = interrupted ? interruptedHint(interrupted) : "\u6267\u884c\u88ab\u4e2d\u65ad";
    status.dataset.turnHint = "1";
  } else if (status.dataset.turnHint) {
    status.textContent = "";
    delete status.dataset.turnHint;
  }
}

/* A runtime state written by any source (list poll, recovery answer, stream
 * event) repaints the chrome when it belongs to the session on screen. */
onSessionRuntimeChange(function (sessionID) {
  if (!sessionID || sessionID !== activeSessionID) { return; }
  syncTurnChrome();
  refreshRunView();
});

var taskRefreshTimer = 0;

export function stopSessionStream() {
  if (taskRefreshTimer) { clearTimeout(taskRefreshTimer); taskRefreshTimer = 0; }
  if (sessionStream) { sessionStream.stop(); sessionStream = null; }
}

export function attachSessionStream(body) {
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
  if (!sessionID) { return; }

  var known = {};   // flow turns already rendered from the record
  groupByTurn(currentRecord.events || []).forEach(function (turn) { known[turn.id] = true; });
  /* Flow turns the task view already knows about, so an event from another
   * task (or the shared entry) does not trigger a re-read of this one. */
  var taskTurns = {};
  if (activeTaskKey && currentRecord) {
    (currentRecord.events || []).forEach(function (event) {
      if (event && event.flow_turn_id) { taskTurns[event.flow_turn_id] = true; }
    });
    ((currentRecord.task && currentRecord.task.turn_roots) || []).forEach(function (id) {
      if (id) { taskTurns[id] = true; }
    });
  }
  function taskEventRelevant(event) {
    var task = currentRecord && currentRecord.task;
    if (!task) { return true; }
    var instances = task.instances || [];
    if (event.team_session_id && instances.indexOf(event.team_session_id) >= 0) { return true; }
    var payload = event.payload || {};
    if (payload.task_key === activeTaskKey) { return true; }
    var teamSession = payload.team_session || {};
    if (teamSession.task_key === activeTaskKey) { return true; }
    var message = payload.message || {};
    if (message.payload && message.payload.task_key === activeTaskKey) { return true; }
    if (event.flow_turn_id && taskTurns[event.flow_turn_id]) { return true; }
    /* A pause or an approval is what keeps the composer's card and the stop
     * control current while the task runs; a recall changes which turns exist,
     * which only the server's projection can answer. */
    if (event.type === "session.agent_turn.idle" ||
        event.type === "session.approval.requested" ||
        event.type === "session.approval.resolved" ||
        event.type === "session.turn.recalled") { return true; }
    /* A new user message can open a new root of this task; the events of the
     * instance itself follow with its team_session_id. */
    return event.type === "session.turn.started" || event.type === "session.turn.ended";
  }
  // Rebuilding the stream re-derives the counter from the record. Without
  // this reset, switching views back and forth would stack counts and leave
  // the stop button on after the turn ended.
  setActiveTurns(0);
  // A turn that was already running when the page loaded will not emit
  // another started event — its started is in the record — so the counter is
  // primed from the record. Terminal statuses mean the session is over, and so
  // does an interrupted session whose recovery answer says nothing is running:
  // its open events are leftovers, not work in flight. idle is not over: it is
  // also written while a dispatched Team still runs in the background.
  var interrupted = sessionRuntime(sessionID) === "interrupted";
  var sessionOver = sessionStatus === "completed" || sessionStatus === "failed" ||
    sessionStatus === "cancelled" || interrupted;
  var openIds = Object.keys(openTurnIds(currentRecord.events || []));
  openTeamTurns = sessionOver ? {} : openTeamTurnIds(currentRecord.events || []);
  if (!sessionOver) {
    openIds.forEach(function () { markTurnActive(1); });
    if (openIds.length > 0 || teamTurnsOpen()) { setSessionRuntime(sessionID, "running"); }
  }
  syncTurnChrome();
  var lastSeq = Math.max(currentRecord.latest_seq || 0, lastSeqOf(currentRecord));
  noteSessionSeq(sessionID, lastSeq);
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
  /* A Team that appears after the page opened is absent from the topology
   * snapshot the first screen carried, and the run board draws only what that
   * snapshot names. Structure events are what can add one; they re-read the
   * graph once the burst settles, without touching the transcript. */
  var topologyRefreshTimer = 0;
  var topologyRefreshInFlight = false;
  var topologyRefreshPending = false;
  function refreshSessionTopology() {
    if (topologyRefreshInFlight) { topologyRefreshPending = true; return; }
    var capturedRecord = currentRecord;
    if (!capturedRecord) { return; }
    topologyRefreshInFlight = true;
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/topology")
      .then(function (response) { return response.ok ? response.json() : null; })
      .then(function (topology) {
        if (!topology || activeSessionID !== sessionID || currentRecord !== capturedRecord) { return; }
        setTopologyState(topology);
        capturedRecord.topology = topology;
        refreshRunView();
      })
      .catch(function () { /* the board keeps the snapshot it has */ })
      .then(function () {
        topologyRefreshInFlight = false;
        if (!topologyRefreshPending) { return; }
        topologyRefreshPending = false;
        refreshSessionTopology();
      });
  }
  function scheduleTopologyRefresh() {
    if (topologyRefreshTimer) { return; }
    topologyRefreshTimer = setTimeout(function () {
      topologyRefreshTimer = 0;
      if (activeSessionID !== sessionID || activeTaskKey) { return; }
      refreshSessionTopology();
    }, 700);
  }
  /* A task view refreshes from the server rather than guessing which streamed
   * events belong to the task; a stream writes many events per second, so the
   * re-read waits for a quiet gap. */
  function scheduleTaskRefresh(sessionID) {
    if (taskRefreshTimer) { return; }
    taskRefreshTimer = setTimeout(function () {
      taskRefreshTimer = 0;
      if (activeSessionID !== sessionID || !activeTaskKey) { return; }
      refreshRecord(sessionID);
    }, 700);
  }
  function isTerminalTurn(type) { return isTurnEndType(type); }
  function settleTurn(id, event) {
    if (settled[id]) { return; }
    settled[id] = true;
    markTurnActive(-1);
    if (activeTurns > 0 || teamTurnsOpen()) {
      setSessionRuntime(sessionID, "running");
    } else {
      // Awaiting a permission answer is a state of its own; awaiting the
      // engine's own tool work keeps it running. Everything else is at rest,
      // and a question waiting for a person is confirmed by the server answer.
      var awaiting = String(((event && event.payload) || {}).awaiting || "");
      if (awaiting === "tool") { setSessionRuntime(sessionID, "running"); }
      else if (awaiting === "approval") { setSessionRuntime(sessionID, "waiting"); }
      else { setSessionRuntime(sessionID, "done"); }
    }
    syncTurnChrome();
    scheduleQuickPoll();
  }

  function onEvent(event) {
    if (!event || !event.type) { return; }
    retry = 1000;
    retryFailedRecord(sessionID);
    /* A reconnect replays from the cursor (the server reads the JSONL log
     * after Last-Event-ID); an event at or below the cursor is already folded
     * and must not be applied twice. */
    if (typeof event.seq === "number" && event.seq <= lastSeq) { return; }
    if (typeof event.seq === "number" && event.seq > lastSeq) {
      lastSeq = event.seq;
      noteSessionSeq(sessionID, lastSeq);
    }
    resolvePendingUserMessageForEvent(sessionID, event);
    /* The task rail, the ask card and the stop control belong to the session,
     * not to one transcript view: these events keep them current whether the
     * reader is in the whole conversation or in a task focus.
     *
     * A background Team turn has no session.turn.started of its own: it is the
     * "running" witness while its caller looks idle. Track it explicitly so
     * the composer offers stop and the row stays running. */
    if (event.type === "session.team_turn.started" || event.type === "session.team_turn.ended") {
      var teamKey = teamTurnKey(event);
      if (teamKey) {
        if (event.type === "session.team_turn.started") {
          openTeamTurns[teamKey] = true;
          setSessionRuntime(sessionID, "running");
        } else {
          delete openTeamTurns[teamKey];
          if (activeTurns <= 0 && !teamTurnsOpen()) {
            setSessionRuntime(sessionID, "done");
            scheduleQuickPoll();
          }
        }
        syncTurnChrome();
      }
    }
    /* Only structure moves the task rows (an instance being created or
     * updated, a turn starting or ending); every streamed tool call does not
     * need the list folded again. */
    if (event.type === "session.team_turn.started" || event.type === "session.team_turn.ended" ||
        event.type === "session.team_session.created" || event.type === "session.team_session.updated" ||
        event.type === "session.turn.started" || event.type === "session.turn.ended") {
      scheduleTaskRailRefresh(sessionID);
    }
    /* The row's state comes from the list's answer — pushed by the workspace
     * stream, or polled compactly when that stream is unavailable. Asking for
     * it here is only what makes the fallback prompt. */
    if (event.type === "session.approval.resolved" || event.type === "session.approval.requested" ||
        event.type === "session.turn.ended" || event.type === "session.team_turn.ended") {
      scheduleQuickPoll();
    }
    /* In a task view the transcript is the server's filtered projection of
     * this task's thread: streamed events are not pushed into it directly, the
     * page is re-read once the burst settles. The running chrome still follows
     * the stream so the stop control does not go quiet while the task works. */
    if (activeTaskKey) {
      if (event.type === "session.turn.started" && !known[event.flow_turn_id]) {
        markTurnActive(1);
        ensureSessionRow(sessionID);
        applyRowState(sessionID, "running");
      } else if (event.type === "session.turn.ended") {
        settleTurn(event.flow_turn_id, event);
      }
      /* The run board folds the same live events here as on the whole
       * conversation: only this task's events may move a task-scoped board. */
      if (taskEventRelevant(event)) {
        if (applyRunEvent(event)) { refreshRunView(); }
        scheduleTaskRefresh(sessionID);
      }
      return;
    }
    /* On the whole conversation the graph is the only source of Team nodes the
     * snapshot predates: a Team starting a turn or a session is created may
     * not be in it yet, so the next repaint has to consult a fresh snapshot. */
    if (event.type === "session.team_turn.started" || event.type === "session.team_turn.ended" ||
        event.type === "session.team_session.created") {
      scheduleTopologyRefresh();
    }
    /* The header totals are frozen at the record snapshot; fold in what the
     * stream adds from here on, same sources the snapshot is computed from. */
    if (event.type === "session.turn.started") {
      var startedOrigin = ((event.payload || {}).turn || {}).origin || "user";
      if (startedOrigin === "" || startedOrigin === "user") { bumpHeaderStat("turns", 1); }
    } else if (event.type === "session.agent.model_response") {
      var liveUsage = (event.payload || {}).usage || {};
      bumpHeaderStat("input", liveUsage.prompt_tokens || 0);
      bumpHeaderStat("output", liveUsage.completion_tokens || 0);
      /* The same hit count arrives under one name or the other, so each name
       * keeps its own total and the card takes the larger one. */
      bumpHeaderStat("cacheHitPrompt", liveUsage.prompt_cache_hit_tokens || 0);
      bumpHeaderStat("cacheHitRead", liveUsage.cache_read_input_tokens || 0);
      bumpHeaderStat("cacheMiss", liveUsage.prompt_cache_miss_tokens || 0);
      /* cache_reported is the Go projection (TokenUsage.CacheHitRate, including
       * the legacy fallback), so the page reads it rather than re-deriving it. */
      markLiveCacheReported(liveUsage.cache_reported === true);
    } else if (event.type === "session.tool_call.started") {
      bumpHeaderStat("tools", 1);
    }
    /* Keep the loaded record in step: switching mode re-renders from it, and
     * resuming the stream uses its last seq. */
    if (currentRecord) { (currentRecord.events = currentRecord.events || []).push(event); }
    /* The open question's header (which sessions are working, for how long) is
     * derived from the record, so it is repainted from it as events land. */
    refreshLiveGroups();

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
        setAskSlot(el("div", { class: "ask-slot" }));
        var composerBox = document.querySelector(".composer");
        if (composerBox && composerBox.parentElement) {
          composerBox.parentElement.insertBefore(askSlot, composerBox);
        }
      }
      renderAskInto(askSlot, currentRecord);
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
      setRecallEpoch(recallEpoch + 1);
      markRecallable("");
    }

    /* The run board learns from team/agent session events, which do not all
     * carry a flow turn id; fold them in before the turn-id gate so the board
     * is not blind to session-level updates. Repaint only when the board's
     * state actually moved: model/tool chatter would otherwise rebuild the run
     * view on every event. */
    var runChanged = applyRunEvent(event);
    var id = event.flow_turn_id;
    /* Notices that belong to no turn (session.created, mailbox enqueued and
     * claimed) used to fall back to the id "flow" and open a card of their
     * own: an empty "flow 运行中…" block above the turn that followed. */
    if (!id) {
      if (runChanged) { refreshRunView(); }
      return;
    }
    /* Every block repaints from the record on streamed events, so the turn
     * itself needs nothing here but the page chrome that follows it. */
    if (event.type === "session.turn.started" && !known[id]) {
      markTurnActive(1);
      ensureSessionRow(sessionID);
      applyRowState(sessionID, "running");
    }
    if (isTerminalTurn(event.type)) {
      settleTurn(id, event);
      syncRecallable(sessionID, lastSeq);
      /* The terminal event changes the session runtime the run toolbar reads;
       * skipping this left the board showing the old running state until the
       * next event or a view switch. */
      refreshRunView();
    } else if (runChanged) {
      refreshRunView();
    }
    followChat();
  }

  var lastActivityAt = Date.now();
  var retryTimer = 0;
  var streamEnded = false;

  /* Any frame, heartbeat included, is proof the stream is alive: it resets the
   * backoff so a reconnect after a long silence does not stall for the 15s
   * ceiling raised by an earlier outage. */
  function onActivity() {
    lastActivityAt = Date.now();
    retry = 1000;
  }

  function reconnect() {
    if (stopped || parked) { return; }
    streamEnded = true;
    if (retryTimer) { return; }
    retryTimer = setTimeout(function () {
      retryTimer = 0;
      if (stopped || parked) { return; }
      retry = Math.min(retry * 2, 15000);
      connect();
    }, retry);
  }

  function connect() {
    if (stopped || parked) { return; }
    streamEnded = false;
    lastActivityAt = Date.now();
    // One stream at a time: a retry timer that fired before the tab was
    // parked would otherwise land a second connection next to the resumed one.
    if (stopFn) { stopFn(); }
    // Reconnect on a clean EOF too: a followed stream that the server closes
    // (a dropped slow subscriber, a proxy cutting an idle one) is not an error,
    // but without this the page stays disconnected until a reload.
    stopFn = subscribeLive(sessionID, lastSeq, onEvent, reconnect, reconnect, onActivity);
  }

  /* Back online: a stream that went quiet with the network is half-open and
   * will not error on its own, so reconnect when it is past the stale window or
   * already ended. A live stream is left alone. */
  function onOnline() {
    if (stopped || parked) { return; }
    if (!streamEnded && Date.now() - lastActivityAt <= STREAM_STALE_MS) { return; }
    if (retryTimer) { clearTimeout(retryTimer); retryTimer = 0; }
    retry = 1000;
    connect();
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
  window.addEventListener("online", onOnline);
  document.addEventListener("visibilitychange", onVisibilityChange);
  connect();

  sessionStream = {
    stop: function () {
      stopped = true;
      window.removeEventListener("online", onOnline);
      document.removeEventListener("visibilitychange", onVisibilityChange);
      if (hiddenTimer) { clearTimeout(hiddenTimer); hiddenTimer = 0; }
      if (retryTimer) { clearTimeout(retryTimer); retryTimer = 0; }
      if (topologyRefreshTimer) { clearTimeout(topologyRefreshTimer); topologyRefreshTimer = 0; }
      if (stopFn) { stopFn(); }
    }
  };
}

/* ---------- chat ---------- */
/* Turns per history page. The server decides how much of each turn to send;
 * this is how many questions one request asks for. */
export var HISTORY_PAGE_TURNS = 10;
