/* heron-ai session viewer.
 *
 * Read-only: it fetches /api/sessions and /api/sessions/:id/record and renders
 * them three ways. There is no framework and no build step; core/ holds the
 * primitives every view shares, features/ one page each, and this file starts
 * them in the order the stages depend on each other.
 *
 * Everything that reaches the DOM goes through el()/text(). innerHTML is never
 * used: the content includes model output, and this page sits in front of an
 * agent that can run commands.
 */
import "./core/shell.js";
import "./core/api.js";
import "./core/router.js";
import "./features/sidebar.js";
import "./features/preview.js";
import "./features/config.js";
import "./features/record.js";
import "./features/composer.js";
import "./features/live.js";
import "./features/turns.js";
import "./features/board.js";
import "./features/touch.js";

import { route } from "./core/router.js";
import { applyTheme, themePreference, watchSystemTheme, applyScale, scalePreference }
  from "./features/config.js";
import { renderSidebarToggle } from "./features/sidebar.js";
import { applyPreviewFont, previewFontSize } from "./features/preview.js";
import { bindPreviewSwipe, watchKeyboard, watchComposerFocus } from "./features/touch.js";

/* The page decides its look and its route only after every module is loaded: a
 * listener registered during evaluation runs later, but a render started during
 * evaluation would run against half a page. */
applyTheme(themePreference());
watchSystemTheme();
applyScale(scalePreference());
renderSidebarToggle();
applyPreviewFont(previewFontSize());
bindPreviewSwipe();
watchKeyboard();
watchComposerFocus();
route();
