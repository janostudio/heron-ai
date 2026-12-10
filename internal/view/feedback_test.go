package view

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A report lands on a page anyone can read, so what the form carries is the shape
// of the problem, not the reporter's machine.
func TestSanitizeReportRemovesEnvironment(t *testing.T) {
	input := "启动失败 at /home/alice/work/heron/.agents/models.json\n" +
		"token: ghp_abcdefghijklmnopqrstuvwxyz0123\n" +
		"Authorization: Bearer abcdef0123456789\n" +
		"写到 alice@example.com 的邮箱\n" +
		"blob " + strings.Repeat("QUJD", 40)

	out := sanitizeReport(input)

	require.NotContains(t, out, "alice", "a user name must not travel")
	require.NotContains(t, out, "ghp_")
	require.NotContains(t, out, "abcdef0123456789")
	require.NotContains(t, out, strings.Repeat("QUJD", 40))
	require.Contains(t, out, "~/work/heron/.agents/models.json", "the path shape stays, the home does not")
	require.Contains(t, out, "<redacted>")
	require.Contains(t, out, "<email>")
	require.Contains(t, out, "<blob>")
}

func TestSanitizeReportTruncatesLongBodies(t *testing.T) {
	out := sanitizeReport(strings.Repeat("行内容\n", 6000))
	require.LessOrEqual(t, len(out), feedbackMaxBodyBytes+32)
	require.Contains(t, out, "截断")
}

// The engine sends nothing and holds nothing: it answers with the form that files
// the report under whoever submits it.
func TestHandleFeedbackAnswersWithTheIssueForm(t *testing.T) {
	t.Setenv("HERON_FEEDBACK_REPO", "")
	rec := httptest.NewRecorder()

	NewHandler().HandleFeedback(rec, httptest.NewRequest(http.MethodPost, "/api/feedback",
		strings.NewReader(`{"title":"启动时报错","body":"引擎起不来，日志里只有一行 authentication failed"}`)))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body := rec.Body.String()
	require.Contains(t, body, `"mode":"form"`)
	require.Contains(t, body, "https://github.com/janostudio/heron-ai/issues/new?")
	require.Contains(t, body, "title=", "the form arrives with the report already in it")
	require.Contains(t, body, `"body":"引擎起不来`, "the full text comes back too, for the local copy")
}

func TestHandleFeedbackRejectsEmptyReports(t *testing.T) {
	handler := NewHandler()
	short := httptest.NewRecorder()
	handler.HandleFeedback(short, httptest.NewRequest(http.MethodPost, "/api/feedback",
		strings.NewReader(`{"title":"错","body":"挂了"}`)))
	require.Equal(t, http.StatusBadRequest, short.Code)

	empty := httptest.NewRecorder()
	handler.HandleFeedback(empty, httptest.NewRequest(http.MethodPost, "/api/feedback",
		strings.NewReader(`{"title":"启动时报错"}`)))
	require.Equal(t, http.StatusBadRequest, empty.Code)
}

// The form is a URL: a report long enough to exceed it still yields a usable
// link, with the truncation said out loud instead of silently.
func TestPrefilledIssueURLTruncatesInsteadOfBreaking(t *testing.T) {
	link := prefilledIssueURL("acme/heron", "启动时报错", strings.Repeat("行内容\n", 3000))
	require.Contains(t, link, "https://github.com/acme/heron/issues/new?")
	require.Contains(t, link, "%E6%88%AA%E6%96%AD", "the note about truncation survives encoding")
	require.Less(t, len(link), 20000)
}
