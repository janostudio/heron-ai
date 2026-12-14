/* Gestures and the software keyboard: the preview swipe, the visual viewport
 * offset, and the scroll a focused composer needs. */
import { scrollRecordToBottom } from "../core/shell.js";
import { isNarrow } from "../core/api.js";
import { closePreview, previewPanel } from "./preview.js";

/* ---------- touch gestures and the software keyboard ---------- */
export function bindPreviewSwipe() {
  var panel = previewPanel();
  if (!panel) { return; }
  var startY = 0;
  var pulled = 0;
  var tracking = false;
  panel.addEventListener("touchstart", function (event) {
    if (!isNarrow() || event.touches.length !== 1) { return; }
    var scroller = event.target.closest ? event.target.closest(".p-list, .p-code") : null;
    // Pulling down inside a scrolled list means scrolling it, not closing.
    if (scroller && scroller.scrollTop > 0) { return; }
    tracking = true;
    startY = event.touches[0].clientY;
    pulled = 0;
  }, { passive: true });
  panel.addEventListener("touchmove", function (event) {
    if (!tracking) { return; }
    pulled = event.touches[0].clientY - startY;
    if (pulled > 0) { panel.style.transform = "translateY(" + Math.round(pulled * 0.5) + "px)"; }
  }, { passive: true });
  panel.addEventListener("touchend", function () {
    if (!tracking) { return; }
    tracking = false;
    panel.style.transform = "";
    var distance = pulled;
    pulled = 0;
    if (distance > 120) { closePreview(); }
  });
  panel.addEventListener("touchcancel", function () {
    tracking = false;
    pulled = 0;
    panel.style.transform = "";
  });
}

// The visual viewport is the only place the software keyboard shows up: 100vh
// does not move for it on iOS, so a bottom-anchored field ends up behind it.
export function watchKeyboard() {
  var vv = window.visualViewport;
  if (!vv) { return; }
  function sync() {
    var covered = Math.max(0, window.innerHeight - vv.height - vv.offsetTop);
    document.documentElement.style.setProperty("--kb-h", Math.round(covered) + "px");
  }
  vv.addEventListener("resize", sync);
  vv.addEventListener("scroll", sync);
  sync();
}

export function watchComposerFocus() {
  document.addEventListener("focusin", function (event) {
    var target = event.target;
    if (!isNarrow() || !target || !target.classList) { return; }
    if (!target.classList.contains("composer-input")) { return; }
    scrollRecordToBottom();
  });
}
