/* The conversation list: its rows, the polls and watches that keep their state
 * current, the new-session controls, and the foot of the rail. */
import { clear, el, icon, text } from "../core/dom.js";
import { relativeTime, tokenCount } from "../core/format.js";
import { app, shell, sidebar } from "../core/refs.js";
import { activeSessionID } from "../core/state.js";
import { onSessionRuntimeChange, sessionRuntime, setSessionRuntime } from "../core/runtime.js";
import { setRecordView } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { focusComposer } from "./composer.js";
import { subscribeSSE } from "./live.js";
import { startTitleEdit } from "./record.js";
import { currentSessionID, navigate } from "../core/router.js";
import { syncAskComposer } from "./turns.js";

/* ---------- new session ---------- */
/* A conversation with meta is an ordinary session whose every message
 * addresses "@meta": the prefix is the routing the runtime already
 * understands, so the persona needs no server-side switch. The marking lives
 * in this browser — a reload keeps it, and another browser simply types the
 * prefix itself. */
export var META_SESSION_PREFIX = "heron.meta.session:";
export var sessionIndex = {};
/* Ids created in this page whose row is already drawn optimistically. A list
 * request already in flight was sent before the create, so its snapshot does
 * not know them; the reconcile must keep those rows until a list that does
 * contain the id arrives. */
var pendingCreated = {};

/* The list is the authority on which session is the meta one: the runtime
 * records source="meta" on it, so any browser can find it. The localStorage
 * mark stays as a fallback for a session created before the source existed. */
export function rememberSessions(list) {
  var previous = sessionIndex;
  sessionIndex = {};
  (list || []).forEach(function (session) {
    if (!session || !session.id) { return; }
    sessionIndex[session.id] = session;
    setSessionRuntime(session.id, effectiveRowState(session));
  });
  // A session created in this page may postdate the list that just landed; its
  // optimistic entry stays until a list that carries the server record does.
  Object.keys(pendingCreated).forEach(function (id) {
    if (!sessionIndex[id] && previous[id]) { sessionIndex[id] = previous[id]; }
  });
}

function markedMetaSession(sessionID) {
  try {
    return window.localStorage.getItem(META_SESSION_PREFIX + sessionID) === "1";
  } catch (error) {
    return false;
  }
}

export function isMetaSession(sessionID) {
  if (!sessionID) { return false; }
  var known = sessionIndex[sessionID];
  if (known && known.source === "meta") { return true; }
  return markedMetaSession(sessionID);
}

/* existingMetaSession answers "which one is it" for the one-conversation rule:
 * a workspace has at most one, and the button opens it instead of making a
 * second. Archived ones are skipped — an archived conversation is one the
 * reader put away, not the one they are asking to reopen. A session marked in
 * this browser before the runtime recorded source="meta" is the fallback. */
export function existingMetaSession() {
  var ids = Object.keys(sessionIndex);
  var legacy = null;
  for (var i = 0; i < ids.length; i += 1) {
    var session = sessionIndex[ids[i]];
    if (!session || session.archived) { continue; }
    if (session.source === "meta") { return session; }
    if (!legacy && markedMetaSession(session.id)) { legacy = session; }
  }
  return legacy;
}

export function markMetaSession(sessionID) {
  if (!sessionID) { return; }
  try {
    window.localStorage.setItem(META_SESSION_PREFIX + sessionID, "1");
  } catch (error) { /* storage disabled */ }
}

/* A workspace with no conversations gets the meta one created once, without
 * navigating away from the welcome page. The guard keeps a list that stays
 * empty (an older runtime that ignores "source") from creating one per render. */
export var metaBootstrapStarted = false;
export function ensureMetaSession() {
  if (metaBootstrapStarted) { return; }
  metaBootstrapStarted = true;
  apiFetch("/api/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ source: "meta" })
  })
    .then(function (response) { return response.ok ? response.json() : null; })
    .then(function (payload) {
      var session = payload && payload.session;
      if (!session || !session.id) { return; }
      markMetaSession(session.id);
      /* The list that was just read is stale: one more read puts the new
       * conversation in the sidebar without moving the reader off this page. */
      sidebarReady = false;
      renderSidebar(currentSessionID());
    })
    .catch(function () { metaBootstrapStarted = false; });
}
/* A freshly created session is idle unless the server says otherwise. */
function createdState(created) {
  var status = String((created && created.status) || "");
  if (status === "running" || status === "waiting" || status === "interrupted") { return status; }
  return "done";
}

/* POST /api/sessions with no body opens an empty conversation; the first turn
 * is typed into that page's composer. Creating a session and starting a turn
 * are two steps for a person: waiting on this form for the first answer — a
 * dispatch can take minutes — leaves them with nothing to look at. */
export function renderNewSession() {
  var busy = false;
  /* The label is rebuilt rather than overwritten: textContent would drop the
   * icon, and the button is the first thing on the page that must look like
   * every other button. */
  function paintToggle(label) {
    clear(toggle);
    toggle.appendChild(icon("plus", true));
    toggle.appendChild(text(label));
  }
  var toggle = el("button", { type: "button", class: "new-toggle", title: "\u65b0\u5efa\u4f1a\u8bdd" });
  paintToggle("\u65b0\u5efa");
  var metaToggle = el("button", { type: "button", class: "new-toggle",
    title: "\u53ea\u548c meta \u5bf9\u8bdd\uff1a\u95ee\u914d\u7f6e\u3001\u95ee\u4e3a\u4ec0\u4e48\u8fd9\u6837\u8dd1\u3001\u95ee\u600e\u4e48\u66f4\u7a33" },
    icon("search", true), text("\u95ee meta"));
  var notice = el("div", { class: "new-notice hidden" });
  var box = el("div", { class: "new-session" },
    el("div", { class: "new-actions" }, toggle, metaToggle), notice);

  function say(text) {
    notice.textContent = text || "";
    notice.classList.toggle("hidden", !text);
  }

  function reset() {
    busy = false;
    toggle.disabled = false;
    metaToggle.disabled = false;
    paintToggle("\u65b0\u5efa");
  }

  function create(meta) {
    if (busy) { return; }
    // Already sitting in an empty session: another one would render the same
    // page with a different id in 8pt grey, which reads as "the click did
    // nothing". Reuse it and move the caret where the next action is.
    //
    // The test is the page's own marker, not a remembered record: the badge is
    // drawn from the record that is on screen right now, so the two cannot
    // disagree about whether this conversation is still empty.
    /* Reusing an empty session is right for "new conversation, same kind". A
     * meta conversation is a different kind: turning this button into a notice
     * would make it impossible to start one from an empty session. */
    /* "Already in a blank session" is judged by the transcript, not by the
     * badge: the badge is drawn when the page is rendered and stays there
     * after the first message arrives over the stream, so trusting it made
     * this button answer "you are already in a new session" from a
     * conversation that had messages in it. */
    var blank = app.querySelector(".badge-new") && !app.querySelector(".chat .msg");
    if (!meta && currentSessionID() && blank) {
      say("\u5df2\u5728\u65b0\u4f1a\u8bdd\u91cc");
      focusComposer();
      return;
    }
    say("");
    busy = true;
    toggle.disabled = true;
    metaToggle.disabled = true;
    paintToggle("\u521b\u5efa\u4e2d\u2026");
    apiFetch("/api/sessions", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: meta ? JSON.stringify({ source: "meta" }) : "{}"
    })
      .then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      })
      .then(function (result) {
        var id = result && result.session && result.session.id;
        if (!id) { throw new Error("\u54cd\u5e94\u91cc\u6ca1\u6709\u4f1a\u8bdd ID"); }
        if (meta) { markMetaSession(id); }
        // Put the row on the rail in this same frame instead of rebuilding the
        // whole sidebar and waiting for the list to come back: the rebuild
        // swapped an empty rows container in first, so the sidebar blanked
        // until /api/sessions answered.
        var created = result.session || {};
        var session = {
          id: id,
          title: created.title || "",
          turns: 0,
          tokens: 0,
          state: createdState(created),
          source: meta ? "meta" : (created.source || ""),
          updated_at: created.created_at || new Date().toISOString()
        };
        sessionIndex[id] = session;
        pendingCreated[id] = true;
        placeRow(session);
        // The rail is no longer rebuilt on create, so the button has to come
        // back to its ready state here instead of by a fresh renderNewSession.
        reset();
        navigate("/s/" + encodeURIComponent(id));
      })
      .catch(function (error) {
        if (error && error.unauthorized) { return; }
        reset();
        // "创建失败" in a hover title is invisible on a click: the button goes
        // back to its normal text and the page stays put, which is exactly
        // what "the button did nothing" looks like.
        say("\u521b\u5efa\u5931\u8d25\uff1a" + error.message);
      });
  }

  var metaLookupPending = false;

  function openMetaFrom(list) {
    rememberSessions(list);
    var existing = existingMetaSession();
    if (existing) {
      navigate("/s/" + encodeURIComponent(existing.id));
      return;
    }
    create(true);
  }

  function openMeta() {
    if (metaLookupPending || busy) { return; }
    var existing = existingMetaSession();
    if (existing) {
      navigate("/s/" + encodeURIComponent(existing.id));
      return;
    }
    /* No meta conversation in the list this page holds. The list may still be
     * loading (the button is drawn before /api/sessions answers) or stale
     * (another tab created one since), and creating blindly is how a workspace
     * ended up with several meta conversations: ask the server — the
     * authority on which one it is — before creating. */
    metaLookupPending = true;
    metaToggle.disabled = true;
    apiFetch("/api/sessions")
      .then(function (response) {
        if (!response.ok) { throw new Error("HTTP " + response.status); }
        return response.json();
      })
      .then(function (payload) {
        metaLookupPending = false;
        metaToggle.disabled = false;
        openMetaFrom((payload && payload.sessions) || []);
      })
      .catch(function (error) {
        metaLookupPending = false;
        metaToggle.disabled = false;
        if (error && error.unauthorized) { return; }
        create(true);
      });
  }

  toggle.addEventListener("click", function () { create(false); });
  metaToggle.addEventListener("click", openMeta);
  return box;
}

/* ---------- sidebar ---------- */
/* The list lives beside the transcript instead of replacing it: switching
 * sessions used to mean a full page jump back to a list, then into another
 * session. Search filters what is already loaded — the list endpoint returns
 * every session, so there is nothing to ask the server for. */
export var sidebarSearch = "";
export var sidebarReady = false;

/* A prompt is often several sentences long. The row shows two lines of it and
 * puts the rest in the tooltip: a list where every item is five lines tall is
 * a list nobody can scan. */
/* Three states, not two: a session can be executing, waiting for a person, or
 * at rest. The dot carried only "active", which the list derived from "the last
 * turn has an awaiting value" — and every turn ends with one, so every row was
 * a blue dot forever. */
export var SESSION_STATE_LABELS = {
  running: "\u6267\u884c\u4e2d",
  waiting: "\u7b49\u5f85\u786e\u8ba4",
  interrupted: "\u5df2\u4e2d\u65ad"
};

/* 会话来源标签：引擎只存 "im:wecom:<instance>" 这样的归属串，怎么显示是页面
 * 的事。侧栏一行已经有两个标签位，来源只需要两个字——完整归属串与来源侧会话
 * id 放悬停里，排查时能直接对回平台里的那段对话。 */
export var SOURCE_PLATFORMS = { wecom: "\u4f01\u5fae", feishu: "\u98de\u4e66" };

export function sourceLabel(source) {
  if (source === "meta") { return "@meta"; }
  if (source === "cron") { return "\u5b9a\u65f6"; }
  var parts = String(source || "").split(":");
  if (parts[0] === "im") {
    return SOURCE_PLATFORMS[parts[1]] || parts[1] || "IM";
  }
  return source;
}

/* A row's state folds the server's interrupted flag in: a session at rest
 * whose previous run left an execution unfinished reads as interrupted. The
 * flag is what the list carries instead of a per-row /recovery probe. */
export function effectiveRowState(session) {
  var state = (session && session.state) || "done";
  if (state === "done" && session && session.interrupted) { return "interrupted"; }
  return state;
}

function rowMetaText(session) {
  return session.turns + " \u8f6e \u00b7 " + tokenCount(session.tokens) + " \u00b7 " + relativeTime(session.updated_at);
}

export function sessionRow(session, activeID) {
  var title = renamedTitles[session.id] || session.title || "(\u672a\u547d\u540d)";
  var state = sessionRuntime(session.id) || effectiveRowState(session);
  var meta = el("div", { class: "meta" }, rowMetaText(session));
  if (session.source) {
    var sourceTitle = session.source + (session.source_ref ? "\n" + session.source_ref : "");
    meta.appendChild(el("span", { class: "row-source", title: sourceTitle }, sourceLabel(session.source)));
  }
  if (SESSION_STATE_LABELS[state]) {
    meta.appendChild(el("span", { class: "row-state " + state }, SESSION_STATE_LABELS[state]));
  }
  var titleNode = el("div", { class: "title", title: session.title ? session.title : "" }, title);
  titleNode.addEventListener("dblclick", function (event) {
    event.preventDefault();
    event.stopPropagation();
    startTitleEdit(titleNode, session.id, session.title || "", function (value) {
      session.title = value;
      titleNode.setAttribute("title", value);
    });
  });
  var main = el("span", { class: "row-main" },
    titleNode,
    meta);
  return el("a", {
    class: "row" + (session.id === activeID ? " active" : "")
      + (session.archived ? " archived" : "")
      + (session.source === "meta" ? " row-meta" : ""),
    href: "/s/" + encodeURIComponent(session.id),
    "data-link": "1",
    "data-id": session.id,
    "data-state": state
  },
    el("span", { class: "dot " + state, title: SESSION_STATE_LABELS[state] || "\u5df2\u7ed3\u675f" }),
    main,
    archiveRowControl(session));
}

/* The sidebar row is the other place the name appears. Renaming in the header
 * updates it in place instead of refetching the list: the list is a derived
 * view, and one rename does not justify a request. */
/* The list is fetched separately from the record, so a rename can land before
 * the rows exist: the new name is remembered and applied when they arrive. */
export var renamedTitles = {};

export function syncSidebarTitle(sessionID, title) {
  if (!title) { return; }
  renamedTitles[sessionID] = title;
  if (!sidebar) { return; }
  var row = sidebar.querySelector('.row[data-id="' + sessionID + '"]');
  if (!row) { return; }
  var node = row.querySelector(".title");
  if (!node) { return; }
  node.textContent = title;
  node.setAttribute("title", title);
}

/* The row shows the server's title. A session created moments ago has none
 * until its first turn is recorded, and the list is fetched once per page, so
 * the row keeps reading "（未命名）" until a reload. That first input is what
 * the server turns into the title, so write it into the row as it is sent. */
export function titleFromInput(text) {
  var s = String(text || "").replace(/\n/g, " ").replace(/^\s+|\s+$/g, "");
  var runes = Array.from(s);
  return runes.length <= 60 ? s : runes.slice(0, 60).join("") + "\u2026";
}

export function setSidebarTitle(sessionID, input) {
  if (!sidebar || !sessionID) { return; }
  var row = sidebar.querySelector('.row[data-id="' + sessionID + '"]');
  if (!row) { return; }
  var node = row.querySelector(".title");
  /* Only a row the server has not named yet: a later input must not replace
   * the title the first one produced. */
  if (!node || node.textContent !== "(\u672a\u547d\u540d)") { return; }
  var title = titleFromInput(input);
  if (!title) { return; }
  node.textContent = title;
  node.setAttribute("title", title);
}

/* Archiving writes a marker beside the transcript, so the row only has to
 * move between the list and the collapsed section. The list is derived from
 * files, and refetching it for one row would drop the search term. */
export var sidebarRows = null;
export var sidebarArchive = null;
export var sidebarArchiveRows = null;
export var sidebarArchiveCount = null;

export function archiveRowControl(session) {
  var label = session.archived ? "\u53d6\u6d88\u5f52\u6863" : "\u5f52\u6863";
  /* The icon follows the action, not the place the row sits in: a row inside
     the archive list used to wear the archive icon, which reads as "archive
     this" and leaves no way back out. */
  var control = el("span", { class: "row-archive", role: "button", tabindex: "0",
    title: label, "aria-label": label }, icon(session.archived ? "unarchive" : "archive", true));
  function fire(event) {
    event.preventDefault();
    event.stopPropagation();
    setArchived(session, !session.archived);
  }
  control.addEventListener("click", fire);
  control.addEventListener("keydown", function (event) {
    if (event.key === "Enter" || event.key === " ") { fire(event); }
  });
  return control;
}

export function setArchived(session, archived) {
  apiFetch("/api/sessions/" + encodeURIComponent(session.id), {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ archived: archived })
  })
    .then(function (response) {
      if (response.ok) { return response.json(); }
      return response.text().then(function (text) {
        throw new Error((text || "").trim() || ("HTTP " + response.status));
      });
    })
    .then(function () {
      session.archived = archived;
      archivedTotal = Math.max(0, archivedTotal + (archived ? 1 : -1));
      placeRow(session);
      updateArchiveCount();
    })
    .catch(function (error) {
      if (error && error.unauthorized) { return; }
      say("\u5f52\u6863\u5931\u8d25\uff1a" + error.message);
    });
}

export function placeRow(session) {
  if (!sidebar) { return; }
  var target = session.archived ? sidebarArchiveRows : sidebarRows;
  if (!target) { return; }
  var old = sidebar.querySelector('.row[data-id="' + session.id + '"]');
  var active = old && old.classList.contains("active");
  var row = sessionRow(session, active ? session.id : "");
  // A row can arrive already running: the list is the first thing that knows.
  if (row.getAttribute("data-state") === "running") { scheduleRowPoll(); }
  if (session.archived) { target.appendChild(row); }
  else { target.insertBefore(row, target.firstChild); }
  if (old) { old.parentNode.removeChild(old); }
}

/* reconcileSessionRows matches a list answer to the rows already drawn by
 * data-id: one row per id, server values replace the optimistic ones in
 * place, missing ids are inserted, and rows the server dropped are removed. */
function reconcileSessionRows(container, sessions, activeID) {
  if (!container) { return; }
  Array.prototype.forEach.call(container.querySelectorAll(".empty"), function (node) {
    if (node.parentNode) { node.parentNode.removeChild(node); }
  });
  var stale = {};
  Array.prototype.forEach.call(container.querySelectorAll(".row"), function (row) {
    var id = row.getAttribute("data-id") || "";
    if (!id || stale[id]) { row.parentNode.removeChild(row); return; }
    stale[id] = row;
  });
  var ordered = [];
  sessions.forEach(function (session) {
    var node = sessionRow(session, activeID);
    var old = stale[session.id];
    if (old) { old.parentNode.replaceChild(node, old); delete stale[session.id]; }
    // The server knows this id now: server values replace the optimistic row.
    delete pendingCreated[session.id];
    ordered.push(node);
  });
  var kept = [];
  Object.keys(stale).forEach(function (id) {
    // A list answer sent before the create cannot list the new session; the
    // optimistic row survives until a list that does carry it arrives.
    if (pendingCreated[id]) { kept.push(stale[id]); return; }
    stale[id].parentNode.removeChild(stale[id]);
  });
  ordered.forEach(function (node) { container.appendChild(node); });
  kept.forEach(function (node) { container.insertBefore(node, container.firstChild); });
}

/* A session's state in the list comes from the server when the list loads and
 * from the event stream afterwards. Refetching the list on every turn would
 * drop the search term and reorder rows under the reader's cursor, so the row
 * is updated where it stands. */
export function applyRowState(sessionID, state) {
  setSessionRuntime(sessionID, state);
}

function paintRowState(sessionID, state) {
  var session = sessionIndex[sessionID];
  if (session) { session.state = state; }
  // Something is running: keep watching the list until nothing is.
  if (state === "running") { scheduleRowPoll(); }
  if (!sidebar) { return; }
  var row = sidebar.querySelector('.row[data-id="' + sessionID + '"]');
  if (!row) { return; }
  row.setAttribute("data-state", state);
  var dot = row.querySelector(".dot");
  if (dot) {
    dot.className = "dot " + state;
    dot.title = SESSION_STATE_LABELS[state] || "\u5df2\u7ed3\u675f";
  }
  var label = SESSION_STATE_LABELS[state];
  var badge = row.querySelector(".row-state");
  if (!label) {
    if (badge) { badge.parentNode.removeChild(badge); }
    return;
  }
  // A row drawn at rest carries no label node; one built here is what lets the
  // row show that a session started executing or waits for approval.
  if (!badge) {
    var meta = row.querySelector(".meta");
    if (!meta) { return; }
    badge = el("span", { class: "row-state" });
    meta.appendChild(badge);
  }
  badge.className = "row-state " + state;
  badge.textContent = label;
}

onSessionRuntimeChange(function (sessionID, state) { paintRowState(sessionID, state); });

/* ---------- keeping the rows current ----------
 * The sidebar is the only place work the reader is not looking at shows its
 * state, so its rows have to keep up with sessions running elsewhere. The
 * server pushes row changes on one workspace stream; a client that already
 * drew the list patches the rows it has instead of polling the whole index.
 *
 * When the stream is unavailable (a server that does not serve it) the same
 * question falls back to a compact state poll: state, cursor and counters,
 * without titles or source labels. Both answers go through applyServerRow, so
 * the row, the header pill and the composer cannot report different states. */
export var ROW_POLL_MS = 3000;
export var QUICK_POLL_MS = 800;
export var rowPollTimer = 0;
export var quickPollTimer = 0;

export var stateStreamConnected = false;
export var stateStreamDisabled = false;
export var stateStreamStop = null;
export var stateStreamTimer = 0;
export var stateStreamRetry = 0;
export var STATE_STREAM_RETRY_MS = 2000;
export var STATE_STREAM_RETRY_MAX_MS = 30000;

function clearQuickPoll() {
  if (!quickPollTimer) { return; }
  clearTimeout(quickPollTimer);
  quickPollTimer = 0;
}

export function stopRowPoll() {
  if (!rowPollTimer) { return; }
  clearTimeout(rowPollTimer);
  rowPollTimer = 0;
}

/* A hidden tab has nobody reading the rail: the stream is closed and no poll
 * is scheduled. Coming back asks for a fresh snapshot (or one poll when the
 * stream is unsupported), so what was missed lands in one answer. */
export function stopStateSync() {
  stopRowPoll();
  clearQuickPoll();
  if (stateStreamStop) { stateStreamStop(); stateStreamStop = null; }
  if (stateStreamTimer) { clearTimeout(stateStreamTimer); stateStreamTimer = 0; }
  stateStreamConnected = false;
}

/* Anything still running in the rail is reason enough to keep asking when the
 * stream is not carrying the answer. */
export function syncRowPollFromSidebar() {
  if (!sidebar || stateStreamConnected) { return; }
  if (sidebar.querySelector('.row[data-state="running"]')) { scheduleRowPoll(); }
}

export function scheduleRowPoll() {
  if (stateStreamConnected || rowPollTimer || document.visibilityState === "hidden") { return; }
  rowPollTimer = setTimeout(pollRowStates, ROW_POLL_MS);
}

export function scheduleQuickPoll() {
  if (stateStreamConnected || quickPollTimer || document.visibilityState === "hidden") { return; }
  quickPollTimer = setTimeout(function () {
    quickPollTimer = 0;
    pollRowStates();
  }, QUICK_POLL_MS);
}

function stateStreamEnded(error) {
  stateStreamStop = null;
  stateStreamConnected = false;
  if (document.visibilityState === "hidden") { return; }
  if (error && (error.status === 404 || error.status === 501)) {
    // A server without the workspace feed: keep the compact poll as the one
    // source of row state instead of reconnecting against an endpoint that
    // will not appear.
    stateStreamDisabled = true;
    syncRowPollFromSidebar();
    scheduleQuickPoll();
    return;
  }
  var delay = Math.min(STATE_STREAM_RETRY_MS * Math.pow(2, Math.min(stateStreamRetry, 5)),
    STATE_STREAM_RETRY_MAX_MS);
  stateStreamRetry += 1;
  if (!stateStreamTimer) {
    stateStreamTimer = setTimeout(function () {
      stateStreamTimer = 0;
      startStateStream();
    }, delay);
  }
  // While the stream is down, the compact poll keeps the rows current.
  syncRowPollFromSidebar();
  scheduleQuickPoll();
}

function onStateStreamEvent(message) {
  if (!message || !message.type) { return; }
  stateStreamConnected = true;
  stateStreamRetry = 0;
  stopRowPoll();
  clearQuickPoll();
  if (message.type === "snapshot") {
    applySessionSnapshot(message.sessions || [], message.archived_count);
  } else if (message.type === "update") {
    applySessionUpdates(message.sessions || []);
  }
}

export function startStateStream() {
  if (!sidebarReady || stateStreamDisabled || document.visibilityState === "hidden") { return; }
  if (stateStreamStop || stateStreamTimer) { return; }
  stateStreamStop = subscribeSSE("/api/sessions/stream", null, onStateStreamEvent,
    function (error) { stateStreamEnded(error); },
    function () { stateStreamEnded(null); });
}

export function pollRowStates() {
  rowPollTimer = 0;
  quickPollTimer = 0;
  if (!sidebar || stateStreamConnected || document.visibilityState === "hidden") { return; }
  apiFetch("/api/sessions/states")
    .then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    })
    .then(function (data) {
      var rows = data.sessions || [];
      if (typeof data.archived_count === "number") {
        archivedTotal = data.archived_count;
        updateArchiveCount();
      }
      var listed = {};
      rows.forEach(function (row) { if (row && row.id) { listed[row.id] = true; } });
      var structural = false;
      var domRows = sidebarRows ? sidebarRows.querySelectorAll(".row") : [];
      if (domRows.length !== rows.length) {
        structural = true;
      } else {
        for (var i = 0; i < domRows.length; i += 1) {
          if (!listed[domRows[i].getAttribute("data-id")]) { structural = true; break; }
        }
      }
      var running = false;
      rows.forEach(function (row) {
        if (!applyServerRow(row, false)) { structural = true; }
        if ((row.state || "done") === "running") { running = true; }
      });
      if (sidebarRows) { applySidebarFilter(sidebarRows, sidebarSearch); }
      if (structural) { scheduleListRefresh(); }
      if (running) { scheduleRowPoll(); }
    })
    .catch(function () { scheduleRowPoll(); });
}

/* The workspace stream also dies half-open when the network drops, and it has
 * no visibility change to wake it: ask for a fresh connection when the browser
 * says it is online again. A stream that is still alive is left alone. */
window.addEventListener("online", function () {
  if (stateStreamDisabled || document.visibilityState === "hidden") { return; }
  stopStateSync();
  startStateStream();
});

document.addEventListener("visibilitychange", function () {
  if (document.visibilityState === "hidden") {
    stopStateSync();
    return;
  }
  if (refreshPendingOnVisible) {
    refreshPendingOnVisible = false;
    refreshSidebar();
  }
  if (!stateStreamDisabled) {
    // The stream's snapshot answers what changed while the tab was hidden; a
    // failure to connect starts the compact poll from its own failure path.
    startStateStream();
    return;
  }
  // Without the stream a hidden tab can miss any change, not only work that
  // was running when it left: ask once now.
  pollRowStates();
});

/* A session this page created has no row until the list is refetched. Its
 * first turn is when the reader expects to see it, so the row is built from
 * what the stream already said and refined when the list next lands. */
export function ensureSessionRow(sessionID) {
  if (!sidebar || !sessionID) { return; }
  if (sidebar.querySelector('.row[data-id="' + sessionID + '"]')) { return; }
  var session = sessionIndex[sessionID] || {
    id: sessionID,
    title: "",
    state: "running",
    turns: 0,
    tokens: 0,
    updated_at: new Date().toISOString()
  };
  sessionIndex[sessionID] = session;
  placeRow(session);
}

/* Archived conversations are read when their section is opened: the polled
 * list carries the active ones and the count of the rest. */
export var archivedLoaded = false;
export var archivedLoading = false;
export var archivedTotal = 0;

export function updateArchiveCount() {
  if (!sidebarArchive || !sidebarArchiveRows || !sidebarArchiveCount) { return; }
  sidebarArchiveCount.textContent = String(archivedTotal);
  sidebarArchive.classList.toggle("hidden", archivedTotal === 0);
  if (archivedTotal === 0) {
    sidebarArchiveRows.classList.add("hidden");
    var toggle = sidebarArchive.querySelector(".archive-toggle");
    if (toggle) { toggle.setAttribute("aria-expanded", "false"); }
  }
}

/* loadArchivedRows fills the archive section the first time it is opened: the
 * rows arrive with the count in the list, their content does not. */
export function loadArchivedRows(container, keyword) {
  if (!container || archivedLoading) { return; }
  if (archivedLoaded) { applySidebarFilter(container, keyword); return; }
  archivedLoading = true;
  apiFetch("/api/sessions?archived=1")
    .then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    })
    .then(function (payload) {
      // The rail was rebuilt while this was in flight: the rows belong to a
      // container that is gone, and the new list starts from "not loaded".
      if (!container.isConnected) { return; }
      var list = payload.sessions || [];
      archivedLoaded = true;
      archivedTotal = list.length;
      list.forEach(function (session) {
        sessionIndex[session.id] = session;
        setSessionRuntime(session.id, session.state || "done");
      });
      clear(container);
      list.forEach(function (session) {
        container.appendChild(sessionRow(session, currentSessionID()));
      });
      applySidebarFilter(container, keyword);
      updateArchiveCount();
    })
    .catch(function (error) {
      if (error && error.unauthorized) { return; }
      if (!container.isConnected) { return; }
      clear(container);
      container.appendChild(el("div", { class: "empty" },
        "\u8bfb\u53d6\u5df2\u5f52\u6863\u5931\u8d25\uff1a" + error.message));
    })
    .then(function () { archivedLoading = false; });
}

/* noteSessionSeq keeps the sidebar's cursor for a session current while the
 * reader is in it: the list next landed here from the stream, and the row
 * should not regress behind events the page has already seen. */
export function noteSessionSeq(id, seq) {
  if (!id || !seq) { return; }
  var known = sessionIndex[id];
  if (known && seq > (known.latest_seq || 0)) { known.latest_seq = seq; }
}

export function applySidebarFilter(rows, keyword) {
  var needle = String(keyword || "").trim().toLowerCase();
  Array.prototype.forEach.call(rows.querySelectorAll(".row"), function (row) {
    var haystack = (row.textContent + " " + (row.getAttribute("data-id") || "")).toLowerCase();
    var hit = needle === "" || haystack.indexOf(needle) >= 0;
    row.classList.toggle("hidden", !hit);
  });
}

export function updateSidebarActive(activeID) {
  if (!sidebar) { return; }
  Array.prototype.forEach.call(sidebar.querySelectorAll(".row"), function (row) {
    var isActive = row.getAttribute("href") === "/s/" + encodeURIComponent(activeID);
    row.classList.toggle("active", isActive);
  });
}

/* The configuration entry sits at the bottom, away from the list it does not
 * act on: it opens the server's own settings, not a session. */
/* The build this page was served from, asked for once and kept. A source
 * build reports dev/unknown, which would make a working page look like an
 * unconfigured install, so only a named build earns the row. */
export var serveVersion = "";
export function loadServeVersion(slot) {
  apiFetch("/api/health").then(function (response) {
    return response.ok ? response.json() : null;
  }).then(function (body) {
    var version = String((body && body.version) || "").trim();
    var lowered = version.toLowerCase();
    if (!version || lowered === "dev" || lowered === "unknown") { return; }
    serveVersion = "v" + version;
    slot.textContent = serveVersion;
    slot.classList.remove("hidden");
  }).catch(function () {
    // The footer is worth nothing when the answer does not arrive.
  });
}

export function renderSidebarFoot() {
  var version = el("span", { class: "ver hidden" });
  if (serveVersion) {
    version.textContent = serveVersion;
    version.classList.remove("hidden");
  } else {
    loadServeVersion(version);
  }
  var entry = el("a", { class: "side-foot-link", href: "/config", "data-link": "1" },
    icon("settings", true), "\u914d\u7f6e", version);
  // The entry doubles as the page's close: on the config page itself a second
  // click goes back to the list instead of re-navigating to the same page.
  entry.addEventListener("click", function (event) {
    if (location.pathname !== "/config") { return; }
    event.preventDefault();
    event.stopPropagation();
    navigate("/");
  });
  return el("div", { class: "side-foot" }, entry);
}

/* The entry's own highlight, kept apart from renderSidebarFoot so switching
 * between a session and the settings page can update it without rebuilding
 * the list — the same reason the rows get updateSidebarActive. */
export function updateSidebarFoot() {
  if (!sidebar) { return; }
  var entry = sidebar.querySelector(".side-foot-link");
  if (entry) { entry.classList.toggle("active", location.pathname === "/config"); }
}

/* Collapse control.
 *
 * It lives outside the sidebar so it stays reachable while the sidebar is
 * gone; it is positioned against the sidebar's edge, half way down, where the
 * eye looks for it. The state is remembered: collapsing is a preference about
 * the page, not about one visit. */
export var SIDEBAR_COLLAPSED_KEY = "heron.sidebar.collapsed";

export function sidebarCollapsedPreference() {
  try { return window.localStorage.getItem(SIDEBAR_COLLAPSED_KEY) === "1"; } catch (error) { return false; }
}

export function applySidebarCollapsed(collapsed) {
  if (!shell) { return; }
  shell.classList.toggle("side-collapsed", collapsed);
  var button = shell.querySelector(".side-toggle");
  if (button) {
    button.setAttribute("aria-expanded", collapsed ? "false" : "true");
    button.title = collapsed ? "\u5c55\u5f00\u4fa7\u680f" : "\u6536\u8d77\u4fa7\u680f";
  }
}

export function renderSidebarToggle() {
  if (!shell || shell.querySelector(".side-toggle")) { return; }
  var button = el("button", { type: "button", class: "side-toggle", "aria-label": "\u6536\u8d77\u4fa7\u680f" },
    el("span", { class: "chev" }));
  button.addEventListener("click", function () {
    var collapsed = !shell.classList.contains("side-collapsed");
    applySidebarCollapsed(collapsed);
    try { window.localStorage.setItem(SIDEBAR_COLLAPSED_KEY, collapsed ? "1" : "0"); } catch (error) { /* storage disabled */ }
  });
  shell.insertBefore(button, app);
  applySidebarCollapsed(sidebarCollapsedPreference());
}

/* Brings the rows up to date from the server. Used when a row's state can have
 * changed underneath it or the set of rows did: the highlight alone
 * (renderSidebar on navigation) is enough for switching sessions. Rows are
 * patched where they stand, because a rebuilt rail is empty until its request
 * lands and drops the reader's scroll, search focus and hover. Only a different
 * set of sessions needs the rail built again. */
export var sidebarRefreshing = false;
export var sidebarRefreshQueued = false;
export var refreshPendingOnVisible = false;
var refreshTimer = 0;

export function scheduleListRefresh() {
  if (document.visibilityState === "hidden") { refreshPendingOnVisible = true; return; }
  if (refreshTimer) { return; }
  refreshTimer = setTimeout(function () {
    refreshTimer = 0;
    refreshSidebar();
  }, 300);
}

function sameSessionSet(sessions) {
  if (!sidebarRows) { return false; }
  var rows = sidebarRows.querySelectorAll(".row");
  if (rows.length !== sessions.length) { return false; }
  for (var i = 0; i < sessions.length; i += 1) {
    if (!sidebarRows.querySelector('.row[data-id="' + sessions[i].id + '"]')) { return false; }
  }
  return true;
}

function patchSessionRow(session) {
  if (!sidebarRows) { return; }
  var row = sidebarRows.querySelector('.row[data-id="' + session.id + '"]');
  if (!row) { return; }
  var meta = row.querySelector(".meta");
  if (meta && meta.firstChild && meta.firstChild.nodeType === 3) {
    meta.firstChild.nodeValue = rowMetaText(session);
  }
  var titleNode = row.querySelector(".title");
  var title = renamedTitles[session.id] || session.title || "";
  if (titleNode && title && titleNode.textContent !== title &&
      !titleNode.querySelector(".title-input")) {
    titleNode.textContent = title;
    titleNode.setAttribute("title", title);
  }
}

/* Applies one row from a list, state poll or workspace stream answer to the
 * index and the rail. Returns false when the row is not on the rail: a change
 * in which sessions exist is the list's to settle, not a state push's.
 * A full row (list or stream) carries the title and source labels; a compact
 * state row (the polling fallback) carries only what moved and merges into the
 * row already known here. */
function applyServerRow(row, full) {
  if (!row || !row.id) { return true; }
  var known = sessionIndex[row.id] || {};
  var merged = row;
  if (full) {
    if ((known.latest_seq || 0) > (row.latest_seq || 0)) {
      row.latest_seq = known.latest_seq;
    }
  } else {
    merged = known;
    merged.id = row.id;
    merged.state = row.state || "done";
    if (row.latest_seq) {
      merged.latest_seq = Math.max(known.latest_seq || 0, row.latest_seq);
    }
    merged.turns = row.turns;
    merged.tokens = row.tokens;
    merged.updated_at = row.updated_at;
    merged.interrupted = row.interrupted === true;
    merged.recovery_count = row.recovery_count || 0;
  }
  // The row carries both halves of the state: the index state and whether a
  // previous run left an execution unfinished (interrupted). A row at rest
  // with an unfinished execution shows as interrupted; a running or waiting
  // row keeps its live state.
  merged.state = effectiveRowState(merged);
  var nextState = merged.state;
  sessionIndex[row.id] = merged;
  setSessionRuntime(row.id, nextState);
  if (!sidebarRows) { return true; }
  if (!sidebarRows.querySelector('.row[data-id="' + row.id + '"]')) { return false; }
  patchSessionRow(merged);
  return true;
}

function applySessionSnapshot(rows, archivedCount) {
  if (typeof archivedCount === "number") {
    archivedTotal = archivedCount;
    updateArchiveCount();
  }
  var listed = {};
  rows.forEach(function (row) { if (row && row.id) { listed[row.id] = true; } });
  var structural = !sidebarRows;
  if (!structural) {
    var domRows = sidebarRows.querySelectorAll(".row");
    if (domRows.length !== rows.length) { structural = true; }
    else {
      for (var i = 0; i < domRows.length; i += 1) {
        if (!listed[domRows[i].getAttribute("data-id")]) { structural = true; break; }
      }
    }
  }
  if (structural) { scheduleListRefresh(); return; }
  rows.forEach(function (row) { applyServerRow(row, true); });
  applySidebarFilter(sidebarRows, sidebarSearch);
  syncRowPollFromSidebar();
}

function applySessionUpdates(rows) {
  var structural = false;
  rows.forEach(function (row) {
    // A row that moved out of the active list (archived elsewhere) is a change
    // of which sessions exist, not of what a state badge says.
    if (row && row.archived) { structural = true; return; }
    if (!applyServerRow(row, true)) { structural = true; }
  });
  if (sidebarRows) { applySidebarFilter(sidebarRows, sidebarSearch); }
  if (structural) { scheduleListRefresh(); }
}

function settleSidebarRefresh() {
  if (!sidebarRefreshQueued) { return; }
  sidebarRefreshQueued = false;
  refreshSidebar();
}

export function refreshSidebar() {
  if (!sidebar || !sidebarReady) { return; }
  if (document.visibilityState === "hidden") { refreshPendingOnVisible = true; return; }
  if (sidebarRefreshing) { sidebarRefreshQueued = true; return; }
  sidebarRefreshing = true;
  var rowsRef = sidebarRows;
  apiFetch("/api/sessions")
    .then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    })
    .then(function (payload) {
      sidebarRefreshing = false;
      /* A rebuild swapped the rail while the request was in flight: its own
         fetch paints the rows this answer was meant to patch. */
      if (rowsRef !== sidebarRows || !sidebarReady) { settleSidebarRefresh(); return; }
      var sessions = payload.sessions || [];
      var inlineArchived = 0;
      sessions.forEach(function (session) { if (session.archived) { inlineArchived += 1; } });
      archivedTotal = typeof payload.archived_count === "number" ? payload.archived_count : inlineArchived;
      var active = sessions.filter(function (session) { return !session.archived; });
      if (inlineArchived > 0 || !sameSessionSet(active)) {
        sidebarReady = false;
        renderSidebar(currentSessionID() || activeSessionID);
        settleSidebarRefresh();
        return;
      }
      active.forEach(function (session) { applyServerRow(session, true); });
      applySidebarFilter(sidebarRows, sidebarSearch);
      updateArchiveCount();
      syncRowPollFromSidebar();
      settleSidebarRefresh();
    })
    .catch(function (error) {
      sidebarRefreshing = false;
      if (error && error.unauthorized) { sidebarRefreshQueued = false; return; }
      scheduleRowPoll();
      settleSidebarRefresh();
    });
}

export function renderSidebar(activeID) {
  if (!sidebar) { return; }
  sidebar.classList.remove("hidden");
  if (shell) { shell.classList.remove("logged-out"); }

  // Switching sessions only moves the highlight; re-fetching the list on
  // every click would make the sidebar flicker and drop the search term.
  if (sidebarReady) {
    updateSidebarActive(activeID);
    updateSidebarFoot();
    return;
  }

  /* Built off to the side and swapped in one go: clearing first left the rail
     blank for a frame every time the list was rebuilt from the server. */
  archivedLoaded = false;
  archivedLoading = false;
  var staging = el("div");
  var search = el("input", {
    class: "side-search",
    type: "search",
    placeholder: "\u641c\u7d22\u4f1a\u8bdd",
    value: sidebarSearch
  });
  // The name is the page's anchor and takes the full width; the two controls
  // that act on the list below share the next row.
  // The mark is the app icon itself, cropped to the bird: the tab and the rail
  // then carry the same identity, and the wordmark gains the one thing a
  // text-only lockup cannot have — a shape to recognise before reading.
  staging.appendChild(el("div", { class: "side-brand" },
    el("a", { class: "side-title", href: "/", "data-link": "1" },
      el("img", { class: "wm-mark", src: "/static/brand-mark.png", alt: "", width: "22", height: "22" }),
      el("span", { class: "wm" }, "heron-"),
      el("span", { class: "wm-tail" }, "ai"))));
  // A field with no mark reads as a line of text until the reader clicks it;
  // the mark is what says "you can type here" from across the rail.
  var searchField = el("div", { class: "side-search-wrap" }, icon("search", true), search);
  staging.appendChild(el("div", { class: "side-actions" }, renderNewSession(), searchField));
  var rows = el("div", { class: "rows side-rows" });
  // A rebuild happens while a list request is in flight; the rows the reader
  // already sees stay on screen until the answer replaces them, so swapping
  // the container never shows an empty rail.
  if (sidebarRows) {
    Array.prototype.forEach.call(sidebarRows.querySelectorAll(".row"), function (row) {
      rows.appendChild(row);
    });
  }
  staging.appendChild(rows);
  /* Archived sessions sit below the list, collapsed. The count stays visible
   * while it is closed: a section that looks identical empty and full would
   * have to be opened to learn whether anything is in it. */
  var archiveToggle = el("a", { class: "archive-toggle", href: "#", role: "button",
    "aria-expanded": "false" },
    el("span", null, "\u5df2\u5f52\u6863"),
    el("span", { class: "archive-count" }, "0"),
    icon("back", true));
  var archiveRows = el("div", { class: "rows archive-rows hidden" });
  var archive = el("div", { class: "side-archive hidden" }, archiveToggle, archiveRows);
  staging.appendChild(archive);
  staging.appendChild(renderSidebarFoot());
  /* One swap, not a clear followed by five appends across a frame. */
  clear(sidebar);
  while (staging.firstChild) { sidebar.appendChild(staging.firstChild); }
  sidebarRows = rows;
  sidebarArchive = archive;
  sidebarArchiveRows = archiveRows;
  sidebarArchiveCount = archive.querySelector(".archive-count");
  archiveToggle.addEventListener("click", function (event) {
    event.preventDefault();
    var open = archiveRows.classList.contains("hidden");
    archiveRows.classList.toggle("hidden", !open);
    archiveToggle.setAttribute("aria-expanded", open ? "true" : "false");
    if (open) { loadArchivedRows(archiveRows, sidebarSearch); }
  });
  updateSidebarFoot();

  search.addEventListener("input", function () {
    sidebarSearch = search.value;
    applySidebarFilter(rows, sidebarSearch);
    applySidebarFilter(archiveRows, sidebarSearch);
  });

  apiFetch("/api/sessions")
    .then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    })
    .then(function (payload) {
      var sessions = payload.sessions || [];
      var inlineArchived = 0;
      sessions.forEach(function (session) { if (session.archived) { inlineArchived += 1; } });
      archivedTotal = typeof payload.archived_count === "number" ? payload.archived_count : inlineArchived;
      rememberSessions(sessions);
      sidebarReady = true;
      startStateStream();
      /* The composer was rendered before the list arrived, so it could not
       * know this is the meta conversation. Now it can. */
      if (currentSessionID() && isMetaSession(currentSessionID())) {
        syncAskComposer(!!document.querySelector(".ask-card"));
      }
      if (sessions.length === 0 && archivedTotal === 0) {
        /* A workspace with no conversations gets the meta one for free: it is
         * the room a reader can always ask in, and creating it here means the
         * next load shows it in the list. It does not navigate — the welcome
         * page stays the first thing a new workspace shows. */
        ensureMetaSession();
        clear(rows);
        clear(archiveRows);
        rows.appendChild(el("div", { class: "empty" },
          "\u8fd8\u6ca1\u6709\u4f1a\u8bdd\u3002\u70b9\u4e0a\u9762\u7684\u300c\u65b0\u5efa\u4f1a\u8bdd\u300d\u5f00\u59cb\u7b2c\u4e00\u4e2a\u3002"));
        return;
      }
      /* Rows can reach these containers before the list does: the rail keeps
       * its rows while the request is in flight, and a create or the stream
       * adds one optimistically. The list is the answer, so every id is
       * matched to its existing row and replaced in place (server values
       * win), missing ids are inserted and rows the server dropped are
       * removed: one row per id, never two. */
      var activeSessions = [];
      var archivedSessions = [];
      sessions.forEach(function (session) {
        if (!session || !session.id) { return; }
        if (session.archived) { archivedSessions.push(session); return; }
        activeSessions.push(session);
      });
      reconcileSessionRows(rows, activeSessions, activeID);
      reconcileSessionRows(archiveRows, archivedSessions, activeID);
      // A server that sends the archived rows inline needs no second fetch.
      if (archivedSessions.length > 0) { archivedLoaded = true; }
      applySidebarFilter(rows, sidebarSearch);
      applySidebarFilter(archiveRows, sidebarSearch);
      updateArchiveCount();
      syncRowPollFromSidebar();
    })
    .catch(function (error) {
      if (error && error.unauthorized) { return; }
      rows.appendChild(el("div", { class: "empty" },
        "\u8bfb\u53d6\u4f1a\u8bdd\u5217\u8868\u5931\u8d25\uff1a" + error.message));
    });
}

export function renderWelcome() {
  clear(app);
  setRecordView(false);
  app.appendChild(el("div", { class: "welcome" },
    el("img", { class: "welcome-mark", src: "/static/brand-mark.png", alt: "" }),
    el("h1", null, "heron-ai"),
    el("p", null, "\u4ece\u5de6\u4fa7\u9009\u4e00\u4e2a\u4f1a\u8bdd\uff0c\u6216\u65b0\u5efa\u4e00\u4e2a\u3002"),
    el("p", { class: "welcome-hint" }, "\u56de\u8f66\u53d1\u9001 \u00b7 Shift+\u56de\u8f66\u6362\u884c")));
}
