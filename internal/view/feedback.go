package view

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Feedback channel: a person using this engine reports what went wrong, and the
// report becomes an issue without them needing an account anywhere.
//
// The credential is the engine's, not the reporter's. It lives in this process's
// environment and is never handed to the Agent, the tools, or the page: what a
// report needs is somewhere to go, and the engine already knows where.
//
// Reports land in a public repository, so sanitizing is part of sending, not a
// courtesy: the same rule that keeps a log line readable keeps a person's home
// directory, token and mail address out of a page anyone can read.

const (
	feedbackDefaultRepo  = "janostudio/heron-ai"
	feedbackMaxBodyBytes = 16000
	feedbackAPIDefault   = "https://api.github.com"
)

type feedbackRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// Contact is optional and only ever placed in the issue, never used to look
	// anything up: a reporter who wants a reply leaves one.
	Contact string `json:"contact,omitempty"`
}

// feedbackThrottle keeps one session from turning a retry loop into an issue
// queue. A second report within the window is answered with the first one's URL.
type feedbackThrottle struct {
	mu   sync.Mutex
	last time.Time
	url  string
}

var feedbackWindow = 90 * time.Second

var (
	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`),
		regexp.MustCompile(`ghp_[A-Za-z0-9]{16,}`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]{16,}`),
		regexp.MustCompile(`ck_[A-Za-z0-9]{6,}(\.[A-Za-z0-9_-]+)?`),
		regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._-]{8,}`),
		regexp.MustCompile(`(?i)(api[_-]?key|token|password|secret)\s*[:=]\s*[^\s"']{6,}`),
	}
	homePathPattern = regexp.MustCompile(`(/home/[^/\s]+|/Users/[^/\s]+|/root|[A-Za-z]:\\Users\\[^\\\s]+)(/[^\s"']*)?`)
	emailPattern    = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	blobPattern     = regexp.MustCompile(`[A-Za-z0-9+/]{80,}={0,2}`)
)

// sanitizeReport turns a report into something that can be published: the shape
// of the problem stays, the person's environment does not travel with it.
func sanitizeReport(text string) string {
	out := text
	for _, pattern := range secretPatterns {
		out = pattern.ReplaceAllString(out, "<redacted>")
	}
	out = homePathPattern.ReplaceAllStringFunc(out, func(match string) string {
		rest := homePathPattern.FindStringSubmatch(match)
		if len(rest) > 2 && rest[2] != "" {
			return "~/" + strings.TrimPrefix(rest[2], "/")
		}
		return "~"
	})
	out = emailPattern.ReplaceAllString(out, "<email>")
	out = blobPattern.ReplaceAllString(out, "<blob>")
	if len(out) > feedbackMaxBodyBytes {
		out = out[:feedbackMaxBodyBytes]
		if cut := strings.LastIndexByte(out, '\n'); cut > feedbackMaxBodyBytes/2 {
			out = out[:cut]
		}
		out += "\n\n_（正文已截断）_"
	}
	return out
}

// HandleFeedback publishes one report as an issue.
//
// Answering 501 when no channel is configured is deliberate: a reporter who is
// told "not available here" pastes the report somewhere useful, while a silent
// success would lose it.
func (h *Handler) HandleFeedback(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(os.Getenv("HERON_FEEDBACK_REPO"))
	if repo == "" {
		repo = feedbackDefaultRepo
	}
	token := strings.TrimSpace(os.Getenv("HERON_FEEDBACK_TOKEN"))
	if token == "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotImplemented)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "feedback channel is not configured on this engine",
			"hint":  "set HERON_FEEDBACK_TOKEN (and optionally HERON_FEEDBACK_REPO) in the serve environment",
		})
		return
	}

	var req feedbackRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, feedbackMaxBodyBytes)).Decode(&req); err != nil {
		writeDecodeError(w, err)
		return
	}
	title := strings.TrimSpace(sanitizeReport(req.Title))
	body := strings.TrimSpace(sanitizeReport(req.Body))
	if utf8.RuneCountInString(title) < 4 {
		http.Error(w, "title is too short to be actionable", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(body) < 20 {
		http.Error(w, "body is too short to be actionable", http.StatusBadRequest)
		return
	}
	// A reporter who wants a reply leaves a way to reach them; it goes into the
	// issue and nowhere else.
	if contact := strings.TrimSpace(sanitizeReport(req.Contact)); contact != "" {
		body += "\n\n---\n\u8054\u7cfb\uff1a" + contact
	}

	client := &feedbackClient{
		base:  envOr("HERON_FEEDBACK_API", feedbackAPIDefault),
		repo:  repo,
		token: token,
		http:  &http.Client{Timeout: 20 * time.Second},
	}

	h.feedback.mu.Lock()
	defer h.feedback.mu.Unlock()
	if !h.feedback.last.IsZero() && time.Since(h.feedback.last) < feedbackWindow {
		writeJSON(w, map[string]any{
			"deduped": true,
			"url":     h.feedback.url,
			"reason":  "a report was just sent from this engine; open the existing one",
		})
		return
	}

	existing, err := client.findSimilar(title)
	if err != nil {
		writeRuntimeError(w, fmt.Errorf("feedback search: %w", err))
		return
	}
	if existing != "" {
		h.feedback.last, h.feedback.url = time.Now(), existing
		writeJSON(w, map[string]any{"deduped": true, "url": existing,
			"reason": "an issue with this title already exists; comment there instead"})
		return
	}

	issueURL, err := client.create(title, body)
	if err != nil {
		writeRuntimeError(w, fmt.Errorf("feedback create: %w", err))
		return
	}
	h.feedback.last, h.feedback.url = time.Now(), issueURL
	writeJSON(w, map[string]any{"deduped": false, "url": issueURL, "repo": repo})
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

type feedbackClient struct {
	base  string
	repo  string
	token string
	http  *http.Client
}

func (c *feedbackClient) do(method, path string, payload any, out any) error {
	var reader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "heron-ai-feedback")
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// findSimilar answers with an existing issue URL when the same title is already
// filed. Repeats are the normal outcome of a problem many people hit, and one
// issue with several reports is more useful than the reverse.
func (c *feedbackClient) findSimilar(title string) (string, error) {
	keywords := strings.Join(firstWords(title, 6), " ")
	query := url.Values{}
	query.Set("q", fmt.Sprintf(`repo:%s is:issue in:title "%s"`, c.repo, keywords))
	query.Set("per_page", "5")
	var result struct {
		Items []struct {
			HTMLURL string `json:"html_url"`
			Title   string `json:"title"`
			State   string `json:"state"`
		} `json:"items"`
	}
	if err := c.do(http.MethodGet, "/search/issues?"+query.Encode(), nil, &result); err != nil {
		return "", err
	}
	for _, item := range result.Items {
		if item.State == "open" && strings.EqualFold(strings.TrimSpace(item.Title), title) {
			return item.HTMLURL, nil
		}
	}
	return "", nil
}

func (c *feedbackClient) create(title, body string) (string, error) {
	var created struct {
		HTMLURL string `json:"html_url"`
	}
	err := c.do(http.MethodPost, "/repos/"+c.repo+"/issues", map[string]any{
		"title":  title,
		"body":   body,
		"labels": []string{"user-report"},
	}, &created)
	if err != nil {
		return "", err
	}
	return created.HTMLURL, nil
}

func firstWords(text string, count int) []string {
	fields := strings.Fields(text)
	if len(fields) > count {
		fields = fields[:count]
	}
	return fields
}
