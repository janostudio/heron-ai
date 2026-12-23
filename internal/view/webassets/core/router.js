/* Address bar to page: the session id, the history pushes, and the two event
 * listeners that turn links and the back button into renders. */
import { clear, el, icon } from "./dom.js";
import { app, shell } from "./refs.js";
import { setRecordView } from "./shell.js";
import { renderConfig } from "../features/config.js";
import { stopSessionStream } from "../features/live.js";
import { previewURLParam, restorePreviewPanel } from "../features/preview.js";
import { renderRecord, stashRecordView } from "../features/record.js";
import { renderSidebar, renderWelcome } from "../features/sidebar.js";
import { renderTasks } from "../features/tasks.js";
import { setActiveTaskKey } from "./state.js";

/* ---------- router ---------- */
export function navigate(href) {
  history.pushState(null, "", href);
  route();
}

document.addEventListener("click", function (event) {
  var anchor = event.target.closest ? event.target.closest("a[data-link]") : null;
  if (!anchor) { return; }
  event.preventDefault();
  navigate(anchor.getAttribute("href"));
});

window.addEventListener("popstate", route);

export function route() {
  /* No local "is there a token" gate here on purpose: loopback serves run
   * without a token, and asking for one up front would lock the reader out of
   * a server that never wanted it. The gate is the API's 401 — apiFetch turns
   * that into the login form, and a clean 200 renders straight through. */
  var match = location.pathname.match(/^\/s\/(.+)$/);
  var sessionID = match ? decodeURIComponent(match[1]) : "";
  var taskKey = new URLSearchParams(location.search).get("task") || "";
  setActiveTaskKey(sessionID ? taskKey : "");
  // Where the reader was, read from the layout that is about to be replaced:
  // coming back to this conversation should land there, not at the newest
  // message.
  stashRecordView();
  // Leaving a conversation must close its stream: one open subscription per
  // visited session would pile up silently.
  stopSessionStream();
  renderSidebar(sessionID);
  // Narrow screens show one panel at a time, so the list owns the screen only
  // on the list route (see the stylesheet's 900px block).
  shell.classList.toggle("list-view", !sessionID && location.pathname === "/");
  // A link that names a file opens that file. The panel is chrome, so it is
  // opened after the page it sits beside, not by it.
  restorePreviewPanel(previewURLParam(),
    new URLSearchParams(location.search).get("files") || "");
  if (sessionID) {
    renderRecord(sessionID);
    renderTasks(sessionID);
    return;
  }
  renderTasks("");
  if (location.pathname === "/config") {
    renderConfig();
    return;
  }
  renderWelcome();
}

export function fail(message) {
  clear(app);
  setRecordView(false);
  app.appendChild(el("div", { class: "error-box" }, message));
  app.appendChild(el("p", null,
    el("a", { href: "/", "data-link": "1", class: "back-link" },
      icon("back", true), "\u8fd4\u56de\u4f1a\u8bdd\u5217\u8868")));
}
/* ---------- new session helpers ---------- */
/* currentSessionID is the id in the address bar, or "" on the list page. */
export function currentSessionID() {
  var match = location.pathname.match(/^\/s\/(.+)$/);
  return match ? decodeURIComponent(match[1]) : "";
}
