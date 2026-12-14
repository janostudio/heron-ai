/* Bearer token, the one fetch wrapper every data request goes through, and
 * the login screen a 401 lands on. */
import { clear, el } from "./dom.js";
import { app, shell, sidebar } from "./refs.js";
import { setRecordView } from "./shell.js";
import { route } from "./router.js";

/* ---------- auth ---------- */
/* The server leaves the page itself open and guards /api/. That split is what
 * makes a token field possible: the browser can load this script and ask for
 * the token here. A page served behind the token would answer 401 in plain
 * text, with no UI to type anything into.
 */
export var TOKEN_KEY = "heron.serve.token";

export function readToken() {
  try { return window.localStorage.getItem(TOKEN_KEY) || ""; } catch (error) { return ""; }
}

export function writeToken(value) {
  try { window.localStorage.setItem(TOKEN_KEY, value); } catch (error) { /* storage disabled */ }
}

export function dropToken() {
  try { window.localStorage.removeItem(TOKEN_KEY); } catch (error) { /* storage disabled */ }
}

export function rejected(error) {
  dropToken();
  error.unauthorized = true;
  renderLogin("token \u4e0d\u6b63\u786e\u6216\u5df2\u5931\u6548\uff0c\u8bf7\u91cd\u65b0\u8f93\u5165\u3002");
  throw error;
}

/* apiFetch attaches the bearer token and turns 401 into the login screen.
 * Every data request goes through it: a bare fetch would fail with an
 * unreadable error whenever the token is missing or stale. */
export function apiFetch(path, options) {
  var init = options || {};
  var headers = init.headers || {};
  var token = readToken();
  if (token) { headers.Authorization = "Bearer " + token; }
  init.headers = headers;
  return fetch(path, init).then(function (response) {
    if (response.status === 401) { return rejected(new Error("HTTP 401")); }
    return response;
  });
}

export function renderLogin(message) {
  if (sidebar) { sidebar.classList.add("hidden"); }
  // The collapse control belongs to the sidebar; on the login screen there is
  // no sidebar to collapse.
  if (shell) { shell.classList.add("logged-out"); }
  clear(app);
  setRecordView(false);
  var input = el("input", {
    type: "password",
    class: "token-input",
    placeholder: "\u8bbf\u95ee token",
    autocomplete: "current-password",
    spellcheck: "false"
  });
  var form = el("form", { class: "login" },
    el("h1", null, "heron-ai"),
    el("p", { class: "muted" }, "\u8fd9\u4e2a\u670d\u52a1\u8981\u6c42\u8bbf\u95ee token\u3002"),
    input,
    el("button", { type: "submit" }, "\u8fdb\u5165"),
    el("p", { class: "login-hint" }, message || ""));
  form.addEventListener("submit", function (event) {
    event.preventDefault();
    var value = input.value.trim();
    if (!value) { input.focus(); return; }
    writeToken(value);
    route();
  });
  app.appendChild(form);
  input.focus();
}

export var narrowScreen = window.matchMedia ? window.matchMedia("(max-width: 900px)") : null;

export function isNarrow() { return Boolean(narrowScreen && narrowScreen.matches); }
