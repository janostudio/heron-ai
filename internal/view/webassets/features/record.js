/* One conversation, read-only: the record fetch and its paging cache, the
 * interrupted-turn recovery, the KPI strip and the timeline. */
import { clear, el, icon, link, tag, text } from "../core/dom.js";
import { cacheHitPercent, cacheRate, clock, elapsed, eventClass, relativeTime, tokenCount } from "../core/format.js";
import { paintHighlight } from "../core/code.js";
import { app, sidebar } from "../core/refs.js";
import { activeSessionID, activeTaskKey, askSlot, chatFollow, currentMode, currentRecord, scrollToBottom, topologyState, setActiveSessionID, setActiveTurns, setChatFollow, setCurrentMode, setCurrentRecord, setScrollToBottom, setTopologyState } from "../core/state.js";
import { chatAtBottom, recordPane, scrollRecordToBottom, setRecordView } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { refreshRunView, renderRaw, renderRunners, renderTree, renderWaterfall, resetRunState } from "./board.js";
import { focusComposer, renderComposer } from "./composer.js";
import { HISTORY_PAGE_TURNS, attachSessionStream, clearOpenTeamTurns, lastSeqOf, oldestSeqOf, syncTurnChrome } from "./live.js";
import { sessionRuntime, setSessionRuntime } from "../core/runtime.js";
import { openPreviewBrowser } from "./preview.js";
import { applyHeadTasks, toggleTasksRail } from "./tasks.js";
import { currentSessionID, fail } from "../core/router.js";
import { syncSidebarTitle } from "./sidebar.js";
import { indexCallAgents, renderChatShell } from "./turns.js";
import { teardownAnswerBar } from "./answer-bar.js";

/* ---------- record ---------- */
/* The heading of a conversation is the question that started it. The product
 * name and the session id used to sit here and said nothing a reader needed:
 * the sidebar already names the workspace, and the id is in the address bar. */
export function sessionHeading(record) {
  // The server names the conversation from the whole timeline. The record is
  // paged from the newest turn, so deriving it here would title the page with
  // the latest question and change it as older turns load.
  var given = String((record && record.session && record.session.title) || "").trim();
  if (given) { return given; }
  var events = (record && record.events) || [];
  // A name someone typed wins over the one derived from the first message, and
  // the last one wins over earlier ones: renaming twice must keep the second.
  var named = "";
  for (var index = 0; index < events.length; index += 1) {
    var named_event = events[index];
    if (named_event.type !== "session.updated" && named_event.type !== "session.created") { continue; }
    var namedPayload = (named_event.payload && named_event.payload.session) || {};
    var candidate = String(namedPayload.title || "").trim();
    if (candidate) { named = candidate; }
  }
  if (named) { return named; }

  for (var index = 0; index < events.length; index++) {
    if (events[index].type !== "session.turn.started") { continue; }
    var payload = events[index].payload || {};
    var input = payload.input || (payload.turn && payload.turn.input) || "";
    var text = String(input).replace(/\s+/g, " ").trim();
    if (text) { return text; }
  }
  return "";
}

/* The record endpoint answers one page of turns at a time. A page carries the
 * newest turns, each folded down to its question and answer when it is too
 * large to send whole; a reader walks back with before=<oldest_first_seq>,
 * which is a turn boundary rather than an event count. */
export function fetchRecordPage(sessionID, query) {
  var path = "/api/sessions/" + encodeURIComponent(sessionID) + "/record";
  /* A task view reads the session's record filtered to that task: every page,
   * including a walk back into history, carries the filter. */
  var scope = activeTaskKey ? "task_key=" + encodeURIComponent(activeTaskKey) : "";
  if (scope && (!query || query.indexOf("task_key=") < 0)) {
    query = query ? scope + "&" + query : scope;
  }
  if (query) { path += "?" + query; }
  return apiFetch(path).then(function (response) {
    if (response.status === 404) {
      return response.text().then(function (text) {
        throw new Error(/task /.test(text || "") ? "\u8be5\u4efb\u52a1\u4e0d\u5b58\u5728" : "\u4f1a\u8bdd\u4e0d\u5b58\u5728");
      });
    }
    if (!response.ok) { throw new Error("HTTP " + response.status); }
    return response.json();
  });
}

/* The execution tree is the one part of a record that the transcript never
 * draws: it is fetched when the tree view is opened instead of riding along
 * with every record page. A task focus reads the tree of that task's thread,
 * the same line the record page draws. */
export function fetchSessionNodes(sessionID) {
  var path = "/api/sessions/" + encodeURIComponent(sessionID) + "/nodes";
  if (activeTaskKey) { path += "?task_key=" + encodeURIComponent(activeTaskKey); }
  return apiFetch(path).then(function (response) {
    if (response.status === 404) {
      return response.text().then(function (text) {
        throw new Error(/task /.test(text || "") ? "\u8be5\u4efb\u52a1\u4e0d\u5b58\u5728" : "\u4f1a\u8bdd\u4e0d\u5b58\u5728");
      });
    }
    if (!response.ok) { throw new Error("HTTP " + response.status); }
    return response.json();
  });
}

/* One request per session and task focus while a tree fetch is in flight:
 * opening the view and the record refresh that follows a tab click both ask
 * for it. */
var nodesFetch = null;

function nodesScopeKey(sessionID) {
  return activeTaskKey ? sessionID + "|" + activeTaskKey : sessionID;
}

function loadNodes(sessionID) {
  var scope = nodesScopeKey(sessionID);
  if (nodesFetch && nodesFetch.scope === scope) { return nodesFetch.promise; }
  var entry = { scope: scope, promise: null };
  entry.promise = fetchSessionNodes(sessionID).then(function (payload) {
    if (nodesFetch === entry) { nodesFetch = null; }
    return payload;
  }, function (error) {
    if (nodesFetch === entry) { nodesFetch = null; }
    throw error;
  });
  nodesFetch = entry;
  return entry.promise;
}

/* Per session, not per response: a refresh returns only the newest page and
 * replaces the record it was drawn from, so the cursor has to outlive it. A
 * task view pages within its own thread, so its cursor is kept apart. */
export var historyWindows = {};

function historyScopeKey(sessionID) {
  return activeTaskKey ? sessionID + "|" + activeTaskKey : sessionID;
}

/* A session's cursors live under the bare key and under one key per task
 * scope, so dropping only the bare key leaves a task view's stale cursor
 * behind: it keeps saying there is nothing older to load, and the reader
 * cannot walk back. */
function dropHistoryWindows(sessionID) {
  if (!sessionID) { return; }
  Object.keys(historyWindows).forEach(function (key) {
    if (key === sessionID || key.indexOf(sessionID + "|") === 0) { delete historyWindows[key]; }
  });
}

export function rememberHistory(sessionID, page, direction) {
  var key = historyScopeKey(sessionID);
  var known = historyWindows[key] || {};
  var responsePage = page.page || {};
  var oldest = responsePage.oldest_first_seq || oldestSeqOf(page.events);
  var state = {
    oldestSeq: known.oldestSeq ? Math.min(known.oldestSeq, oldest || known.oldestSeq) : oldest,
    hasMoreBefore: typeof known.hasMoreBefore === "boolean"
      ? known.hasMoreBefore
      : responsePage.has_more_before === true
  };
  if (direction === "older") {
    state.oldestSeq = oldest || known.oldestSeq;
    state.hasMoreBefore = responsePage.has_more_before === true;
  }
  historyWindows[key] = state;
  page.history = state;
  /* The open record reads its cursor from its own history, so a walk back has
   * to move it too: leaving it behind asks for the same page again. */
  if (currentRecord && recordSessionID(currentRecord) === sessionID) {
    currentRecord.history = state;
  }
}

/* mergeRecordEvents folds a walked-back page into the open record. Pages meet
 * at a sequence boundary the client already holds, and a duplicated event
 * would double a turn. */
export function mergeRecordEvents(page) {
  if (!currentRecord) { return; }
  var seen = {};
  var merged = [];
  (page.events || []).concat(currentRecord.events || []).forEach(function (event) {
    if (!event || typeof event.seq !== "number" || seen[event.seq]) { return; }
    seen[event.seq] = true;
    merged.push(event);
  });
  merged.sort(function (a, b) { return a.seq - b.seq; });
  currentRecord.events = merged;
  /* The older page is the previous copy here: the turns already on screen are
   * the newer reading of any turn both pages name. */
  currentRecord.turns = mergeTurnPages(page.turns, currentRecord.turns);
}

export function fetchRecord(sessionID, fields) {
  var query = "limit_turns=" + HISTORY_PAGE_TURNS;
  if (fields) { query += "&fields=" + encodeURIComponent(fields); }
  return fetchRecordPage(sessionID, query)
    .then(function (record) {
      rememberHistory(sessionID, record, "tail");
      return record;
    });
}

/* fetchHead asks for the first screen of a session in one request: the record
 * page, the task rail summary, the topology snapshot and the recovery state.
 * The tree, older pages and the delta stay on their own endpoints. */
export function fetchHead(sessionID, taskKey) {
  var query = "limit_turns=" + HISTORY_PAGE_TURNS;
  if (taskKey) { query += "&task_key=" + encodeURIComponent(taskKey); }
  var path = "/api/sessions/" + encodeURIComponent(sessionID) + "/head?" + query;
  return apiFetch(path).then(function (response) {
    if (response.status === 404) {
      return response.text().then(function (text) {
        throw new Error(/task /.test(text || "") ? "\u8be5\u4efb\u52a1\u4e0d\u5b58\u5728" : "\u4f1a\u8bdd\u4e0d\u5b58\u5728");
      });
    }
    if (!response.ok) { throw new Error("HTTP " + response.status); }
    return response.json();
  });
}

/* How many events one delta request may carry. The server caps it too; asking
 * for a page keeps a session that grew a lot from arriving in one piece. */
export var RECORD_DELTA_LIMIT = 500;

/* fetchRecordDelta asks for what was appended after latest_seq. The record is
 * already in memory on a return visit, so re-downloading it byte for byte is
 * the one cost this page can avoid entirely. */
export function fetchRecordDelta(sessionID, afterSeq) {
  var query = "after_seq=" + afterSeq + "&limit=" + RECORD_DELTA_LIMIT;
  if (currentMode === "raw") { query += "&fields=full"; }
  return fetchRecordPage(sessionID, query);
}

/* lastSeqOfEvents is the highest sequence the page holds, which is where the
 * next delta request resumes from. */
export function lastSeqOfEvents(events, fallback) {
  var last = fallback || 0;
  (events || []).forEach(function (event) {
    if (event && typeof event.seq === "number" && event.seq > last) { last = event.seq; }
  });
  return last;
}

/* applyRecordDelta folds a delta into the open record. Turn boundaries the
 * page already holds stay: a new turn arrives as events, which is what the
 * chat is drawn from.
 *
 * A truncated answer stops short of latest_seq, so the cursor stops at the
 * last event actually merged: moving it to latest_seq would skip the events
 * the server left out, and every later catch-up would start past them. */
export function applyRecordDelta(sessionID, delta, after) {
  if (!currentRecord || recordSessionID(currentRecord) !== sessionID) { return false; }
  if (!delta || typeof delta.latest_seq !== "number") { return false; }
  var before = typeof after === "number" ? after : (currentRecord.latest_seq || 0);
  mergeRecordEvents(delta);
  ["session", "nodes", "facts", "turn_parents", "call_agents", "pending_input", "pending_approval", "recallable_turn_id"]
    .forEach(function (key) {
      if (Object.prototype.hasOwnProperty.call(delta, key)) { currentRecord[key] = delta[key]; }
    });
  if (delta.truncated > 0) {
    currentRecord.latest_seq = lastSeqOfEvents(currentRecord.events, before);
  } else {
    currentRecord.latest_seq = delta.latest_seq;
  }
  if (currentRecord.latest_seq !== before) {
    /* New events mean the tree the reader pulled no longer describes the
     * session: its next open fetches it again. */
    currentRecord.nodes = null;
    indexCallAgents(currentRecord, topologyState);
  }
  return currentRecord.latest_seq !== before;
}

/* drainRecordDelta keeps asking until the server stops truncating. A long
 * catch-up is bounded by pages, not by one response. */
export var RECORD_DELTA_MAX_PAGES = 20;

export function drainRecordDelta(sessionID, afterSeq) {
  var pages = 0;
  function step(after, changed) {
    return fetchRecordDelta(sessionID, after).then(function (delta) {
      var applied = applyRecordDelta(sessionID, delta, after);
      changed = changed || applied;
      var next = currentRecord && currentRecord.latest_seq ? currentRecord.latest_seq : after;
      if (delta && delta.truncated > 0 && applied && next > after) {
        pages += 1;
        /* Too far behind to walk page by page: read the conversation again
         * rather than letting one catch-up run unbounded. */
        if (pages >= RECORD_DELTA_MAX_PAGES) {
          return reloadRecord(sessionID).then(function () { return true; });
        }
        return step(next, changed);
      }
      return changed;
    });
  }
  return step(afterSeq || 0, false);
}

/* mergeTurnPages keeps the boundary data of turns loaded from earlier pages:
 * a refresh returns only the newest page, and a turn without its boundary
 * data loses the count of what it left folded.
 *
 * The incoming page is the newer reading of every turn it covers — a turn
 * opened while its process was empty carries no call summary, the page
 * returned after a refresh does — so its fields win, while an empty field
 * never erases what the previous copy already knew. */
export function mergeTurnPages(previous, incoming) {
  var byID = {};
  var order = [];
  function put(turn) {
    if (!turn || !turn.id) { return; }
    var existing = byID[turn.id];
    if (!existing) {
      byID[turn.id] = Object.assign({}, turn);
      order.push(turn.id);
      return;
    }
    Object.keys(turn).forEach(function (key) {
      var value = turn[key];
      if (value === undefined || value === null) { return; }
      if (Array.isArray(value) && !value.length) { return; }
      existing[key] = value;
    });
  }
  (previous || []).forEach(put);
  (incoming || []).forEach(put);
  return order.map(function (id) { return byID[id]; });
}

/* One folded turn's process, whole. The endpoint pages too, and a turn longer
 * than one page is walked the same way a record used to be. */
export var TURN_EVENT_PAGE = 200;

export function loadTurnEvents(sessionID, turnID) {
  function load(events, afterSeq) {
    var query = "/api/sessions/" + encodeURIComponent(sessionID) + "/turns/" +
      encodeURIComponent(turnID) + "/events?limit=" + TURN_EVENT_PAGE + "&fields=summary";
    if (afterSeq > 0) { query += "&after_seq=" + afterSeq; }
    /* Expanding a folded turn from a task view keeps the task filter: the
     * whole turn holds other tasks and the shared entry's process too. */
    if (activeTaskKey) { query += "&task_key=" + encodeURIComponent(activeTaskKey); }
    return apiFetch(query).then(function (response) {
      if (!response.ok) { throw new Error("HTTP " + response.status); }
      return response.json();
    }).then(function (page) {
      var merged = events.concat(page.events || []);
      var next = afterSeq;
      merged.forEach(function (event) {
        if (typeof event.seq === "number" && event.seq > next) { next = event.seq; }
      });
      if (!page.truncated || next <= afterSeq) { return merged; }
      return load(merged, next);
    });
  }
  return load([], 0);
}

export function recordSessionID(record) {
  var session = record && record.session;
  if (session && session.id) { return session.id; }
  return typeof session === "string" ? session : "";
}

/* A refresh that failed leaves the view as it was and says so above it: the
 * alternative is showing yesterday's events as if they were today's. */
export function syncRefreshNotice(text) {
  var note = app.querySelector(".refresh-note");
  if (!text) {
    if (note) { note.remove(); }
    return;
  }
  if (!note) {
    note = el("div", { class: "error-box refresh-note" });
    var modes = app.querySelector(".modes");
    if (modes) { app.insertBefore(note, modes); }
  }
  note.textContent = text;
}

/* Switching views re-reads the open session. The page used to be frozen at
 * the moment it opened, so a turn that finished elsewhere — another browser,
 * the CLI, a scheduled wake-up — only appeared after a reload. Only the open
 * session is read here: the list and the other sessions are left alone, and
 * one request per session is kept in flight so clicking through the tabs asks
 * once. */
export var recordRefresh = null;

/* The last event sequence of the record the topology snapshot was read with.
 * Replaying a refreshed record marks everything past it as live, so the run
 * board keeps a state the stream already retired instead of letting the
 * snapshot's older reading take it back. */
var topologySnapshotSeq = 0;

export function refreshRecord(sessionID) {
  if (!sessionID) { return null; }
  var scope = historyScopeKey(sessionID);
  if (recordRefresh && recordRefresh.scope === scope) { return recordRefresh.promise; }
  var entry = { sessionID: sessionID, scope: scope };
  // The raw view exists to read whole payloads: it asks for the unprojected
  // payload while every other view keeps the default summary projection.
  var fields = currentMode === "raw" ? "full" : "";
  entry.promise = fetchRecord(sessionID, fields)
    .then(function (record) {
      if (recordRefresh === entry) { recordRefresh = null; }
      applyRecord(record);
    })
    .catch(function (error) {
      if (recordRefresh === entry) { recordRefresh = null; }
      if (error && error.unauthorized) { return; }
      syncRefreshNotice("\u5237\u65b0\u5931\u8d25\uff1a" + error.message);
    });
  recordRefresh = entry;
  return entry.promise;
}

export function applyRecord(record) {
  var body = document.getElementById("record-body");
  if (!body) { return; }
  // The answer can belong to a session the user has already left.
  var open = recordSessionID(currentRecord);
  if (open && recordSessionID(record) !== open) { return; }
  // ... or to a task focus the reader has already left.
  if ((activeTaskKey || "") !== ((record.task && record.task.task_key) || "")) { return; }
  /* The tree is fetched by its view, not by the record: a refresh of the same
   * snapshot keeps what the reader already pulled for this session. */
  var keepNodes = Boolean(currentRecord && currentRecord.nodes && !record.nodes &&
    recordSessionID(currentRecord) === recordSessionID(record) &&
    (currentRecord.latest_seq || 0) === (record.latest_seq || 0) &&
    lastSeqOf(currentRecord) === lastSeqOf(record));
  /* The snapshot comes from disk and can lag the stream by a moment. Events
   * already on the page beyond it are newer than anything the server could
   * return, so they are kept rather than dropped. lastSeqOf is the fallback
   * for a server that does not send latest_seq: without it the whole page
   * would look newer than the snapshot and every event would double up. */
  var latest = Math.max(record.latest_seq || 0, lastSeqOf(record));
  var previous = (currentRecord && currentRecord.events) || [];
  /* A response is the newest page. Anything below its cursor was walked back
   * to by the reader and is not in it. The cursor is the server's turn
   * boundary: the page's own events start above it, session-level ones below. */
  var pageOldest = (record.page && record.page.oldest_first_seq) || oldestSeqOf(record.events) || 0;
  var walkedBack = pageOldest ? previous.filter(function (event) {
    return typeof event.seq === "number" && event.seq < pageOldest;
  }) : [];
  var newer = previous.filter(function (event) {
    return typeof event.seq === "number" && event.seq > latest;
  });
  record.events = walkedBack.concat(record.events || []).concat(newer);
  var loadedWindow = (currentRecord && currentRecord.history) || record.history;
  if (loadedWindow) {
    record.history = {
      // The merged list, not this page: the walk back continues from the
      // oldest turn on screen, which may have come from an earlier page.
      oldestSeq: oldestSeqOf(record.events) || pageOldest || loadedWindow.oldestSeq,
      hasMoreBefore: loadedWindow.hasMoreBefore
    };
  }
  record.turns = mergeTurnPages(currentRecord && currentRecord.turns, record.turns);

  if (keepNodes) { record.nodes = currentRecord.nodes; }

  setCurrentRecord(record);
  indexCallAgents(record, topologyState);
  resetRunState(record, topologySnapshotSeq);
  refreshTaskTopology(record);
  syncRefreshNotice("");

  var heading = sessionHeading(record);
  var title = app.querySelector(".top .session-title");
  if (title && heading) {
    title.textContent = heading;
    title.title = heading;
  }
  // Redrawing clears the pane, which drops the scroll offset; the transcript
  // has to come back to where the reader was.
  if (currentMode === "chat") { rememberChatPlace(); }
  showMode(body, currentMode);
  if (currentMode === "chat") { restoreChatPlace(); }
}

/* A task's team set grows as later stages run. The topology snapshot is read
 * when the page opens; when a refreshed record names a Team the snapshot does
 * not carry, reading it again is what lets the run board draw that Team. */
function refreshTaskTopology(record) {
  var task = record && record.task;
  if (!task || !topologyState) { return; }
  var known = {};
  (topologyState.teams || []).forEach(function (team) { known[team.name] = true; });
  var missing = (task.teams || []).some(function (name) { return !known[name]; });
  if (!missing) { return; }
  var sessionID = recordSessionID(record);
  apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/topology?task_key=" +
    encodeURIComponent(task.task_key))
    .then(function (response) { return response.ok ? response.json() : null; })
    .then(function (topology) {
      if (!topology || currentRecord !== record) { return; }
      setTopologyState(topology);
      refreshRunView();
    })
    .catch(function () { /* the board keeps the snapshot it has */ });
}

/* The header counters are computed from the record when the page loads. A
 * turn in flight adds events that snapshot predates, so without this the four
 * numbers stood still until a reload. */
export var headerStats = null;

/* The stream reports usage that the snapshot predates. Its cache_reported is
 * the one Go projected (TokenUsage.CacheHitRate), and live events fold into the
 * session's flag with the same AND Accumulate uses: the aggregate counts as
 * reported only when the snapshot and every live response reported. */
export function markLiveCacheReported(reported) {
  if (!headerStats) { return; }
  var values = headerStats.values;
  values.liveCacheReported = values.liveCacheSeen
    ? (values.liveCacheReported && reported === true)
    : reported === true;
  values.liveCacheSeen = true;
  if (headerStats.refresh) { headerStats.refresh(); }
}

export function bumpHeaderStat(key, delta) {
  if (!headerStats || !delta) { return; }
  headerStats.values[key] = (headerStats.values[key] || 0) + delta;
  var value = headerStats.values[key];
  var node = headerStats.nodes[key];
  // A total the header does not show has no node; only an open card does.
  if (node) {
    node.querySelector("b").textContent =
      key === "input" || key === "output" ? tokenCount(value) : String(value);
  }
  if (headerStats.refresh) { headerStats.refresh(); }
}

/* What this page already built for a conversation: the accumulated record
 * (walked-back pages included), the topology it was drawn with, and where the
 * reader was looking.
 *
 * Coming back to a conversation lands where it was left — same scroll
 * position, same history depth. A reload is the deliberate exception: it
 * starts from memory again and draws the newest page, because reloading is the
 * reader asking for the current state rather than for their place in it.
 *
 * The request behind a restore exists only to notice new events. It never
 * replaces what is on screen with the server's newest page, because that page
 * is ten turns and the reader may have walked back two hundred. */
export var recordCache = {};
export var RECORD_CACHE_LIMIT = 8;
/* A cached conversation is a convenience, not an archive: past this age it is
 * read again from the server instead of being painted as current. */
export var RECORD_CACHE_TTL_MS = 5 * 60 * 1000;
// A conversation deep enough to rebuild slowly is not worth restoring: the
// point of the cache is to avoid a wait, and replaying thousands of nodes
// would trade a network wait for a paint one.
export var RECORD_CACHE_EVENTS = 2000;

/* The session the address bar points at. Deliberately not currentSessionID:
 * that name is also used further down this file for "the session the open
 * record belongs to, or a ?session= parameter", and a check that has to
 * follow the URL cannot share it. */
export function sessionInPath() {
  var match = location.pathname.match(/^\/s\/(.+)$/);
  return match ? decodeURIComponent(match[1]) : "";
}

/* Called before the pane is replaced, so "where the reader was" is read from
 * the layout that is about to go away. */
export function stashRecordView() {
  if (!currentRecord) { return; }
  // A task view's record is a filtered projection; the session cache holds the
  // whole conversation and must not be replaced by it (nor read from it).
  if (activeTaskKey || (currentRecord.task && currentRecord.task.task_key)) { return; }
  var id = recordSessionID(currentRecord);
  if (!id) { return; }
  if ((currentRecord.events || []).length > RECORD_CACHE_EVENTS) {
    delete recordCache[id];
    /* The history cursor goes with the cached conversation: kept behind, it
     * says there is nothing older to load and the reader cannot walk back. */
    dropHistoryWindows(id);
    return;
  }
  var pane = recordPane();
  var scrollTop = 0;
  var atBottom = true;
  if (pane) {
    scrollTop = pane.scrollTop;
    atBottom = (pane.scrollHeight - pane.scrollTop - pane.clientHeight) < 160;
  }
  recordCache[id] = {
    record: currentRecord,
    topology: topologyState,
    seq: lastSeqOf(currentRecord),
    scrollTop: scrollTop,
    atBottom: atBottom,
    stashedAt: Date.now()
  };
  var ids = Object.keys(recordCache);
  while (ids.length > RECORD_CACHE_LIMIT) {
    var oldest = ids.shift();
    if (oldest !== id) {
      delete recordCache[oldest];
      dropHistoryWindows(oldest);
    }
  }
}

export function restoreRecordView(entry) {
  var pane = recordPane();
  if (!pane) { return; }
  if (entry.atBottom) {
    // Reading at the bottom means following the conversation: stay there.
    setChatFollow(true);
    scrollRecordToBottom();
    return;
  }
  // Scrolling up is the reader saying "I am reading this part": the new
  // messages below must not pull the view away from it.
  setChatFollow(false);
  pane.scrollTop = entry.scrollTop;
}

/* reloadRecord drops the cached copy and asks for the record again.
 *
 * A recall removes turns, and the delta path (after_seq=...) can only describe
 * what was appended — a deletion is invisible to it. Redrawing from the cache
 * therefore repainted the conversation that no longer exists, which is why the
 * recalled turn stayed on screen until a refresh forced a full load. */
export function reloadRecord(sessionID) {
  delete recordCache[sessionID];
  dropHistoryWindows(sessionID);
  var fields = currentMode === "raw" ? "full" : "";
  return fetchRecord(sessionID, fields).then(function (record) {
    paintRecord(sessionID, record, null, null);
    return record;
  });
}

/* A record read that failed used to leave the page on a stale or empty copy
 * and say nothing: nothing ever asked again. The failure is remembered and a
 * later signal (a stream event, the tab coming back, the network returning)
 * retries it once, no more often than this interval. */
export var RETRY_FAILED_RECORD_MS = 5000;
var failedRecordAt = {};

function noteRecordLoadFailure(sessionID) {
  if (!sessionID) { return; }
  failedRecordAt[sessionID] = Date.now();
}

function retryRecordAfterFailure(sessionID) {
  var at = failedRecordAt[sessionID];
  if (!at || Date.now() - at < RETRY_FAILED_RECORD_MS) { return; }
  delete failedRecordAt[sessionID];
  reloadRecord(sessionID).catch(function () { noteRecordLoadFailure(sessionID); });
}

/* Called by the stream on every event: a read that failed is retried once the
 * interval has passed, so a conversation whose load failed comes back without
 * the reader having to reload the page. */
export function retryFailedRecord(sessionID) {
  if (!sessionID) { return; }
  retryRecordAfterFailure(sessionID);
}

function openRecordSessionID() {
  var id = currentRecord ? recordSessionID(currentRecord) : "";
  return id || currentSessionID();
}

window.addEventListener("online", function () { retryFailedRecord(openRecordSessionID()); });
document.addEventListener("visibilitychange", function () {
  if (document.visibilityState === "visible") { retryFailedRecord(openRecordSessionID()); }
});

export function renderRecord(sessionID) {
  var requestedTask = activeTaskKey || "";
  var cached = activeTaskKey ? null : recordCache[sessionID];
  if (cached && Date.now() - (cached.stashedAt || 0) > RECORD_CACHE_TTL_MS) {
    delete recordCache[sessionID];
    dropHistoryWindows(sessionID);
    cached = null;
  }
  if (cached) {
    // paintRecord merges against currentRecord, so handing it the stored copy
    // is what keeps the walked-back pages on screen after a switch.
    setCurrentRecord(cached.record);
    paintRecord(sessionID, cached.record, cached.topology);
    restoreRecordView(cached);
    /* The conversation is already on screen, so ask for what was appended
     * instead of for the conversation: `seq` is where the stored copy ends,
     * and the delta either confirms it or patches it. */
    var after = cached.seq || 0;
    if (after > 0) {
      drainRecordDelta(sessionID, after)
        .then(function (changed) {
          if (!changed) { return; }
          var pane = recordPane();
          var fromBottom = 0;
          var atBottom = true;
          if (pane) {
            fromBottom = pane.scrollHeight - pane.scrollTop;
            atBottom = (fromBottom - pane.clientHeight) < 160;
          }
          paintRecord(sessionID, currentRecord, cached.topology || null);
          if (pane && !atBottom) {
            pane.scrollTop = Math.max(0, pane.scrollHeight - fromBottom);
          }
        })
        .catch(function () {
          /* The stored copy stays on screen, but the catch-up failure is
           * remembered so a later signal retries the read. */
          noteRecordLoadFailure(sessionID);
        });
      return;
    }
  } else {
    setCurrentRecord(null);
    /* What is on screen stays until the conversation arrives. Clearing first and
     * painting a skeleton made every switch blink twice: the old page went, the
     * skeleton appeared, then the conversation replaced it. A line at the top
     * says the click landed without taking the page away. */
    app.classList.add("record-loading");
    /* The rail says the same thing at the same time: the click landed, and the
       list is still the one the reader was looking at. */
    if (sidebar) { sidebar.classList.add("side-loading"); }
  }

  /* The first screen is one request: the record page, the task rail summary,
   * the topology snapshot and the recovery answer all come back from /head.
   * The tree, the walk back and the delta stay on their own endpoints. */
  fetchHead(sessionID, requestedTask)
    .then(function (head) {
      // The reader moved on: this answer belongs to a page that is no longer
      // the one on screen.
      if (sessionInPath() !== sessionID) { return; }
      if ((activeTaskKey || "") !== requestedTask) { return; }
      var topology = head.topology || null;
      applyHeadTasks(sessionID, head.tasks || null);
      if (cached && lastSeqOf(head) === cached.seq) {
        // Nothing arrived. Recording the fresh topology is all this round is
        // worth; the pane stays exactly as the reader left it.
        cached.topology = topology;
        applyHeadRecovery(sessionID, head);
        return;
      }
      // New events: redraw, keeping the reader's distance from the bottom so a
      // turn landing below does not yank the view.
      var pane = recordPane();
      var fromBottom = 0;
      var atBottom = true;
      if (pane) {
        fromBottom = pane.scrollHeight - pane.scrollTop;
        atBottom = (fromBottom - pane.clientHeight) < 160;
      }
      rememberHistory(sessionID, head, "tail");
      paintRecord(sessionID, head, topology, head);
      if (pane && !atBottom) {
        pane.scrollTop = Math.max(0, pane.scrollHeight - fromBottom);
      }
    })
    .catch(function (error) {
      if (error && error.unauthorized) { return; }
      // A stale copy is still the conversation the reader opened; replacing it
      // with an error message would be the worse outcome.
      noteRecordLoadFailure(sessionID);
      if (cached) { return; }
      fail("读取会话记录失败：" + error.message);
    });
}

/* A skeleton rather than a spinner: the shape of what is coming is known — a
 * question, then an answer — and blocking out that shape tells the reader more
 * than a turning circle, which only says "wait". The bars breathe in place so
 * the pane looks busy without anything moving across the page. */

/* Renaming is an edit of one word, not a dialog: the title turns into an input
 * in place, Enter saves, Escape gives up. The name is stored as an event, so
 * the sidebar and the header read it back from the record instead of from a
 * value the page has to keep in sync. */
export function startTitleEdit(host, sessionID, current, onSaved) {
  if (host.querySelector(".title-input")) { return; }
  var input = el("input", { class: "title-input", type: "text", value: current,
    maxlength: "120", spellcheck: "false" });
  var done = false;
  function finish(save) {
    if (done) { return; }
    done = true;
    var value = input.value.trim();
    if (!save || value === current) {
      host.textContent = current;
      return;
    }
    host.textContent = value || current;
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID), {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ title: value })
    }).then(function (response) {
      if (!response.ok) {
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      }
      if (onSaved) { onSaved(value); }
    }).catch(function (error) {
      host.textContent = current;
      var note = el("span", { class: "title-error" }, "\u91cd\u547d\u540d\u5931\u8d25\uff1a" + (error.message || error));
      host.appendChild(note);
      setTimeout(function () { if (note.parentNode) { note.remove(); } }, 4000);
    });
  }
  input.addEventListener("keydown", function (event) {
    if (event.key === "Enter") { event.preventDefault(); finish(true); }
    if (event.key === "Escape") { event.preventDefault(); finish(false); }
  });
  input.addEventListener("blur", function () { finish(true); });
  host.textContent = "";
  host.appendChild(input);
  input.focus();
  input.select();
}

/* ---------- interrupted execution ---------- */
/* A restart can leave a turn with no ending event: the page then shows a step
 * "running" that nobody is running, and the only control it offers is "stop",
 * which writes cancelled over the very state that could be resumed. The runtime
 * knows the difference; asking it once per session is what turns a stuck screen
 * into a choice. */
/* Keyed by session: an array means "this many executions are unfinished", null
 * means "asked, nothing to recover". */
export var interruptedCache = {};
/* The last recovery answer each session received (from the head, a refresh or
 * the recovery endpoint), so a repaint from the cache does not re-ask it. */
var lastRecovery = {};

/* Asking once is not enough: paintRecord clears the page and rebuilds it, and a
 * banner inserted by an earlier render goes with the old DOM. Every render
 * re-applies the cached answer instead of re-asking. */
function applyRecoveryStatus(sessionID, status) {
  var interrupted = (status && status.interrupted) || [];
  lastRecovery[sessionID] = { running: Boolean(status && status.running === true), interrupted: interrupted };
  interruptedCache[sessionID] = interrupted.length ? interrupted : null;
  if (status && typeof status.running === "boolean") {
    if (status.running) {
      setSessionRuntime(sessionID, "running");
    } else if (interrupted.length) {
      setSessionRuntime(sessionID, "interrupted");
    } else if (sessionRuntime(sessionID) === "running") {
      if (sessionID === activeSessionID) { clearStaleTurnState(); }
      else { setSessionRuntime(sessionID, "done"); }
    }
  } else if (interrupted.length) {
    setSessionRuntime(sessionID, "interrupted");
  }
  if (sessionID === activeSessionID) { syncTurnChrome(); }
}

/* The first screen carries the recovery answer in its own response; a later
 * re-read (a refresh or a tab switch) still asks for it on its own. */
export function applyHeadRecovery(sessionID, head) {
  if (!sessionID || !head) { return; }
  applyRecoveryStatus(sessionID, { running: head.running === true, interrupted: head.interrupted || [] });
}

export function checkInterrupted(sessionID) {
  if (!sessionID) { return; }
  apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/recovery")
    .then(function (response) { return response.ok ? response.json() : null; })
    .then(function (status) { applyRecoveryStatus(sessionID, status); })
    .catch(function () { interruptedCache[sessionID] = null; });
}

export function currentInterrupted() {
  var id = activeSessionID || currentSessionID();
  return (id && interruptedCache[id]) || null;
}

/* The one line the composer shows instead of "正在执行…": what stopped, and the
 * two things a reader can do about it. The buttons themselves live in the
 * composer, so repeating them in a banner would be the same choice twice. */
export function interruptedHint(interrupted) {
  var items = interrupted || [];
  var first = items[0] || {};
  var when = first.started_at ? relativeTime(first.started_at) : "";
  var more = items.length > 1 ? "\uff0c\u5171 " + items.length + " \u5904" : "";
  return "\u6267\u884c\u88ab\u4e2d\u65ad" + (when ? "\uff08" + when + "\uff09" : "") + more;
}

/* The composer and the header answer "is anything running here" from the event
 * stream, and a turn that was interrupted left its started event behind — so
 * both keep saying "running" forever. This is the one place that knows the
 * difference, and it rewrites the two labels the reader acts on. */
/* Used when the runtime says no turn is running: the fold can only say "started,
 * no terminal", which after a crash stays true forever. */
export function clearStaleTurnState() {
  clearOpenTeamTurns();
  setActiveTurns(0);
  if (activeSessionID) { setSessionRuntime(activeSessionID, "done"); }
  if (document.querySelector(".composer")) { syncTurnChrome(); }
}

export function applyInterruptedState() {
  syncTurnChrome();
}

/* "Undo the turn and send again" is only a way out when the turn can actually
 * be undone. A turn that never finished — the process stopped in the middle of
 * a tool call — has no recall control, and the runtime refuses a new message
 * while it is unresolved, so the resume control is the one way forward. */
export function resumeAdvice() {
  if (currentRecord && currentRecord.recallable_turn_id) {
    return "\u8bf7\u5148\u64a4\u9500\u8fd9\u4e00\u8f6e\uff0c\u518d\u91cd\u65b0\u53d1\u9001\u6d88\u606f\u3002";
  }
  return "\u8bf7\u5148\u70b9\u300c\u7ee7\u7eed\u300d\u6062\u590d\u672a\u6536\u5c3e\u7684\u6267\u884c\uff0c\u6062\u590d\u540e\u518d\u53d1\u9001\u6d88\u606f\u3002";
}

/* The execution one "继续" press can recover, and how.
 *
 * Retry re-runs a Team turn, so its target has to name one (team_turn_id /
 * call_turn_id) and carry the TeamID the runtime activates; the first such
 * target is used. When nothing can be retried — a FlowTurn started by a
 * wake-up has no Team at all — coordinate hands the interruption back to the
 * Flow's entry Team, which needs no TeamID. */
export function pickResumeTarget(interrupted) {
  var items = interrupted || [];
  for (var i = 0; i < items.length; i++) {
    var item = items[i] || {};
    if (item.team_id && item.safe_to_retry !== false) {
      return { action: "retry", target: item };
    }
  }
  if (!items.length) { return null; }
  return { action: "coordinate", target: items[0] };
}

export function resumeTargetID(item) {
  item = item || {};
  return item.team_turn_id || item.call_turn_id || item.flow_turn_id || "";
}

export function requestResume(sessionID, interrupted, onError) {
  var picked = pickResumeTarget(interrupted);
  var targetID = picked ? resumeTargetID(picked.target) : "";
  if (!picked || !targetID) {
    onError("\u6ca1\u6709\u53ef\u6062\u590d\u7684\u6267\u884c\u3002" + resumeAdvice());
    return;
  }
  var payload = { action: picked.action, target_turn_id: targetID };
  if (picked.action === "retry") {
    /* Replay may repeat workspace or external side effects; the reader pressed
     * the control that asks for the retry, so the permission travels with it. */
    payload.allow_side_effect_replay = true;
  } else if (!picked.target.input) {
    /* A wake-up turn carries no text of its own and the entry Team still needs
     * a sentence saying why it is being asked again. */
    payload.input = "\u4e0a\u4e00\u8f6e\u6267\u884c\u88ab\u4e2d\u65ad\uff0c\u8bf7\u68c0\u67e5\u5f53\u524d\u72b6\u6001\u5e76\u63a5\u7eed\u5904\u7406\u3002";
  }
  apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/recovery", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  }).then(function (response) {
    if (!response.ok) {
      return response.text().then(function (body) {
        throw new Error((body || "").trim() || ("HTTP " + response.status));
      });
    }
    /* The runtime accepted the resume and is streaming its events into the open
     * session stream. Reloading the page for that flashed the whole document and
     * dropped the transcript's scroll position; refresh the record in place and
     * keep the reader where they were. */
    interruptedCache[sessionID] = null;
    setSessionRuntime(sessionID, "running");
    syncTurnChrome();
    refreshRecord(sessionID);
  }).catch(function (error) { onError("\u7ee7\u7eed\u5931\u8d25\uff1a" + (error.message || error)); });
}

export function paintRecord(sessionID, record, topology, recovery) {
  // A new page: the place remembered from another session's transcript must
  // not be applied to this one.
  chatPlace = null;
  setActiveSessionID(sessionID);
  setCurrentRecord(record);
  // Kept for the delta path: returning to this session paints from memory and
  // needs the board it was drawn with.
  record.topology = topology || null;
  if (recovery) {
    applyHeadRecovery(sessionID, recovery);
  } else if (lastRecovery[sessionID]) {
    applyHeadRecovery(sessionID, lastRecovery[sessionID]);
  } else {
    checkInterrupted(sessionID);
  }
  setTopologyState(topology || null);
  topologySnapshotSeq = Math.max(lastSeqOf(record), record.latest_seq || 0);
  indexCallAgents(record, topologyState);
  resetRunState(record);
  // A conversation with nothing in it renders the same chrome as one with
  // history: same header, same counters at zero, no messages. Saying "新会话"
  // and putting the caret in the box is what makes the arrival visible.
  var empty = isEmptyRecord(record);
  var heading = sessionHeading(record);
  app.classList.remove("record-loading");
  if (sidebar) { sidebar.classList.remove("side-loading"); }
  clear(app);
  setRecordView(true);
  var titleNode = el("h1", { class: "session-title", title: heading }, heading);
  function beginRename() {
    startTitleEdit(titleNode, sessionID, sessionHeading(record), function (value) {
      titleNode.title = value;
      syncSidebarTitle(sessionID, value);
    });
  }
  titleNode.addEventListener("dblclick", beginRename);
  var rename = el("button", { type: "button", class: "session-rename",
    title: "\u91cd\u547d\u540d", "aria-label": "\u91cd\u547d\u540d" }, icon("pencil", true));
  rename.addEventListener("click", beginRename);
  // The pencil belongs to the title, not to the counters: it sits with the text
  // it edits, and only takes width when the header is hovered.
  var titleRow = el("div", { class: "title-row" }, titleNode, rename);
  var top = el("div", { class: "top" },
    /* Narrow screens have no sidebar beside the transcript, so the way back to
       the list belongs to the transcript's own header. */
    el("a", { class: "back-link back-left", href: "/", "data-link": "1", "aria-label": "返回会话列表" },
      icon("back", true)),
    titleRow);
  if (empty) { top.appendChild(el("span", { class: "badge-new" }, "\u65b0\u4f1a\u8bdd")); }
  /* Session totals sit in the header because they answer the question the
   * reader brings to a long conversation ("how much did this cost") without
   * switching to 概览. They are reads of facts the record already carries. */
  var facts = record.facts || {};
  var stats = el("div", { class: "stats" });
  /* The header carries the two numbers a reader checks while reading — what went
   * in, what came back. The rest of the session's totals are one click away in
   * a card: a title, a file button and a back link already share this row, and
   * four more counters pushed the title into an ellipsis on a phone. */
  var statNodes = {};
  function statItem(key, label, value, tag) {
    var node = el(tag || "span", { class: "stat", "data-stat": key },
      el("span", { class: "stat-label" }, label), el("b", null, value));
    statNodes[key] = node;
    return node;
  }
  var statsToggle = el("button", { type: "button", class: "stats-toggle",
    "aria-expanded": "false", "aria-haspopup": "dialog",
    title: "\u4f1a\u8bdd\u7528\u91cf\uff1a\u70b9\u5f00\u770b\u5168\u90e8" },
    statItem("input", "\u8f93\u5165", tokenCount(facts.input_tokens || 0)),
    statItem("output", "\u8f93\u51fa", tokenCount(facts.output_tokens || 0)),
    icon("caret", true));
  stats.appendChild(statsToggle);
  headerStats = {
    root: stats,
    nodes: statNodes,
    /* A running turn keeps a card that is already open in step with the header;
       a closed card is rebuilt when it opens. */
    refresh: function () { if (statsOpen) { fillStatsPop(); } },
    values: {
      turns: facts.turns || 0,
      input: facts.input_tokens || 0,
      output: facts.output_tokens || 0,
      tools: facts.tool_calls || 0,
      cacheHitPrompt: facts.prompt_cache_hit_tokens || 0,
      cacheHitRead: facts.cache_read_input_tokens || 0,
      cacheMiss: facts.cache_miss_tokens || 0,
      cacheReported: Boolean(facts.cache_reported),
      cacheHitRate: facts.cache_hit_rate || 0,
      liveCacheReported: false,
      liveCacheSeen: false
    }
  };
  // Painted by CSS off body.turn-active: the stream owns that class, so the
  // indicator cannot disagree with the turn it describes.
  //
  // Named live-pill, not live: a running turn carries `turn live`, and a global
  // `.live` rule reached it too — the whole turn became an inline-flex row a
  // third of the column wide.
  stats.appendChild(el("span", { class: "live-pill" }, "\u6267\u884c\u4e2d"));
  top.appendChild(stats);
  /* The panel opens from a path in the transcript, and nothing else on the
   * page says it exists — so the reader who never clicks a path never learns
   * there is a place to read files. This is that place. */
  var panelToggle = el("button", { type: "button", class: "top-action",
    title: "\u5728\u53f3\u4fa7\u6253\u5f00\u6587\u4ef6\u9762\u677f" },
    icon("file", true), "\u6587\u4ef6");
  panelToggle.addEventListener("click", function () { openPreviewBrowser(); });
  top.appendChild(panelToggle);
  var tasksToggle = el("button", { type: "button", class: "top-action",
    title: "\u6253\u5f00\u6216\u6536\u8d77\u4efb\u52a1\u5217",
    "aria-label": "\u4efb\u52a1\u5217" }, icon("folder", true), "\u4efb\u52a1");
  tasksToggle.addEventListener("click", function () { toggleTasksRail(); });
  top.appendChild(tasksToggle);
  app.appendChild(top);

  /* Everything the header no longer shows: a popover, not a row. Opening it must
     not move the tabs or the transcript, and it must close as easily as it
     opened. Turns and tool calls stay counted here even while collapsed. */
  var statsPop = el("div", { class: "stats-pop hidden", role: "dialog",
    "aria-label": "\u4f1a\u8bdd\u7528\u91cf" });
  function fillStatsPop() {
    clear(statsPop);
    function row(label, value) {
      statsPop.appendChild(el("span", { class: "pop-row" },
        el("span", { class: "pop-label" }, label), el("b", null, value)));
    }
    var values = headerStats.values;
    row("\u56de\u5408", String(values.turns || 0));
    row("\u8f93\u5165", tokenCount(values.input || 0));
    row("\u8f93\u51fa", tokenCount(values.output || 0));
    row("\u5de5\u5177", String(values.tools || 0));
    var cacheHit = Math.max(values.cacheHitPrompt || 0, values.cacheHitRead || 0);
    /* Snapshot and live fold with AND (Go Accumulate). Only once live events
       arrived can the snapshot's rate go stale; the merged rate then uses the
       Go CacheHitRate formula (hit over prompt tokens, clamped). */
    /* An empty snapshot contributes nothing to the AND — the first live
       response supplies the flag, the same way Go's Accumulate adopts the first
       non-empty usage. */
    var snapshotHasUsage = (values.input || 0) > 0 || (values.output || 0) > 0 ||
      cacheHit > 0 || (values.cacheMiss || 0) > 0;
    var reported = values.liveCacheSeen
      ? ((snapshotHasUsage ? values.cacheReported : true) && values.liveCacheReported)
      : values.cacheReported;
    var rate = values.liveCacheSeen
      ? cacheHitPercent(cacheHit, values.input)
      : values.cacheHitRate;
    row("\u7f13\u5b58\u547d\u4e2d", cacheRate(reported, rate) || "\u2014");
    row("\u547d\u4e2d / \u672a\u547d\u4e2d",
      tokenCount(cacheHit) + " / " + tokenCount(values.cacheMiss || 0));
  }
  stats.appendChild(statsPop);
  var statsOpen = false;
  function setStatsPop(open) {
    statsOpen = open;
    statsToggle.setAttribute("aria-expanded", open ? "true" : "false");
    if (open) { fillStatsPop(); }
    statsPop.classList.toggle("hidden", !open);
    if (open) {
      document.addEventListener("mousedown", onStatsOutside, true);
      document.addEventListener("keydown", onStatsKey, true);
      return;
    }
    document.removeEventListener("mousedown", onStatsOutside, true);
    document.removeEventListener("keydown", onStatsKey, true);
  }
  function onStatsOutside(event) {
    if (statsPop.contains(event.target) || statsToggle.contains(event.target)) { return; }
    setStatsPop(false);
  }
  function onStatsKey(event) {
    if (event.key !== "Escape") { return; }
    setStatsPop(false);
    statsToggle.focus();
  }
  statsToggle.addEventListener("click", function () { setStatsPop(!statsOpen); });

  /* Every view on a task page follows the same task focus: the record, the
   * run board's topology and the tree's nodes all take task_key, so a task
   * page describes the task rather than the whole session. */
  app.appendChild(el("div", { class: "modes" },
    el("div", { class: "seg", role: "tablist", "aria-label": "\u89c6\u56fe" },
      modeButton("chat", "\u5bf9\u8bdd", true),
      modeButton("overview", "概览", false),
      modeButton("run", "\u8fd0\u884c", false),
      modeButton("waterfall", "\u65f6\u5e8f", false),
      modeButton("tree", "\u7ed3\u6784", false),
      modeButton("raw", "\u539f\u59cb", false)),
    el("div", { class: "modes-slot" })));

  var body = el("div", { id: "record-body" });
  app.appendChild(body);
  showMode(body, "chat");

  /* Switching views re-renders the transcript and builds a fresh slot: drop the
   * previous one so the same question cannot stack up twice above the input. */
  var staleSlot = app.querySelector(".ask-slot");
  if (staleSlot) { staleSlot.remove(); }
  if (askSlot) { app.appendChild(askSlot); }
  app.appendChild(renderComposer(sessionID));
  // The stream subscribed while the transcript rendered: paint the running
  // state onto the composer that only exists now.
  syncTurnChrome();
  if (empty) { focusComposer(); }

  /* A conversation is read from its newest message, so opening one lands at
   * the bottom. The button is the way back after scrolling up into history. */
  var jump = el("button", { type: "button", class: "scroll-bottom", title: "\u5230\u4f1a\u8bdd\u5e95\u90e8" },
    el("span", { class: "chev" }));
  jump.addEventListener("click", function () {
    setChatFollow(true);
    jump.classList.remove("has-new");
    scrollRecordToBottom();
  });
  function syncJump() {
    var distance = body.scrollHeight - body.scrollTop - body.clientHeight;
    jump.classList.toggle("hidden", distance < 160);
  }
  body.addEventListener("scroll", function () {
    setChatFollow(chatAtBottom(body));
    if (chatFollow) { jump.classList.remove("has-new"); }
    syncJump();
  });
  app.appendChild(jump);

  if (currentMode === "chat" || scrollToBottom) {
    setScrollToBottom(false);
    scrollRecordToBottom();
    syncJump();
  }
}

export function modeButton(mode, label, pressed) {
  var button = el("button", {
    type: "button",
    "data-mode": mode,
    role: "tab",
    "aria-selected": pressed ? "true" : "false"
  }, label);
  button.addEventListener("click", function () {
    // A view switch shows the new view's beginning; 对话 keeps the reader's
    // place (selectMode owns both rules).
    selectMode(mode);
    // The view is drawn from what the page already has, then the open session
    // is re-read and the view redrawn from the answer: the tab switch is what
    // makes a turn finished elsewhere visible, without reloading the page.
    refreshRecord(recordSessionID(currentRecord));
  });
  return button;
}

/* Where the reader was in the transcript when they left for another tab. The
 * pane is cleared and rebuilt on every view change, and a clear takes the
 * scroll offset with it; coming back to 对话 has to land where it was, not at
 * the top. Only the transcript remembers its place: the other views are read
 * from their beginning.
 *
 * A conversation switch resets this in paintRecord: the place belongs to the
 * session it was read in. */
var chatPlace = null;

function rememberChatPlace() {
  var pane = recordPane();
  if (!pane) { return; }
  chatPlace = {
    scrollTop: pane.scrollTop,
    atBottom: chatAtBottom(pane)
  };
}

function restoreChatPlace() {
  var pane = recordPane();
  if (!pane || !chatPlace) { return; }
  if (chatPlace.atBottom) {
    // Reading at the bottom means following the conversation: stay there.
    setChatFollow(true);
    scrollRecordToBottom();
    return;
  }
  setChatFollow(false);
  pane.scrollTop = chatPlace.scrollTop;
}

/* One way to change view.
 *
 * There used to be two: the tab handler set aria-selected and reset scroll, the
 * timeline's jump set aria-pressed and did neither, so a jump left 概览 looking
 * selected while 原始 was on screen.
 */
export function selectMode(mode) {
  if (currentMode === "chat") { rememberChatPlace(); }
  Array.prototype.forEach.call(document.querySelectorAll(".seg button"), function (button) {
    button.setAttribute("aria-selected", button.getAttribute("data-mode") === mode ? "true" : "false");
  });
  showMode(document.getElementById("record-body"), mode);
  var pane = recordPane();
  if (!pane) { return; }
  if (mode === "chat") { restoreChatPlace(); }
  else { pane.scrollTop = 0; }
}

export function showMode(body, mode) {
  if (!body || !currentRecord) { return; }
  setCurrentMode(mode);
  teardownAnswerBar();
  clear(body);
  /* Every view but the transcript draws the turns that are loaded. Saying so
   * keeps a waterfall of the last ten turns from reading like a session that
   * only had ten. */
  if (mode !== "chat" && (currentRecord.history || {}).hasMoreBefore) {
    body.appendChild(historyWindowNote());
  }
  // The session stream belongs to the session, not to one view: keeping it
  // attached on every tab is what lets the run board and the page chrome keep
  // following the same events the transcript would have received.
  if (mode === "overview") {
    // The strip is navigation, not a statistic, but it is about the session as
    // a whole: it sat above every view before, taking height from the
    // transcript on all of them. Here it sits next to the numbers it indexes.
    body.appendChild(timeline(currentRecord));
    body.appendChild(kpiStrip(currentRecord));
    attachSessionStream(body);
    return;
  }
  if (mode === "run") {
    body.appendChild(renderRunners());
    attachSessionStream(body);
    return;
  }
  if (mode === "waterfall") {
    body.appendChild(renderWaterfall(currentRecord));
    attachSessionStream(body);
    return;
  }
  if (mode === "tree") {
    renderTreeInto(body, currentRecord);
    attachSessionStream(body);
    return;
  }
  if (mode === "raw") {
    body.appendChild(renderRaw(currentRecord));
    attachSessionStream(body);
    return;
  }
  body.appendChild(renderChatShell(currentRecord));
  mountAskSlot();
  attachSessionStream(body);
}

/* renderChat builds a fresh ask slot on every paint: without mounting it here,
 * a card that arrives on the stream or on a tab switch stays in a detached
 * node and only shows up after the page is reloaded. */
function mountAskSlot() {
  var staleSlot = document.querySelector(".ask-slot");
  if (staleSlot && staleSlot !== askSlot) { staleSlot.remove(); }
  if (!askSlot) { return; }
  var composerBox = document.querySelector(".composer");
  if (composerBox && composerBox.parentElement) {
    composerBox.parentElement.insertBefore(askSlot, composerBox);
    return;
  }
  app.appendChild(askSlot);
}

/* The strip that says the current view holds the newest turns, not all of
 * them. Only the transcript can walk back: the other views read one loaded
 * window and would otherwise look complete. */
export function historyWindowNote() {
  return el("div", { class: "history-note muted" },
    "\u5f53\u524d\u663e\u793a\u6700\u8fd1 " + HISTORY_PAGE_TURNS +
    " \u4e2a\u56de\u5408\u3002\u5728\u5bf9\u8bdd\u89c6\u56fe\u5411\u4e0a\u6eda\u52a8\u53ef\u52a0\u8f7d\u66f4\u65e9\u7684\u56de\u5408\u3002");
}

/* The tree view is the only reader of the execution graph, which the record
 * page leaves out. Opening the view fetches it once and keeps it on the record
 * for the next repaint of the same session. */
function renderTreeInto(body, record) {
  if (!record) { return; }
  if (record.nodes) {
    body.appendChild(renderTree(record));
    return;
  }
  var sessionID = recordSessionID(record);
  var slot = el("div", { class: "tree-slot" });
  slot.appendChild(el("div", { class: "history-note muted" }, "\u52a0\u8f7d\u6267\u884c\u6811\u2026"));
  body.appendChild(slot);
  loadNodes(sessionID).then(function (payload) {
    if (!currentRecord || recordSessionID(currentRecord) !== sessionID) { return; }
    currentRecord.nodes = payload.nodes || [];
    if (currentMode !== "tree" || !slot.isConnected) { return; }
    clear(slot);
    slot.appendChild(renderTree(currentRecord));
  }).catch(function (error) {
    if (error && error.unauthorized) { return; }
    if (!slot.isConnected) { return; }
    clear(slot);
    slot.appendChild(el("div", { class: "error-box" },
      "\u8bfb\u53d6\u6267\u884c\u6811\u5931\u8d25\uff1a" + ((error && error.message) || String(error))));
  });
}

/* ---------- kpi ---------- */
/* Session totals, minus what every turn header already shows.
 *
 * 模型 and 缓存命中 used to be listed here too, but each turn's header carries
 * both — repeating them in the summary made the summary look like a stat sheet
 * nobody needed. What is left is what the headers do not answer: how long the
 * session took, and which calls it spent that time in.
 */
export function kpiStrip(record) {
  var facts = record.facts || {};
  var events = record.events || [];
  var span = sessionSpan(events);
  var slowest = slowestCalls(events, 3);

  var tools = String(facts.tool_calls || 0);
  if (facts.tool_failures) { tools += " \u00b7 " + facts.tool_failures + " \u5931\u8d25"; }

  var items = [
    // User turns, not flow turns: one question makes the engine run extra
    // internal turns (a dispatch, a continuation after a tool), and counting
    // those made a single question look like four.
    ["\u56de\u5408", String(facts.turns || 0), facts.internal_turns ? "+" + facts.internal_turns + " \u6267\u884c\u8f6e" : ""],
    ["\u5de5\u5177\u8c03\u7528", tools],
    ["\u603b\u8017\u65f6", span || "\u2014"],
    ["Token \u5165 / \u51fa", tokenCount(facts.input_tokens) + " / " + tokenCount(facts.output_tokens)],
    ["\u6700\u6162\u5de5\u5177\u8c03\u7528", slowest.length
      ? slowest.map(function (call) { return call.name + " " + call.took; }).join(" \u00b7 ")
      : "\u2014", "", "v-list"]
  ];
  var strip = el("div", { class: "kpi" });
  items.forEach(function (item) {
    strip.appendChild(el("div", null,
      el("div", { class: "k" }, item[0]),
      el("div", { class: "v" + (item[3] ? " " + item[3] : "") },
        String(item[1]),
        item[2] ? el("span", { class: "v-note",
          title: "\u672c\u6b21\u4f1a\u8bdd\u7684\u5185\u90e8\u56de\u5408\uff1a\u6d3e\u7ed9\u4e0b\u6e38 team \u7684\u90a3\u4e00\u8f6e\uff0c\u4ee5\u53ca\u5de5\u5177\u7ed3\u679c\u56de\u6765\u540e\u7684\u7eed\u8dd1" },
          " " + item[2]) : null)));
  });
  return strip;
}

export function sessionSpan(events) {
  if (!events.length) { return ""; }
  var first = Date.parse((events[0] || {}).created_at || "");
  var last = Date.parse((events[events.length - 1] || {}).created_at || "");
  if (isNaN(first) || isNaN(last) || last < first) { return ""; }
  return elapsed((events[0] || {}).created_at || "", (events[events.length - 1] || {}).created_at || "");
}

/* The three calls that ate the session. Paired by tool_call_id: a call that
 * never completed has no duration and is not guessed at. */
export function slowestCalls(events, limit) {
  var started = {};
  var calls = [];
  events.forEach(function (event) {
    var payload = event.payload || {};
    if (event.type === "session.tool_call.started") {
      started[payload.tool_call_id] = { at: event.created_at || "", name: payload.tool_name || "tool" };
      return;
    }
    if (event.type !== "session.tool_call.completed" && event.type !== "session.tool_call.failed") { return; }
    var from = started[payload.tool_call_id];
    if (!from) { return; }
    var took = elapsed(from.at, event.created_at || "");
    if (took) { calls.push({ name: from.name, took: took, ms: Date.parse(event.created_at || "") - Date.parse(from.at) }); }
  });
  calls.sort(function (a, b) { return b.ms - a.ms; });
  return calls.slice(0, limit);
}

/* ---------- timeline ---------- */
/* The event strip: what the session is made of, in order.
 *
 * One row was not enough to navigate by: a 130-event session squeezed into
 * 736px gives each event about five pixels — you can click, but you cannot aim.
 * The strip is one row per user turn, and a segment's width is the time it
 * covered rather than an equal share, so a four-second tool call is visibly
 * wider than a millisecond event and the wide stretches are the waits.
 *
 * Clicking a segment opens the event in place (see eventDetail); that panel
 * links to 原始 for the full table.
 */
export function timeline(record) {
  var events = record.events || [];
  var wrap = el("div", { class: "timeline" });
  var detail = el("div", { class: "event-detail-slot" });
  var selected = null;

  function segmentFor(event, span) {
    var node = el("i", {
      class: eventClass(event),
      style: "flex:" + span,
      title: "#" + event.seq + " " + event.type + "  " + clock(event.created_at || "")
    });
    node.addEventListener("click", function () {
      if (selected) { selected.classList.remove("sel"); }
      selected = node;
      node.classList.add("sel");
      clear(detail);
      detail.appendChild(eventDetail(record, event));
    });
    return node;
  }

  // One row per question: a long session becomes something to scan, not a
  // hairline of indistinguishable pixels.
  var lanes = [];
  events.forEach(function (event) {
    if (event.type === "session.turn.started" || lanes.length === 0) {
      lanes.push({ events: [] });
    }
    lanes[lanes.length - 1].events.push(event);
  });

  lanes.forEach(function (lane, index) {
    var first = lane.events[0];
    var last = lane.events[lane.events.length - 1];
    var row = el("div", { class: "lane" },
      el("span", { class: "lane-name" }, "\u56de\u5408 " + (index + 1)));
    var bar = el("div", { class: "bar" });
    lane.events.forEach(function (event, position) {
      // Width from the gap to the next event: what this one occupied in time.
      var next = lane.events[position + 1];
      var from = Date.parse(event.created_at || "");
      var to = next ? Date.parse(next.created_at || "") : NaN;
      var span = (!isNaN(from) && !isNaN(to) && to > from) ? Math.max(1, Math.round((to - from) / 100)) : 1;
      bar.appendChild(segmentFor(event, span));
    });
    row.appendChild(bar);
    row.appendChild(el("span", { class: "lane-span" }, elapsed(first.created_at || "", last.created_at || "")));
    wrap.appendChild(row);
  });

  var counts = {};
  events.forEach(function (event) {
    var key = eventClass(event);
    counts[key] = (counts[key] || 0) + 1;
  });
  wrap.appendChild(el("div", { class: "legend" },
    legendItem("mm-user", "\u7528\u6237", counts["mm-user"]),
    legendItem("mm-step", "\u6b65\u9aa4", counts["mm-step"]),
    legendItem("mm-tool", "\u5de5\u5177", counts["mm-tool"]),
    legendItem("mm-compact", "\u538b\u7f29", counts["mm-compact"]),
    legendItem("mm-error", "\u9519\u8bef", counts["mm-error"]),
    legendItem("mm-wakeup", "\u5b9a\u65f6\u68c0\u67e5", counts["mm-wakeup"]),
    legendItem("mm-cron", "\u5b9a\u65f6\u4efb\u52a1", counts["mm-cron"])));
  wrap.appendChild(detail);
  return wrap;
}

/* One event, shown in place: the same four fields 原始 lists, without the
 * table's filter and without leaving the summary. */
export function eventDetail(record, event) {
  var payload = event.payload || {};
  var link = el("button", { type: "button", class: "event-detail-link" },
    "\u5728\u300c\u539f\u59cb\u300d\u4e2d\u67e5\u770b");
  link.addEventListener("click", function () {
    selectMode("raw");
    var row = document.getElementById("ev-" + event.seq);
    if (row && row.scrollIntoView) { row.scrollIntoView({ block: "center" }); }
  });
  var pre = el("pre");
  paintHighlight(pre, JSON.stringify(payload, null, 2), "json");
  return el("div", { class: "event-detail" },
    el("div", { class: "event-detail-head" },
      el("span", { class: "seq" }, "#" + event.seq),
      el("span", { class: "type" }, event.type),
      el("span", { class: "when" }, clock(event.created_at || "")),
      link),
    pre);
}

export function legendItem(cls, label, count) {
  var text = typeof count === "number" ? label + " \u00b7 " + count : label;
  return el("span", null, el("b", { class: cls }), text);
}


/* isEmptyRecord answers "does this conversation have anything in it yet".
 * The created event is the session itself, not content. */
export function isEmptyRecord(record) {
  if (!record) { return false; }
  if ((record.facts || {}).turns) { return false; }
  var events = record.events || [];
  for (var i = 0; i < events.length; i++) {
    if (events[i].type !== "session.created") { return false; }
  }
  return events.length > 0;
}
