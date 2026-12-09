// Package decision calls a decision model: one state, a few typed questions, one
// round trip, structured answers instead of prose.
//
// It is deliberately not a chat provider. A decision model returns probabilities
// and labels the caller's code can branch on, and the surfaces differ enough that
// wrapping one as a chat completion would mean throwing the structure away.
package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Question kinds. They decide how an answer is read back.
const (
	// KindNoul is a yes/no question. The answer is P(yes); a verdict needs a
	// threshold, which is why the caller supplies one.
	KindNoul = "noul"
	// KindChoice is a labelled choice. The answer is one of the labels.
	KindChoice = "choice"
	// KindScore is a rubric score. The answer is a weighted number.
	KindScore = "score"
)

// Question is one item to decide.
type Question struct {
	// ID comes back as the key of the answer. Letters, digits, _ and -, and it
	// is what VerdictFrom names.
	ID           string
	Kind         string
	Instructions string
	// Options applies to KindChoice: the labels the model picks from.
	Options []string
	// Levels applies to KindScore: the rubric, lowest first.
	Levels []string
}

// Answer is one decision's result, in the shape the provider returned plus the
// single value a router can match on.
type Answer struct {
	ID    string
	Kind  string
	Value string
	// Confidence is the model's own 0..1 confidence, when it reports one.
	Confidence float64
	// Probabilities holds every option's probability for choice answers.
	Probabilities map[string]float64
}

// Result is one round trip.
type Result struct {
	// Verdict is the single value a Route matches against.
	Verdict string
	Answers []Answer
	// InputTokens is the billed quantity: decision models bill what they read.
	InputTokens int
	Model       string
	LatencyMS   int
}

// Client calls one decision model.
type Client struct {
	model   string
	baseURL string
	apiKey  string
	client  *http.Client
	// NoulThreshold turns P(yes) into yes/no. A router needs one of two strings.
	NoulThreshold float64
	// Timeout bounds one call; decision models are fast but a hung request must
	// fail the call rather than the turn.
	Timeout time.Duration
}

// NewClient builds a client for one capability model.
//
// It returns false when the model cannot serve decisions: a decision model is
// addressed by type, not by name, so a chat model passed here would be sent a
// request it does not understand.
func NewClient(capability types.CapabilityModel, threshold float64, timeout time.Duration) (*Client, bool) {
	if capability.Type != "decision" || strings.TrimSpace(capability.BaseURL) == "" {
		return nil, false
	}
	if threshold <= 0 || threshold >= 1 {
		threshold = 0.5
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{
		model:         capability.Name,
		baseURL:       strings.TrimRight(capability.BaseURL, "/"),
		apiKey:        capability.APIKey,
		client:        &http.Client{Timeout: timeout},
		NoulThreshold: threshold,
		Timeout:       timeout,
	}, true
}

// ModelName reports which model answers, for logs and tool metadata.
func (c *Client) ModelName() string { return c.model }

type wireQuestion struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
}

type wireAnswer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul"`
	Choice        string             `json:"choice"`
	Score         *float64           `json:"score"`
	Probabilities map[string]float64 `json:"probabilities"`
	Confidence    float64            `json:"confidence"`
}

type wireResponse struct {
	Model   string                `json:"model"`
	Answers map[string]wireAnswer `json:"answers"`
	Usage   struct {
		InputTokens int `json:"input_tokens"`
	} `json:"usage"`
	LatencyMS int `json:"latency_ms"`
	Error     *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// Judge asks every question about one state.
//
// verdictFrom names the question whose answer becomes the verdict. Empty means
// "the only question": a Flow routes on one value, and guessing which of several
// answers was meant would hide a configuration mistake.
func (c *Client) Judge(ctx context.Context, state string, questions []Question, verdictFrom string) (*Result, error) {
	if strings.TrimSpace(state) == "" {
		return nil, fmt.Errorf("state is required")
	}
	if len(questions) == 0 {
		return nil, fmt.Errorf("at least one question is required")
	}

	wire := make(map[string]wireQuestion, len(questions))
	for _, question := range questions {
		if strings.TrimSpace(question.ID) == "" {
			return nil, fmt.Errorf("every question needs an id")
		}
		kind := strings.ToLower(strings.TrimSpace(question.Kind))
		if kind == "" {
			kind = KindNoul
		}
		spec := wireQuestion{Type: kind, Instructions: question.Instructions}
		switch kind {
		case KindNoul:
			// criteria is path-specific: noul answers yes/no with no labels.
		case KindChoice:
			if len(question.Options) < 2 {
				return nil, fmt.Errorf("question %q: choice needs at least two options", question.ID)
			}
			criteria := make(map[string]string, len(question.Options))
			for _, option := range question.Options {
				criteria[option] = option
			}
			spec.Criteria = criteria
		case KindScore:
			if len(question.Levels) < 2 {
				return nil, fmt.Errorf("question %q: score needs at least two levels", question.ID)
			}
			for index, level := range question.Levels {
				spec.Criteria = setCriteria(spec.Criteria, fmt.Sprintf("%d", index), level)
			}
		default:
			return nil, fmt.Errorf("question %q: unknown type %q (noul, choice, score)", question.ID, kind)
		}
		wire[question.ID] = spec
	}

	if verdictFrom != "" {
		if _, ok := wire[verdictFrom]; !ok {
			return nil, fmt.Errorf("verdict_from %q is not one of the questions", verdictFrom)
		}
	}

	body, err := json.Marshal(map[string]any{
		"model":     c.model,
		"state":     state,
		"questions": wire,
	})
	if err != nil {
		return nil, err
	}

	response, err := c.post(ctx, body)
	if err != nil {
		return nil, err
	}
	if response.Error != nil && response.Error.Message != "" {
		return nil, fmt.Errorf("decision model: %s", response.Error.Message)
	}
	if len(response.Answers) == 0 {
		return nil, fmt.Errorf("decision model returned no answers")
	}

	result := &Result{
		Model:       response.Model,
		InputTokens: response.Usage.InputTokens,
		LatencyMS:   response.LatencyMS,
	}
	// Deterministic order: a caller printing answers should not get a different
	// order per run because Go maps are unordered.
	ids := make([]string, 0, len(response.Answers))
	for id := range response.Answers {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		raw := response.Answers[id]
		answer := Answer{
			ID:            id,
			Kind:          raw.Type,
			Confidence:    raw.Confidence,
			Probabilities: raw.Probabilities,
		}
		switch strings.ToLower(raw.Type) {
		case KindNoul:
			if raw.Noul == nil {
				return nil, fmt.Errorf("answer %q: noul type without a value", id)
			}
			if *raw.Noul >= c.NoulThreshold {
				answer.Value = "yes"
			} else {
				answer.Value = "no"
			}
			answer.Confidence = *raw.Noul
		case KindChoice:
			answer.Value = raw.Choice
		case KindScore:
			if raw.Score == nil {
				return nil, fmt.Errorf("answer %q: score type without a value", id)
			}
			answer.Value = formatScore(*raw.Score)
		default:
			// An unknown answer type is still a value the caller may want; keep
			// the raw label rather than failing a call that already succeeded.
			answer.Value = raw.Choice
		}
		result.Answers = append(result.Answers, answer)
		if id == verdictFrom || (verdictFrom == "" && len(questions) == 1 && id == questions[0].ID) {
			result.Verdict = answer.Value
		}
	}

	if result.Verdict == "" && len(result.Answers) == 1 {
		result.Verdict = result.Answers[0].Value
	}
	return result, nil
}

func setCriteria(existing map[string]string, key, value string) map[string]string {
	if existing == nil {
		existing = map[string]string{}
	}
	existing[key] = value
	return existing
}

func formatScore(value float64) string {
	if value == float64(int64(value)) {
		return fmt.Sprintf("%d", int64(value))
	}
	return fmt.Sprintf("%.2f", value)
}

func (c *Client) post(ctx context.Context, body []byte) (*wireResponse, error) {
	// The catalog reports the family endpoint; the decision surface lives one
	// path below it.
	url := c.baseURL + "/systemone"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	response, err := c.client.Do(request)
	if err != nil {
		// The client carries its own timeout and the caller supplies a context;
		// either can fire, and both mean "no answer came back", not "the network
		// broke". Reporting the transport message instead would make a slow
		// provider look like a misconfiguration.
		if ctx.Err() == context.DeadlineExceeded || isTimeoutError(err) {
			return nil, fmt.Errorf("决策模型在 %s 内没有返回", c.Timeout)
		}
		return nil, fmt.Errorf("决策模型请求失败：%w", err)
	}
	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("读取决策响应失败：%w", err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("决策模型返回 HTTP %d：%s", response.StatusCode, truncate(string(raw)))
	}

	decoded := &wireResponse{}
	if err := json.Unmarshal(raw, decoded); err != nil {
		return nil, fmt.Errorf("决策响应无法解析：%w", err)
	}
	return decoded, nil
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func truncate(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > 300 {
		return text[:300] + "…"
	}
	return text
}
