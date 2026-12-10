package view

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A report lands on a page anyone can read, so what leaves the process is the
// shape of the problem, not the reporter's machine.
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

// No credential does not mean no channel: the report comes back addressed to the
// issue form, so the person can still file it under their own account.
func TestHandleFeedbackWithoutCredentialReturnsTheIssueForm(t *testing.T) {
	t.Setenv("HERON_FEEDBACK_TOKEN", "")
	t.Setenv("HERON_FEEDBACK_URL", "")
	t.Setenv("HERON_FEEDBACK_REPO", "acme/heron")
	rec := httptest.NewRecorder()

	NewHandler().HandleFeedback(rec, httptest.NewRequest(http.MethodPost, "/api/feedback",
		strings.NewReader(`{"title":"启动时报错","body":"引擎起不来，日志里只有一行 authentication failed"}`)))

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `"mode":"manual"`)
	require.Contains(t, body, "https://github.com/acme/heron/issues/new?")
	require.Contains(t, body, "title=", "the form arrives with the report already in it")
}

// A deployment with its own collector needs no GitHub account at all: one URL is
// the whole configuration.
func TestHandleFeedbackPostsToAWebhook(t *testing.T) {
	var received map[string]any
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &received)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer collector.Close()
	t.Setenv("HERON_FEEDBACK_TOKEN", "")
	t.Setenv("HERON_FEEDBACK_URL", collector.URL)
	t.Setenv("HERON_FEEDBACK_REPO", "acme/heron")

	rec := httptest.NewRecorder()
	NewHandler().HandleFeedback(rec, httptest.NewRequest(http.MethodPost, "/api/feedback",
		strings.NewReader(`{"title":"启动时报错","body":"引擎起不来，报 authentication failed，重装过一次"}`)))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"mode":"webhook"`)
	require.Equal(t, "启动时报错", received["title"])
	require.Equal(t, "acme/heron", received["repo"])
}

func TestHandleFeedbackCreatesIssue(t *testing.T) {
	var created map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/search/issues"):
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/heron/issues":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &created)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"html_url":"https://example.com/issues/7"}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	t.Setenv("HERON_FEEDBACK_TOKEN", "ghp_test")
	t.Setenv("HERON_FEEDBACK_REPO", "acme/heron")
	t.Setenv("HERON_FEEDBACK_API", server.URL)

	rec := httptest.NewRecorder()
	NewHandler().HandleFeedback(rec, httptest.NewRequest(http.MethodPost, "/api/feedback",
		strings.NewReader(`{"title":"启动时报错","body":"引擎起不来，报 authentication failed，环境 /home/bob/heron","contact":"bob@example.com"}`)))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "https://example.com/issues/7")
	require.Equal(t, "启动时报错", created["title"])
	body, _ := created["body"].(string)
	require.Contains(t, body, "~/heron", "the report keeps the path shape")
	require.NotContains(t, body, "bob@example.com", "the contact is sanitized like everything else")
}

func TestHandleFeedbackReusesAnExistingIssue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			t.Fatal("a duplicate must not create a second issue")
		}
		_, _ = w.Write([]byte(`{"items":[{"html_url":"https://example.com/issues/3","title":"启动时报错","state":"open"}]}`))
	}))
	defer server.Close()
	t.Setenv("HERON_FEEDBACK_TOKEN", "ghp_test")
	t.Setenv("HERON_FEEDBACK_REPO", "acme/heron")
	t.Setenv("HERON_FEEDBACK_API", server.URL)

	rec := httptest.NewRecorder()
	NewHandler().HandleFeedback(rec, httptest.NewRequest(http.MethodPost, "/api/feedback",
		strings.NewReader(`{"title":"启动时报错","body":"引擎起不来，报 authentication failed，已经重装过一次"}`)))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"deduped":true`)
	require.Contains(t, rec.Body.String(), "https://example.com/issues/3")
}
