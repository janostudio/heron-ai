/* The state more than one module writes.
 *
 * Reading is a plain import — the binding stays live, so a reader always sees
 * the current value. Writing goes through a setter: a module cannot assign to a
 * binding it imported, and keeping one copy is what stops two views from
 * disagreeing about which session is on screen. */
export var chatFollow = true;
export var currentMode = "chat";
export var currentRecord = null;
export var activeSessionID = "";
export var activeTurns = 0;
export var askSlot = null;
export var liveTurnViews = {};
export var recallEpoch = 0;
export var scrollToBottom = false;
export var topologyState = null;

export function setChatFollow(value) { chatFollow = value; }
export function setCurrentMode(value) { currentMode = value; }
export function setCurrentRecord(value) { currentRecord = value; }
export function setActiveSessionID(value) { activeSessionID = value; }
export function setActiveTurns(value) { activeTurns = value; }
export function setAskSlot(value) { askSlot = value; }
export function setLiveTurnViews(value) { liveTurnViews = value; }
export function setRecallEpoch(value) { recallEpoch = value; }
export function setScrollToBottom(value) { scrollToBottom = value; }
export function setTopologyState(value) { topologyState = value; }
