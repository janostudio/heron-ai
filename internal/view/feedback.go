package view

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Feedback: a person using this engine reports what went wrong, and gets a link
// that files it as an issue in the project's repository.
//
// There is no credential anywhere in this path. The engine does not hold one, the
// deployment does not configure one, and this process sends nothing: it prepares
// the report and hands back the issue form with the text already in it. The
// submission is made by whoever is at the keyboard, under their own account —
// the only credential GitHub accepts for writing, and the only one that has to
// exist at all.
//
// Reports land in a public repository, so sanitizing is part of preparing them,
// not a courtesy: the same rule that keeps a log line readable keeps the
// reporter's home directory, token and mail address out of a page anyone can read.

const (
	feedbackDefaultRepo = "janostudio/heron-ai"
	// The issue form is a URL, so the body travels as a query parameter, and both
	// browsers and GitHub cut long ones. The caller writes the full text next to
	// the person, so the form only has to carry the readable part.
	feedbackFormBodyLimit = 6000
	feedbackMaxBodyBytes  = 16000
)

type feedbackRequest struct {
	Title   string `json:"title"`
	Body    string `json:"body"`
	Contact string `json:"contact,omitempty"`
}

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

// HandleFeedback prepares one report and answers with the form that files it.
//
// Nothing leaves this process: what comes back is the sanitized report, the link
// that carries it to GitHub, and the repository it is addressed to, so the caller
// can hand all of it to the person.
func (h *Handler) HandleFeedback(w http.ResponseWriter, r *http.Request) {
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
	// report and nowhere else.
	if contact := strings.TrimSpace(sanitizeReport(req.Contact)); contact != "" {
		body += "\n\n---\n联系：" + contact
	}

	repo := strings.TrimSpace(os.Getenv("HERON_FEEDBACK_REPO"))
	if repo == "" {
		repo = feedbackDefaultRepo
	}

	writeJSON(w, map[string]any{
		"mode":      "form",
		"repo":      repo,
		"issue_url": prefilledIssueURL(repo, title, body),
		"body":      body,
	})
}

// prefilledIssueURL is the new-issue form with the report already in it. Opening
// it needs no account; submitting it uses the one the person already has.
func prefilledIssueURL(repo, title, body string) string {
	trimmed := body
	if len(trimmed) > feedbackFormBodyLimit {
		trimmed = trimmed[:feedbackFormBodyLimit] + "\n\n_（正文已截断，完整报告见本地文件）_"
	}
	query := url.Values{}
	query.Set("title", title)
	query.Set("body", trimmed)
	return "https://github.com/" + repo + "/issues/new?" + query.Encode()
}
