/* The input box: attachments, the draft it keeps, the stop control, and the
 * @-menu that aims a message at one Team. */
import { clear, el, icon, text } from "../core/dom.js";

import { activeTaskKey, currentRecord, setChatFollow } from "../core/state.js";
import { scrollRecordToBottom } from "../core/shell.js";
import { apiFetch } from "../core/api.js";
import { markSendPending, settleStoppedTurns } from "./live.js";
import { currentInterrupted, refreshRecord, requestResume } from "./record.js";
import { isMetaSession, setSidebarTitle } from "./sidebar.js";
import { exitTaskView } from "./tasks.js";
import { ASK_PLACEHOLDER, COMPOSER_PLACEHOLDER, META_COMPOSER_PLACEHOLDER, addPendingUserMessage, markAskAnswered, resolvePendingUserMessage } from "./turns.js";
import { app } from "../core/refs.js";

/* ---------- composer ---------- */
/* The page was read-only; this sends a turn into the session already on
 * screen: POST /api/sessions/{id}/events with {input, attachments}.
 *
 * That call answers 202 as soon as the message is accepted, so the composer
 * frees immediately — a dispatching turn runs for minutes, and the events
 * describing it arrive on the session stream, not on this response. Whether
 * a turn is still running is shown by the stop button, which the stream
 * drives (markTurnActive), not by the composer's sending state.
 */
export var MAX_ATTACHMENT_BYTES = 8 * 1024 * 1024;

export function attachmentKind(mime) {
  if (!mime) { return "file"; }
  if (mime.indexOf("image/") === 0) { return "image"; }
  if (mime.indexOf("audio/") === 0) { return "audio"; }
  if (mime.indexOf("video/") === 0) { return "video"; }
  return "file";
}

export function humanSize(bytes) {
  if (!bytes) { return "0B"; }
  if (bytes < 1024) { return bytes + "B"; }
  if (bytes < 1024 * 1024) { return Math.round(bytes / 1024) + "KB"; }
  if (bytes < 1024 * 1024 * 1024) {
    return (bytes / 1024 / 1024).toFixed(1).replace(/\.0$/, "") + "MB";
  }
  return (bytes / 1024 / 1024 / 1024).toFixed(1).replace(/\.0$/, "") + "GB";
}

export function readBase64(file) {
  return new Promise(function (resolve, reject) {
    var reader = new FileReader();
    reader.onload = function () {
      var result = String(reader.result || "");
      var comma = result.indexOf(",");
      resolve(comma >= 0 ? result.slice(comma + 1) : result);
    };
    reader.onerror = function () { reject(reader.error || new Error("\u8bfb\u53d6\u5931\u8d25")); };
    reader.readAsDataURL(file);
  });
}

/* A draft outlives the page. The text is in this browser already, so keeping
 * it costs nothing and losing it costs the whole question: a reload, a closed
 * tab, or a send that never reached the server all leave the box empty on a
 * page that has no other copy. Cleared only when a send is accepted — the one
 * event that means the text is now somewhere else. */
export var DRAFT_PREFIX = "heron.draft.";

export function readDraft(sessionID) {
  try { return window.localStorage.getItem(DRAFT_PREFIX + sessionID) || ""; } catch (error) { return ""; }
}

export function writeDraft(sessionID, text) {
  try {
    if (text) { window.localStorage.setItem(DRAFT_PREFIX + sessionID, text); }
    else { window.localStorage.removeItem(DRAFT_PREFIX + sessionID); }
  } catch (error) { /* storage disabled: the draft lives in memory only */ }
}

export function renderComposer(sessionID) {
  var pending = [];
  var busy = false;
  /* In a meta conversation the correspondent is fixed: every message leaves
   * with "@meta", and the @ picker would only offer addresses this
   * conversation will drop. */
  var metaSession = isMetaSession(sessionID);

  /* A task focus aims every message at that task unless the reader names
   * another target: the page is already filtered to it, so the composer says
   * the same thing the transcript is showing. */
  var task = activeTaskKey && currentRecord && currentRecord.task &&
    currentRecord.task.task_key === activeTaskKey ? currentRecord.task : null;
  var selectedTaskTarget = task && task.team ? task.team : "__entry__";

  var chips = el("div", { class: "chips" });
  var input = el("textarea", {
    class: "composer-input",
    rows: "1",
    // The question card may already be on screen: the composer is rendered
    // after the transcript, so it asks the DOM rather than the other way round.
    placeholder: metaSession
      ? META_COMPOSER_PLACEHOLDER
      : (task ? "继续给这个任务发消息…" : (document.querySelector(".ask-card") ? ASK_PLACEHOLDER : COMPOSER_PLACEHOLDER))
  });
  var filePicker = el("input", { type: "file", multiple: "multiple", class: "composer-file" });
  var attachButton = el("button", { type: "button", class: "composer-attach" }, icon("paperclip", true), "\u9644\u4ef6");
  var sendButton = el("button", { type: "button", class: "composer-send" }, "\u53d1\u9001");
  var stopButton = el("button", { type: "button", class: "composer-stop" }, "\u505c\u6b62");
  /* Shown instead of 停止 when the runtime says this turn has no runner: the
   * action a reader wants from a dead turn is "resume", not "stop". */
  var resumeButton = el("button", { type: "button", class: "composer-resume" }, "\u7ee7\u7eed");
  var status = el("span", { class: "composer-status" }, "");

  /* While the input is a bare "@prefix", offer the Team names this Flow binds.
     The names come from the runtime snapshot, so the list cannot drift from
     what the engine would accept; picking one just writes the prefix and the
     person keeps typing the message. */
  var targetHints = el("div", { class: "composer-targets", hidden: "hidden" });

  /* The task bar names where a message goes while the page is filtered to one
   * task: the task's own team by default, or the entry team — which leaves the
   * task view when the message is sent. */
  var taskBar = null;
  if (task) {
    var choices = (task.teams && task.teams.length ? task.teams.slice() : []);
    if (!choices.length && task.team) { choices.push(task.team); }
    if (choices.indexOf(selectedTaskTarget) < 0 && selectedTaskTarget !== "__entry__") {
      selectedTaskTarget = choices.length ? choices[0] : "__entry__";
    }
    var taskSelect = el("select", { class: "composer-task-target", "aria-label": "消息目标" });
    choices.forEach(function (name) {
      var option = el("option", { value: name }, "@" + name);
      option.selected = name === selectedTaskTarget;
      taskSelect.appendChild(option);
    });
    var entryOption = el("option", { value: "__entry__" }, "入口");
    entryOption.selected = selectedTaskTarget === "__entry__";
    taskSelect.appendChild(entryOption);
    taskSelect.addEventListener("change", function () { selectedTaskTarget = taskSelect.value; });
    taskBar = el("div", { class: "composer-task" },
      el("span", { class: "composer-task-label" }, "任务"),
      el("span", { class: "composer-task-key", title: task.task_key }, task.task_key),
      el("span", { class: "composer-task-arrow" }, "发给"),
      taskSelect);
  }

  var box = el("div", { class: "composer" },
    chips,
    taskBar,
    targetHints,
    input,
    el("div", { class: "composer-bar" },
      attachButton,
      filePicker,
      status,
      sendButton,
      resumeButton,
      stopButton));

  resumeButton.addEventListener("click", function () {
    var interrupted = currentInterrupted();
    if (!interrupted) { return; }
    resumeButton.disabled = true;
    status.textContent = "\u6b63\u5728\u7ee7\u7eed\u4e0a\u6b21\u4e2d\u65ad\u7684\u6267\u884c\u2026";
    status.dataset.turnHint = "1";
    requestResume(sessionID, interrupted, function (message) {
      resumeButton.disabled = false;
      status.textContent = message;
      status.dataset.turnHint = "1";
    });
  });

  function refreshChips() {
    clear(chips);
    chips.style.display = pending.length ? "" : "none";
    pending.forEach(function (item, index) {
      var remove = el("button", { type: "button", class: "chip-x", title: "\u79fb\u9664", "aria-label": "\u79fb\u9664" }, icon("close", true));
      remove.addEventListener("click", function () {
        pending.splice(index, 1);
        refreshChips();
      });
      chips.appendChild(el("span", { class: "chip" },
        el("span", { class: "chip-kind" }, item.kind),
        el("span", { class: "chip-name" }, item.name),
        el("span", { class: "chip-size" }, humanSize(item.size_bytes)),
        remove));
    });
  }

  function addFiles(files) {
    if (!files || !files.length) { return; }
    Array.prototype.forEach.call(files, function (file) {
      if (file.size > MAX_ATTACHMENT_BYTES) {
        status.textContent = "\u300c" + file.name + "\u300d \u8d85\u8fc7 " + humanSize(MAX_ATTACHMENT_BYTES) + "\uff0c\u672a\u6dfb\u52a0\u3002";
        return;
      }
      /* Whether a file reaches the provider depends on which content blocks
       * that provider builds, so a text file may work under one and not
       * another — that answer is only known at the request, and the send path
       * already puts the chips back when it fails. Audio and video are the
       * exception: no request builder has a branch for them, so those fail
       * whatever the model is. Refusing them here costs nothing usable. */
      var kind = attachmentKind(file.type);
      if (kind === "audio" || kind === "video") {
        status.textContent = "\u300c" + file.name + "\u300d \u65e0\u6cd5\u643a\u5e26\uff1a\u5f53\u524d\u53ea\u652f\u6301\u56fe\u7247\u4e0e\u6587\u6863\u3002";
        return;
      }
      readBase64(file).then(function (data) {
        pending.push({
          name: file.name || "pasted",
          mime_type: file.type || "application/octet-stream",
          kind: kind,
          size_bytes: file.size || 0,
          data_base64: data
        });
        refreshChips();
      }).catch(function (error) {
        status.textContent = "\u8bfb\u53d6\u300c" + file.name + "\u300d\u5931\u8d25\uff1a" + error.message;
      });
    });
  }

  // Sending only disables the composer. Whether a turn is running is shown by
  // the stop button, which the session stream drives (see markTurnActive):
  // an accepted message frees the composer at once, while the turn it started
  // may still be running.
  function setBusy(value, text) {
    busy = value;
    box.classList.toggle("busy", value);
    input.disabled = value;
    attachButton.disabled = value;
    /* Disabled, not hidden: a message sent while a turn runs steers that turn,
       and hiding the button also took away the auto margin that kept the row's
       buttons on the right. */
    sendButton.disabled = value;
    status.textContent = text || "";
  }

  function autosize() {
    input.style.height = "auto";
    input.style.height = Math.min(input.scrollHeight || 0, 180) + "px";
  }

  /* Team names are fetched once and kept: the Flow does not change while the
   * composer is open, and a request per keystroke would be a lot of chatter for
   * a list that is almost always the same. */
  var teamBindings = null;
  var teamBindingsRequest = null;
  var teamInstancesRequest = null;

  /* The choices "@" accepts are the Flow bindings plus the isolated instances
   * this session already owns. The bindings are cached: the Flow does not change
   * while the composer is open, and a request per keystroke would be chatter for
   * almost the same list. */
  function loadTeamBindings() {
    if (teamBindings) { return Promise.resolve(teamBindings); }
    if (teamBindingsRequest) { return teamBindingsRequest; }
    teamBindingsRequest = apiFetch("/api/config")
      .then(function (response) { return response.ok ? response.json() : null; })
      .then(function (config) {
        /* A non-2xx answer is not the same as "this Flow binds no Teams":
           caching the empty list is what left the hints dead until reload. */
        if (!config) { teamBindingsRequest = null; return []; }
        var bindings = (config.flow || {}).teams || [];
        teamBindings = bindings.filter(function (team) {
          return team && team.name;
        }).map(function (team) {
          return { name: team.name, lifecycle: team.lifecycle || "" };
        });
        return teamBindings;
      })
      .catch(function () {
        teamBindingsRequest = null;
        return [];
      });
    return teamBindingsRequest;
  }

  /* Instances that exist in this session, read from the topology the board
   * draws from. A missing or older topology simply offers none.
   *
   * Which of them a message may name is the server's answer (continuable):
   * the flow can allow continuing a task a Team dispatched, so "started by
   * this session" is not the rule. An older server has no such field, and
   * then is_mine is the only thing it can mean. */
  function loadTeamInstances() {
    if (teamInstancesRequest) { return teamInstancesRequest; }
    teamInstancesRequest = apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/topology")
      .then(function (response) { return response.ok ? response.json() : null; })
      .then(function (topology) {
        var out = [];
        ((topology && topology.teams) || []).forEach(function (team) {
          (team.instance_list || []).forEach(function (instance) {
            if (!instance.task_key) { return; }
            var continuable = instance.continuable === undefined
              ? instance.is_mine
              : instance.continuable;
            if (!continuable) { return; }
            out.push({
              name: team.name,
              taskKey: instance.task_key,
              status: instance.status || "",
              dispatchCount: instance.dispatch_count || 0,
              instance: instance.instance || ""
            });
          });
        });
        return out;
      })
      .catch(function () {
        teamInstancesRequest = null;
        return [];
      });
    return teamInstancesRequest;
  }

  /* Instances of one Team, most relevant first: one executing now, then those
   * that can still be continued, then the closed ones; among equal states the
   * most dispatched, then the newest instance. */
  function instanceRank(status) {
    if (status === "running") { return 0; }
    if (status === "closed") { return 2; }
    return 1;
  }

  function instanceOrder(a, b) {
    var rank = instanceRank(a.status) - instanceRank(b.status);
    if (rank) { return rank; }
    if (a.dispatchCount !== b.dispatchCount) { return b.dispatchCount - a.dispatchCount; }
    var aTail = Number((a.instance.match(/:(\d+)$/) || [0, 0])[1]) || 0;
    var bTail = Number((b.instance.match(/:(\d+)$/) || [0, 0])[1]) || 0;
    return bTail - aTail;
  }

  /* The @-token under the caret, anywhere in the box.
   *
   * Naming a Team used to require the whole input to be a bare "@prefix", so
   * the list vanished as soon as anything else was typed: a Team could not be
   * named after the message it was about. A token is the run of characters
   * from the last whitespace to the caret, starting with "@". */
  function targetToken() {
    if (isMetaSession(sessionID)) { return null; }
    var caret = input.selectionStart;
    if (caret === null || caret === undefined) { caret = input.value.length; }
    var before = input.value.slice(0, caret);
    var match = /(^|\s)@([^\s]*)$/.exec(before);
    if (!match) { return null; }
    return { start: caret - match[2].length - 1, end: caret, prefix: match[2] };
  }

  /* What the last candidate click aimed at, so the send can carry the task
   * identity the "@name" text cannot: a new instance and an existing one read
   * the same word in the box. */
  var pickedTarget = null;

  function refreshTargets() {
    var token = targetToken();
    if (!token) { targetHints.hidden = true; clear(targetHints); return; }
    loadTeamBindings().then(function (bindings) {
      loadTeamInstances().then(function (instances) {
        var now = targetToken();
        /* The person kept typing while the list was being fetched: what is about
         * to be drawn belongs to a token that no longer sits at the caret. */
        if (!now || now.start !== token.start || now.end !== token.end) { return; }
        /* One row per Team: its own entry first (talk to it, or start a new
         * instance), then the instances that already exist. Every row is laid
         * out along the Flow's own bindings order, so where a Team sits does
         * not move as instances come and go. */
        var groups = [];
        var byName = {};
        function groupFor(name) {
          if (!byName[name]) { byName[name] = { name: name, picks: [] }; groups.push(byName[name]); }
          return byName[name];
        }
        bindings.forEach(function (binding) {
          if (binding.name.indexOf(now.prefix) !== 0) { return; }
          var group = groupFor(binding.name);
          if (binding.lifecycle === "isolated") {
            group.picks.push({ name: binding.name, label: "@" + binding.name + " · new", newInstance: true });
          } else {
            group.picks.push({ name: binding.name, label: "@" + binding.name });
          }
        });
        instances.forEach(function (instance) {
          if (instance.name.indexOf(now.prefix) !== 0) { return; }
          groupFor(instance.name).picks.push({
            name: instance.name,
            label: "@" + instance.name + " · " + instance.taskKey,
            taskKey: instance.taskKey,
            instanceInfo: instance
          });
        });
        groups.forEach(function (group) {
          /* The entry stays on top; an old Team whose instances carry no entry
             row of their own still gets a last group rather than losing them. */
          var entry = group.picks.filter(function (choice) { return !choice.taskKey; });
          var rest = group.picks.filter(function (choice) { return choice.taskKey; });
          rest.sort(function (a, b) { return instanceOrder(a.instanceInfo, b.instanceInfo); });
          group.picks = entry.concat(rest);
        });
        clear(targetHints);
        targetHints.hidden = groups.length === 0;
        groups.forEach(function (group) {
          var row = el("div", { class: "composer-target-group", "data-team": group.name });
          group.picks.forEach(function (choice) {
            var attrs = { type: "button", class: "composer-target" };
            if (choice.taskKey) {
              attrs["data-task-key"] = choice.taskKey;
            } else if (choice.newInstance) {
              attrs["data-new-instance"] = "1";
            }
            var pick = el("button", attrs, choice.label);
            pick.addEventListener("click", function () {
              /* Replace the token where it stands, not the whole box: the text
                 around it is the message the reader already wrote. */
              var at = targetToken() || token;
              var value = input.value;
              var caret = at.start + choice.name.length + 2;
              input.value = value.slice(0, at.start) + "@" + choice.name + " " + value.slice(at.end);
              pickedTarget = {
                team: choice.name,
                taskKey: choice.taskKey || "",
                newInstance: !choice.taskKey && choice.newInstance === true
              };
              targetHints.hidden = true;
              autosize();
              input.focus();
              input.setSelectionRange(caret, caret);
            });
            row.appendChild(pick);
          });
          targetHints.appendChild(row);
        });
      });
    });
  }

  /* Bumped on every send and on every stop. A POST that answers after the
   * reader already stopped (or started another turn) must not touch the UI. */
  var runToken = 0;

  function submit() {
    if (busy) { return; }
    var typed = input.value;
    var value = typed.trim();
    if (!value && pending.length === 0) { return; }
    /* The first message turns a blank session into a named one. Everything the
     * header shows — the title, the turn counter, the running state — is
     * derived from the record, and the record on screen still says "no turns
     * yet"; only the sidebar row was patched here, which is why the row named
     * the conversation while the header above it stayed empty. */
    var wasBlank = !!app.querySelector(".chat .empty");
    var payload = { input: value };
    /* The runtime takes the start binding from the request, so the message the
     * reader typed is what the transcript shows — no "@meta " prefix to read
     * past, and a leftover "@lead" cannot address anyone else. */
    if (isMetaSession(sessionID)) { payload.team = "meta"; }
    var sentTarget = pickedTarget;
    if (pickedTarget && value.indexOf("@" + pickedTarget.team) >= 0) {
      payload.team = pickedTarget.team;
      if (pickedTarget.taskKey) { payload.task_key = pickedTarget.taskKey; }
      if (pickedTarget.newInstance) { payload.new_instance = true; }
    }
    /* From a task view the message belongs to that task: it carries the task's
     * team and task_key so the runtime reaches the same instance without
     * guessing. Naming another target — an explicit @, or the entry team on the
     * bar — leaves the task, so the page returns to the whole conversation
     * after the send. */
    var leavesTask = false;
    var typedTarget = /(^|\s)@\S/.test(value);
    if (task && !isMetaSession(sessionID)) {
      if (payload.team) {
        leavesTask = payload.task_key !== task.task_key;
      } else if (typedTarget) {
        leavesTask = true;
      } else if (!selectedTaskTarget || selectedTaskTarget === "__entry__") {
        leavesTask = true;
      } else {
        payload.team = selectedTaskTarget;
        payload.task_key = task.task_key;
      }
    }
    // The pick belongs to this send only: a message typed by hand afterwards
    // must not inherit the instance or the new-instance flag.
    pickedTarget = null;
    if (pending.length) { payload.attachments = pending.slice(); }

    var token = ++runToken;

    setSidebarTitle(sessionID, value);

    input.value = "";
    autosize();
    // The text stays in storage until the POST is accepted: a send that fails
    // and a reload in between both have to leave it somewhere, and the input
    // box is emptied the moment the turn starts.
    writeDraft(sessionID, typed);
    targetHints.hidden = true;
    // Kept aside so a rejected send puts the files back with the text. The
    // chips used to clear before the POST and stay cleared, which made a
    // failure cost the reader everything they had attached.
    var sentAttachments = pending.slice();
    pending = [];
    refreshChips();
    setBusy(true, "\u5df2\u53d1\u9001\uff0c\u6b63\u5728\u6267\u884c\u2026");
    // Show the sent text at once; the transcript event arrives later (or the
    // message waits in the queue), and a send that leaves no visible trace
    // looks like nothing happened.
    addPendingUserMessage(sessionID, typed);
    setChatFollow(true);
    scrollRecordToBottom();

    /* 202 means accepted, not done. The body says *where* it was accepted:
     * `steered` means the turn that is running already has the message and
     * will read it before its next decision, `queued` alone means the next
     * turn will. Showing the difference is the point — otherwise the message
     * leaves the composer and nothing visible happens for minutes. */
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/turns", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    })
      .then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      })
      .then(function (accepted) {
        // Accepted, so the text is no longer a draft: keeping it would put the
        // message that just started a turn back in the box on the next redraw.
        // Done before the token check: a stop() in between bumps the token and
        // the redraw it triggers would otherwise re-fill this very message.
        // Compared against the stored text so a draft typed after the stop is
        // left alone.
        if (readDraft(sessionID) === typed) { writeDraft(sessionID, ""); }
        if (token !== runToken) { return; }
        var hint = "";
        if (accepted && accepted.steered) {
          hint = "\u5df2\u63d2\u5165\u5f53\u524d\u8f6e\u6b21";
        } else if (accepted && accepted.queued) {
          hint = "\u5df2\u6392\u961f\uff1a\u5f53\u524d\u8f6e\u7ed3\u675f\u540e\u6267\u884c\u3002";
        }
        setBusy(false, hint);
        // A new turn may have created an instance, so the next "@" re-reads
        // which ones exist instead of offering the list from before it ran.
        teamInstancesRequest = null;
        // Accepted but not yet running: keep the stop button where it is until
        // this turn's own event lands.
        if (!document.body.classList.contains("turn-active")) { markSendPending(); }
        // A blank page has no title, no counters and no run state to update in
        // place: re-read the record once now that the first turn exists.
        if (wasBlank) { refreshRecord(sessionID); }
        // A message is an answer too: leaving the card armed would invite a
        // second answer to the same question.
        Array.prototype.forEach.call(document.querySelectorAll(".ask-card"), function (card) {
          if (!card.classList.contains("ask-sent")) { markAskAnswered(); }
        });
        if (leavesTask) { exitTaskView(sessionID); }
      })
      .catch(function (error) {
        if (error && error.unauthorized) { return; }
        resolvePendingUserMessage(sessionID, typed);
        if (token !== runToken) { return; }
        // The send did not land, so the text goes back where it came from
        // instead of only into the error line — and so do the attachments,
        // which are the part the reader cannot retype.
        input.value = typed;
        autosize();
        pending = sentAttachments;
        // The text goes back into the box, so the aim it carried has to go back
        // with it: a retry of the same send must still reach the same instance.
        pickedTarget = sentTarget;
        refreshChips();
        /* The refusal is a state, not a bad request: the message will land
         * once the unfinished turn is dealt with, so name the two ways to
         * deal with it instead of quoting the runtime error. */
        var refusal = "\u53d1\u9001\u5931\u8d25\uff1a" + error.message;
        if (String(error.message || "").indexOf("unfinished execution") >= 0) {
          refusal = "\u4e0a\u4e00\u8f6e\u6ca1\u6709\u6536\u5c3e\uff1a\u5148\u64a4\u9500\u90a3\u4e00\u8f6e\u518d\u91cd\u65b0\u53d1\u9001\uff0c\u6216\u70b9\u300c\u7ee7\u7eed\u300d\u91cd\u653e\u8fd9\u4e00\u8f6e\u3002";
        }
        setBusy(false, refusal);
      });
  }

  /* Stopping is two things, and only the first one is fully ours to do:
   * drop the client stream, and ask the server to cancel the session. The
   * server marks the session cancelled; whether the in-flight model call dies
   * with it depends on ctx propagation inside the runtime, which this page
   * cannot see. So the copy says "停止" and reports what the server answered,
   * rather than claiming the work definitely ended. */
  var stopping = false;

  function stop() {
    // The button is shown by CSS from the same class, so a click that arrives
    // here is a click on a visible button. The guard that used to sit here
    // tested that class instead, which made the handler depend on a style rule
    // nothing guaranteed — and the listener itself was missing, so the button
    // did nothing at all. `stopping` is the real duplicate-click guard.
    if (stopping) { return; }
    stopping = true;
    runToken += 1;
    setBusy(false, "\u6b63\u5728\u8bf7\u6c42\u505c\u6b62\u2026");
    apiFetch("/api/sessions/" + encodeURIComponent(sessionID) + "/cancel", { method: "POST" })
      .then(function (response) {
        if (response.ok) { return response.json(); }
        return response.text().then(function (text) {
          throw new Error((text || "").trim() || ("HTTP " + response.status));
        });
      })
      .then(function () {
        stopping = false;
        /* Stopping is not a reload. Rebuilding the page dropped the reader's
           scroll position and every fold they had opened; the turn is marked
           stopped where it stands, and its own terminal event still arrives to
           fill in the real outcome. */
        settleStoppedTurns();
        setBusy(false, "\u5df2\u8bf7\u6c42\u505c\u6b62");
      })
      .catch(function (error) {
        stopping = false;
        if (error && error.unauthorized) { return; }
        setBusy(false, "\u505c\u6b62\u5931\u8d25\uff1a" + error.message);
      });
  }

  input.addEventListener("keydown", function (event) {
    // isComposing: an Enter that confirms an IME candidate must not send.
    if (event.key === "Enter" && !event.shiftKey && !event.isComposing) {
      event.preventDefault();
      submit();
    }
  });
  input.addEventListener("input", function () {
    autosize();
    refreshTargets();
    writeDraft(sessionID, input.value);
  });
  sendButton.addEventListener("click", submit);
  stopButton.addEventListener("click", stop);
  attachButton.addEventListener("click", function () { filePicker.click(); });
  filePicker.addEventListener("change", function () {
    addFiles(filePicker.files);
    filePicker.value = "";
  });
  box.addEventListener("paste", function (event) {
    var files = (event.clipboardData && event.clipboardData.files) || [];
    if (!files.length) { return; } // plain text keeps the browser default
    event.preventDefault();
    addFiles(files);
  });
  box.addEventListener("dragover", function (event) {
    event.preventDefault();
    box.classList.add("dragging");
  });
  box.addEventListener("dragleave", function () { box.classList.remove("dragging"); });
  box.addEventListener("drop", function (event) {
    event.preventDefault();
    box.classList.remove("dragging");
    if (event.dataTransfer && event.dataTransfer.files) { addFiles(event.dataTransfer.files); }
  });

  refreshChips();
  // The draft is put back after the box is in the document: the textarea has
  // no measurable height before that, so sizing it here would collapse it.
  var draft = readDraft(sessionID);
  if (draft) {
    input.value = draft;
    window.requestAnimationFrame(autosize);
  }
  return box;
}

export function focusComposer() {
  var input = app.querySelector(".composer-input");
  if (input) { input.focus(); }
}
