/* A turn drawn once it is on disk: messages, tools, folded processes, delivery
 * and recall, approvals, and the chat the record page paints. */
import { clear, el, icon, tag, text } from "../core/dom.js";
import { cacheHitPercent, cacheRate, clock, elapsed, stamp, tokenCount } from "../core/format.js";
import { copyText, messageCopyButton, paintCode, renderCode, renderMarkdown } from "../core/render.js";
import { languageForPath, parseJsonText } from "../core/code.js";
import { shell } from "../core/refs.js";
import { activeSessionID, activeTaskKey, askSlot, currentMode, currentRecord, recallEpoch, setAskSlot } from "../core/state.js";
import { followChat, recordPane } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { humanSize, writeDraft } from "./composer.js";
import { HISTORY_PAGE_TURNS, dropEmptyHint, oldestSeqOf } from "./live.js";
import { answerBar, syncAnswerBar } from "./answer-bar.js";
import { openPreview, previewBaseName } from "./preview.js";
import { currentInterrupted, fetchRecordPage, loadTurnEvents, mergeRecordEvents, recordSessionID, reloadRecord, rememberHistory, syncRefreshNotice } from "./record.js";
import { groupStats, indexSessions, markRedelivered, progressAndAnswer, questionGroups, sessionOfEvent, teamTurnIndex, verdictOf } from "./session-tree.js";
import { isMetaSession } from "./sidebar.js";

/* ---------- pause requests ---------- */
/* The page selects sessions by click, not by URL, so the id has to be kept
 * while a record is on screen: the streaming path redraws the card after the
 * URL has stopped mentioning it. */

/* Optimistic user messages: drawn as soon as the server accepts the send and
 * removed when the turn or injection carrying the same text arrives. A send
 * otherwise waits for the session stream, which lags behind the POST or may
 * not be connected at all. */
var pendingUserMessages = {};

export function addPendingUserMessage(sessionID, text) {
  if (!sessionID || !text) { return; }
  var list = pendingUserMessages[sessionID] || (pendingUserMessages[sessionID] = []);
  list.push({ text: String(text), at: new Date().toISOString() });
  syncPendingUserMessages(sessionID);
}

export function resolvePendingUserMessage(sessionID, text) {
  var list = pendingUserMessages[sessionID];
  if (!list || !list.length) { return; }
  if (!text) {
    delete pendingUserMessages[sessionID];
  } else {
    var index = -1;
    for (var position = 0; position < list.length; position += 1) {
      if (list[position].text === String(text)) { index = position; break; }
    }
    if (index < 0) { index = 0; }
    list.splice(index, 1);
    if (!list.length) { delete pendingUserMessages[sessionID]; }
  }
  syncPendingUserMessages(sessionID);
}

export function resolvePendingUserMessageForEvent(sessionID, event) {
  if (!event || !event.type) { return; }
  var payload = event.payload || {};
  if (event.type === "session.turn.started") {
    var started = payload.input || ((payload.turn || {}).input) || "";
    if (started) { resolvePendingUserMessage(sessionID, started); }
    return;
  }
  if (event.type === INJECTED_EVENT) {
    var injected = String(payload.input || "");
    if (injected) { resolvePendingUserMessage(sessionID, injected); }
  }
}

function pendingUserNode(item) {
  return el("div", { class: "msg from-user pending" },
    el("div", { class: "who" }, "\u4f60", stamp(item.at)),
    el("div", { class: "body markdown" }, renderMarkdown(item.text)));
}

function appendPendingUserMessages(host, sessionID) {
  var list = pendingUserMessages[sessionID];
  if (!host || !list || !list.length) { return; }
  var holder = el("div", { class: "chat-pending" });
  list.forEach(function (item) { holder.appendChild(pendingUserNode(item)); });
  host.appendChild(holder);
}

function syncPendingUserMessages(sessionID) {
  var host = document.querySelector(".chat");
  if (!host) { return; }
  var current = recordSessionID(currentRecord) || currentSessionID();
  var target = sessionID || current;
  if (current && target && target !== current) { return; }
  var old = host.querySelector(".chat-pending");
  if (old && old.parentNode) { old.parentNode.removeChild(old); }
  appendPendingUserMessages(host, current);
}

export function currentSessionID() {
  if (activeSessionID) { return activeSessionID; }
  var match = /[?&]session=([^&]+)/.exec(window.location.search || "");
  return match ? decodeURIComponent(match[1]) : "";
}

/* A turn that stopped to ask leaves its request where the server answers it
 * (pending_input), or in the checkpoint for sessions recorded before that
 * field existed. The text of the question also appears in the reply, but only
 * this structure says what is answerable, so the card is never built by
 * parsing a reply. */
export function pendingRequest(record) {
  if (record && record.pending_input) { return record.pending_input; }
  var events = (record && record.events) || [];
  var latest = null;
  var answered = false;
  events.forEach(function (event) {
    if (event.type === "session.agent_turn.idle") {
      var call = (event.payload && event.payload.call_result) || {};
      var checkpoint = call.checkpoint || {};
      if (call.status === "waiting_input" && checkpoint.pending_input) {
        latest = { seq: event.seq, pending: checkpoint.pending_input };
        answered = false;
      }
      return;
    }
    if (latest && event.type === "session.turn.started" && event.seq > latest.seq) {
      answered = true;
    }
  });
  return latest && !answered ? latest.pending : null;
}

/* An answer travels as an ordinary message: the tool is a pause request, not a
 * form endpoint, so the next turn reads it the way it reads any other input. */
export function pendingCard(record) {
  var pending = pendingRequest(record);
  if (!pending) { return null; }
  var sessionID = (record && record.session && record.session.id) || currentSessionID();
  if (!sessionID) { return null; }

  var wrap = el("div", { class: "ask-card" });
  if (pending.header) { wrap.appendChild(el("div", { class: "ask-header" }, pending.header)); }
  wrap.appendChild(el("div", { class: "ask-question" }, pending.question || ""));

  var answer = {};
  var body = el("div", { class: "ask-body" });

  (pending.fields || []).forEach(function (field) {
    var name = field.name;
    var id = "ask-" + name;
    var label = el("label", { class: "ask-field", for: id },
      el("span", { class: "ask-label" }, name + (field.required ? " *" : "")));
    if (field.description) { label.appendChild(el("span", { class: "ask-hint" }, field.description)); }

    var type = field.type || "string";
    var control;
    if (type === "enum") {
      control = el("select", { id: id, class: "ask-input" },
        el("option", { value: "" }, "\u8bf7\u9009\u62e9"),
        (field.options || []).map(function (option) {
          return el("option", { value: option }, option);
        }));
      control.value = field.default || "";
      control.addEventListener("change", function () { answer[name] = control.value; });
    } else if (type === "boolean") {
      control = el("input", { id: id, type: "checkbox", class: "ask-check" });
      control.checked = field.default === "true";
      control.addEventListener("change", function () { answer[name] = control.checked ? "true" : "false"; });
    } else {
      control = el("input", {
        id: id,
        class: "ask-input",
        type: type === "number" ? "number" : "text",
        value: field.default || ""
      });
      control.addEventListener("input", function () { answer[name] = control.value; });
    }
    if (field.default) {
      answer[name] = type === "boolean" ? (field.default === "true" ? "true" : "false") : field.default;
    }
    label.appendChild(control);
    body.appendChild(label);
  });

  var options = pending.options || [];
  if (options.length) {
    var multi = !!pending.multi_select;
    var picked = [];
    answer.__options = picked;
    options.forEach(function (option) {
      var button = el("button", { type: "button", class: "ask-option", "data-value": option },
        el("span", { class: "ask-option-mark" }, option.charAt(0).toUpperCase()),
        el("span", null, option));
      button.addEventListener("click", function () {
        if (multi) {
          var at = picked.indexOf(option);
          if (at >= 0) { picked.splice(at, 1); } else { picked.push(option); }
          button.setAttribute("aria-pressed", at >= 0 ? "false" : "true");
        } else {
          picked.length = 0;
          picked.push(option);
          Array.prototype.forEach.call(body.querySelectorAll(".ask-option"), function (other) {
            other.setAttribute("aria-pressed", other === button ? "true" : "false");
          });
        }
      });
      body.appendChild(button);
    });
    if (multi) { body.appendChild(el("div", { class: "ask-hint" }, "\u53ef\u591a\u9009")); }
  }
  wrap.appendChild(body);

  var status = el("div", { class: "ask-status" });
  var submit = el("button", { type: "button", class: "ask-submit" }, "\u63d0\u4ea4");
  submit.addEventListener("click", function () {
    var lines = [];
    var pickedOptions = answer.__options || [];
    if (pickedOptions.length) { lines.push(pickedOptions.join("\u3001")); }
    Object.keys(answer).forEach(function (name) {
      if (name.indexOf("__") === 0) { return; }
      var value = answer[name];
      if (value === "" || value === undefined) { return; }
      lines.push(name + ": " + value);
    });
    if (!lines.length) {
      status.textContent = "\u5148\u9009\u4e00\u9879\u6216\u586b\u4e00\u4e2a\u503c\u3002";
      return;
    }
    submit.disabled = true;
    status.textContent = "\u63d0\u4ea4\u4e2d\u2026";
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/turns", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ input: lines.join("\n") })
    })
      .then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      })
      .then(function () {
        status.textContent = "\u5df2\u63d0\u4ea4";
        wrap.classList.add("ask-done");
        Array.prototype.forEach.call(wrap.querySelectorAll("button, input, select"), function (control) {
          control.disabled = true;
        });
      })
      .catch(function (error) {
        submit.disabled = false;
        status.textContent = "\u63d0\u4ea4\u5931\u8d25\uff1a" + (error.message || error);
      });
  });
  /* Status first, buttons last: the status carries `margin-right: auto`, which
     only pushes the buttons to the right when it sits before them. */
  wrap.appendChild(el("div", { class: "ask-actions" }, status, submit));
  return wrap;
}

/* An approval is the other way a turn stops for a person. The request carries
 * the tool call, so the card shows what would run — not just "waiting". */
/* The record the page loaded carries pending_approval, but an approval that
 * arrives while the page is open only exists as an event. Deriving it from the
 * events the same way the server does is what lets the card appear without a
 * reload. */
export function pendingApprovalOf(record) {
  if (record && record.pending_approval) { return record.pending_approval; }
  var events = (record && record.events) || [];
  var found = null;
  var at = 0;
  events.forEach(function (event) {
    var seq = typeof event.seq === "number" ? event.seq : 0;
    if (event.type === "session.approval.requested") {
      var approval = (event.payload && event.payload.approval) || null;
      if (approval) { found = approval; at = seq; }
      return;
    }
    if (event.type === "session.approval.resolved" || event.type === "session.turn.started") {
      if (seq >= at) { found = null; }
    }
  });
  return found;
}

/* The engine phrases these reasons in English; the page speaks Chinese. Only
   the engine's own fixed phrasings are translated — anything else is shown as
   it came rather than mangled. */
export function approvalReasonText(reason) {
  var text = String(reason || "").trim();
  var match = /^shell command runs "(.+)", which this engine always asks about \(paused at step (\d+): (\S+)\)$/.exec(text);
  if (match) {
    return "命令包含 " + match[1] + "，引擎默认先询问（第 " + match[2] + " 步：" + match[3] + "）";
  }
  return text;
}

export function approvalCard(record) {
  var approval = pendingApprovalOf(record);
  if (!approval) { return null; }
  var sessionID = (record.session && record.session.id) || currentSessionID();
  if (!sessionID) { return null; }

  var wrap = el("div", { class: "ask-card ask-approval" });
  wrap.appendChild(el("div", { class: "ask-header" }, "\u9700\u8981\u4f60\u6279\u51c6"));
  if (approval.reason) {
    wrap.appendChild(el("div", { class: "ask-question" }, approvalReasonText(approval.reason)));
  }
  if (approval.tool_name) {
    wrap.appendChild(el("div", { class: "ask-tool" },
      el("code", null, approval.tool_name),
      approval.channel ? el("span", { class: "ask-hint" }, " \u00b7 " + approval.channel) : null));
  }
  var args = approval.arguments;
  if (args && Object.keys(args).length) {
    wrap.appendChild(el("pre", { class: "ask-args" }, JSON.stringify(args, null, 2)));
  } else if (!approval.reason) {
    wrap.appendChild(el("div", { class: "ask-hint" }, "\u6ca1\u6709\u53c2\u6570\u9700\u8981\u5ba1\u67e5\u3002"));
  }

  var status = el("div", { class: "ask-status" });
  var approve = el("button", { type: "button", class: "ask-approve" }, "\u6279\u51c6");
  var deny = el("button", { type: "button", class: "ask-deny" }, "\u62d2\u7edd");
  function submit(approved) {
    approve.disabled = true;
    deny.disabled = true;
    status.textContent = "\u63d0\u4ea4\u4e2d\u2026";
    // The decision belongs to a session: the endpoint takes it from the path.
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/approvals", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        request_id: approval.request_id,
        approved: approved,
        channel: "web"
      })
    })
      .then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      })
      .then(function () {
        status.textContent = approved ? "\u5df2\u6279\u51c6\uff0c\u7ee7\u7eed\u6267\u884c\u3002" : "\u5df2\u62d2\u7edd\u3002";
        wrap.classList.add("ask-done");
        markApprovalStep(approval.request_id, approved);
      })
      .catch(function (error) {
        approve.disabled = false;
        deny.disabled = false;
        status.textContent = "\u63d0\u4ea4\u5931\u8d25\uff1a" + (error.message || error);
      });
  }
  approve.addEventListener("click", function () { submit(true); });
  deny.addEventListener("click", function () { submit(false); });
  wrap.appendChild(el("div", { class: "ask-actions" }, status, approve, deny));
  return wrap;
}

/* The step row inside the turn says "等待审批" until the decision arrives as an
 event. The decision is known here first; waiting for that event left an
 answered approval still reading as pending. */
export function markApprovalStep(requestID, approved) {
  if (!requestID) { return; }
  var rows = document.querySelectorAll('.approval-step[data-request="' + requestID + '"]');
  Array.prototype.forEach.call(rows, function (row) {
    var state = row.querySelector(".step-state");
    if (state) { state.textContent = approved ? "\u5df2\u6279\u51c6" : "\u5df2\u62d2\u7edd"; }
    row.classList.toggle("approved", Boolean(approved));
    row.classList.toggle("denied", !approved);
  });
}

/* Redrawn from the event list, not only on first paint: a question can arrive
 * while the page is open, and asking the person to reload before they can
 * answer is not an option. */
export function renderAskInto(slot, record) {
  if (!slot) { return; }
  clear(slot);
  var ask = pendingCard(record);
  if (ask) { slot.appendChild(ask); }
  var approval = approvalCard(record);
  if (approval) { slot.appendChild(approval); }
  syncAskComposer(Boolean(ask || approval));
}

export var COMPOSER_PLACEHOLDER = "\u53d1\u6d88\u606f\u7ed9\u8fd9\u4e2a\u4f1a\u8bdd\uff0c\u53ef\u7c98\u8d34\u56fe\u7247\u6216\u62d6\u5165\u6587\u4ef6\u3002";
export var ASK_PLACEHOLDER = "\u4e5f\u53ef\u4ee5\u76f4\u63a5\u7528\u6587\u5b57\u56de\u7b54\u4e0a\u9762\u7684\u95ee\u9898";
export var META_COMPOSER_PLACEHOLDER = "\u8fd9\u4e2a\u4f1a\u8bdd\u53ea\u548c meta \u5bf9\u8bdd\uff1a\u63cf\u8ff0\u914d\u7f6e\u3001\u4e3a\u4ec0\u4e48\u8fd9\u6837\u8dd1\u3001\u600e\u4e48\u66f4\u7a33\u3002\u4e0d\u7528\u5199 @meta\u3002";

/* The question card and the composer both send a message: the form is a
 * structured way to answer, the composer a free-text one. Saying so is the
 * difference between two competing inputs and one input with a shortcut. */
export function syncAskComposer(hasAsk) {
  var input = app.querySelector(".composer-input");
  if (!input) { return; }
  /* A meta conversation says what it is for, whether or not a question card is
   * on screen: its composer addresses one correspondent. */
  if (isMetaSession(currentSessionID())) {
    input.placeholder = META_COMPOSER_PLACEHOLDER;
    return;
  }
  input.placeholder = hasAsk ? ASK_PLACEHOLDER : COMPOSER_PLACEHOLDER;
}

/* Answering in the composer closes the form's loop: the card stays visible so
 * the question is still readable, but it no longer looks like it is waiting for
 * a submit that will never come. */
export function markAskAnswered() {
  Array.prototype.forEach.call(document.querySelectorAll(".ask-card:not(.ask-done)"), function (card) {
    card.classList.add("ask-done");
    Array.prototype.forEach.call(card.querySelectorAll("button, input, select, textarea"), function (control) {
      control.disabled = true;
    });
    var status = card.querySelector(".ask-status");
    if (status) { status.textContent = "\u5df2\u7528\u6587\u5b57\u56de\u7b54\uff0c\u8868\u5355\u5df2\u6536\u8d77\u3002"; }
  });
  syncAskComposer(false);
}

/* The page's own summary of each turn, keyed by the turn that roots the block
 * it belongs to. A block is painted from it as well as from the events: a
 * folded turn sends no process events, so what its calls ran is only in here. */
function turnPagesOf(record) {
  var pages = {};
  ((record && record.turns) || []).forEach(function (turn) { pages[turn.id] = turn; });
  return pages;
}

/* The scroll listener that arms the walk back belongs to the transcript on
 * screen; a redraw makes a new one and drops the previous listener. */
var olderScrollTeardown = null;

/* Every renderChat is a new transcript: a page that comes back for an earlier
 * one must not be appended to the transcript now on screen. */
var chatGeneration = 0;

export function renderChat(record) {
  var wrap = el("div", { class: "chat" });
  var generation = ++chatGeneration;
  var turns = groupByTurn(record.events || []);
  var turnPages = turnPagesOf(record);
  fillTurnUsage(turns, record.turn_usage);
  // A turn the record still has open is drawn as a live one and handed to the
  // stream, so the events that follow it are appended instead of dropped.
  if (turns.length === 0) {
    wrap.appendChild(el("div", { class: "empty" },
      record && record.task ? "\u8fd9\u4e2a\u4efb\u52a1\u8fd8\u6ca1\u6709\u6d88\u606f\u3002" : "\u65b0\u4f1a\u8bdd\uff0c\u8f93\u5165\u7b2c\u4e00\u53e5\u5f00\u59cb\u3002"));
    // The slot exists before the first turn does: a question can be the very
    // first thing that comes back.
    setAskSlot(el("div", { class: "ask-slot" }));
    appendPendingUserMessages(wrap, recordSessionID(record) || currentSessionID());
    return wrap;
  }

  /* Older turns are not in memory: a walk back asks the server for the page
   * that ends before the oldest turn already on screen. Scrolling back to the
   * top triggers it; there is no button or status block of its own. */
  var loadingOlder = false;
  /* A scroll to the top only loads once the reader has been away from it: the
   * page itself sets scrollTop on redraw and when it restores a place, and a
   * bare "near the top" test would read those as a request. */
  var olderArmed = false;
  var OLDER_TOP_SLACK = 48;
  /* A transcript that fits the viewport offers no scroll to trigger the walk
   * back, so older pages are pulled in on mount until it overflows. Two pages
   * per mount; a failed request stops that and leaves the button. */
  var AUTO_FILL_MAX_PAGES = 2;
  var autoFillState = "idle";
  var autoFilledPages = 0;
  var autoFillGrew = false;
  var autoScope = activeTaskKey || "";
  var olderButton = el("button", { type: "button", class: "older-button" },
    "\u52a0\u8f7d\u66f4\u65e9\u7684\u56de\u5408");
  olderButton.addEventListener("click", function () {
    if (loadingOlder) { return; }
    loadOlder(false);
  });
  var olderBar = el("div", { class: "older-bar" }, olderButton);
  wrap.appendChild(olderBar);
  syncOlderButton();

  function historyState() {
    return (currentRecord && currentRecord.history) || record.history || {};
  }

  function hasOlder() {
    return !!historyState().hasMoreBefore;
  }

  function teardownOlderScroll() {
    if (olderScrollTeardown) { olderScrollTeardown(); olderScrollTeardown = null; }
  }

  function syncOlderButton() {
    if (!olderBar) { return; }
    olderBar.hidden = !hasOlder();
    olderButton.disabled = loadingOlder;
    olderButton.textContent = loadingOlder
      ? "\u6b63\u5728\u52a0\u8f7d\u66f4\u65e9\u7684\u56de\u5408\u2026"
      : "\u52a0\u8f7d\u66f4\u65e9\u7684\u56de\u5408";
  }

  function loadOlder(auto) {
    if (loadingOlder || !hasOlder()) { return; }
    var sessionID = recordSessionID(currentRecord) || recordSessionID(record);
    var before = historyState().oldestSeq || oldestSeqOf((currentRecord && currentRecord.events) || record.events);
    if (!sessionID || !before) { return; }
    var scope = activeTaskKey || "";
    /* A scroll pane clamps its scrollHeight to the viewport when the content
     * fits, so growth is read from the content wrapper instead. */
    var contentBefore = wrap.scrollHeight;
    loadingOlder = true;
    autoFillGrew = false;
    if (auto) { autoFillState = "loading"; autoFilledPages += 1; }
    syncOlderButton();

    var olderQuery = "limit_turns=" + HISTORY_PAGE_TURNS + "&before=" + before;
    if (currentMode === "raw") { olderQuery += "&fields=full"; }
    fetchRecordPage(sessionID, olderQuery)
      .then(function (page) {
        /* The transcript on screen, or the task scope it reads from, may have
         * moved while the page was in flight: a late page must not be merged
         * into another conversation. */
        if (generation !== chatGeneration || !wrap.isConnected) { return; }
        if ((activeTaskKey || "") !== scope) { return; }
        if ((recordSessionID(currentRecord) || recordSessionID(record)) !== sessionID) { return; }
        var pane = recordPane();
        var keepFromBottom = pane ? pane.scrollHeight - pane.scrollTop : 0;
        var olderTurns = groupByTurn(page.events || []);
        fillTurnUsage(olderTurns, page.turn_usage);
        var olderPages = {};
        (page.turns || []).forEach(function (item) { olderPages[item.id] = item; });
        mergeRecordEvents(page);
        rememberHistory(sessionID, page, "older");
        var fragment = document.createDocumentFragment();
        /* An older page is drawn the same way the newest one is: the page a
         * reader scrolls back to must not switch back to the flat list. */
        questionGroups(olderTurns, (currentRecord && (currentRecord.turn_parents || currentRecord.nodes)) || []).forEach(function (group) {
          fragment.appendChild(renderQuestion(group, olderPages));
        });
        wrap.insertBefore(fragment, olderBar ? olderBar.nextSibling : wrap.firstChild);
        // Inserting above the viewport must not move what the reader is looking at.
        if (pane) { pane.scrollTop = pane.scrollHeight - keepFromBottom; }
        syncAnswerBar();
        autoFillGrew = wrap.scrollHeight > contentBefore;
      })
      .catch(function (error) {
        if (auto) { autoFillState = "failed"; }
        if (error && error.unauthorized) { return; }
        syncRefreshNotice("\u8bfb\u53d6\u66f4\u65e9\u7684\u56de\u5408\u5931\u8d25\uff1a" + error.message);
      })
      .then(function () {
        loadingOlder = false;
        if (!hasOlder()) { teardownOlderScroll(); }
        syncOlderButton();
        /* Only a page that came back and made the transcript taller is followed
         * by another one: a failure stays put for the button to retry. */
        if (auto && autoFillState === "loading") {
          if (autoFillGrew && autoFilledPages < AUTO_FILL_MAX_PAGES) {
            autoFillState = "idle";
            autoFillOlder();
          } else {
            autoFillState = "done";
          }
        }
      });
  }

  function autoFillOlder() {
    if (generation !== chatGeneration || !wrap.isConnected) { return; }
    if ((activeTaskKey || "") !== autoScope) { return; }
    if (autoFillState !== "idle") { return; }
    if (!hasOlder()) { autoFillState = "done"; return; }
    if (autoFilledPages >= AUTO_FILL_MAX_PAGES) { autoFillState = "done"; return; }
    var pane = recordPane();
    if (!pane || pane.clientHeight <= 0) { return; }
    if (pane.scrollHeight > pane.clientHeight + 1) { autoFillState = "done"; return; }
    loadOlder(true);
  }

  function scheduleAutoFillOlder(tries) {
    if (generation !== chatGeneration) { return; }
    if (autoFillState !== "idle") { return; }
    if (!hasOlder()) { autoFillState = "done"; return; }
    if (typeof requestAnimationFrame !== "function") { return; }
    var pane = recordPane();
    if (!wrap.isConnected || !pane || pane.clientHeight <= 0) {
      if (tries < 120) { requestAnimationFrame(function () { scheduleAutoFillOlder(tries + 1); }); }
      return;
    }
    autoFillOlder();
  }

  function onOlderScroll() {
    var pane = recordPane();
    if (!wrap.isConnected || !pane) { return; }
    var overflow = pane.scrollHeight - pane.clientHeight;
    if (overflow <= 1) { return; }
    /* An overflow smaller than the slack has no room to scroll that far: the
     * top is reached once the overflow itself is passed. */
    var slack = Math.max(1, Math.min(OLDER_TOP_SLACK, overflow - 1));
    if (pane.scrollTop > slack) { olderArmed = true; return; }
    if (!olderArmed) { return; }
    olderArmed = false;
    loadOlder(false);
  }

  teardownOlderScroll();
  var olderPane = recordPane();
  if (olderPane && hasOlder()) {
    olderPane.addEventListener("scroll", onOlderScroll);
    olderScrollTeardown = function () { olderPane.removeEventListener("scroll", onOlderScroll); };
  }

  /* One block per question, with the Team sessions that answered it inside.
   * The turns themselves are unchanged: they are drawn by the same renderer as
   * before, one level in, behind a fold that is closed by default. */
  var groups = questionGroups(turns, record.turn_parents || record.nodes || []);
  var rendered = {};
  groups.forEach(function (group) {
    group.turns.forEach(function (turn) { rendered[turn.id] = true; });
    wrap.appendChild(renderQuestion(group, turnPages));
    dropEmptyHint();
  });
  /* Turns the grouping does not know about (an older record with no causes)
   * are still drawn, one block each: a missing parent link must not hide a
   * turn from the page. */
  turns.forEach(function (turn) {
    if (rendered[turn.id]) { return; }
    wrap.appendChild(renderTurn(turn, turnPages[turn.id]));
    dropEmptyHint();
  });
  /* The slot is not part of the transcript. A card placed after the last turn
   * moves as the conversation grows — the same question would appear at a
   * different height every time — so the caller puts it directly above the
   * composer, where a person is already looking when a turn stops to ask. */
  setAskSlot(el("div", { class: "ask-slot" }));
  renderAskInto(askSlot, record);
  appendPendingUserMessages(wrap, recordSessionID(record) || currentSessionID());
  /* The pane has a height only once the wrap is in the page: a transcript that
   * fits the viewport is filled from the older pages on its own. */
  scheduleAutoFillOlder(0);
  return wrap;
}

/* The chat view the record page mounts. The answers entry lives in the
 * view-switch row instead of above the transcript, so it costs no height from
 * the chat column. */
export function renderChatShell(record) {
  var shell = el("div", { class: "chat-shell" });
  var chat = renderChat(record);
  answerBar(chat);
  shell.appendChild(chat);
  return shell;
}

/* A folded turn arrives without its agent events, so the sum the transcript
 * would do itself comes up empty. The page carries what each turn spent, keyed
 * by turn id; fill it in only where the events had nothing to say. */
export function fillTurnUsage(turns, index) {
  if (!index) { return; }
  turns.forEach(function (turn) {
    var extra = index[turn.id];
    if (!extra) { return; }
    if (!turn.promptTokens && !turn.completionTokens && extra.usage) {
      turn.promptTokens = extra.usage.prompt_tokens || 0;
      turn.completionTokens = extra.usage.completion_tokens || 0;
      turn.cacheHitTokens = extra.usage.cache_hit_tokens || 0;
      turn.cacheMissTokens = extra.usage.cache_miss_tokens || 0;
      turn.cacheReported = extra.usage.cache_reported === true;
      turn.hasHitRate = Object.prototype.hasOwnProperty.call(extra.usage, "cache_hit_rate");
      turn.cacheHitRate = extra.usage.cache_hit_rate || 0;
    }
    if (!turn.models.length && extra.models) { turn.models = extra.models; }
  });
}

export function groupByTurn(events) {
  var order = [];
  var map = {};
  events.forEach(function (event) {
    // Session-level events (created/updated) belong to no turn. Showing them
    // as an empty turn would add a blank block with no way to act on it.
    if (!event.flow_turn_id) { return; }
    var key = event.flow_turn_id;
    if (!map[key]) {
      map[key] = {
        id: key, events: [], input: "", origin: "", reply: "",
        error: "", intermediate: false, limit: null, startedAt: "", endedAt: "",
        firstSeq: event.seq || 0, recordReply: "",
        models: [], promptTokens: 0, completionTokens: 0,
        cacheHitTokens: 0, cacheMissTokens: 0, attachments: [],
        contextBlocks: [],
        deliveries: [], contributors: [], stopReason: "", awaiting: ""
      };
      order.push(map[key]);
    }
    var turn = map[key];
    turn.events.push(event);
    var payload = event.payload || {};
    /* The words a Team meant for the user travel as a record, not as the
     * turn's reply: an intermediate turn ends with an empty reply and a
     * published CoordinatorReply. Reading only `turn.ended.reply` is why a
     * hand-off looked like a turn with nothing to say. The record's own summary
     * is capped at 200 characters, so the complete reply in its data is what an
     * answer has to show; the summary stays as the fallback when a page ships
     * no record data. */
    if (event.type === "session.record.published") {
      var published = payload.record || {};
      if (published.name === "CoordinatorReply") {
        var recordText = published.data && typeof published.data.reply === "string"
          ? published.data.reply.trim()
          : "";
        if (!recordText) { recordText = published.summary || ""; }
        if (recordText) { turn.recordReply = recordText; }
      }
    }
    if (event.type === "session.agent.model_response") {
      var usage = payload.usage || {};
      if (payload.model && turn.models.indexOf(payload.model) < 0) { turn.models.push(payload.model); }
      turn.promptTokens += usage.prompt_tokens || 0;
      turn.completionTokens += usage.completion_tokens || 0;
      // 同一件事有两种字段名（OpenAI 兼容 prompt_cache_hit_tokens / Anthropic 兼容
      // cache_read_input_tokens），而且有网关一次请求两个都发。取较大值，不相加，
      // 否则命中率会翻倍。
      turn.cacheHitTokens += Math.max(usage.prompt_cache_hit_tokens || 0, usage.cache_read_input_tokens || 0);
      turn.cacheMissTokens += usage.prompt_cache_miss_tokens || 0;
      var reported = usage.cache_reported === true;
      turn.cacheReported = turn.seenUsage ? (turn.cacheReported && reported) : reported;
      turn.seenUsage = true;
    }
    if (event.type === "session.turn.started") {
      if (payload.input) { turn.input = payload.input; }
      var startedBlocks = payload.turn && payload.turn.context_blocks;
      if (Array.isArray(startedBlocks) && startedBlocks.length && !turn.contextBlocks.length) {
        turn.contextBlocks = startedBlocks;
      }
      turn.attachments = turnAttachments(payload);
      turn.startedAt = event.created_at || turn.startedAt;
    }
    if (event.type === "session.turn.ended") {
      turn.origin = payload.origin || turn.origin;
      turn.reply = payload.reply || turn.reply || turn.recordReply;
      turn.error = payload.error || turn.error;
      turn.intermediate = payload.intermediate === true;
      if (payload.limit) { turn.limit = payload.limit; }
      // The terminal event carries four more fields this page renders: who
      // contributed to the reply, the messages a Team delivered to the user,
      // how the turn ended and who it waits for.
      if (payload.contributors) { turn.contributors = payload.contributors; }
      if (payload.deliveries) { turn.deliveries = payload.deliveries; }
      turn.stopReason = payload.stop_reason || turn.stopReason;
      turn.awaiting = payload.awaiting || turn.awaiting;
      turn.endedAt = event.created_at || turn.endedAt;
    }
  });
  order.forEach(function (turn) {
    /* A record can arrive before the terminal event, or after it: whichever
     * order the stream wrote, the turn has one thing to say to the user. */
    if (!turn.reply && turn.recordReply) { turn.reply = turn.recordReply; }
  });
  return order;
}

/* How a turn ended, and who it is waiting for. Two fields on one event, not a
 * state to be inferred from the event's name. */
export var STOP_REASON_LABELS = {
  end_turn: "\u6b63\u5e38\u7ed3\u675f",
  max_rounds: "\u8fbe\u5230\u6b65\u6570\u4e0a\u9650",
  max_tool_calls: "\u8fbe\u5230\u5de5\u5177\u8c03\u7528\u4e0a\u9650",
  max_tokens: "\u8fbe\u5230 token \u4e0a\u9650",
  cancelled: "\u5df2\u53d6\u6d88",
  refusal: "\u6a21\u578b\u62d2\u7edd",
  failed: "\u5931\u8d25"
};
export var AWAITING_LABELS = {
  user: "\u7b49\u5f85\u4f60\u8f93\u5165",
  tool: "\u7b49\u5f85\u5de5\u5177\u8fd4\u56de",
  approval: "\u7b49\u5f85\u5ba1\u6279"
};

export function renderTurnOutcome(box, stopReason, awaiting) {
  var parts = [];
  if (stopReason && stopReason !== "end_turn") {
    parts.push("\u7ed3\u675f\uff1a" + (STOP_REASON_LABELS[stopReason] || stopReason));
  }
  // "等待你输入" is how every turn ends: the composer below already says the
  // page is waiting for a message, so the line only repeats it — on every turn
  // in the transcript. The other two states are worth a line because they are
  // not the default.
  if (awaiting && awaiting !== "user") {
    parts.push(AWAITING_LABELS[awaiting] || ("\u7b49\u5f85\uff1a" + awaiting));
  }
  if (!parts.length) { return; }
  box.appendChild(el("div", { class: "turn-outcome" }, parts.join(" \u00b7 ")));
}

/* A delivery is a message a Team sent the user, carried on the turn's
 * terminal event rather than as a reply: it has to be read as the user's own
 * message, with the Team that sent it named. */
export function renderDeliveries(box, deliveries) {
  (deliveries || []).forEach(function (delivery) {
    var text = (delivery && delivery.text) || "";
    if (!text.trim()) { return; }
    box.appendChild(el("div", { class: "msg delivery" },
      el("div", { class: "who" },
        el("span", { class: "delivery-tag" }, "\u6295\u9012"),
        delivery.team_id || "team"),
      el("div", { class: "body markdown" }, renderMarkdown(text))));
  });
}

/* Provenance of the closing answer: which Teams said what. Folded, because it
 * is a second reading of the reply above, not a new one. */
export function renderContributors(box, contributors) {
  /* One contributor is the Team that already signed the message above: a fold
     that opens onto a single repeated name is a fold the reader learns to
     ignore. Show it when there is more than one to compare. */
  if (!contributors || contributors.length < 2) { return; }
  var details = el("details", { class: "turn-contributors" },
    el("summary", null, "\u6765\u6e90\uff1a" + contributors.map(function (item) {
      return item.team || "team";
    }).join("\u3001")));
  contributors.forEach(function (item) {
    details.appendChild(el("div", { class: "contributor" },
      el("span", { class: "contributor-team" }, item.team || "team"),
      el("span", { class: "contributor-reply" }, item.reply || "")));
  });
  box.appendChild(details);
}

/* A cron turn has no user input: its task text travels in the system-placed
 * cron_note block so the model does not read it as a message from a person.
 * The transcript still has to show what the schedule asked for, or the session
 * shows an answer with no question. */
function cronNoteOf(turn) {
  var blocks = (turn && turn.contextBlocks) || [];
  for (var index = 0; index < blocks.length; index += 1) {
    var block = blocks[index];
    if (block && block.kind === "cron_note" && block.text) { return String(block.text); }
  }
  return "";
}

function cronPromptText(note) {
  var index = note.indexOf("\n\n");
  return (index >= 0 ? note.slice(index + 2) : note).trim();
}

function cronScheduleText(note) {
  var idMatch = /cron schedule "([^"]+)"/.exec(note || "");
  var scheduleMatch = /Schedule:\s*([^\n]+)/.exec(note || "");
  var parts = [];
  if (idMatch) { parts.push(idMatch[1]); }
  if (scheduleMatch) { parts.push(scheduleMatch[1].trim()); }
  return parts.join(" \u00b7 ");
}

/* The first turn carries what the user attached, inside
 * turn.context_blocks[].parts[].media. The transcript used to show only the
 * text, so a message that was mostly a file looked like a sentence. */
export function turnAttachments(payload) {
  var turn = (payload && payload.turn) || {};
  var blocks = turn.context_blocks || [];
  var items = [];
  blocks.forEach(function (block) {
    (block.parts || []).forEach(function (part) {
      // ContentPart serialises its attachment as `source` (provider-neutral
      // wire shape); older recordings and the live-preview path use `media`.
      // Reading only one of them is why an attached image rendered as nothing.
      var media = part && (part.source || part.media);
      if (media) { items.push(media); }
    });
  });
  return items;
}

/* Media bytes live on disk, so the page has to fetch them. The bytes are
 * cached per storage ref: the same attachment shows up in several turns and
 * should not be downloaded again. */
export var mediaURLCache = {};

export function loadMedia(ref) {
  if (!ref) { return Promise.reject(new Error("no storage ref")); }
  if (mediaURLCache[ref]) { return Promise.resolve(mediaURLCache[ref]); }
  return apiFetch("/api/media?ref=" + encodeURIComponent(ref)).then(function (response) {
    if (!response.ok) { throw new Error("HTTP " + response.status); }
    return response.blob();
  }).then(function (blob) {
    var url = URL.createObjectURL(blob);
    mediaURLCache[ref] = url;
    return url;
  });
}

/* mediaKindOf names the attachment's kind. Recorded parts carry media_type
 * (image/png) but no kind, so reading only `kind` labelled every image a
 * "file" and never rendered it. */
export function mediaKindOf(item) {
  var kind = item.kind || "";
  if (kind) { return kind; }
  var mime = item.media_type || item.mime_type || "";
  if (mime.indexOf("image/") === 0) { return "image"; }
  if (mime.indexOf("video/") === 0) { return "video"; }
  if (mime.indexOf("audio/") === 0) { return "audio"; }
  return "file";
}

/* mediaNode renders an attachment inline. It returns null for anything the
 * transcript cannot display, so the caller keeps the chip. */
export function mediaNode(item) {
  var kind = mediaKindOf(item);
  var ref = item.storage_ref || "";
  var node = null;
  if (kind === "image") {
    node = el("img", { class: "msg-media", alt: item.name || "attachment" });
  } else if (kind === "video") {
    node = el("video", { class: "msg-media", controls: "controls" });
  } else if (kind === "audio") {
    node = el("audio", { class: "msg-media", controls: "controls" });
  } else {
    return null;
  }
  if (!ref) { return null; }
  loadMedia(ref).then(function (url) {
    node.src = url;
  }).catch(function () {
    // Keep the chip: the file is gone or unreadable, and a broken <img> says
    // less than the name and size do.
    if (node.parentNode) { node.parentNode.removeChild(node); }
  });
  return node;
}

export function attachmentChips(items) {
  var row = el("div", { class: "msg-attachments" });
  items.forEach(function (item) {
    var preview = mediaNode(item);
    if (preview) { row.appendChild(preview); }
    row.appendChild(el("span", { class: "chip" },
      el("span", { class: "chip-kind" }, mediaKindOf(item)),
      el("span", { class: "chip-name" }, item.name || "(\u672a\u547d\u540d)"),
      el("span", { class: "chip-size" }, humanSize(item.size_bytes || 0))));
  });
  return row;
}

/* Who said it: team_id plus the call name carried in call_turn_id
 * ("<team_turn_id>:<call name>"). One flow turn really can hold several
 * agents — a coordinator that dispatches keeps the sub-agent's turns inside
 * the same flow turn — and without this every one of them renders as the same
 * "助手".
 *
 * Agent names are only unique inside a team: `inspect` runs in both the facts
 * and repo-info teams. So the team belongs in the label, not in a tooltip
 * that needs a mouse to reveal.
 *
 * The call name is not the agent: the coding team's coding call is run by
 * code-fixer. Both layers matter — the team says where the work belongs, the
 * agent says who spoke — so the label always carries both, even when the two
 * names coincide. Dropping the team in that case left the message signed with
 * one word that named neither layer. */
/* team + call name → the agent that runs it. Built from the record's call
 * agents and the configured topology: the first says what ran, the second also
 * knows the calls that were configured but never started. */
export var callAgents = {};

export function indexCallAgents(record, topology) {
  callAgents = {};
  function put(team, call, agent) {
    if (!team || !call || !agent) { return; }
    callAgents[team + "\u0000" + call] = agent;
  }
  ((record && record.call_agents) || []).forEach(function (item) {
    put(item.team, item.call, item.agent);
  });
  ((record && record.nodes) || []).forEach(function (node) {
    if (node.kind === "call_turn" || node.kind === "agent_session") {
      put(node.team_id, node.call_id, node.agent_id);
    }
  });
  ((topology && topology.teams) || []).forEach(function (team) {
    (team.calls || []).forEach(function (call) {
      put(team.name, call.name, call.agent);
    });
  });
}

/* How many Teams took part in the session being read. A Flow can bind several
 * Teams and still use one of them; repeating that single name on every message
 * says nothing the reader did not already know, so the name is shown only when
 * there is more than one to tell apart. */
export var teamCountFor = { session: null, count: 0 };

export function multiTeam() {
  var sid = recordSessionID(currentRecord) || "";
  if (teamCountFor.session !== sid) {
    var seen = {};
    ((currentRecord && currentRecord.events) || []).forEach(function (event) {
      var id = (event && event.team_id) || "";
      if (id) { seen[id] = true; }
    });
    teamCountFor = { session: sid, count: Object.keys(seen).length };
  }
  return teamCountFor.count > 1;
}

export function speakerLabel(event) {
  var call = event.call_turn_id || "";
  var index = call.lastIndexOf(":");
  var name = index >= 0 ? call.slice(index + 1) : "";
  var team = event.team_id || "";
  if (!name) { return { team: "", agent: team }; }
  return { team: team, agent: callAgents[team + "\u0000" + name] || name };
}

/* session.agent.model_response carries the reply twice: `reply` is what the engine
 * unwrapped for the caller, `text` is what the model literally emitted —
 * usually a JSON envelope holding reply/intent_hint/next.action/user_request.
 * Reading the envelope aloud is noise, so show `reply` and keep `text` behind
 * a fold; the envelope is the only place intent_hint and next.action survive.
 *
 * Older events have no `reply`. For those, unwrap a JSON envelope here rather
 * than printing the braces. Anything that is not an envelope passes through
 * untouched. */
export function modelReply(payload) {
  var reply = typeof payload.reply === "string" ? payload.reply.trim() : "";
  var text = typeof payload.text === "string" ? payload.text.trim() : "";
  if (reply) {
    return { body: reply, raw: text && text !== reply ? text : "" };
  }
  if (text.charAt(0) === "{") {
    try {
      var parsed = JSON.parse(text);
      if (parsed && typeof parsed.reply === "string" && parsed.reply.trim()) {
        return { body: parsed.reply.trim(), raw: text };
      }
    } catch (error) { /* not an envelope: fall through to the raw text */ }
  }
  return { body: text, raw: "" };
}

/* A model call that was rate-limited and is waiting to retry. Without this row
 * the turn looks frozen for the length of the backoff. */
export function modelRetryRow(payload, event) {
  var title = payload.display_message || "\u6a21\u578b\u7e41\u5fd9";
  var delay = Math.round((payload.delay_ms || 0) / 1000);
  var attempt = payload.attempt || 0;
  var text = title;
  if (delay > 0) { text += "\uff0c" + delay + " \u79d2\u540e\u91cd\u8bd5"; }
  if (attempt > 0) { text += "\uff08\u7b2c " + attempt + " \u6b21\uff09"; }
  return el("div", { class: "step retry-step", title: payload.display_tip || payload.error || "" },
    el("span", { class: "step-kind" }, "\u91cd\u8bd5"),
    el("span", { class: "step-target" }, text),
    stamp(event && event.created_at));
}

/* Gateway errors often carry localized text for people (displayMsg /
 * displayTips). Prefer that over the raw JSON body; fall back to the raw error
 * when the body has none. */
export function friendlyErrorText(error) {
  var text = String(error || "");
  var start = text.indexOf("{");
  if (start >= 0) {
    var body = null;
    var tail = text.slice(start);
    try { body = JSON.parse(tail); } catch (error) { /* try the trimmed form below */ }
    if (!body) {
      var end = tail.lastIndexOf("}");
      if (end > 0) {
        try { body = JSON.parse(tail.slice(0, end + 1)); } catch (error) { /* keep raw text */ }
      }
    }
    if (body) {
      var message = localizedText(body.displayMsg) || (typeof body.msg === "string" ? body.msg.trim() : "");
      var tip = localizedText(body.displayTips);
      if (message) { return tip ? message + "\uff08" + tip + "\uff09" : message; }
    }
  }
  return text;
}

function localizedText(map) {
  if (!map || typeof map !== "object") { return ""; }
  var order = ["zh", "zh-CN", "zh-Hans", "zh-hant", "zh-Hant", "en"];
  for (var i = 0; i < order.length; i++) {
    var value = map[order[i]];
    if (typeof value === "string" && value.trim()) { return value.trim(); }
  }
  var keys = Object.keys(map);
  for (var j = 0; j < keys.length; j++) {
    var item = map[keys[j]];
    if (typeof item === "string" && item.trim()) { return item.trim(); }
  }
  return "";
}

/* The reasoning behind an answer — the messages that thought aloud and the
 * tools they called — reads as one block once the turn is over: what a reader
 * wants first is the conclusion, and the process is one click away instead of
/* The process of a turn — what the model thought, the tools it called, and the
 * thinking after them — folds into one block, in order, above the answer.
 *
 * One fold, not one per step: a tool round produces thinking + tools + thinking
 * + tools, and three separate folds buried the answer under three summaries.
 * Inside, the thinking stays text and adjacent tools keep their own fold, so the
 * shape is: summary → text → tools → text → tools.
 *
 * The last agent message is the answer and stays outside. A turn with nothing
 * behind its answer is not folded at all. */
/* What the model thought before it answered. Providers already parse it
 * (reasoning_content, anthropic thinking blocks); the event carries it as
 * `reasoning`. */
export function reasoningText(payload) {
  var text = (payload && (payload.reasoning || payload.reasoning_content)) || "";
  return String(text).trim();
}

/* One paragraph of thinking. Not folded on its own: the fold is the whole
 * process of the turn, and a fold per paragraph turned three steps into three
 * collapsible boxes the reader has to open one by one to follow one thought. */
export function thinkingText(text) {
  /* The 思考 tag is drawn by CSS (see .think-text::before): the block keeps
     the model's own words, so what is copied and what is read is the same
     string. Markdown is rendered because reasoning carries fenced code and
     inline code; the children sit directly under .think-text so the tag
     stays on the first line. */
  var box = el("div", { class: "think-text md" });
  var rendered = renderMarkdown(String(text));
  while (rendered.firstChild) { box.appendChild(rendered.firstChild); }
  return box;
}

export function foldProcess(body) {
  var children = Array.prototype.slice.call(body.children);
  var lastAnswer = null;
  children.forEach(function (node) {
    if (node.classList && node.classList.contains("msg") && node.classList.contains("from-agent")) {
      lastAnswer = node;
    }
  });

  var collected = [];
  var paragraphs = 0;
  var tools = 0;
  children.forEach(function (node) {
    if (node === lastAnswer) { return; }
    if (!node.classList) { return; }
    if (node.classList.contains("think-text")) {
      collected.push(node);
      paragraphs += 1;
      return;
    }
    if (node.classList.contains("team-step")) {
      // A dispatch line is a step of the turn, not a headline: folded away with
      // the rest of the process once the turn ends, it stops repeating the
      // Team name that the message below already carries.
      collected.push(node);
      return;
    }
    if (node.classList.contains("tool-group")) {
      collected.push(node);
      // Top-level calls only: a program's inner calls are counted by the REPL
      // row they hang under, and adding them here would report one program as
      // four calls.
      tools += node.querySelectorAll(".tool-group-body > .tool").length;
      return;
    }
    if (node.classList.contains("msg") && node.classList.contains("from-agent")) {
      // An intermediate reply: the model said something before going on.
      collected.push(node);
      paragraphs += 1;
    }
  });
  if (!collected.length) { return; }

  var fold = el("details", { class: "turn-process" },
    el("summary", null, "\u601d\u8003\u8fc7\u7a0b \u00b7 " + paragraphs +
      " \u6bb5 \u00b7 " + tools + " \u6b21\u5de5\u5177"),
    el("div", { class: "turn-process-body" }));
  body.insertBefore(fold, collected[0]);
  var target = fold.querySelector(".turn-process-body");
  collected.forEach(function (item) { target.appendChild(item); });
}

/* Taking a turn back: the row disappears and its text returns to the composer.
 *
 * The confirmation reuses the page's existing one (window.confirm) rather than
 * inventing a dialog: this is one question with one answer, and a bespoke
 * modal would be a second interaction language for the same decision.
 *
 * What it does not undo is stated in the design and nowhere else — the reader
 * asked for the model to forget the turn, not for a rollback of the files. */
/* A question asked before something the reader cannot undo. The page owns the
 * dialog so it can follow the theme, keep focus inside it, and answer with the
 * keyboard; window.confirm froze the page and wore the browser's own clothes.
 * Escape and the mask cancel, Enter confirms, and focus returns where it was. */
export function confirmAction(options) {
  var settings = options || {};
  return new Promise(function (resolve) {
    var previous = document.activeElement;
    var mask = el("div", { class: "confirm-mask" });
    var card = el("div", { class: "confirm-card", role: "dialog", "aria-modal": "true" });
    card.appendChild(el("div", { class: "confirm-title" }, settings.title || "确认"));
    if (settings.body) {
      card.appendChild(el("div", { class: "confirm-body" }, settings.body));
    }
    var cancel = el("button", { type: "button", class: "confirm-cancel" }, settings.cancelLabel || "取消");
    var ok = el("button", {
      type: "button",
      class: "confirm-ok" + (settings.danger ? " danger" : "")
    }, settings.okLabel || "确定");

    function close(answer) {
      document.removeEventListener("keydown", onKey, true);
      mask.remove();
      if (previous && previous.focus) { previous.focus(); }
      resolve(answer);
    }
    function onKey(event) {
      if (event.key === "Escape") { event.preventDefault(); close(false); }
      else if (event.key === "Enter") { event.preventDefault(); close(true); }
    }

    cancel.addEventListener("click", function () { close(false); });
    ok.addEventListener("click", function () { close(true); });
    mask.addEventListener("click", function (event) { if (event.target === mask) { close(false); } });
    card.appendChild(el("div", { class: "confirm-actions" }, cancel, ok));
    mask.appendChild(card);
    document.body.appendChild(mask);
    document.addEventListener("keydown", onKey, true);
    ok.focus();
  });
}

export function recallControl(turnID, sessionID) {
  var button = el("button", {
    type: "button", class: "recall-msg", title: "\u64a4\u56de\u8fd9\u4e00\u8f6e\u5bf9\u8bdd"
  }, "\u64a4\u56de");
  var busy = false;

  function run() {
    if (busy) { return; }
    busy = true;
    button.disabled = true;
    button.textContent = "\u64a4\u56de\u4e2d\u2026";
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/recall", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ flow_turn_id: turnID })
    })
      .then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      })
      .then(function (result) {
        /* The text goes to the draft store rather than straight into the box:
         * the redraw below rebuilds the composer, and the composer reads the
         * draft. Writing it anywhere else would be lost on the next refresh. */
        writeDraft(sessionID, (result && result.draft) || "");
        reloadRecord(sessionID).catch(function (error) {
          if (error && error.unauthorized) { return; }
          syncRefreshNotice("\u64a4\u56de\u540e\u5237\u65b0\u5931\u8d25\uff1a" + ((error && error.message) || String(error)));
        });
      })
      .catch(function (error) {
        busy = false;
        if (error && error.unauthorized) { return; }
        button.disabled = false;
        button.textContent = "\u64a4\u56de";
        syncRefreshNotice("\u64a4\u56de\u5931\u8d25\uff1a" + error.message);
      });
  }

  /* Recalling throws away the answer and puts the question back, which is not
     something to do on a stray click: the page asks first, in its own dialog. */
  button.addEventListener("click", function () {
    var typing = document.querySelector(".composer-input") &&
      document.querySelector(".composer-input").value.trim();
    confirmAction({
      title: "\u64a4\u56de\u8fd9\u4e00\u8f6e\u5bf9\u8bdd\uff1f",
      body: typing
        ? "\u6587\u5b57\u4f1a\u56de\u5230\u8f93\u5165\u6846\uff0c\u5f53\u524d\u8f93\u5165\u7684\u5185\u5bb9\u4f1a\u88ab\u66ff\u6362\u3002"
        : "\u6587\u5b57\u4f1a\u56de\u5230\u8f93\u5165\u6846\uff0c\u53ef\u4ee5\u6539\u5b8c\u518d\u53d1\u3002",
      okLabel: "\u64a4\u56de",
      danger: true
    }).then(function (ok) { if (ok) { run(); } });
  });
  return button;
}

/* The page keeps at most one recall control: the turn the server says can
 * still be taken back is always the latest user turn, so drawing the new one
 * is what removes the previous one. Two would offer a recall the endpoint
 * refuses with a 409. */
export function markRecallable(turnID, sessionID) {
  Array.prototype.forEach.call(document.querySelectorAll(".recall-msg"), function (node) {
    node.remove();
  });
  if (!turnID || !sessionID) { return; }
  /* The question is drawn by the question block, not by its turn any more: the
   * recall control belongs on the words the reader typed. */
  var message = document.querySelector('.user-turn[data-question="' + turnID + '"] .msg.from-user') ||
    document.querySelector('.turn[data-turn="' + turnID + '"] .msg.from-user');
  if (!message) { return; }
  message.appendChild(recallControl(turnID, sessionID));
}

/* The stream carries no answer to "what can be taken back": it is derived from
 * the whole timeline on the server, so the page asks for it once per finished
 * turn. One event is enough — the head fields come with any page.
 *
 * Every turn that starts bumps the epoch; a response landing afterwards is
 * about a turn that is no longer the latest and must be dropped. */

export function syncRecallable(sessionID, afterSeq) {
  if (!currentRecord || recordSessionID(currentRecord) !== sessionID) { return; }
  var epoch = recallEpoch;
  fetchRecordPage(sessionID, "after_seq=" + (afterSeq || 0) + "&limit=1")
    .then(function (head) {
      if (epoch !== recallEpoch) { return; }
      if (!currentRecord || recordSessionID(currentRecord) !== sessionID) { return; }
      currentRecord.recallable_turn_id = head.recallable_turn_id || "";
      markRecallable(currentRecord.recallable_turn_id, sessionID);
    })
    .catch(function () { /* the next turn, or a reload, asks again */ });
}

/* The control a folded turn owes a reader: the page kept the question and the
 * answer, and this says how much of the process is behind them. */
/* A turn the record folded arrives as its question and its answer, plus the
 * count of what the server left out. The control that brings the process back
 * is the same fold the live renderer closes at the end of a turn — same shape,
 * same place — and the process is fetched when the reader opens it: a page of
 * turns does not pull the whole process of every folded turn it shows. */
export function turnExpandBar(box, turn, pageTurn) {
  var label = "\u5c55\u5f00\u8fd9\u4e00\u8f6e\u7684\u8fc7\u7a0b\uff08" + pageTurn.folded_events + " \u6761\u4e8b\u4ef6\uff09";
  var summary = el("summary", null, label);
  var details = el("details", { class: "turn-process turn-expand" }, summary);
  var loading = false;

  function load() {
    if (loading) { return; }
    var sessionID = recordSessionID(currentRecord);
    if (!sessionID) { return; }
    loading = true;
    summary.textContent = "\u52a0\u8f7d\u4e2d\u2026";
    loadTurnTurns(sessionID, turn.id).then(function (expanded) {
      if (!expanded.length) { return; }
      /* The record already knows what the turn cost; the events are the better
         source when they carry it, and the record is what keeps the numbers
         from dropping to zero when an older recording does not. */
      fillTurnUsage(expanded, currentRecord && currentRecord.turn_usage);
      /* The turn endpoint answers a whole question: the user turn plus every
       * execution turn it started. Drawing only the first group would drop
       * the process of the turns that did the work. */
      var fragment = document.createDocumentFragment();
      expanded.forEach(function (item) { fragment.appendChild(renderTurn(item, null)); });
      box.replaceWith(fragment);
    }).catch(function (error) {
      loading = false;
      details.open = false;
      summary.textContent = label;
      if (error && error.unauthorized) { return; }
      syncRefreshNotice("\u5c55\u5f00\u8fd9\u4e00\u8f6e\u5931\u8d25\uff1a" + error.message);
    });
  }

  details.addEventListener("toggle", function () { if (details.open) { load(); } });
  return details;
}

/* ---------- one question, one block ---------- */

function metaText(stats, sessionCount) {
  var parts = [];
  if (stats.duration) { parts.push("\u23f1 " + stats.duration); }
  if (sessionCount) { parts.push(sessionCount + " \u4e2a\u56e2\u961f\u4f1a\u8bdd"); }
  if (stats.tools) { parts.push(stats.tools + " \u6b21\u5de5\u5177" + (stats.failures ? " \u00b7 " + stats.failures + " \u5931\u8d25" : "")); }
  if (stats.tokens) { parts.push(tokenCount(stats.tokens) + " tokens"); }
  return parts.join(" \u00b7 ");
}

function questionBlock(turn) {
  var message = el("div", { class: "msg from-user ut-question" },
    el("div", { class: "who" }, "\u4f60", stamp(turn.startedAt)),
    el("div", { class: "body markdown" }, renderMarkdown(turn.input)));
  if (turn.attachments && turn.attachments.length) {
    message.appendChild(attachmentChips(turn.attachments));
  }
  /* Only the turn the server says is recallable gets the control, and it
   * belongs on the question: that is the text it puts back in the composer. */
  var sessionID = currentRecord && recordSessionID(currentRecord);
  if (turn.id && sessionID && currentRecord.recallable_turn_id === turn.id) {
    message.appendChild(recallControl(turn.id, sessionID));
  }
  return message;
}

/* Hand-offs are lines, not messages: one line per "still working", with the
 * time it was said. Opening the fold shows what each of them said. */
function progressNode(split) {
  var details = el("details", { class: "ut-progress" },
    el("summary", null, "\u8fdb\u5ea6 " + split.progress.length + " \u6761"));
  var list = el("ol", { class: "ut-progress-list" });
  split.progress.forEach(function (entry) {
    list.appendChild(el("li", null,
      el("span", { class: "ut-progress-time" }, clock(entry.time)),
      el("span", { class: "ut-progress-text" }, String(entry.text).replace(/\s+/g, " "))));
  });
  (split.dropped || []).forEach(function (entry) {
    list.appendChild(el("li", { class: "ut-dropped" },
      clock(entry.time),
      " \u540c\u4e00\u7ed3\u8bba\u91cd\u590d\u6295\u9012\u5df2\u4e22\u5f03" +
        (entry.consumer ? "\uff08" + entry.consumer + "\uff09" : "")));
  });
  details.appendChild(list);
  return details;
}

function answerNode(turn) {
  /* A failed turn carries the engine's error text in `reply`; painting it
     under the answer's check mark would read it as a conclusion. Show the
     same error box the flat turn view gives the turn's `error`. */
  if (turn.error && turn.stopReason !== "cancelled") {
    return el("div", { class: "msg from-agent ut-answer failed" },
      el("div", { class: "who" }, "\u7b54\u590d", stamp(turn.endedAt)),
      el("div", { class: "body" },
        el("div", { class: "error-box" }, friendlyErrorText(turn.error))),
      messageCopyButton(turn.error));
  }
  return el("div", { class: "msg from-agent ut-answer" },
    el("div", { class: "who" }, "\u7b54\u590d", stamp(turn.endedAt)),
    el("div", { class: "body markdown" }, renderMarkdown(turn.reply)),
    messageCopyButton(turn.reply));
}

/* ---------- the call stream ---------- */

/* A block is a sequence of calls: the entry Team's agent, then whatever it
 * dispatched, then the entry agent again when the result comes back. One call
 * is one step a reader follows — what it thought, what it ran, what came out —
 * so the transcript draws calls, not Team sessions and not flow turns. */

function callLabel(call) {
  return (call.team || "team") + "-" + (call.callId || call.callType || "call");
}

function formatDuration(ms) {
  if (!ms || ms < 1000) { return ""; }
  var seconds = Math.round(ms / 1000);
  if (seconds < 60) { return seconds + "s"; }
  var minutes = Math.floor(seconds / 60);
  var rest = seconds % 60;
  if (minutes < 60) { return minutes + "m" + (rest ? rest + "s" : ""); }
  return Math.floor(minutes / 60) + "h" + (minutes % 60 ? (minutes % 60) + "m" : "");
}

function firstLine(text) {
  var line = String(text || "").trim().split("\n")[0] || "";
  return line.length > 120 ? line.slice(0, 120) : line;
}

/* deriveCalls reads one call per call_turn_id out of a group's events: the
 * fallback for a record whose page does not carry the server's own summary. */
function deriveCalls(group) {
  var events = [];
  group.turns.forEach(function (turn) {
    turn.events.forEach(function (event) { events.push(event); });
  });
  var turnIndex = teamTurnIndex(events);
  var sessions = indexSessions(events).byID;
  var order = [];
  var byID = {};

  function ensure(event) {
    var id = event.call_turn_id || "";
    if (!id) { return null; }
    if (byID[id]) { return byID[id]; }
    var session = sessionOfEvent(event, turnIndex);
    var row = sessions[session];
    var call = {
      id: id,
      callId: event.call_id || id.slice(id.lastIndexOf(":") + 1),
      callType: event.call_type || "",
      team: event.team_id || (row && row.team) || "",
      teamSessionID: session,
      instance: (row && row.instance) || 0,
      entry: Boolean(row && !row.dispatchedBy),
      seq: event.seq,
      startedAt: event.created_at || "",
      endedAt: "",
      tools: 0,
      failures: 0,
      rounds: {},
      responses: 0,
      result: "",
      products: [],
      verdict: "",
      error: "",
      status: "",
      flowTurnID: event.flow_turn_id || "",
      promptTokens: 0,
      outputTokens: 0,
      models: []
    };
    byID[id] = call;
    order.push(call);
    return call;
  }

  events.forEach(function (event) {
    if (!event) { return; }
    var payload = event.payload || {};
    /* A record names the call that published it through its producer, even
     * when the event itself carries no call id: it is filed under that call
     * before the call-id check drops it. */
    if (event.type === "session.record.published") {
      var record = payload.record || {};
      var producer = record.producer || {};
      var owner = producer.call_turn_id || "";
      if (!owner || (event.call_turn_id && owner !== event.call_turn_id)) { return; }
      var publisher = byID[owner];
      if (!publisher) {
        publisher = ensure({
          call_turn_id: owner, seq: event.seq, created_at: event.created_at || "",
          team_id: event.team_id || "", call_id: producer.call_id || ""
        });
      }
      if (!publisher) { return; }
      if (record.name && publisher.products.indexOf(record.name) < 0) { publisher.products.push(record.name); }
      if (!publisher.verdict) { publisher.verdict = verdictOf(record); }
      if (!publisher.result && record.summary) { publisher.result = firstLine(record.summary); }
      if (!publisher.status) { publisher.status = "completed"; }
      return;
    }
    if (!event.call_turn_id) { return; }
    if (event.type === "session.agent_turn.started" || event.type === "session.command_turn.started") {
      var started = ensure(event);
      if (started && (event.seq < started.seq || !started.startedAt)) {
        started.seq = event.seq;
        started.startedAt = event.created_at || "";
      }
      return;
    }
    if (event.type === "session.agent_turn.completed" || event.type === "session.command_turn.completed") {
      var done = ensure(event);
      if (!done) { return; }
      done.endedAt = event.created_at || "";
      var result = payload.call_result || {};
      if (result.status) { done.status = result.status; }
      if (result.error && !done.error) { done.error = firstLine(result.error); }
      if (result.reply) { done.result = firstLine(result.reply); }
      return;
    }
    if (event.type === "session.agent.model_response") {
      var call = ensure(event);
      if (!call) { return; }
      call.responses += 1;
      if (typeof payload.round === "number") { call.rounds[payload.round] = true; }
      var usage = payload.usage || {};
      call.promptTokens += usage.prompt_tokens || 0;
      call.outputTokens += usage.completion_tokens || 0;
      if (payload.model && call.models.indexOf(payload.model) < 0) { call.models.push(payload.model); }
      if (payload.reply) { call.result = firstLine(payload.reply); }
      return;
    }
    if (event.type === "session.tool_call.started") {
      var tooling = ensure(event);
      if (tooling) { tooling.tools += 1; }
      return;
    }
    if (event.type === "session.tool_call.failed") {
      var failing = ensure(event);
      if (!failing) { return; }
      failing.failures += 1;
      if (!failing.error && payload.error) { failing.error = firstLine(payload.error); }
      return;
    }
  });

  var stops = {};
  events.forEach(function (event) {
    if (event.type !== "session.turn.ended") { return; }
    stops[event.flow_turn_id || ""] = event.payload || {};
  });

  order.forEach(function (call) {
    call.rounds = Object.keys(call.rounds).length || call.responses;
    if (!call.status) { call.status = call.endedAt ? "completed" : "running"; }
    var stop = stops[call.flowTurnID];
    if (call.status === "running" && stop) {
      if (stop.stop_reason === "cancelled") { call.status = "cancelled"; }
      else if (stop.error) { call.status = "failed"; call.error = firstLine(stop.error); }
      else { call.status = "completed"; }
    }
    if (call.startedAt && call.endedAt) {
      var start = Date.parse(call.startedAt);
      var end = Date.parse(call.endedAt);
      if (!isNaN(start) && !isNaN(end) && end >= start) { call.durationMS = end - start; }
    }
  });
  if (order.length && !order.some(function (call) { return call.entry; })) {
    order[0].entry = true;
  }
  return order;
}

/* Calls a group shows: the page's own summary merged with what the events say
 * now.
 *
 * A folded question ships only the summary; a live page keeps receiving
 * events. Both are the same rows: identity (team, call, instance, entry) from
 * the summary, and whatever the events know better — status, tools, result —
 * taken from the events as they arrive. A record with neither falls back to the
 * events alone. */
function callsOfGroup(group, pageTurn, events) {
  var derived = deriveCalls(group);
  var derivedByID = {};
  derived.forEach(function (call) { derivedByID[call.id] = call; });
  var listed = (pageTurn && pageTurn.calls) || [];
  var rows = [];
  var seen = {};

  listed.forEach(function (row) {
    var base = summaryCall(row);
    var live = derivedByID[base.id] || (events && base.id ? deriveCallFromEvents(events, base.id) : null);
    if (live) { mergeCall(base, live); }
    rows.push(base);
    seen[base.id] = true;
  });
  derived.forEach(function (call) {
    if (seen[call.id]) { return; }
    rows.push(call);
    seen[call.id] = true;
  });
  if (rows.length && !rows.some(function (call) { return call.entry; })) {
    rows[0].entry = true;
  }
  return rows;
}

function summaryCall(row) {
  return {
    id: row.id || "",
    callId: row.call_id || "",
    callType: row.call_type || "",
    team: row.team || "",
    teamSessionID: row.team_session_id || "",
    instance: row.instance || 0,
    entry: row.entry === true,
    seq: row.seq || 0,
    startedAt: row.started_at || "",
    durationMS: row.duration_ms || 0,
    status: row.status || "",
    rounds: row.rounds || 0,
    tools: row.tools || 0,
    failures: row.tool_failures || 0,
    result: row.result || "",
    products: (row.products || []).slice(),
    verdict: row.verdict || "",
    error: row.error || "",
    promptTokens: row.prompt_tokens || 0,
    outputTokens: row.output_tokens || 0,
    models: (row.models || []).slice()
  };
}

/* One call read out of the whole event list, even when the turn that ran it is
 * not part of this question's group (an internal execution turn whose cause the
 * page never knew). */
function deriveCallFromEvents(events, callID) {
  var prefix = callID.slice(0, Math.max(0, callID.lastIndexOf(":")));
  var subset = [];
  events.forEach(function (event) {
    if (!event) { return; }
    if (event.call_turn_id === callID) { subset.push(event); return; }
    if (!event.call_turn_id && prefix && event.team_turn_id === prefix) { subset.push(event); return; }
    if (event.type === "session.record.published") {
      var producer = ((event.payload || {}).record || {}).producer || {};
      if (producer.call_turn_id === callID) { subset.push(event); }
    }
  });
  if (!subset.length) { return null; }
  var calls = deriveCalls({ turns: [{ events: subset }] });
  return calls.length ? calls[0] : null;
}

function mergeCall(base, live) {
  if (live.status) { base.status = live.status; }
  if (live.startedAt && (!base.startedAt || live.startedAt < base.startedAt)) { base.startedAt = live.startedAt; }
  if (live.durationMS) { base.durationMS = live.durationMS; }
  if (live.tools > base.tools) { base.tools = live.tools; }
  if (live.failures > base.failures) { base.failures = live.failures; }
  if (live.rounds > base.rounds) { base.rounds = live.rounds; }
  if (live.result) { base.result = live.result; }
  if (live.error && !base.error) { base.error = live.error; }
  if (live.verdict && !base.verdict) { base.verdict = live.verdict; }
  (live.products || []).forEach(function (name) {
    if (base.products.indexOf(name) < 0) { base.products.push(name); }
  });
  if (live.promptTokens) { base.promptTokens = live.promptTokens; }
  if (live.outputTokens) { base.outputTokens = live.outputTokens; }
  if (live.models && live.models.length) { base.models = live.models; }
  if (live.seq && (!base.seq || live.seq < base.seq)) { base.seq = live.seq; }
  if (!base.teamSessionID && live.teamSessionID) { base.teamSessionID = live.teamSessionID; }
  if (!base.team && live.team) { base.team = live.team; }
  return base;
}

// A call with no end event is "running" only while the session is not known to
// be interrupted: an interrupted session's open call turns are leftovers the
// recovery answer already named, so they read as stopped, matching the row.
function callInterrupted(call) {
  var items = currentInterrupted();
  if (!items || !call || !call.id) { return false; }
  for (var i = 0; i < items.length; i += 1) {
    var item = items[i] || {};
    if (item.call_turn_id && item.call_turn_id === call.id) { return true; }
    if (item.team_turn_id && call.id.indexOf(item.team_turn_id + ":") === 0) { return true; }
  }
  return false;
}

function callState(call) {
  if (call.status === "cancelled") {
    return { text: "\u2715 \u5df2\u4e2d\u65ad", cls: "warn" };
  }
  if (call.status === "failed") {
    return { text: "\u2717 " + (call.error ? firstLine(call.error) : "\u5931\u8d25"), cls: "bad" };
  }
  if (call.status === "running" || !call.status) {
    if (callInterrupted(call)) {
      return { text: "\u2715 \u5df2\u4e2d\u65ad", cls: "warn" };
    }
    return { text: "\u25cf \u8fdb\u884c\u4e2d", cls: "run" };
  }
  return { text: "\u2713 \u5b8c\u6210", cls: "ok" };
}

function callEventsOf(events, callID) {
  var teamTurn = callID.slice(0, Math.max(0, callID.lastIndexOf(":")));
  var own = [];
  (events || []).forEach(function (event) {
    if (!event) { return; }
    if (event.call_turn_id === callID) { own.push(event); return; }
    /* Team-level rows (a dispatch, an approval it raised) carry the Team
     * turn and no call: they belong to the call the turn is running. */
    if (!event.call_turn_id && teamTurn && event.team_turn_id === teamTurn) { own.push(event); }
    if (event.type === "session.record.published") {
      var producer = ((event.payload || {}).record || {}).producer || {};
      if (producer.call_turn_id === callID) { own.push(event); }
    }
  });
  return own;
}

/* What one call ran: its own events, drawn by the same turn renderer the
 * transcript used before — thinking, tool folds, messages, approvals — with
 * the result it came back with underneath. */
function callTurnOf(events, call) {
  var started = "";
  var ended = "";
  if (events.length) {
    started = events[0].created_at || "";
    ended = events[events.length - 1].created_at || "";
  }
  if (!started) { started = call.startedAt || ""; }
  return {
    id: call.id,
    events: events,
    startedAt: started,
    endedAt: ended,
    origin: "call",
    running: call.status === "running",
    reply: "",
    intermediate: false,
    stopReason: call.status === "failed" ? "failed" : "",
    error: call.status === "failed" ? (call.error || "") : "",
    promptTokens: call.promptTokens || 0,
    completionTokens: call.outputTokens || 0,
    models: call.models || [],
    deliveries: [],
    attachments: []
  };
}

function hasReplyMessage(events) {
  return events.some(function (event) {
    if (event.type !== "session.agent.model_response") { return false; }
    var payload = event.payload || {};
    return Boolean(payload.reply || payload.text);
  });
}

function paintCallBody(body, events, call, answerText) {
  var own = callEventsOf(events, call.id);
  if (!own.length) {
    body.appendChild(el("div", { class: "cs-empty" }, "\u8fd9\u4e00\u6b65\u6ca1\u6709\u8bb0\u5f55"));
    return;
  }
  body.appendChild(renderTurn(callTurnOf(own, call), null, {
    flat: true,
    hideInput: true,
    hideReply: true,
    hideDeliveries: true,
    hideContributors: true,
    hideOutcome: true,
    noFold: true
  }));

  var result = String(call.result || "").trim();
  if (result && !hasReplyMessage(own)) {
    var same = answerText && firstLine(answerText) === firstLine(result);
    if (same) {
      body.appendChild(el("div", { class: "cs-result-ref" }, "\u7ed3\u679c \u2192 \u89c1\u5757\u5e95\u7b54\u590d"));
    } else {
      body.appendChild(el("div", { class: "cs-result-block" },
        el("div", { class: "cs-result-title" }, "\u7ed3\u679c"),
        el("div", { class: "body markdown" }, renderMarkdown(result))));
    }
  }
  if (call.products && call.products.length) {
    body.appendChild(el("div", { class: "cs-products" },
      call.products.join("\u3001") + (call.verdict ? " \u00b7 " + call.verdict : "")));
  }
}

/* A folded question ships the question and the answer, not the process: the
 * body asks for the turn's events the first time it is opened. */
var fetchedTurnEvents = {};
var pendingTurnEvents = {};

/* One request per question, shared by every reader of it. */
function loadTurnTurns(sessionID, rootID) {
  if (fetchedTurnEvents[rootID]) { return Promise.resolve(fetchedTurnEvents[rootID]); }
  if (pendingTurnEvents[rootID]) { return pendingTurnEvents[rootID]; }
  pendingTurnEvents[rootID] = loadTurnEvents(sessionID, rootID).then(function (events) {
    var turns = groupByTurn(events);
    fetchedTurnEvents[rootID] = turns;
    delete pendingTurnEvents[rootID];
    return turns;
  }, function (error) {
    delete pendingTurnEvents[rootID];
    throw error;
  });
  return pendingTurnEvents[rootID];
}

/* A call body taller than its cap scrolls inside its own box (.cs-body in
 * app.css). It is read from the bottom while the call runs: new output keeps
 * the body at the end until the reader scrolls up into what came before. */
var CALL_BODY_FOLLOW_SLACK = 24;

function callBodyAtBottom(body) {
  return body.scrollHeight - body.scrollTop - body.clientHeight <= CALL_BODY_FOLLOW_SLACK;
}

/* Where a (re)painted body starts: the reader's own place when they scrolled
 * into the earlier part, otherwise the bottom. */
function placeCallBodyScroll(body) {
  if (body._keepScroll !== undefined) {
    body.scrollTop = body._keepScroll;
    return;
  }
  body.scrollTop = body.scrollHeight;
}

function fillCallBody(body, group, call, turnPages, answerText, events) {
  if (callEventsOf(events, call.id).length) {
    paintCallBody(body, events, call, answerText);
    placeCallBodyScroll(body);
    return;
  }
  var sessionID = (currentRecord && recordSessionID(currentRecord)) || "";
  if (!sessionID) {
    paintCallBody(body, events, call, answerText);
    placeCallBodyScroll(body);
    return;
  }
  body.appendChild(el("div", { class: "cs-empty" }, "\u52a0\u8f7d\u4e2d\u2026"));
  loadTurnTurns(sessionID, group.root).then(function (turns) {
    var fetched = [];
    turns.forEach(function (turn) {
      (turn.events || []).forEach(function (event) { fetched.push(event); });
    });
    clear(body);
    paintCallBody(body, fetched, call, answerText);
    placeCallBodyScroll(body);
  }).catch(function (error) {
    clear(body);
    body.appendChild(el("div", { class: "cs-empty" },
      "\u52a0\u8f7d\u5931\u8d25\uff1a" + ((error && error.message) || String(error))));
  });
}

/* Message input the user sent while a turn was already running (steering). It
 * belongs to that turn's block, never a block of its own. */
var INJECTED_EVENT = "session.user_input.injected";

/* injectedInputsOf collects the mid-turn user inputs of one question group,
 * ordered by the seq they were taken at. */
function injectedInputsOf(turns) {
  var items = [];
  (turns || []).forEach(function (turn) {
    (turn.events || []).forEach(function (event) {
      if (!event || event.type !== INJECTED_EVENT) { return; }
      var text = String((event.payload || {}).input || "").trim();
      if (!text) { return; }
      items.push({ seq: event.seq || 0, at: event.created_at || "", text: text });
    });
  });
  items.sort(function (a, b) { return a.seq - b.seq; });
  return items;
}

function interjectionRow(item) {
  return el("div", { class: "cs-interject" },
    el("div", { class: "cs-interject-head" },
      el("span", { class: "cs-interject-tag" }, "\u4f60\uff08\u63d2\u8bdd\uff09"),
      stamp(item.at)),
    el("div", { class: "cs-interject-body" }, renderMarkdown(item.text)));
}

/* The stream shows every call in the order they started. While the block has
 * no answer yet, only a row whose call is still running holds its body open:
 * the process arriving is what the reader is here for. A row whose call is
 * over stays folded whether or not the answer is on screen, and only a row the
 * reader opened by hand stays open across repaints. */
function callStream(group, turnPages, calls, answerText, events, options) {
  var settings = options || {};
  var openIDs = settings.open || {};
  var scrolls = settings.scrolls || {};
  var sticks = settings.sticks || {};
  var wrap = el("div", { class: "cs-stream" });
  var counters = {};
  var interjections = (settings.interjections || []).slice().sort(function (a, b) {
    return a.seq - b.seq;
  });
  var nextInterjection = 0;

  /* Inputs taken before a call started belong above that call's row; the ones
   * taken while the last call was still running land after it. */
  function flushInterjections(seq) {
    if (!seq) { return; }
    while (nextInterjection < interjections.length && interjections[nextInterjection].seq < seq) {
      wrap.appendChild(interjectionRow(interjections[nextInterjection]));
      nextInterjection += 1;
    }
  }

  calls.forEach(function (call) {
    flushInterjections(call.seq);
    var label = callLabel(call);
    counters[label] = (counters[label] || 0) + 1;
    var state = callState(call);
    var row = el("summary", { class: "cs-row" },
      el("span", { class: "cs-name" }, label + " #" + counters[label]),
      el("span", { class: "cs-state " + state.cls }, state.text),
      call.durationMS || call.status === "running"
        ? el("span", { class: "cs-took" + (call.status === "running" ? " cs-running" : ""),
            "data-started": call.startedAt || "" }, formatDuration(call.durationMS))
        : null,
      el("span", { class: "cs-summary" },
        call.status === "failed" ? (call.error || "\u5931\u8d25") : (call.result || "")));
    var body = el("div", { class: "cs-body" });
    /* A long call body scrolls inside its own box (.cs-body in app.css). The
     * reader's place is kept per call so the repaint the stream triggers on
     * every chunk does not send them back to the top; being at the end is what
     * keeps new output following. */
    body.addEventListener("scroll", function () {
      if (body.scrollHeight <= body.clientHeight) { return; }
      sticks[call.id] = callBodyAtBottom(body);
      scrolls[call.id] = body.scrollTop;
    });
    /* Folding a tool open grows the body as well: a reader who was at the end
     * stays there. Details toggles do not bubble, hence the capture phase. */
    body.addEventListener("toggle", function () {
      if (body._keepScroll !== undefined) { return; }
      body.scrollTop = body.scrollHeight;
    }, true);
    var node = el("details", { class: "cs-node", "data-call": call.id }, row, body);
    node.open = Boolean(openIDs[call.id]) ||
      (settings.autoOpen !== false && call.status === "running");
    var manual = false;
    /* A programmatic `open = true` still fires an asynchronous toggle event;
     * only a click or key on the summary is the reader asking to keep this row
     * open, so auto-expanded running calls are not remembered as manual. */
    row.addEventListener("click", function () { manual = true; });
    row.addEventListener("keydown", function (event) {
      if (event.key === "Enter" || event.key === " ") { manual = true; }
    });
    node.addEventListener("toggle", function () {
      if (node.open) {
        if (!body.childNodes.length) {
          fillCallBody(body, group, call, turnPages, answerText, events);
        } else {
          placeCallBodyScroll(body);
        }
      }
      if (manual && settings.onToggle) { settings.onToggle(call.id, node.open); }
      manual = false;
    });
    if (node.open) { fillCallBody(body, group, call, turnPages, answerText, events); }
    wrap.appendChild(node);
  });
  while (nextInterjection < interjections.length) {
    wrap.appendChild(interjectionRow(interjections[nextInterjection]));
    nextInterjection += 1;
  }
  return wrap;
}

function sessionCountOf(calls) {
  var seen = {};
  var count = 0;
  (calls || []).forEach(function (call) {
    var key = call.teamSessionID || call.team || "";
    if (key && !seen[key]) { seen[key] = true; count += 1; }
  });
  return count;
}

/* ---------- one question, one block ---------- */

/* Every block is painted the same way, whether the turn is over or still
 * producing events: same rows, same body, same answer at the bottom. What
 * differs while something runs is only that the events keep arriving, so the
 * block is painted again — nothing else about it is special. */
var blocks = {};
var refreshTimer = 0;

export function renderQuestion(group, turnPages) {
  return renderBlock(group, turnPages);
}

function renderBlock(group, turnPages) {
  var root = group.root;
  var section = el("section", { class: "user-turn", "data-question": root });
  var questionSlot = el("div");
  var metaSlot = el("div", { class: "ut-meta" });
  var progressSlot = el("div", { class: "ut-progress-slot" });
  var streamSlot = el("div", { class: "ut-stream-slot" });
  var answerSlot = el("div", { class: "ut-answer-slot" });
  var stoppedSlot = el("div", { class: "ut-stopped-slot" });
  [questionSlot, metaSlot, progressSlot, streamSlot, answerSlot, stoppedSlot].forEach(function (node) {
    section.appendChild(node);
  });

  var opened = {};
  var scrolls = {};
  var sticks = {};
  var hadAnswer = false;
  var painted = null;
  var entry = { section: section, callIDs: {}, paint: paint };
  blocks[root] = entry;

  function paint(current, events) {
    var turns = current.turns.slice().sort(function (a, b) { return a.firstSeq - b.firstSeq; });
    var split = progressAndAnswer(turns, markRedelivered(turns));
    var pageTurn = (turnPages || {})[root] || {};
    var calls = callsOfGroup(current, pageTurn, events);
    var answerText = (split.answer && split.answer.reply) || "";
    var interjections = injectedInputsOf(turns);
    /* The answer is the result: whatever the process rows were showing while
     * it ran, they all close when the result lands. Manual opens after that
     * still persist across repaints. */
    if (split.answer && !hadAnswer) { opened = {}; scrolls = {}; sticks = {}; }
    hadAnswer = Boolean(split.answer);

    var ownIDs = {};
    calls.forEach(function (call) { ownIDs[call.id] = true; });
    entry.callIDs = ownIDs;

    var lastSeq = 0;
    var eventCount = 0;
    turns.forEach(function (turn) {
      (turn.events || []).forEach(function (event) {
        eventCount += 1;
        if (event && event.seq > lastSeq) { lastSeq = event.seq; }
      });
    });
    var signature = calls.map(function (call) {
      return [call.id, call.status, call.tools || 0, call.failures || 0, call.rounds || 0,
        call.result ? "1" : "0", call.durationMS || 0, (call.products || []).join(",")].join(":");
    }).join("|") + "#" + (split.answer ? split.answer.id : "-") + "#" +
      split.progress.length + "/" + (split.dropped || []).length + "#" +
      eventCount + "@" + lastSeq + "#" + turns.length + "#" +
      interjections.map(function (item) { return item.seq; }).join(",");
    if (signature === painted) { return false; }
    painted = signature;
    clear(questionSlot);
    if (turns[0].input) { questionSlot.appendChild(questionBlock(turns[0])); }

    var meta = metaText(groupStats(turns), sessionCountOf(calls));
    metaSlot.textContent = meta;
    metaSlot.hidden = !meta;

    clear(progressSlot);
    if (split.progress.length || (split.dropped && split.dropped.length)) {
      progressSlot.appendChild(progressNode(split));
    }

    clear(streamSlot);
    if (calls.length) {
      streamSlot.appendChild(callStream(current, turnPages, calls, answerText, events, {
        interjections: interjections,
        open: opened,
        scrolls: scrolls,
        sticks: sticks,
        autoOpen: !split.answer,
        onToggle: function (callID, isOpen) {
          if (isOpen) { opened[callID] = true; } else {
            delete opened[callID]; delete scrolls[callID]; delete sticks[callID];
          }
        }
      }));
      /* The rows only have a scroll box once they are in the document; the
       * reader's place inside an open call body is put back here, and a body
       * the reader never left starts at the end. */
      Array.prototype.forEach.call(streamSlot.querySelectorAll(".cs-node"), function (node) {
        var body = node.querySelector(".cs-body");
        if (!body) { return; }
        var callID = node.getAttribute("data-call");
        if (sticks[callID] === false) {
          var top = scrolls[callID] || 0;
          body._keepScroll = top;
          body.scrollTop = top;
          return;
        }
        body.scrollTop = body.scrollHeight;
      });
      /* The first paint of a block runs before it is in the document: a body
       * has no height to sit at the bottom of until layout exists. */
      if (typeof requestAnimationFrame === "function") {
        requestAnimationFrame(function () {
          Array.prototype.forEach.call(streamSlot.querySelectorAll(".cs-node[open] .cs-body"), function (body) {
            if (body._keepScroll !== undefined) { return; }
            body.scrollTop = body.scrollHeight;
          });
        });
      }
    } else {
      /* A record with no call to read (written before call_turn_id existed) is
       * still a transcript: draw its turns the old way rather than nothing.
       * The reply stays out: the answer and the progress lines above it are
       * this block's reading of the same words. */
      turns.forEach(function (turn) {
        streamSlot.appendChild(renderTurn(turn, (turnPages || {})[turn.id], {
          hideInput: true,
          hideReply: true
        }));
      });
    }

    clear(answerSlot);
    if (split.answer) {
      answerSlot.appendChild(answerNode(split.answer));
      /* A delivery is a message a Team sent the user: it belongs with the answer. */
      renderDeliveries(answerSlot, split.answer.deliveries);
    }

    clear(stoppedSlot);
    appendStopped(stoppedSlot, turns);
    tickRunning();
    return true;
  }

  paint(group, (currentRecord && currentRecord.events) || []);
  return section;
}

/* A turn that stopped before finishing says so once, under the answer: a
 * cancelled turn is not a failure, and the reason belongs in words. */
function appendStopped(slot, turns) {
  var stopped = null;
  turns.forEach(function (turn) {
    if (turn.stopReason && turn.stopReason !== "end_turn") { stopped = turn; }
  });
  if (!stopped) { return; }
  if (stopped.stopReason === "cancelled") {
    slot.appendChild(el("div", { class: "ut-stopped" }, tag("\u5df2\u4e2d\u65ad", "warn")));
  }
  renderTurnOutcome(slot, stopped.stopReason, stopped.awaiting);
}

/* Repaint every block from the record: the same paint the first render used,
 * so a page left open ends up the same shape as a reload. */
export function refreshLiveGroups() {
  if (!currentRecord) { return; }
  if (refreshTimer) { return; }
  refreshTimer = setTimeout(function () {
    refreshTimer = 0;
    refreshBlocks();
  }, 150);
}

function refreshBlocks() {
  var events = (currentRecord && currentRecord.events) || [];
  var nodes = (currentRecord && (currentRecord.turn_parents || currentRecord.nodes)) || [];
  var groups = questionGroups(groupByTurn(events), nodes);
  var turnPages = turnPagesOf(currentRecord);
  var byRoot = {};
  groups.forEach(function (group) { byRoot[group.root] = group; });
  var changed = false;

  Object.keys(blocks).forEach(function (root) {
    var entry = blocks[root];
    if (!entry || !entry.section || !entry.section.isConnected) {
      delete blocks[root];
      return;
    }
    var group = byRoot[root];
    if (!group) { return; }
    if (entry.paint(group, events)) { changed = true; }
  });

  /* A turn that arrived on the stream and belongs to no block yet: draw it as
   * a block of its own unless its calls are already on screen somewhere. */
  var claimed = {};
  Object.keys(blocks).forEach(function (root) {
    var ids = blocks[root].callIDs || {};
    Object.keys(ids).forEach(function (id) { claimed[id] = true; });
  });
  groups.forEach(function (group) {
    if (blocks[group.root]) { return; }
    var calls = callsOfGroup(group, turnPages[group.root], events);
    if (calls.length && calls.every(function (call) { return claimed[call.id]; })) { return; }
    var first = group.turns[0] || {};
    if (!calls.length && !first.input) { return; }
    var section = renderBlock(group, turnPages);
    var host = document.querySelector(".chat");
    if (host) {
      host.appendChild(section);
      dropEmptyHint();
      changed = true;
    }
  });

  /* The recallable turn is decided by the server after a turn ends; a block
   * painted before that answer landed still gets the control once it is known. */
  if (currentRecord && currentRecord.recallable_turn_id) {
    markRecallable(currentRecord.recallable_turn_id, recordSessionID(currentRecord) || "");
  }

  /* Repaints happen 150ms after the event that caused them, so following at
   * event time scrolls against the old height and the new output lands below
   * the fold. Follow once the new height is in the DOM instead. */
  if (changed) {
    syncAnswerBar();
    followChat();
  }
  syncPendingUserMessages(recordSessionID(currentRecord) || currentSessionID());
}

/* A running row's clock ticks without waiting for the next event: a call that
 * has been quiet for a minute still has to look alive. One interval for the
 * page, started only while something is running. */
var tickTimer = 0;

function tickingText(since) {
  var started = Date.parse(since || "");
  if (isNaN(started)) { return ""; }
  var diff = Date.now() - started;
  if (diff < 1000) { return ""; }
  var seconds = Math.round(diff / 1000);
  if (seconds < 60) { return "\u5df2 " + seconds + "s"; }
  var minutes = Math.floor(seconds / 60);
  var rest = seconds % 60;
  if (minutes < 60) { return "\u5df2 " + minutes + "m" + (rest ? rest + "s" : ""); }
  return "\u5df2 " + Math.floor(minutes / 60) + "h" + (minutes % 60 ? (minutes % 60) + "m" : "");
}

function tickRunning() {
  var rows = document.querySelectorAll(".cs-running");
  Array.prototype.forEach.call(rows, function (node) {
    var text = tickingText(node.getAttribute("data-started"));
    if (text) { node.textContent = text; }
  });
  var tools = document.querySelectorAll("[data-tool-running]");
  Array.prototype.forEach.call(tools, function (node) {
    var text = tickingText(node.getAttribute("data-tool-running"));
    if (text) { node.textContent = "\u8fdb\u884c\u4e2d \u00b7 " + text; }
  });
  if ((rows.length || tools.length) && !tickTimer) {
    tickTimer = setInterval(tickRunning, 1000);
  }
  if (!rows.length && !tools.length && tickTimer) {
    clearInterval(tickTimer);
    tickTimer = 0;
  }
}
export function renderTurn(turn, pageTurn, options) {
  var settings = options || {};
  // A dispatch or resume turn has no words of the user in it: labelling it
  // with its id made one question read as four 回合. The id stays in the
  // tooltip, and the block is indented because it belongs to the turn above.
  // A dispatch turn never emits session.turn.started (it is not the entry
  // turn), so its startedAt is empty; that plus the origin tells the two
  // apart without trusting one field alone.
  var userTurn = Boolean(turn.startedAt) && (turn.origin === "user" || turn.origin === "");
  var cls = "turn";
  if (!userTurn && !settings.flat) { cls += " exec"; }
  if (turn.origin === "wakeup") { cls += " wakeup"; }
  if (turn.origin === "schedule") { cls += " wakeup"; }
  if (settings.depth) { cls += " ts-depth-" + Math.min(settings.depth, 4); }
  /* A cancelled turn carries an error string ("turn cancelled") but is not a
     failure: the person asked for it to stop. Marking it failed painted the
     whole turn in the error style and put the engine's wording in a red box. */
  if (turn.error && turn.stopReason !== "cancelled") { cls += " failed"; }
  /* The turn id stays on the block as a hook: the visible "回合" label is gone,
     and a rebuild or a paging test still has to name the turn it is looking at. */
  var box = el("div", { class: cls, "data-turn": turn.id });

  /* Per-call spans, so a message can say how long its agent actually ran.
   * session.agent_turn.started/completed carry the same call_turn_id as the messages;
   * a call that never completed (still running, or the turn was cut) simply
   * has no end and shows no duration. */
  var spans = {};
  var lastSeqOfCall = {};
  turn.events.forEach(function (event) {
    var call = event.call_turn_id || "";
    if (!call) { return; }
    if (event.type === "session.agent_turn.started") {
      spans[call] = { start: event.created_at || "", end: "" };
    }
    if (event.type === "session.agent_turn.completed") {
      if (!spans[call]) { spans[call] = { start: "", end: "" }; }
      spans[call].end = event.created_at || "";
    }
    if (event.type === "session.agent.model_response") {
      lastSeqOfCall[call] = event.seq;
    }
  });

  /* Which message is the call's last word: anything said before it, or
   * anything said while the call is still running, is process (过程). */
  var lastReplySeq = 0;
  turn.events.forEach(function (event) {
    if (event.type !== "session.agent.model_response") { return; }
    if (modelReply(event.payload || {}).body) { lastReplySeq = event.seq; }
  });

  /* The "回合" label named nothing — every block in the transcript is a turn —
     and the labels that do say something were the only content on that line.
     Draw it only when one of them is there. */
  var headTags = [];
  if (settings.label) { headTags.push(tag(settings.label, null, "\u8fd9\u4e00\u6bb5\u662f\u54ea\u4e2a\u56e2\u961f\u4f1a\u8bdd\u8dd1\u7684")); }
  if (turn.origin === "wakeup") { headTags.push(tag("定时检查", "warn")); }
  if (turn.origin === "schedule") { headTags.push(tag("定时任务", "warn")); }
  if (turn.origin === "event") { headTags.push(tag("事件触发", "warn")); }
  // "中间回合" is engine vocabulary for "this reply is a step, not the answer".
  // What the reader needs to know is that the work was handed on.
  if (turn.intermediate) {
    headTags.push(tag("已派发", null, "这一轮只是把活派下去，结果稍后回到这里"));
  }
  /* stop_reason is the field that says how a turn ended; matching the error
     text for "cancel" was a stand-in for it and would miss the label the day
     that wording changes. */
  if (turn.stopReason === "cancelled") {
    headTags.push(tag("\u5df2\u4e2d\u65ad", "warn"));
  }
  if (turn.limit) { headTags.push(tag("\u88ab " + turn.limit.name + " \u7ec8\u6b62", "danger")); }
  if (headTags.length) {
    var head = el("div", { class: "turn-head" });
    headTags.forEach(function (node) { head.appendChild(node); });
    box.appendChild(head);
  }
  var turnSpan = elapsed(turn.startedAt, turn.endedAt);

  /* A folded turn carries its question and its answer only. The process it
   * ran is one request away, so only the reader who wants it pays. */
  var expandBar = (pageTurn && pageTurn.folded) ? turnExpandBar(box, turn, pageTurn) : null;

  if (turn.input && !settings.hideInput) {
    var userMessage = el("div", { class: "msg from-user" },
      el("div", { class: "who" },
        "\u4f60",
        stamp(turn.startedAt)),
      el("div", { class: "body markdown" }, renderMarkdown(turn.input)));
    if (turn.attachments && turn.attachments.length) {
      userMessage.appendChild(attachmentChips(turn.attachments));
    }
    /* Only the turn the server says is recallable gets the control: the rule
     * (latest, finished, not already folded into a summary) is decided there,
     * and a button that always answers 409 is worse than no button. */
    if (turn.id && currentRecord && turn.id === currentRecord.recallable_turn_id) {
      userMessage.appendChild(recallControl(turn.id, recordSessionID(currentRecord)));
    }
    box.appendChild(userMessage);
  }
  var cronNote = cronNoteOf(turn);
  if (cronNote && !settings.hideInput) {
    var cronMeta = cronScheduleText(cronNote);
    box.appendChild(el("div", { class: "msg from-cron" },
      el("div", { class: "who" },
        "\u5b9a\u65f6\u4efb\u52a1",
        cronMeta ? el("span", { class: "cron-when" }, cronMeta) : null,
        stamp(turn.startedAt)),
      el("div", { class: "body markdown" }, renderMarkdown(cronPromptText(cronNote)))));
  }
  /* After the question, where the live renderer puts the fold it closes at the
     end of a turn: the process belongs between the question and the answer,
     not above the question. */
  if (expandBar) { box.appendChild(expandBar); }

  var tools = {};
  var toolStarts = {};
  var teamRows = {};
  var lastText = "";
  var run = toolRun(box);
  turn.events.forEach(function (event) {
    var payload = event.payload || {};
    // Input the user sent while this turn was running: same reason as the live
    // view — the reply below is answering it, so it has to be visible.
    if (event.type === INJECTED_EVENT) {
      run.segment();
      box.appendChild(interjectionRow({
        at: event.created_at || "",
        text: String(payload.input || "")
      }));
      return;
    }
    if (event.type === "session.agent.model_retry") {
      run.segment();
      box.appendChild(modelRetryRow(payload, event));
      return;
    }
    if (event.type === "session.agent.model_response") {
      var view = modelReply(payload);
      var thought = reasoningText(payload);
      if (thought) {
        // Same boundary as a message: the tools above belong to the step that
        // came before this thought, not to it.
        run.segment();
        box.appendChild(thinkingText(thought));
      }
      if (view.body) {
        // Same boundary as the live renderer: a message ends the current tool
        // fold, so the tools below it belong to this message, not the one above.
        run.segment();
        lastText = view.body;
        var body = el("div", { class: "body markdown" }, renderMarkdown(view.body));
        if (view.raw) { body.appendChild(rawReplyDetails(view.raw)); }
        var speaker = speakerLabel(event);
        var interim = Boolean(turn.running) || (lastReplySeq > 0 && event.seq < lastReplySeq);
        var who = el("div", { class: "who" },
          multiTeam() && speaker.team ? el("span", { class: "who-team" }, speaker.team + " / ") : null,
          speaker.agent || "\u52a9\u624b",
          interim ? el("span", { class: "interim-tag" }, "\u8fc7\u7a0b") : null,
          stamp(event.created_at));
        var message = el("div", { class: "msg from-agent" + (interim ? " interim" : "") }, who, body,
          messageCopyButton(view.body));
        box.appendChild(message);
      }
      return;
    }
    if (event.type === "session.tool_call.started") {
      var key = payload.tool_call_id || ("seq-" + event.seq);
      var card = buildTool(payload);
      tools[key] = run.add(card, payload, event);
      toolStarts[key] = event.created_at || "";
      /* A call still running shows it on its own row: the same row a reload
       * draws, only not finished yet. */
      var runningState = tools[key].querySelector(".state");
      if (runningState) {
        runningState.textContent = "\u8fdb\u884c\u4e2d";
        runningState.setAttribute("data-tool-running", event.created_at || "");
      }
      return;
    }
    if (event.type === "session.tool_call.completed" || event.type === "session.tool_call.failed") {
      var node = tools[payload.tool_call_id || ""];
      if (!node) { return; }
      /* The same per-call duration the live renderer writes, taken from the
         same pair of events: a reload must not lose it. */
      paintToolResult(node, payload, event, toolStarts[payload.tool_call_id || ""] || "");
      if (event.type === "session.tool_call.failed") {
        node.open = true;
        run.failure();
      }
      return;
    }
    /* The same two rows the live renderer builds, built from the same events:
     * a Team dispatch and the approval request it may raise. Without them a
     * reload dropped the dispatch line and never showed a pending approval at
     * all, even though both are in the record.
     */
    if (event.type === "session.team_turn.started") {
      var teamTurn = payload.team_turn || {};
      var teamTurnID = teamTurn.id || "";
      if (!teamTurnID) { return; }
      // Same boundary as the live renderer: a fold belongs to one Team.
      run.setTeam(teamTurn.team_id || event.team_id || "");
      var teamRow = el("div", { class: "step team-step", "data-team-turn": teamTurnID },
        el("span", { class: "step-kind" }, "\u6d3e\u53d1"),
        el("span", { class: "step-target" }, teamTurn.team_id || event.team_id || "team"),
        stamp(event.created_at),
        el("span", { class: "step-state" }, "\u8fd0\u884c\u4e2d"));
      teamRows[teamTurnID] = teamRow;
      box.appendChild(teamRow);
      return;
    }
    if (event.type === "session.team_turn.ended") {
      var endedTurn = (payload.team_result || {}).turn || {};
      var endedRow = teamRows[endedTurn.id || event.team_turn_id || ""];
      if (!endedRow) { return; }
      var endedState = endedRow.querySelector(".step-state");
      if (endedState) { endedState.textContent = "\u5b8c\u6210"; }
      var teamTook = elapsed(endedTurn.started_at || "", event.created_at || "");
      if (teamTook) { endedRow.appendChild(el("span", { class: "took" }, teamTook)); }
      return;
    }
    if (event.type === "session.approval.requested") {
      var approval = payload.approval || {};
      var approvalRow = el("div", { class: "step approval-step", "data-request": approval.request_id || "" },
        el("span", { class: "step-kind" }, "\u5ba1\u6279"),
        el("span", { class: "step-target" }, approval.tool_name || "tool"),
        stamp(event.created_at),
        el("span", { class: "step-state" }, "\u7b49\u5f85\u5ba1\u6279"));
      teamRows["approval:" + (approval.request_id || approval.tool_call_id || "")] = approvalRow;
      box.appendChild(approvalRow);
      return;
    }
    if (event.type === "session.approval.resolved") {
      var decision = payload.approval || {};
      var pendingRow = teamRows["approval:" + (decision.request_id || "")];
      if (!pendingRow) { return; }
      var pendingState = pendingRow.querySelector(".step-state");
      if (pendingState) { pendingState.textContent = decision.approved ? "\u5df2\u6279\u51c6" : "\u5df2\u62d2\u7edd"; }
      if (decision.reason) { pendingRow.appendChild(el("span", { class: "took" }, decision.reason)); }
      return;
    }
  });

  if (run.labelTeams) { run.labelTeams(); }

  if (turn.limit) {
    box.appendChild(el("div", { class: "error-box" },
      "\u9650\u5236 " + turn.limit.name + " \u89e6\u53d1\uff08\u9608\u503c " + turn.limit.value +
      "\uff0c\u5b9e\u9645 " + turn.limit.observed + "\uff09\n" +
      "\u6700\u9891\u7e41\u7684\u8fb9\uff1a" + (turn.limit.top_pairs || []).join("\u3001") + "\n" +
      "\u6700\u8fd1\uff1a" + (turn.limit.recent || []).join(" \u2192 ")));
  } else if (turn.error && turn.stopReason !== "cancelled") {
    box.appendChild(el("div", { class: "error-box" }, friendlyErrorText(turn.error)));
  } else if (turn.reply && turn.reply.trim() !== lastText.trim() && !settings.hideReply) {
    // The turn's reply is often the last model response restated. Rendering
    // both would show the same paragraph twice with no hint why.
    //
    // When it does differ it is the turn's closing answer — one level above
    // the individual agent messages, possibly a coordinator summary of them —
    // so it is labelled by level rather than by agent.
    box.appendChild(el("div", { class: "msg from-agent" + (turn.intermediate ? " intermediate" : "") },
      el("div", { class: "who" }, "\u56de\u5408\u7b54\u590d", stamp(turn.endedAt)),
      el("div", { class: "body markdown" }, renderMarkdown(turn.reply))));
  }
  if (!settings.hideDeliveries) { renderDeliveries(box, turn.deliveries); }
  if (!settings.hideContributors) { renderContributors(box, turn.contributors); }
  if (!settings.hideOutcome) { renderTurnOutcome(box, turn.stopReason, turn.awaiting); }
  if (!settings.noFold) { foldProcess(box); }
  /* What the turn cost closes it, not opens it: the reader asks "what did this
     answer cost" after reading the answer. */
  if (!settings.hideFoot) {
    var foot = turnFoot(turnSpan, turn);
    if (foot) { box.appendChild(foot); }
  }
  return box;
}

/* turnFoot is the turn's closing line: how long it ran, which model answered,
   what it spent, and how much of that the cache covered.
 *
 * A folded turn arrives without its events; renderChat fills its numbers from
 * the page's turn_usage before this runs. An expanded turn has the events and
 * the client sums them — the two agree because both cover the same model
 * responses. */
export function turnFoot(turnSpan, turn) {
  var usage = {
    prompt: turn.promptTokens || 0, completion: turn.completionTokens || 0,
    hit: turn.cacheHitTokens || 0, miss: turn.cacheMissTokens || 0,
    reported: turn.cacheReported === true,
    hasHitRate: turn.hasHitRate === true,
    hitRate: turn.cacheHitRate || 0,
    models: (turn.models || []).slice()
  };

  var hasUsage = usage.prompt || usage.completion;
  if (!turnSpan && !hasUsage) { return null; }
  var foot = el("div", { class: "turn-foot" });
  if (turnSpan) { foot.appendChild(el("span", { class: "turn-span" }, turnSpan)); }
  if (!hasUsage) { return foot; }
  var title = "\u8f93\u5165 / \u8f93\u51fa token";
  var text = (usage.models.length ? usage.models.join(", ") + " \u00b7 " : "") +
    tokenCount(usage.prompt) + " / " + tokenCount(usage.completion);
  /* A projected rate is authoritative even when it is 0 (reported, zero hits);
     only turns summed from events recompute it from their own totals. */
  var computedRate = usage.hasHitRate ? usage.hitRate : cacheHitPercent(usage.hit, usage.prompt);
  var rate = usage.reported ? cacheRate(true, computedRate) : "";
  if (rate) {
    title += "\uff0c\u5176\u4e2d\u7f13\u5b58\u547d\u4e2d " + tokenCount(usage.hit);
    text += " \u00b7 \u7f13\u5b58 " + rate;
  } else {
    text += " \u00b7 \u7f13\u5b58 \u2014";
  }
  foot.appendChild(el("span", { class: "turn-usage", title: title }, text));
  return foot;
}

/* The envelope's raw text stays available, formatted when it parses as JSON
 * so a one-line payload can be read without an editor. */
export function rawReplyDetails(raw) {
  var parsed = parseJsonText(raw);
  var pre = el("pre");
  paintCode(pre, parsed ? parsed.pretty : raw, parsed ? "json" : "");
  return el("details", { class: "raw-reply" },
    el("summary", null, "\u539f\u59cb\u8f93\u51fa"),
    pre);
}

/* A tool call reads better as "what did it act on" than as a JSON blob: Bash
 * wants its command, Read/Write their path, Team its description. The full
 * arguments stay available in the expanded body. */
export function toolSummary(name, args) {
  var value = args || {};
  if (typeof value === "string") { return value.slice(0, 160); }
  if (value.command) { return String(value.command).split("\n")[0].slice(0, 160); }
  if (value.code) { return String(value.code).split("\n")[0].slice(0, 160); }
  if (value.file) { return String(value.file); }
  if (value.file_path) { return value.file_path; }
  if (value.pattern) { return value.pattern + (value.path ? "  " + value.path : ""); }
  if (value.description) { return value.description.slice(0, 160); }
  if (value.query) { return String(value.query).slice(0, 160); }
  var json = JSON.stringify(value);
  if (!json || json === "{}") { return ""; }
  return json.slice(0, 120);
}

/* A file a tool touched is one click from being read. The row is a <details>,
 * so the click is stopped here: opening the preview must not also fold the
 * call the reader is looking at. */
export function toolOpenButton(call) {
  var args = call.arguments || {};
  var path = String(args.file || args.file_path || "").trim();
  if (!path) { return null; }
  var button = el("button", { type: "button", class: "tool-open",
    title: "\u5728\u53f3\u4fa7\u6253\u5f00", "aria-label": "\u5728\u53f3\u4fa7\u6253\u5f00 " + path },
    icon("external", true));
  button.addEventListener("click", function (event) {
    event.preventDefault();
    event.stopPropagation();
    openPreview({ kind: "file", path: path, name: previewBaseName(path) });
  });
  return button;
}

/* A finished tool call writes its own verdict onto the card: how it ended,
 * how long it took, and what came back. */
function paintToolResult(card, payload, event, startedAt) {
  var state = card.querySelector(".state");
  var took = elapsed(startedAt || "", event.created_at || "");
  if (state) {
    state.removeAttribute("data-tool-running");
    state.textContent = (event.type === "session.tool_call.failed" ? "\u5931\u8d25" : "\u6210\u529f") +
      (took ? " \u00b7 " + took : "");
  }
  fillToolOutput(card, payload, event);
}

/* Arguments are drawn by what the tool does with them: a command is a shell
 * block, a program is source, a path and line range are a caption. Anything
 * the renderer does not know stays key=value lines. */
function metaLine(values) {
  var parts = [];
  Object.keys(values).forEach(function (key) {
    var value = values[key];
    if (value === undefined || value === null || value === "") { return; }
    parts.push(key + "=" + (typeof value === "string" ? value : JSON.stringify(value)));
  });
  return parts.length ? el("div", { class: "tool-meta" }, parts.join(" \u00b7 ")) : null;
}

function toolArgsNodes(name, args) {
  var rest = {};
  Object.keys(args).forEach(function (key) { rest[key] = args[key]; });
  function take(key) { var value = rest[key]; delete rest[key]; return value; }
  var nodes = [];
  if (name === "Bash" && typeof args.command === "string") {
    take("command");
    nodes.push(el("div", { class: "tool-args" }, renderCode(args.command, "bash")));
  } else if (name === "REPL" && typeof args.code === "string") {
    take("code");
    nodes.push(el("div", { class: "tool-args" }, renderCode(args.code, "javascript")));
  } else if (name === "Write") {
    var file = take("file") || take("file_path");
    var mode = take("mode");
    var content = take("content");
    if (file) {
      nodes.push(el("div", { class: "tool-meta" },
        String(file) + (mode ? " \u00b7 " + mode : "")));
    }
    if (typeof content === "string") {
      nodes.push(el("div", { class: "tool-args" },
        renderCode(content, languageForPath(file || "") || "text")));
    }
  } else if (name === "Read") {
    var readFile = take("file") || take("file_path");
    var start = take("line_start");
    var end = take("line_end");
    if (readFile) {
      var range = "";
      if (start !== undefined || end !== undefined) {
        range = " \u00b7 \u884c " + (start || 1) + "\u2013" + (end || "\u2026");
      }
      nodes.push(el("div", { class: "tool-meta" }, String(readFile) + range));
    }
  } else if (name === "Grep" || name === "Glob") {
    var query = [take("pattern"), take("path"), take("include"), take("glob")]
      .filter(function (value) { return value !== undefined && value !== null && value !== ""; })
      .join("  ");
    if (query) { nodes.push(el("div", { class: "tool-meta" }, query)); }
  } else if (name === "Team") {
    var team = [take("subagent_type"), take("description")].filter(Boolean).join(" \u00b7 ");
    if (team) { nodes.push(el("div", { class: "tool-meta" }, team)); }
    var prompt = take("prompt");
    if (typeof prompt === "string") { nodes.push(el("pre", { class: "args" }, prompt)); }
  }
  var leftover = metaLine(rest);
  if (nodes.length) {
    if (leftover) { nodes.push(leftover); }
    return nodes;
  }
  if (!Object.keys(args).length) { return []; }
  var pre = el("pre", { class: "args" });
  paintCode(pre, JSON.stringify(args, null, 2), "json");
  return [pre];
}

/* Output arrives as whatever the tool printed: a JSON document, a diff, source
 * code or a log. The order below is conservative — a log that merely starts
 * with "{" or contains "---" falls back to text instead of being misread. */
var OUT_FOLD_LINES = 120;
var OUT_PREVIEW_LINES = 40;
var OUT_FOLD_CHARS = 8192;
var OUT_PREVIEW_CHARS = 4096;

function toolOutputKind(card, payload, content) {
  var parsed = parseJsonText(content);
  if (parsed) { return { text: parsed.pretty, language: "json" }; }
  if (/(^|\n)diff --git /.test(content) || /(^|\n)@@ -\d/.test(content)) {
    return { text: content, language: "diff" };
  }
  if ((payload.tool_name || "") === "Read") {
    var args = card._toolArgs || {};
    var language = languageForPath(args.file || args.file_path || "");
    if (language) { return { text: content, language: language }; }
  }
  return { text: content, language: "" };
}

function toolOutputNotes(payload, failed) {
  var parts = [];
  if (!failed && typeof payload.exit_code === "number" && payload.exit_code !== 0) {
    parts.push("\u9000\u51fa\u7801 " + payload.exit_code);
  }
  if (payload.timed_out) { parts.push("\u8d85\u65f6"); }
  if (payload.canceled) { parts.push("\u5df2\u53d6\u6d88"); }
  if (payload.truncated && !payload.omitted) { parts.push("\u8f93\u51fa\u5df2\u622a\u65ad"); }
  // A projected payload lists the fields it left out in omitted: they were not
  // sent, not truncated, and a caller can fetch them on demand (fields=full or
  // fields=blob). Reporting "\u8f93\u51fa\u5df2\u622a\u65ad" for those would be wrong.
  if (payload.omitted) { parts.push("\u5927\u5b57\u6bb5\u672a\u4e0b\u53d1\uff08\u53ef\u6309\u9700\u53d6\uff09"); }
  if (typeof payload.steps === "number" && payload.steps > 1) { parts.push("\u6b65\u9aa4 " + payload.steps); }
  return parts.join(" \u00b7 ");
}

function paintToolNotes(card, payload, event) {
  var body = card.querySelector(".tool-body");
  if (!body) { return; }
  var label = toolOutputNotes(payload, event && event.type === "session.tool_call.failed");
  var notes = body.querySelector(".tool-notes");
  if (!label) { if (notes) { notes.remove(); } return; }
  if (!notes) {
    notes = el("div", { class: "tool-notes" });
    body.insertBefore(notes, body.querySelector("pre.out") || null);
  }
  notes.textContent = label;
}

/* fillToolOutput is shared by the transcript and the live stream so a call's
 * output reads the same whichever path drew the card. Outputs past the fold
 * limit render their start; the rest is one click away. */
export function fillToolOutput(card, payload, event) {
  var body = card && card.querySelector(".tool-body");
  var pre = body && body.querySelector("pre.out");
  if (!body || !pre) { return; }
  var failed = Boolean(event && event.type === "session.tool_call.failed");
  var raw = failed ? (payload.error || "") :
    (typeof payload.content === "string" ? payload.content : JSON.stringify(payload.content || "", null, 2));
  var kind = failed ? { text: raw, language: "" } : toolOutputKind(card, payload, raw);
  var full = kind.text;
  var lines = full.split("\n");
  var foldable = !failed && (lines.length > OUT_FOLD_LINES || full.length > OUT_FOLD_CHARS);
  var expanded = false;

  function previewText() {
    var first = lines.slice(0, OUT_PREVIEW_LINES).join("\n");
    if (first.length > OUT_PREVIEW_CHARS) {
      first = first.slice(0, OUT_PREVIEW_CHARS);
      var cut = first.lastIndexOf("\n");
      if (cut > 0) { first = first.slice(0, cut); }
    }
    return first;
  }
  function foldLabel() {
    var preview = previewText();
    var hiddenLines = lines.length - preview.split("\n").length;
    var hiddenChars = Math.max(0, full.length - preview.length);
    var parts = [];
    if (hiddenLines > 0) { parts.push(hiddenLines + " \u884c"); }
    if (hiddenChars > 0) { parts.push("~" + humanSize(hiddenChars)); }
    return "\u663e\u793a\u5168\u90e8\uff08\u8fd8\u6709 " + parts.join(" \u00b7 ") + "\uff09";
  }
  function paint() {
    paintCode(pre, (!foldable || expanded) ? full : previewText(), kind.language);
  }
  paint();
  paintToolNotes(card, payload, event);
  if (!full) {
    var stale = body.querySelector(".tool-actions");
    if (stale) { stale.remove(); }
    return;
  }

  var actions = body.querySelector(".tool-actions");
  if (!actions) {
    actions = el("div", { class: "tool-actions" });
    var children = body.querySelector(".tool-children");
    if (children) { body.insertBefore(actions, children); } else { body.appendChild(actions); }
  }
  clear(actions);
  var copy = el("button", { type: "button", class: "tool-copy" }, "\u590d\u5236\u8f93\u51fa");
  copy.addEventListener("click", function () { copyText(full, copy); });
  actions.appendChild(copy);
  if (foldable) {
    var more = el("button", { type: "button", class: "out-more" }, foldLabel());
    more.addEventListener("click", function () {
      expanded = !expanded;
      more.textContent = expanded ? "\u6536\u8d77" : foldLabel();
      paint();
    });
    actions.appendChild(more);
  }
}

export function buildTool(call) {
  var args = call.arguments || {};
  var card = el("details", { class: "tool" },
    el("summary", null,
      el("span", { class: "name" }, call.tool_name || "tool"),
      el("span", { class: "arg" }, toolSummary(call.tool_name, args)),
      el("span", { class: "calls", hidden: "hidden" }),
      el("span", { class: "state" }, "\u8fdb\u884c\u4e2d"),
      toolOpenButton(call)),
    el("div", { class: "tool-body" }));
  var body = card.querySelector(".tool-body");
  toolArgsNodes(call.tool_name || "", args).forEach(function (node) {
    body.appendChild(node);
  });
  body.appendChild(el("pre", { class: "out" }, ""));
  body.appendChild(el("div", { class: "tool-children", hidden: "hidden" }));
  card._toolArgs = args;
  card._toolName = call.tool_name || "";
  return card;
}

/* A turn's tool calls, folded behind a header per message.
 *
 * A question can leave dozens of calls behind it, and one line per call turns
 * the transcript into a wall of tool rows that has to be scrolled past to
 * find the next thing the agent said. Each fold covers the calls one message
 * led to, so the reader can see which message prompted which calls.
 *
 * A fold that holds a single call still folds, and names that call on its
 * header line: a bare row among folded groups breaks the rhythm, and the
 * header would otherwise hide the only thing it holds. */
/* A fold's header names the calls it holds.
 *
 * Consecutive calls of the same tool collapse to "Bash ×3": three reads of the
 * same file are one action repeated, and listing them separately is how a fold
 * of forty rows still read as forty different things. A different tool starts a
 * new run. A failure does not break the run — the header already reports how
 * many failed, and the failed call is the one card the fold opens on its own —
 * so "Read ×2" stays one action rather than becoming two rows. */
export function toolRunLabel(cards) {
  if (!cards || !cards.length) { return "\u5de5\u5177\u8c03\u7528 0 \u6b21"; }
  var parts = [];
  var run = null;
  var runCount = 0;
  var total = 0;

  function flush() {
    if (!run) { return; }
    parts.push(runCount > 1 ? run + " \u00d7" + runCount : run);
    run = null;
    runCount = 0;
  }

  cards.forEach(function (card) {
    var nameNode = card.querySelector(".name");
    var name = nameNode ? nameNode.textContent : "tool";
    total += 1;
    if (run !== name) {
      flush();
      run = name;
      runCount = 1;
      return;
    }
    runCount += 1;
  });
  flush();

  var shown = parts.slice(0, 3).join(" \u00b7 ");
  if (parts.length > 3) { shown += " \u00b7 \u2026"; }
  return parts.length > 1 ? shown + " \u00b7 " + total + " \u6b21" : shown;
}

export function toolRun(parent, options) {
  var run = { group: null, body: null, cards: [], failures: 0, count: null, fails: null, team: "", groups: [] };
  /* A live fold is shown while its calls run: the reader watching a turn needs
     to see the command and what it returned, not a summary line that hides
     both. A finished turn keeps the folds closed — the process is history
     there, one click away. */
  var live = Boolean(options && options.live);

  /* The REPL rows of this fold, by the program they run. An inner call names
   * the program it belongs to (`script_call_id`) and the REPL call names the
   * same program (`script_id`), so the pair is what lets one be drawn inside
   * the other. Keyed by call_turn_id as well: two agents may run the same
   * program text, and their steps must not land in each other's row.
   *
   * Kept across segment(): an inner call follows the row that issued it even
   * when a message closed the fold in between. */
  var chains = {};

  /* The REPL row a call with no matching chain still belongs to: records
   * written before the outer call carried `script_id` have only the inner
   * half of the pair. A program runs its inner calls one after another, so the
   * most recently opened REPL row of the same agent call is the parent in
   * every ordinary case. Two programs launched in the same batch are the
   * exception, and there the steps can land under the wrong one — still
   * nested, but with the wrong owner, which is the price of a record that
   * does not say. */
  var openByCall = {};

  function openKey(event) {
    return (event && event.call_turn_id) || "";
  }

  function chainKey(scriptID, event) {
    if (!scriptID) { return ""; }
    return scriptID + "|" + ((event && event.call_turn_id) || "");
  }

  function isProgram(payload) {
    return Boolean(payload && payload.script_id);
  }

  /* The tool that runs a program, and therefore owns the calls made inside it.
   * Spelled here as the fallback for records written before the outer call
   * carried `script_id`: those have the inner half of the pair only. */
  var PROGRAM_TOOL = "REPL";

  function isProgramRow(payload) {
    return isProgram(payload) || Boolean(payload && payload.tool_name === PROGRAM_TOOL);
  }

  function bumpCalls(owner) {
    var badge = owner.querySelector("summary > .calls");
    if (!badge) { return; }
    var count = owner.querySelectorAll(":scope > .tool-body > .tool-children > .tool").length;
    badge.textContent = "\u21b3 " + count;
    badge.hidden = count === 0;
  }

  function paint() {
    if (!run.group) { return; }
    var label = toolRunLabel(run.cards);
    // A fold that holds one call would otherwise hide the only thing it has:
    // name what that call did on the header line. The tool name is already
    // there, so only the argument is added.
    if (run.cards.length === 1) {
      var arg = run.cards[0].querySelector(".arg");
      var detail = (arg && arg.textContent) || "";
      if (detail) { label += " \u00b7 " + detail; }
    }
    run.group.setAttribute("data-run-base", label);
    run.group.setAttribute("data-run-team", run.team || "");
    run.count.textContent = teamLabel(run.group);
    run.fails.textContent = run.failures ? " \u00b7 " + run.failures + " \u5931\u8d25" : "";
  }

  /* Which team the calls belong to, when this box holds more than one: two
   * Teams dispatch in parallel, and an unlabelled fold of two calls cannot say
   * which call went with which. One team needs no label. */
  function teamLabel(group) {
    var teams = {};
    run.groups.forEach(function (node) {
      var name = node.getAttribute("data-run-team") || "";
      if (name) { teams[name] = true; }
    });
    var base = group.getAttribute("data-run-base") || "";
    var team = group.getAttribute("data-run-team") || "";
    return Object.keys(teams).length > 1 && team ? team + " \u00b7 " + base : base;
  }

  run.labelTeams = function () {
    run.groups.forEach(function (node) {
      var count = node.querySelector("summary > .count");
      if (count) { count.textContent = teamLabel(node); }
    });
  };

  /* Every call goes into a fold, even a lone one: a message followed by one
   * raw tool row and a message followed by a folded group read as two
   * different things, and the row is what breaks the rhythm of the
   * transcript.
   *
   * A call a program made belongs inside the call that ran the program, not
   * beside it: listed flat, `Bash` and `Read` read as calls the model made
   * itself, and the REPL row above them explains nothing. A call whose owner
   * is not in this fold — the record was trimmed, the fold was closed before
   * it appeared — stays at the top level rather than disappearing. */
  run.add = function (node, payload, event) {
    var inner = Boolean(payload && payload.script_call_id);
    var owner = chains[chainKey(payload && payload.script_call_id, event)];
    if (!owner && inner) { owner = openByCall[openKey(event)]; }
    var slot = owner && owner.querySelector(":scope > .tool-body > .tool-children");
    if (slot) {
      slot.hidden = false;
      slot.appendChild(node);
      bumpCalls(owner);
      return node;
    }
    if (!run.group) {
      run.count = el("span", { class: "count" });
      run.fails = el("span", { class: "fails" });
      run.group = el("details", { class: "tool-group" },
        el("summary", null, run.count, run.fails));
      run.body = el("div", { class: "tool-group-body" });
      run.group.appendChild(run.body);
      run.groups.push(run.group);
      parent.appendChild(run.group);
    }
    run.body.appendChild(node);
    run.cards.push(node);
    if (isProgramRow(payload)) {
      if (isProgram(payload)) { chains[chainKey(payload.script_id, event)] = node; }
      openByCall[openKey(event)] = node;
      bumpCalls(node);
    }
    paint();
    return node;
  };

  run.failure = function () {
    run.failures += 1;
    paint();
  };

  /* A message closes the current fold: the tools after it are what that
   * message led to, and folding them together with the ones it explained
   * makes the next message look unmotivated. */
  run.segment = function () {
    run.group = null;
    run.body = null;
    run.cards = [];
    run.failures = 0;
    run.count = null;
    run.fails = null;
  };

  /* A Team change closes the fold too: two Teams dispatch in parallel, and
   * their calls landing in one fold is what turned "Read login.ts" into an
   * anonymous "工具调用 2 次" the reader cannot attribute to either. */
  run.setTeam = function (name) {
    var next = name || "";
    if (next === run.team) { return; }
    run.team = next;
    run.segment();
  };

  return run;
}
