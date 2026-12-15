/* The markdown renderer, wired to the preview panel and the API.
 *
 * Both of those are features built after this module, so the instance is made
 * on first use: at module evaluation time their exports are not ready yet, and
 * a renderer holding that moment's `undefined` would fail on the first message.
 */
import { el, text, icon } from "./dom.js";
import { createMarkdown } from "./markdown.js";
import { paintHighlight } from "./code.js";
import { apiFetch } from "./api.js";
import { openPreview, openPreviewBrowser, previewBaseName } from "../features/preview.js";

var instance = null;

function renderer() {
  if (!instance) {
    instance = createMarkdown({
      el: el,
      text: text,
      icon: icon,
      apiFetch: apiFetch,
      openPreview: openPreview,
      openPreviewBrowser: openPreviewBrowser,
      previewBaseName: previewBaseName
    });
  }
  return instance;
}

export function renderMarkdown(source) { return renderer().renderMarkdown(source); }
export function renderCode(source, language) { return renderer().renderCode(source, language); }
export function paintCode(node, text, language) { return paintHighlight(node, text, language); }
export function copyText(value, button) { return renderer().copyText(value, button); }
export function messageCopyButton(value) { return renderer().messageCopyButton(value); }
