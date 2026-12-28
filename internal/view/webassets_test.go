package view

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// pageScript is the embedded controller the browser runs. The page is a set of
// ES modules; an assertion here is about the bytes that ship, not about which
// file a function happens to live in, so every module is read and joined.
// Reading from the embed FS (rather than from disk) keeps the test on those
// bytes.
func pageScript(t *testing.T) string {
	t.Helper()
	modules, err := fs.Glob(webAssets, "webassets/core/*.js")
	require.NoError(t, err)
	features, err := fs.Glob(webAssets, "webassets/features/*.js")
	require.NoError(t, err)
	var page strings.Builder
	for _, name := range append(append([]string{"webassets/app.js"}, modules...), features...) {
		raw, err := webAssets.ReadFile(name)
		require.NoError(t, err)
		page.Write(raw)
		page.WriteString("\n")
	}
	return page.String()
}

// TestEveryImportedModuleExists pins the graph the browser walks. A moved or
// renamed module is a 404 at load time, and the page comes up blank without
// anything in the session log to explain why.
func TestEveryImportedModuleExists(t *testing.T) {
	core, err := fs.Glob(webAssets, "webassets/core/*.js")
	require.NoError(t, err)
	features, err := fs.Glob(webAssets, "webassets/features/*.js")
	require.NoError(t, err)
	imports := 0
	for _, name := range append(append([]string{"webassets/app.js"}, core...), features...) {
		raw, err := webAssets.ReadFile(name)
		require.NoError(t, err)
		rest := string(raw)
		for {
			index := strings.Index(rest, `from "./`)
			if index < 0 {
				break
			}
			rest = rest[index+len(`from "./`):]
			end := strings.Index(rest, `"`)
			require.Greater(t, end, 0, "%s has an import path that is never closed", name)
			spec := rest[:end]
			_, err := webAssets.ReadFile(path.Join(path.Dir(name), spec))
			require.NoError(t, err, "%s imports %q with no file behind it", name, spec)
			imports++
		}
	}
	require.Greater(t, imports, 0, "the page loads its modules through import")
}

// TestModuleIsServedFromTheEmbed pins the other half of the module split: the
// path an import resolves to has to be a route the server answers with a
// JavaScript content type, or the page dies before its first line runs.
func TestModuleIsServedFromTheEmbed(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&Handler{}).HandleWebStatic(recorder,
		httptest.NewRequest(http.MethodGet, "/static/core/markdown.js", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Header().Get("Content-Type"), "text/javascript")
	require.Contains(t, recorder.Body.String(), "export function createMarkdown")
}

// TestStopButtonIsWired pins the one property a reader cannot see from the
// rendered page: a button that exists and is styled is not a button that works.
// The stop control was created, hidden and shown by CSS for weeks while nothing
// listened to its clicks, so every click was silent — no request, no error, and
// nothing in the session log to explain it.
func TestStopButtonIsWired(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, `stopButton.addEventListener("click", stop)`,
		"the stop control must have a click handler; without one it is a decoration")
}

// TestStopCallsCancelEndpoint pins the other half: the handler has to reach the
// API that actually stops the turn, not just repaint the page.
func TestStopCallsCancelEndpoint(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, `"/cancel"`,
		"stopping has to ask the runtime to cancel, not only drop the client stream")
	require.Contains(t, script, `method: "POST"`,
		"the cancel route only accepts POST")
}

// TestStopDoesNotDependOnTurnClass keeps the handler off the styling hook. The
// button's visibility is driven by body.turn-active, so reading that class inside
// the handler makes the click depend on a CSS rule: any repaint that clears the
// class silently disables stopping while the turn keeps running.
func TestStopDoesNotDependOnTurnClass(t *testing.T) {
	script := pageScript(t)
	start := strings.Index(script, "function stop() {")
	require.GreaterOrEqual(t, start, 0, "stop() must exist")
	end := strings.Index(script[start:], "\n    }")
	require.Greater(t, end, 0)
	body := script[start : start+end]
	require.NotContains(t, body, "turn-active",
		"stop() must not gate on the class that only decides whether the button is painted")
}

// TestSubmitReportsWhereTheMessageWent pins the feedback the composer owes after a
// send. A message that leaves the box with no visible outcome is indistinguishable
// from one that was dropped, which is what made a steered turn look broken: the
// server had taken the text and the page said nothing.
func TestSubmitReportsWhereTheMessageWent(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, "accepted.steered",
		"the composer has to read steered, or a message handed to the running turn looks ignored")
	require.Contains(t, script, "accepted.queued",
		"and it has to say when the message is waiting for the next turn instead")
}

// TestInjectedInputIsVisibleInTheTranscript: the correction is part of the turn's
// story. Rendering only the answer makes the turn look like it changed direction on
// its own. There is one renderer for the transcript now, so one place draws it.
func TestInjectedInputIsVisibleInTheTranscript(t *testing.T) {
	script := pageScript(t)
	require.Equal(t, 1, strings.Count(script, `"session.user_input.injected"`),
		"the transcript renderer must show the injected message")
	require.Contains(t, script, "injectedInputsOf",
		"the call-stream block must collect the injected input of its turn")
	require.Contains(t, script, "cs-interject",
		"the injected message is drawn inside the block that absorbed it")
}

// TestModeSwitcherCarriesOnlyTabs pins that the view switcher is just the tabs.
// A description line beside the controls shares the row with the buttons and
// repeats what the labels already say, so it belongs neither in the markup nor
// in the stylesheet.
func TestModeSwitcherCarriesOnlyTabs(t *testing.T) {
	script := pageScript(t)
	require.NotContains(t, script, "mode-hint", "the tab group must not render a description line")

	style, err := webAssets.ReadFile("webassets/app.css")
	require.NoError(t, err)
	require.NotContains(t, string(style), ".modes .hint",
		"no style may be left behind for the removed line")
}

// TestFirstPaintPlaceholderIsCentered pins the one line index.html ships inside
// #app before any module has run. #app is a column flexbox with no centring of
// its own, so that line sat in the top-left corner and read as a stray label
// instead of "the page is coming". The rule is scoped to :only-child because
// every loaded page starts with a header: the placeholder is the only state
// where the loading line is the pane's sole child.
func TestFirstPaintPlaceholderIsCentered(t *testing.T) {
	page, err := webAssets.ReadFile("webassets/index.html")
	require.NoError(t, err)
	require.Contains(t, string(page), `<main id="app" class="app"><p class="muted">`,
		"the placeholder is the muted line #app carries before the script runs")

	style, err := webAssets.ReadFile("webassets/app.css")
	require.NoError(t, err)
	rule := strings.Index(string(style), ".app > .muted:only-child {")
	require.GreaterOrEqual(t, rule, 0,
		"the first-paint placeholder needs a centring rule of its own")
	body := string(style)[rule:]
	require.Contains(t, body[:strings.Index(body, "}")], "margin: auto",
		"auto margins are what centre the line in the column flexbox top to bottom")
	require.Contains(t, body[:strings.Index(body, "}")], "text-align: center",
		"and the line is centred across the pane, not just pushed down")
}

// TestMessageLinksAreClickable pins what the reply renderer owes a reader: a URL
// the model wrote has to be clickable. Models paste links bare and wrap them in
// bold, and both used to reach the page as plain text, so a PR link had to be
// selected and copied by hand.
func TestMessageLinksAreClickable(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, "function anchor(href, label)",
		"an outbound link needs one builder, or target/rel drift apart")
	require.Contains(t, script, "splitUrlTail(",
		"a bare URL has to shed the sentence's punctuation before it becomes an href")
	require.Contains(t, script, "target: \"_blank\"",
		"a link out of the viewer opens away from it")
}

// TestMermaidFenceRendersAsDiagram pins that a fence tagged mermaid goes
// through the diagram module instead of the plain code block. The detailed
// geometry lives in web-e2e/; this is the wiring check CI can run.
func TestMermaidFenceRendersAsDiagram(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, "from \"./mermaid.js\"",
		"the markdown renderer has to import the diagram module")
	require.Contains(t, script, "renderMermaid(",
		"a mermaid fence is drawn, not shown as source")
	require.Contains(t, script, "md-mermaid",
		"a recognised diagram needs its container so the stylesheet can size it")
}

// TestMermaidModuleIsServed pins the route the browser imports the module
// from; a missing file is a blank page with nothing in the log.
func TestMermaidModuleIsServed(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&Handler{}).HandleWebStatic(recorder,
		httptest.NewRequest(http.MethodGet, "/static/core/mermaid.js", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Header().Get("Content-Type"), "text/javascript")
	require.Contains(t, recorder.Body.String(), "export function renderMermaid")
}

// TestApprovalRequestDoesNotResendSessionID pins the approval body to the fields
// the server reads. The session comes from the path; a session_id in the body is
// dropped by the decoder, so carrying it makes the two ends read as agreeing on a
// value that only one of them uses.
func TestApprovalRequestDoesNotResendSessionID(t *testing.T) {
	script := pageScript(t)
	require.NotContains(t, script, "session_id: sessionID",
		"the approval body must not carry a session_id the server ignores")
	require.Contains(t, script, `"/approvals"`,
		"the decision still goes to the session's approvals route")
	require.Contains(t, script, `channel: "web"`,
		"the channel lets the server acknowledge the decision without waiting on the runtime")
}

// TestStreamWatchdogIsWired pins the reconnect path for a half-open stream. A
// followed stream sends only a comment heartbeat when idle, so a connection
// that dies without an error leaves the page silent for ever: the watchdog has
// to compare timestamps (a hidden tab throttles timers), stop when closed, and
// report the timeout to onError rather than swallowing it as AbortError.
func TestStreamWatchdogIsWired(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, "STREAM_STALE_MS", "the watchdog threshold must be named and exported")
	require.Contains(t, script, "Date.now() - lastFrameAt <= STREAM_STALE_MS", "silence is measured on the clock, not in ticks")
	require.Contains(t, script, `onError(new Error("stream timeout"))`, "a timeout has to reach onError, or no reconnect is scheduled")
	require.Contains(t, script, "clearInterval(watchdog)", "stop() must release the watchdog timer")
}

// TestReplayedEventIsNotAppliedTwice: a reconnect replays from the cursor, so
// an event at or below lastSeq is already folded. Pushing it again doubled the
// turn on screen.
func TestReplayedEventIsNotAppliedTwice(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, `typeof event.seq === "number" && event.seq <= lastSeq`, "events at or below the cursor must be skipped")
}

// TestStaleRecordCacheIsReadAgain pins the cache TTL and the cursor it takes
// with it: a cached history window left behind says there is nothing older to
// load, so the reader can no longer walk back.
func TestStaleRecordCacheIsReadAgain(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, "RECORD_CACHE_TTL_MS", "the cache must expire")
	require.Contains(t, script, "function dropHistoryWindows(sessionID)", "one helper drops a session cursor in every task scope")
	require.Contains(t, script, "key.indexOf(sessionID + \"|\") === 0", "task-scoped cursors go with the bare key")
	require.Contains(t, script, "RECORD_CACHE_TTL_MS) {\n    delete recordCache[sessionID];\n    dropHistoryWindows(sessionID);", "the TTL branch drops the cursor it invalidates")
	require.Contains(t, script, "RECORD_DELTA_MAX_PAGES", "the delta catch-up must be bounded by pages")
}

// TestRunViewRefreshesOnTerminalTurn: the terminal turn event changes the
// session runtime the run toolbar reads. Skipping the repaint there left the
// run view showing the old running state until the next event or a tab switch.
func TestRunViewRefreshesOnTerminalTurn(t *testing.T) {
	script := pageScript(t)
	require.Contains(t, script, "var runChanged = applyRunEvent(event)",
		"run state must be folded before the flow-turn-id gate")
	repo := strings.Index(script, "syncRecallable(sessionID, lastSeq);")
	require.GreaterOrEqual(t, repo, 0)
	require.Contains(t, script[repo:repo+420], "refreshRunView()",
		"the terminal turn branch must repaint the run view")
}
