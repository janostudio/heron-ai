/* A turn drawn once it is on disk: messages, tools, folded processes, delivery
 * and recall, approvals, and the chat the record page paints. */
import { clear, el, icon, tag, text } from "../core/dom.js";
import { cacheRate, clock, elapsed, stamp, tokenCount } from "../core/format.js";
import { messageCopyButton, renderMarkdown } from "../core/render.js";
import { shell } from "../core/refs.js";
import { activeSessionID, askSlot, currentRecord, liveTurnViews, recallEpoch, setAskSlot, setLiveTurnViews } from "../core/state.js";
import { recordPane } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { humanSize, writeDraft } from "./composer.js";
import { HISTORY_PAGE_TURNS, createLiveTurn, dropEmptyHint, oldestSeqOf, openTurnIds } from "./live.js";
import { openPreview, previewBaseName } from "./preview.js";
import { fetchRecordPage, loadTurnEvents, mergeRecordEvents, recordSessionID, reloadRecord, rememberHistory, syncRefreshNotice } from "./record.js";
import { groupStats, indexSessions, markRedelivered, progressAndAnswer, questionGroups, rowsFor, renderTree, sessionOfEvent, sessionsByTurn, teamTurnIndex, tickRunning } from "./session-tree.js";
import { isMetaSession } from "./sidebar.js";

/* ---------- pause requests ---------- */
/* The page selects sessions by click, not by URL, so the id has to be kept
 * while a record is on screen: the streaming path redraws the card after the
 * URL has stopped mentioning it. */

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
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/events", {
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
    // The decision belongs to a session: the endpoint takes it from the query
    // string, and sending it in the body too keeps the two ends agreeing.
    apiFetch("/api/approvals?session_id=" + encodeURIComponent(sessionID), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        request_id: approval.request_id,
        session_id: sessionID,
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

export function renderChat(record) {
  var wrap = el("div", { class: "chat" });
  var turns = groupByTurn(record.events || []);
  var turnPages = {};
  (record.turns || []).forEach(function (pageTurn) { turnPages[pageTurn.id] = pageTurn; });
  fillTurnUsage(turns, record.turn_usage);
  // A turn the record still has open is drawn as a live one and handed to the
  // stream, so the events that follow it are appended instead of dropped.
  var open = openTurnIds(record.events || []);
  setLiveTurnViews({});
  if (turns.length === 0) {
    wrap.appendChild(el("div", { class: "empty" }, "\u65b0\u4f1a\u8bdd\uff0c\u8f93\u5165\u7b2c\u4e00\u53e5\u5f00\u59cb\u3002"));
    // The slot exists before the first turn does: a question can be the very
    // first thing that comes back.
    setAskSlot(el("div", { class: "ask-slot" }));
    return wrap;
  }

  /* Older turns are not in memory: a walk back asks the server for the page
   * that ends before the oldest turn already on screen. The bar sits at the
   * top and loads that page as soon as it comes into view. */
  var loadingOlder = false;
  var older = null;
  var observer = null;

  function historyState() {
    return (currentRecord && currentRecord.history) || record.history || {};
  }

  function hasOlder() {
    return !!historyState().hasMoreBefore;
  }

  function paintOlderBar() {
    if (older) { older.remove(); older = null; }
    if (!hasOlder()) {
      if (observer) { observer.disconnect(); observer = null; }
      return;
    }
    older = el("button", { type: "button", class: "load-older" },
      "\u52a0\u8f7d\u66f4\u65e9\u7684 " + HISTORY_PAGE_TURNS + " \u4e2a\u56de\u5408");
    older.addEventListener("click", loadOlder);
    wrap.insertBefore(older, wrap.firstChild);
    watchOlderBar();
  }

  /* Observing the bar rather than listening to scroll: the pane this lives in
   * changes with the layout (chat, record, narrow), and an intersection is
   * the same question in all of them. */
  function watchOlderBar() {
    if (typeof IntersectionObserver !== "function") { return; }
    if (observer) { observer.disconnect(); }
    observer = new IntersectionObserver(function (entries) {
      entries.forEach(function (entry) { if (entry.isIntersecting) { loadOlder(); } });
    }, { rootMargin: "200px 0px 0px 0px" });
    observer.observe(older);
  }

  function loadOlder() {
    if (loadingOlder || !hasOlder() || !older) { return; }
    var sessionID = recordSessionID(currentRecord) || recordSessionID(record);
    var before = historyState().oldestSeq || oldestSeqOf((currentRecord && currentRecord.events) || record.events);
    if (!sessionID || !before) { return; }
    loadingOlder = true;
    var label = older.textContent;
    older.textContent = "\u52a0\u8f7d\u4e2d\u2026";
    older.disabled = true;

    fetchRecordPage(sessionID, "limit_turns=" + HISTORY_PAGE_TURNS + "&before=" + before)
      .then(function (page) {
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
        var index = indexSessions((currentRecord && currentRecord.events) || []);
        var sessionOf = sessionsByTurn(page.events || []);
        questionGroups(olderTurns, (currentRecord && currentRecord.nodes) || []).forEach(function (group) {
          fragment.appendChild(renderQuestion(group, olderPages, index, sessionOf));
        });
        wrap.insertBefore(fragment, wrap.firstChild);
        // Inserting above the viewport must not move what the reader is looking at.
        if (pane) { pane.scrollTop = pane.scrollHeight - keepFromBottom; }
      })
      .catch(function (error) {
        if (error && error.unauthorized) { return; }
        syncRefreshNotice("\u8bfb\u53d6\u66f4\u65e9\u7684\u56de\u5408\u5931\u8d25\uff1a" + error.message);
      })
      .then(function () {
        loadingOlder = false;
        paintOlderBar();
        if (older) { older.textContent = label; }
      });
  }

  paintOlderBar();

  /* One block per question, with the Team sessions that answered it inside.
   * The turns themselves are unchanged: they are drawn by the same renderer as
   * before, one level in, behind a fold that is closed by default. */
  var sessionIndex = indexSessions(record.events || []);
  var sessionOf = sessionsByTurn(record.events || []);
  var groups = questionGroups(turns, record.nodes || []);
  var rendered = {};
  groups.forEach(function (group) {
    var hasOpen = group.turns.some(function (turn) { return open[turn.id]; });
    if (hasOpen) {
      group.turns.forEach(function (turn) { rendered[turn.id] = true; });
      wrap.appendChild(renderOpenGroup(group, turnPages, sessionIndex, sessionOf, record));
      dropEmptyHint();
      return;
    }
    group.turns.forEach(function (turn) { rendered[turn.id] = true; });
    wrap.appendChild(renderQuestion(group, turnPages, sessionIndex, sessionOf));
    dropEmptyHint();
  });
  /* Turns the grouping does not know about (an older record with no causes)
   * are still drawn, one block each: a missing parent link must not hide a
   * turn from the page. */
  turns.forEach(function (turn) {
    if (rendered[turn.id]) { return; }
    if (open[turn.id]) {
      var live = createLiveTurn(turn.id);
      live.replaying = true;
      turn.events.forEach(function (past) { live.push(past); });
      live.replaying = false;
      liveTurnViews[turn.id] = live;
      wrap.appendChild(live.box);
      dropEmptyHint();
      return;
    }
    wrap.appendChild(renderTurn(turn, turnPages[turn.id]));
    dropEmptyHint();
  });
  /* A folded turn is the record keeping its response small, not a question to
     the reader: the process is one request away, so fetch it as the page
     renders. The control stays until that request lands, and stays put if it
     fails. */
  Array.prototype.forEach.call(wrap.querySelectorAll(".turn-expand"), function (bar) {
    if (bar.expandNow) { bar.expandNow(); }
  });
  /* The slot is not part of the transcript. A card placed after the last turn
   * moves as the conversation grows — the same question would appear at a
   * different height every time — so the caller puts it directly above the
   * composer, where a person is already looking when a turn stops to ask. */
  setAskSlot(el("div", { class: "ask-slot" }));
  renderAskInto(askSlot, record);
  return wrap;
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
     * hand-off looked like a turn with nothing to say. */
    if (event.type === "session.record.published") {
      var published = payload.record || {};
      if (published.name === "CoordinatorReply" && published.summary) {
        turn.recordReply = published.summary;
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
    }
    if (event.type === "session.turn.started") {
      if (payload.input) { turn.input = payload.input; }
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
/* team + call name → the agent that runs it. Built from the record's nodes
 * and the configured topology: the first says what ran, the second also knows
 * the calls that were configured but never started. */
export var callAgents = {};

export function indexCallAgents(record, topology) {
  callAgents = {};
  function put(team, call, agent) {
    if (!team || !call || !agent) { return; }
    callAgents[team + "\u0000" + call] = agent;
  }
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
  /* The 思考 tag is drawn by CSS (see .think-text::before): the paragraph keeps
     the model's own words, so what is copied and what is read is the same
     string. Blank lines are the exception — the paragraph is pre-wrapped, so
     every empty line the model wrote stays an empty line, and a fold of them
     reads as gaps the text does not have. */
  return el("div", { class: "think-text" }, String(text).replace(/\n{2,}/g, "\n"));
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
    apiFetch("/api/sessions/recall", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ session_id: sessionID, flow_turn_id: turnID })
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
 * same place — and the record's folding is a size decision, not a question for
 * the reader, so the process is fetched as soon as the page renders. The
 * control stays as the fallback when that request fails. */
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
  details.expandNow = load;
  return details;
}

/* ---------- one question, one block ---------- */

/* The sessions of a group, in first-seen order, with the numbers the tree
 * needs. A turn can hold two sessions (a dispatch and the reply that came back
 * inside it); both belong to the question, so both are listed. */
function groupSessionRows(group, sessionIndex, sessionOf) {
  var seen = {};
  var rows = [];
  group.turns.forEach(function (turn) {
    (sessionOf[turn.id] || []).forEach(function (id) {
      if (seen[id] || !sessionIndex.byID[id]) { return; }
      seen[id] = true;
      rows.push(sessionIndex.byID[id]);
    });
  });
  return rows;
}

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
    el("div", { class: "body" }, turn.input));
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
  return el("div", { class: "msg from-agent ut-answer" },
    el("div", { class: "who" }, "\u7b54\u590d", stamp(turn.endedAt)),
    el("div", { class: "body markdown" }, renderMarkdown(turn.reply)),
    messageCopyButton(turn.reply));
}

/* The process of a question, one level in. Closed by default: the reader who
 * wants "how" opens it, and the reader who wants "what happened" never has to
 * scroll past it. */
function timelineNode(group, turnPages, sessionIndex, sessionOf) {
  var tools = 0;
  group.turns.forEach(function (turn) {
    turn.events.forEach(function (event) {
      if (event.type === "session.tool_call.started") { tools += 1; }
    });
  });
  var details = el("details", { class: "ut-timeline" },
    el("summary", null, "\u5c55\u5f00\u65f6\u95f4\u7ebf \u00b7 " + group.turns.length +
      " \u4e2a\u56de\u5408" + (tools ? " \u00b7 " + tools + " \u6b21\u5de5\u5177" : "")));
  var body = el("div", { class: "ut-timeline-body" });
  group.turns.forEach(function (turn, position) {
    var sessionID = (sessionOf[turn.id] || [])[0] || "";
    var session = sessionIndex.byID[sessionID];
    body.appendChild(renderTurn(turn, turnPages[turn.id], {
      hideInput: position === 0,
      hideReply: true,
      hideDeliveries: true,
      depth: session ? depthOfSession(sessionIndex, sessionID) : 0,
      label: session ? sessionLabel(session) : ""
    }));
  });
  details.appendChild(body);
  return details;
}

function depthOfSession(sessionIndex, id) {
  var depth = 0;
  var seen = {};
  var current = id;
  while (current && sessionIndex.byID[current] && !seen[current]) {
    seen[current] = true;
    var parent = sessionIndex.byID[current].dispatchedBy;
    if (!parent || !sessionIndex.byID[parent]) { break; }
    depth += 1;
    current = parent;
  }
  return depth;
}

function sessionLabel(session) {
  if (!session) { return ""; }
  var team = session.team || "team";
  return session.instance ? team + " #" + session.instance : team;
}

/* The tree's rows open onto what that session did: its own turns, their tool
 * folds and thinking. A session's rows are a subset of the question's turns —
 * a turn can hold two sessions (a dispatch and the reply that came back inside
 * it), so the same turn can appear under both, which is the truth of it. */
function sessionTree(group, rows, turnPages, sessionIndex, sessionOf, answerID) {
  var page = turnPages || {};
  return renderTree(rows, {
    body: function (row) {
      return buildSessionDetail(group, row, page, answerID);
    }
  });
}

/* Events fetched for a turn the record folded away, by turn id. One fetch per
 * question serves every row of that question: the endpoint answers the whole
 * user turn. */
var fetchedTurnEvents = {};
var pendingTurnEvents = {};

/* One request per question, shared by every reader of it: the folded turn's
 * own process control and each session row open ask for the same events. */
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

/* A session row opens onto what that session did. The record a page arrives
 * with may have folded the process away — then the rows are built from the
 * server's session summary and there are no events to draw, so the detail asks
 * for them on the first open instead of claiming there is nothing. */
function buildSessionDetail(group, row, page, answerID) {
  var detail = el("div", { class: "ts-detail" });
  if (renderSessionDetail(detail, group, row, page, answerID)) { return detail; }

  var sessionID = currentRecord && recordSessionID(currentRecord);
  if (!sessionID) { return detail; }
  var cached = fetchedTurnEvents[group.root];
  if (cached) {
    if (!renderSessionDetail(detail, { root: group.root, turns: cached }, row, page, answerID)) {
      detail.appendChild(el("div", { class: "ts-empty" }, "这个会话没有往返记录"));
    }
    return detail;
  }

  detail.appendChild(el("div", { class: "ts-empty" }, "加载中…"));
  loadTurnTurns(sessionID, group.root).then(function (turns) {
    clear(detail);
    if (!renderSessionDetail(detail, { root: group.root, turns: turns }, row, page, answerID)) {
      detail.appendChild(el("div", { class: "ts-empty" }, "这个会话没有往返记录"));
    }
  }).catch(function (error) {
    clear(detail);
    detail.appendChild(el("div", { class: "ts-empty" },
      "加载失败：" + ((error && error.message) || String(error))));
  });
  return detail;
}

/* Draws the session's own record into detail; false when there is nothing to
 * draw from what is in hand. */
function renderSessionDetail(detail, group, row, page, answerID) {
  var mine = sessionEvents(group, row.id);
  var calls = sessionRounds(mine);
  if (calls.length) {
    detail.appendChild(renderRounds(calls));
    return true;
  }
  /* A session whose record carries no agent rounds (a command-only Team, or an
   * older record) still has its turns: draw those so the row is not a dead
   * end. The turn's own session list is recomputed here because a fetched
   * question carries the turns the page never had. */
  var events = [];
  group.turns.forEach(function (turn) { turn.events.forEach(function (event) { events.push(event); }); });
  var turnSessions = sessionsByTurn(events);
  var turns = group.turns.slice()
    .sort(function (a, b) { return a.firstSeq - b.firstSeq; })
    .filter(function (turn) { return (turnSessions[turn.id] || []).indexOf(row.id) >= 0; });
  turns.forEach(function (turn) {
    detail.appendChild(renderTurn(turn, page[turn.id], {
      hideInput: true,
      hideReply: turn.id === answerID,
      hideDeliveries: true
    }));
  });
  return turns.length > 0;
}

/* ---------- L2: one row per model round ---------- */

/* The events of one session, with the agent layer's missing session id resolved
 * through the Team turn it belongs to. */
function sessionEvents(group, sessionID) {
  var events = [];
  group.turns.forEach(function (turn) {
    turn.events.forEach(function (event) { events.push(event); });
  });
  var turnIndex = teamTurnIndex(events);
  return events.filter(function (event) {
    return sessionOfEvent(event, turnIndex) === sessionID;
  });
}

function pad2(value) { return value < 10 ? "0" + value : String(value); }

function firstLine(text) {
  var line = String(text || "").trim().split("\n")[0] || "";
  return line.length > 120 ? line.slice(0, 120) : line;
}

function formatDuration(ms) {
  if (!ms || ms < 1000) { return ""; }
  var seconds = Math.round(ms / 1000);
  if (seconds < 60) { return seconds + "s"; }
  var minutes = Math.floor(seconds / 60);
  return minutes < 60 ? minutes + "m" + (seconds % 60 ? (seconds % 60) + "s" : "")
    : Math.floor(minutes / 60) + "h" + (minutes % 60 ? (minutes % 60) + "m" : "");
}

/* What the model asked for in one round, in one line: consecutive calls of the
 * same tool collapse to `Bash x3`, and the first call's key argument says what
 * it was run on. */
function roundAction(tools) {
  if (!tools.length) { return ""; }
  var parts = [];
  var run = null;
  tools.forEach(function (tool) {
    var payload = tool.payload || {};
    var name = payload.tool_name || "tool";
    if (run && run.name === name) { run.count += 1; return; }
    run = { name: name, count: 1, arg: toolSummary(name, payload.arguments || {}) };
    parts.push(run);
  });
  return parts.slice(0, 3).map(function (item) {
    var label = item.count > 1 ? item.name + " \u00d7" + item.count : item.name;
    return item.arg ? label + " " + String(item.arg).slice(0, 48) : label;
  }).join(" \u00b7 ") + (parts.length > 3 ? " \u00b7 \u2026" : "");
}

/* sessionRounds groups a session's events by agent call and round number.
 *
 * The engine writes the round number on both the model response and the tool
 * calls it asked for, so one round is that response plus its calls: what was
 * asked, what came back, and how long the model itself took. */
export function sessionRounds(events) {
  var calls = [];
  var byCall = {};
  events.forEach(function (event) {
    var callID = event.call_turn_id || "";
    if (!callID) { return; }
    var payload = event.payload || {};
    var isResponse = event.type === "session.agent.model_response";
    var isStarted = event.type === "session.tool_call.started";
    var isEnded = event.type === "session.tool_call.completed" || event.type === "session.tool_call.failed";
    if (!isResponse && !isStarted && !isEnded) { return; }

    var call = byCall[callID];
    if (!call) {
      call = { id: callID, agent: callID.slice(callID.lastIndexOf(":") + 1), rounds: [], byNumber: {} };
      byCall[callID] = call;
      calls.push(call);
    }
    var number = typeof payload.round === "number" ? payload.round : 0;
    var round = call.byNumber[number];
    if (!round) {
      round = {
        number: number, agent: call.agent, firstSeq: event.seq, tools: [], toolByID: {},
        response: null, durationMS: 0, model: "", tokens: 0,
        failed: false, error: "", conclusion: ""
      };
      call.byNumber[number] = round;
      call.rounds.push(round);
    }
    if (isResponse) {
      round.response = event;
      round.durationMS = payload.duration_ms || 0;
      round.model = payload.model || "";
      var usage = payload.usage || {};
      round.tokens = (usage.prompt_tokens || 0) + (usage.completion_tokens || 0);
      var view = modelReply(payload);
      if (view.body) { round.conclusion = view.body; }
      return;
    }
    if (isStarted) {
      var key = payload.tool_call_id || ("seq-" + event.seq);
      var tool = { id: key, payload: payload, started: event, ended: null, failed: false, error: "", took: "" };
      round.toolByID[key] = tool;
      round.tools.push(tool);
      return;
    }
    var done = round.toolByID[payload.tool_call_id || ""];
    if (!done) { return; }
    done.ended = event;
    done.failed = event.type === "session.tool_call.failed";
    done.error = payload.error || "";
    done.took = elapsed(done.started.created_at || "", event.created_at || "");
    if (done.failed && !round.error) { round.error = firstLine(done.error); }
  });

  calls.forEach(function (call) {
    call.rounds.sort(function (a, b) { return a.number - b.number; });
    call.rounds.forEach(function (round) {
      round.action = roundAction(round.tools);
      round.failed = round.tools.some(function (tool) { return tool.failed; });
    });
  });
  return calls;
}

function roundBody(round) {
  var body = el("div", { class: "rd-body" });
  var payload = (round.response && round.response.payload) || {};
  var thought = reasoningText(payload);
  if (thought) { body.appendChild(thinkingText(thought)); }
  round.tools.forEach(function (tool) {
    var card = buildTool(tool.payload);
    if (tool.ended) {
      var state = card.querySelector(".state");
      if (state) {
        state.textContent = (tool.failed ? "\u5931\u8d25" : "\u6210\u529f") + (tool.took ? " \u00b7 " + tool.took : "");
      }
      var pre = card.querySelector("pre.out");
      if (pre) {
        var content = (tool.ended.payload || {}).content;
        pre.textContent = tool.failed ? tool.error
          : (typeof content === "string" ? content : JSON.stringify(content || "", null, 2));
      }
      if (tool.failed) { card.open = true; }
    }
    body.appendChild(card);
  });
  if (round.conclusion) {
    body.appendChild(el("div", { class: "body markdown" }, renderMarkdown(round.conclusion)));
  }
  return body;
}

function roundRow(round) {
  var summary = el("summary", { class: "rd-row" },
    el("span", { class: "rd-no" }, pad2(round.number + 1)),
    el("span", { class: "rd-action" }, round.action || "\uff08\u65e0\u5de5\u5177\u8c03\u7528\uff09"),
    round.failed ? el("span", { class: "rd-bad" }, "\u2717 " + (round.error || "\u5931\u8d25")) : null,
    el("span", { class: "rd-conclusion" }, firstLine(round.conclusion).slice(0, 60)),
    el("span", { class: "rd-usage" }, [round.model, round.tokens ? tokenCount(round.tokens) : ""].filter(Boolean).join(" ")),
    el("span", { class: "rd-took" }, formatDuration(round.durationMS)));
  var node = el("details", { class: "rd" }, summary);
  var built = false;
  node.addEventListener("toggle", function () {
    if (!node.open || built) { return; }
    built = true;
    node.appendChild(roundBody(round));
  });
  return el("li", { class: "rd-item" }, node);
}

function renderRounds(calls) {
  var wrap = el("div", { class: "rd-list" });
  calls.forEach(function (call) {
    wrap.appendChild(el("div", { class: "rd-agent" },
      call.agent + "\uff08" + call.rounds.length + " \u8f6e\uff09"));
    var list = el("ol", { class: "rd-rows" });
    call.rounds.forEach(function (round) { list.appendChild(roundRow(round)); });
    wrap.appendChild(list);
  });
  return wrap;
}

export function renderQuestion(group, turnPages, sessionIndex, sessionOf) {
  var turns = group.turns.slice().sort(function (a, b) { return a.firstSeq - b.firstSeq; });
  var root = turns[0];
  var redelivered = markRedelivered(turns);
  var split = progressAndAnswer(turns, redelivered);
  var stats = groupStats(turns);
  var rows = rowsFor(groupSessionRows(group, sessionIndex, sessionOf),
    (turnPages[group.root] || {}).sessions, sessionIndex.byID);

  var section = el("section", { class: "user-turn", "data-question": group.root });
  if (root.input) { section.appendChild(questionBlock(root)); }
  var meta = metaText(stats, rows.length);
  if (meta) { section.appendChild(el("div", { class: "ut-meta" }, meta)); }
  if (rows.length) {
    section.appendChild(sessionTree(group, rows, turnPages, sessionIndex, sessionOf, split.answer && split.answer.id));
  }
  if (split.progress.length || (split.dropped && split.dropped.length)) { section.appendChild(progressNode(split)); }
  if (split.answer) {
    section.appendChild(answerNode(split.answer));
    /* A delivery is a message a Team sent the user: it belongs with the answer,
     * not inside a fold the reader has to open to notice it. */
    renderDeliveries(section, split.answer.deliveries);
  }
  if (turns.length) { section.appendChild(timelineNode(group, turnPages, sessionIndex, sessionOf)); }
  return section;
}

/* A question whose turn is still running.
 *
 * The live renderer owns the open turn and appends its events. This section
 * owns what the question looks like from the outside: which sessions are
 * working, for how long, and what they have said so far. It is repainted on
 * streamed events and, once nothing in it runs any more, swapped for the
 * finished rendering — a page left open ends up the same shape as a reload. */
var liveGroups = {};
var liveRefreshTimer = 0;

export function refreshLiveGroups() {
  if (!currentRecord) { return; }
  if (liveRefreshTimer) { return; }
  liveRefreshTimer = setTimeout(function () {
    liveRefreshTimer = 0;
    Object.keys(liveGroups).forEach(function (root) {
      var entry = liveGroups[root];
      if (!entry || !entry.section || !entry.section.isConnected) {
        delete liveGroups[root];
        return;
      }
      entry.refresh();
    });
    tickRunning();
  }, 150);
}

function groupForRoot(events, nodes, root) {
  var found = null;
  questionGroups(groupByTurn(events), nodes || []).forEach(function (group) {
    if (group.root === root) { found = group; }
  });
  return found;
}

function renderOpenGroup(group, turnPages, sessionIndex, sessionOf, record) {
  var root = group.root;
  var rootID = root;
  var turns = group.turns.slice().sort(function (a, b) { return a.firstSeq - b.firstSeq; });
  var openNow = openTurnIds(record.events || {});
  var section = el("section", { class: "user-turn", "data-question": rootID });
  /* The live renderer replays the open turn's own events, starting with the
   * question: drawing it here as well is how the same sentence appeared twice. */
  if (turns[0].input && !openNow[turns[0].id]) { section.appendChild(questionBlock(turns[0])); }

  var metaSlot = el("div", { class: "ut-meta" });
  var treeSlot = el("div", { class: "ut-tree-slot" });
  var progressSlot = el("div", { class: "ut-progress-slot" });
  section.appendChild(metaSlot);
  section.appendChild(treeSlot);
  section.appendChild(progressSlot);

  turns.forEach(function (turn, position) {
    if (openNow[turn.id]) {
      var live = createLiveTurn(turn.id);
      live.replaying = true;
      turn.events.forEach(function (past) { live.push(past); });
      live.replaying = false;
      liveTurnViews[turn.id] = live;
      section.appendChild(live.box);
      return;
    }
    section.appendChild(renderTurn(turn, turnPages && turnPages[turn.id], {
      hideInput: position === 0, hideReply: true, hideDeliveries: true
    }));
  });

  function paint() {
    var events = (currentRecord && currentRecord.events) || [];
    var current = groupForRoot(events, currentRecord && currentRecord.nodes, rootID);
    if (!current) { return; }
    var open = openTurnIds(events);
    var running = current.turns.some(function (turn) { return open[turn.id]; });
    var index = indexSessions(events);
    var byTurn = sessionsByTurn(events);
    var rows = rowsFor(groupSessionRows(current, index, byTurn), null, index.byID);
    var ordered = current.turns.slice().sort(function (a, b) { return a.firstSeq - b.firstSeq; });
    var split = progressAndAnswer(ordered, markRedelivered(ordered));

    /* A row the reader opened stays open: the list is rebuilt on every event,
     * and folding itself under their hands is worse than a stale row. */
    var opened = {};
    Array.prototype.forEach.call(treeSlot.querySelectorAll(".ts-node[open]"), function (node) {
      opened[node.getAttribute("data-session")] = true;
    });

    metaSlot.textContent = metaText(groupStats(current.turns), rows.length);
    clear(treeSlot);
    if (rows.length) {
      treeSlot.appendChild(sessionTree(current, rows, turnPages, index, byTurn, split.answer && split.answer.id));
      Array.prototype.forEach.call(treeSlot.querySelectorAll(".ts-node"), function (node) {
        if (opened[node.getAttribute("data-session")]) { node.open = true; }
      });
    }
    clear(progressSlot);
    if (split.progress.length || (split.dropped && split.dropped.length)) { progressSlot.appendChild(progressNode(split)); }

    if (!running) {
      var replacement = renderQuestion(current, turnPages, index, byTurn);
      section.replaceWith(replacement);
      delete liveGroups[rootID];
    }
  }

  liveGroups[rootID] = { section: section, refresh: paint };
  paint();
  return section;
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
  if (!userTurn) { cls += " exec"; }
  if (turn.origin === "wakeup") { cls += " wakeup"; }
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

  /* The "回合" label named nothing — every block in the transcript is a turn —
     and the labels that do say something were the only content on that line.
     Draw it only when one of them is there. */
  var headTags = [];
  if (settings.label) { headTags.push(tag(settings.label, null, "\u8fd9\u4e00\u6bb5\u662f\u54ea\u4e2a\u56e2\u961f\u4f1a\u8bdd\u8dd1\u7684")); }
  if (turn.origin === "wakeup") { headTags.push(tag("定时检查", "warn")); }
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
      el("div", { class: "body" }, turn.input));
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
    if (event.type === "session.user_input.injected") {
      run.segment();
      box.appendChild(el("div", { class: "msg from-user" },
        el("div", { class: "who" }, "\u4f60\uff08\u63d2\u8bdd\uff09", stamp(event.created_at)),
        el("div", { class: "body" }, payload.input || "")));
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
        if (view.raw) {
          body.appendChild(el("details", { class: "raw-reply" },
            el("summary", null, "\u539f\u59cb\u8f93\u51fa"),
            el("pre", null, view.raw)));
        }
        var speaker = speakerLabel(event);
        var who = el("div", { class: "who" },
          multiTeam() && speaker.team ? el("span", { class: "who-team" }, speaker.team + " / ") : null,
          speaker.agent || "\u52a9\u624b",
          stamp(event.created_at));
        var message = el("div", { class: "msg from-agent" }, who, body,
          messageCopyButton(view.body));
        box.appendChild(message);
      }
      return;
    }
    if (event.type === "session.tool_call.started") {
      var key = payload.tool_call_id || ("seq-" + event.seq);
      tools[key] = run.add(buildTool(payload), payload, event);
      toolStarts[key] = event.created_at || "";
      return;
    }
    if (event.type === "session.tool_call.completed" || event.type === "session.tool_call.failed") {
      var node = tools[payload.tool_call_id || ""];
      if (!node) { return; }
      var state = node.querySelector(".state");
      /* The same per-call duration the live renderer writes, taken from the
         same pair of events: a reload must not lose it. */
      var staticTook = elapsed(toolStarts[payload.tool_call_id || ""] || "", event.created_at || "");
      if (state) {
        state.textContent = (event.type === "session.tool_call.failed" ? "\u5931\u8d25" : "\u6210\u529f") +
          (staticTook ? " \u00b7 " + staticTook : "");
      }
      var pre = node.querySelector("pre.out");
      if (pre) {
        var output = event.type === "session.tool_call.failed"
          ? (payload.error || "")
          : (typeof payload.content === "string" ? payload.content : JSON.stringify(payload.content || "", null, 2));
        pre.textContent = output;
      }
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

  if (turn.limit) {
    box.appendChild(el("div", { class: "error-box" },
      "\u9650\u5236 " + turn.limit.name + " \u89e6\u53d1\uff08\u9608\u503c " + turn.limit.value +
      "\uff0c\u5b9e\u9645 " + turn.limit.observed + "\uff09\n" +
      "\u6700\u9891\u7e41\u7684\u8fb9\uff1a" + (turn.limit.top_pairs || []).join("\u3001") + "\n" +
      "\u6700\u8fd1\uff1a" + (turn.limit.recent || []).join(" \u2192 ")));
  } else if (turn.error && turn.stopReason !== "cancelled") {
    box.appendChild(el("div", { class: "error-box" }, turn.error));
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
  renderContributors(box, turn.contributors);
  renderTurnOutcome(box, turn.stopReason, turn.awaiting);
  foldProcess(box);
  /* What the turn cost closes it, not opens it: the reader asks "what did this
     answer cost" after reading the answer. */
  var foot = turnFoot(turnSpan, turn);
  if (foot) { box.appendChild(foot); }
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
  var rate = cacheRate(usage.hit, usage.miss, usage.prompt);
  if (rate) {
    title += "\uff0c\u5176\u4e2d\u7f13\u5b58\u547d\u4e2d " + tokenCount(usage.hit);
    text += " \u00b7 \u7f13\u5b58 " + rate;
  }
  foot.appendChild(el("span", { class: "turn-usage", title: title }, text));
  return foot;
}

/* A tool call reads better as "what did it act on" than as a JSON blob: Bash
 * wants its command, Read/Write their path, Team its description. The full
 * arguments stay available in the expanded body. */
export function toolSummary(name, args) {
  var value = args || {};
  if (typeof value === "string") { return value.slice(0, 160); }
  if (value.command) { return String(value.command).split("\n")[0].slice(0, 160); }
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
  var path = String((call.arguments || {}).file_path || "").trim();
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

export function buildTool(call) {
  var args = call.arguments || {};
  return el("details", { class: "tool" },
    el("summary", null,
      el("span", { class: "name" }, call.tool_name || "tool"),
      el("span", { class: "arg" }, toolSummary(call.tool_name, args)),
      el("span", { class: "calls", hidden: "hidden" }),
      el("span", { class: "state" }, "\u8fdb\u884c\u4e2d"),
      toolOpenButton(call)),
    el("div", { class: "tool-body" },
      Object.keys(args).length ? el("pre", { class: "args" }, JSON.stringify(args, null, 2)) : null,
      el("pre", { class: "out" }, ""),
      el("div", { class: "tool-children", hidden: "hidden" })));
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
  var run = { group: null, body: null, cards: [], failures: 0, count: null, fails: null, team: "" };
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
    /* Which team the calls belong to, while a turn runs: two Teams dispatch in
     * parallel, and an unlabelled fold of two calls cannot say which call went
     * with which. A finished turn is folded away anyway, so it keeps the short
     * label. */
    var label = (live && run.team ? run.team + " \u00b7 " : "") + toolRunLabel(run.cards);
    // A fold that holds one call would otherwise hide the only thing it has:
    // name what that call did on the header line. The tool name is already
    // there, so only the argument is added.
    if (run.cards.length === 1) {
      var arg = run.cards[0].querySelector(".arg");
      var detail = (arg && arg.textContent) || "";
      if (detail) { label += " \u00b7 " + detail; }
    }
    run.count.textContent = label;
    run.fails.textContent = run.failures ? " \u00b7 " + run.failures + " \u5931\u8d25" : "";
  }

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
