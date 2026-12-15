/* The running turn: one stream per open conversation, the frames it turns into
 * DOM, and the page chrome the stream keeps in step. */
import { el, tag } from "../core/dom.js";
import { elapsed, stamp } from "../core/format.js";
import { messageCopyButton, renderMarkdown } from "../core/render.js";

import { activeSessionID, activeTurns, askSlot, currentRecord, liveTurnViews, recallEpoch, setActiveTurns, setAskSlot, setLiveTurnViews, setRecallEpoch } from "../core/state.js";
import { followChat } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { applyRunEvent, refreshRunView } from "./board.js";
import { applyInterruptedState, bumpHeaderStat, reloadRecord } from "./record.js";
import { applyRowState, ensureSessionRow, refreshSidebar, rememberSession } from "./sidebar.js";
import { attachmentChips, buildTool, foldProcess, groupByTurn, markRecallable, modelReply, mountLiveTurn, multiTeam, reasoningText, refreshLiveGroups, renderAskInto, renderContributors, renderDeliveries, renderTurnOutcome, speakerLabel, syncRecallable, thinkingText, toolRun, toolSummary, turnAttachments } from "./turns.js";
import { app } from "../core/refs.js";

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

export function subscribeLive(sessionID, lastSeq, onEvent, onError) {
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
export function dropEmptyHint() {
  var hint = app.querySelector(".chat > .empty");
  if (hint) { hint.remove(); }
}

export function createLiveTurn(flowTurnID) {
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
export var sessionStream = null;

/* Live views for turns the record still had open when it was read. renderChat
 * builds them from the record; attachSessionStream takes them over and keeps
 * appending, so a turn that was already running keeps growing on screen. */

/* A turn is active from its started event to its terminal one. The stop
 * button follows this rather than the composer's sending state: a message
 * that was accepted but whose turn is still running must keep 停止 available. */
/* What the runtime last said about "is anything running here", keyed by
 * session. The event fold cannot answer it: a turn whose process died keeps its
 * started event and never gets a terminal one, so the fold calls it running
 * forever. Rendering happens more than once (tab switches, stream reconnects),
 * and each render re-primes that count — so the answer has to outlive the
 * render, not just correct it once. */
export var runningCache = {};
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

/* Marks whatever is still painted as running as stopped, without touching the
 * rest of the transcript. */
export function settleStoppedTurns() {
  Array.prototype.forEach.call(document.querySelectorAll(".turn.live"), function (turn) {
    turn.classList.remove("live");
    var status = turn.querySelector(".turn-status");
    if (!status) { return; }
    var span = status.querySelector(".turn-span");
    if (span) { span.textContent = "\u5df2\u8bf7\u6c42\u505c\u6b62"; }
    var now = status.querySelector(".turn-now");
    if (now) { now.hidden = true; now.textContent = ""; }
  });
  setActiveTurns(0);
  clearSendPending();
  syncTurnChrome();
}

export function markTurnActive(delta) {
  setActiveTurns(Math.max(0, activeTurns + delta));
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
export var pendingSend = false;
export var pendingSendTimer = 0;

export function markSendPending() {
  pendingSend = true;
  window.clearTimeout(pendingSendTimer);
  pendingSendTimer = window.setTimeout(function () { pendingSend = false; syncTurnChrome(); }, 15000);
  syncTurnChrome();
}

export function clearSendPending() {
  if (!pendingSend) { return; }
  pendingSend = false;
  window.clearTimeout(pendingSendTimer);
}

export function syncTurnChrome() {
  /* A stale fold must not outvote the runtime: if it says nothing is running,
   * nothing is, whatever the record still holds open. */
  if (activeSessionID && runningCache[activeSessionID] === false) { setActiveTurns(0); }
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

export function stopSessionStream() {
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
  setActiveTurns(0);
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
  setLiveTurnViews({});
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
      /* A call the record already lists gets its process inside its own row;
       * anything the record never summarised keeps the old bottom placement. */
      if (!mountLiveTurn(id, turns[id].box)) { container.appendChild(turns[id].box); }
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
      setRecallEpoch(recallEpoch + 1);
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
export var HISTORY_PAGE_TURNS = 10;
