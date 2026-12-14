/* The page frame: where the record pane is scrolled to, whether the reader is
 * following a running turn, and the class that tells the stylesheet which view
 * is on screen. */
import { app } from "./refs.js";
import { chatFollow } from "./state.js";

var CHAT_FOLLOW_SLACK = 80;

export function recordPane() { return document.getElementById("record-body"); }

export function scrollRecordToBottom() {
  var pane = recordPane();
  if (pane) { pane.scrollTop = pane.scrollHeight; return; }
  window.scrollTo(0, document.body.scrollHeight);
}

/* A conversation that is still running is read in two ways: at the bottom,
 * where new content should follow, and up in the history, where it must not.
 * `chatFollow` is the reader's answer, and a scroll is the only thing that
 * changes it — appending a message never does. */
export function chatAtBottom(pane) {
  if (!pane) { return true; }
  return pane.scrollHeight - pane.scrollTop - pane.clientHeight <= CHAT_FOLLOW_SLACK;
}

/* Called after appending to the transcript. While the reader is up in the
 * history this is a no-op: pulling them to the bottom is what makes reading a
 * running turn impossible. */
export function followChat() {
  if (!chatFollow) {
    // Say that something arrived, without moving the page: the reader is the
    // one who decides when to come back down.
    var jump = document.querySelector(".scroll-bottom");
    if (jump) { jump.classList.add("has-new"); }
    return false;
  }
  scrollRecordToBottom();
  return true;
}

export function setRecordView(inRecord) {
  app.className = inRecord ? "app record-view" : "app";
}
