package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
)

// KnowledgeSchemaVersion is written to every entry this package distills.
const KnowledgeSchemaVersion = "v1"

// KnowledgeKinds are the entry kinds the summarizer may emit and the loader
// accepts.
var KnowledgeKinds = []string{"fact", "rule", "preference", "procedure", "decision", "lesson"}

// KnowledgeConfidences are the confidence levels an entry may carry.
var KnowledgeConfidences = []string{"high", "medium", "low"}

// ValidKnowledgeKind reports whether kind is one of KnowledgeKinds.
func ValidKnowledgeKind(kind string) bool {
	for _, candidate := range KnowledgeKinds {
		if candidate == kind {
			return true
		}
	}
	return false
}

// ValidKnowledgeConfidence reports whether confidence is one of KnowledgeConfidences.
func ValidKnowledgeConfidence(confidence string) bool {
	for _, candidate := range KnowledgeConfidences {
		if candidate == confidence {
			return true
		}
	}
	return false
}

// scopeValue is the decoded form of a generated entry's scope field. The
// frontmatter library uses yaml.v2, which does not accept a scalar where a
// struct is expected, so the scope is decoded from interface{} and both the
// object form (`scope: {type: flow}`) and the scalar form (`scope: flow`) are
// accepted.
type scopeValue struct {
	Type   string
	Teams  []string
	Agents []string
}

func parseScopeValue(raw interface{}) scopeValue {
	switch typed := raw.(type) {
	case string:
		return scopeValue{Type: strings.TrimSpace(typed)}
	case map[interface{}]interface{}:
		out := scopeValue{}
		if value, ok := typed["type"]; ok {
			out.Type, _ = value.(string)
		}
		out.Teams = stringSlice(typed["teams"])
		out.Agents = stringSlice(typed["agents"])
		out.Type = strings.TrimSpace(out.Type)
		return out
	case map[string]interface{}:
		out := scopeValue{}
		if value, ok := typed["type"]; ok {
			out.Type, _ = value.(string)
		}
		out.Teams = stringSlice(typed["teams"])
		out.Agents = stringSlice(typed["agents"])
		out.Type = strings.TrimSpace(out.Type)
		return out
	default:
		return scopeValue{}
	}
}

func stringSlice(raw interface{}) []string {
	switch typed := raw.(type) {
	case []interface{}:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if value, ok := item.(string); ok {
				out = append(out, strings.TrimSpace(value))
			}
		}
		return out
	case []string:
		return typed
	default:
		return nil
	}
}

// canonicalEntryID derives a stable entry id from kind and title. The model no
// longer picks an id: the same kind and title always map to the same file name,
// so re-learning a topic updates the existing entry instead of creating a new
// one. A short hash of the normalized title keeps distinct titles that truncate
// to the same slug apart.
func canonicalEntryID(kind, title string) string {
	trimmed := strings.TrimSpace(title)
	lower := strings.ToLower(trimmed)
	var b strings.Builder
	lastDash := false
	for _, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	normalized := strings.Trim(b.String(), "-")
	if normalized == "" {
		normalized = "entry"
	}
	slug := normalized
	if runes := []rune(slug); len(runes) > 40 {
		slug = strings.Trim(string(runes[:40]), "-")
	}
	sum := sha256.Sum256([]byte(kind + "\x00" + normalized))
	return fmt.Sprintf("%s-%s-%s", kind, slug, hex.EncodeToString(sum[:3]))
}

// stripCodeFence removes a single outer Markdown code fence, which models
// sometimes wrap the whole response in despite an explicit instruction not to.
func stripCodeFence(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) == 0 {
		return trimmed
	}
	lines = lines[1:]
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
		lines = lines[:len(lines)-1]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// truncateText bounds one source fragment to limit runes, keeping the head.
func truncateText(text string, limit int) string {
	if limit <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…[truncated]"
}

// normalizeTopic turns a topic label into a single lowercase path segment.
func normalizeTopic(topic string) string {
	lower := strings.ToLower(strings.TrimSpace(topic))
	var b strings.Builder
	lastDash := false
	for _, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	normalized := strings.Trim(b.String(), "-")
	if runes := []rune(normalized); len(runes) > 48 {
		normalized = strings.Trim(string(runes[:48]), "-")
	}
	return normalized
}

// normalizeKeySet lowercases and trims keys, dropping empties.
func normalizeKeySet(keys []string) map[string]struct{} {
	set := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		normalized := strings.ToLower(strings.TrimSpace(key))
		if normalized == "" {
			continue
		}
		set[normalized] = struct{}{}
	}
	return set
}

// keySetsEqual reports whether two key sets hold exactly the same values.
func keySetsEqual(a, b map[string]struct{}) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	for key := range a {
		if _, ok := b[key]; !ok {
			return false
		}
	}
	return true
}

// titleTokens returns lowercase tokens of length >= 3 for a headline.
func titleTokens(title string) []string {
	fields := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	tokens := make([]string, 0, len(fields))
	for _, field := range fields {
		if len([]rune(field)) >= 3 {
			tokens = append(tokens, field)
		}
	}
	return tokens
}
