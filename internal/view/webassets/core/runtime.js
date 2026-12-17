/* One runtime state per session, shared by every surface that shows it.
 *
 * The run board, the sidebar row and the composer/header chrome read the same
 * value here, so they cannot report different states for the same session.
 * Written by the server session list, recovery answers and the session stream.
 *
 * Values: "done" | "running" | "waiting" | "interrupted".
 */
var states = {};
var listeners = [];

export function sessionRuntime(sessionID) {
  return (sessionID && states[sessionID]) || "";
}

export function setSessionRuntime(sessionID, state) {
  if (!sessionID) { return; }
  var next = state || "done";
  if (states[sessionID] === next) { return; }
  states[sessionID] = next;
  for (var i = 0; i < listeners.length; i += 1) {
    listeners[i](sessionID, next);
  }
}

export function onSessionRuntimeChange(listener) {
  if (typeof listener !== "function") { return; }
  listeners.push(listener);
}
