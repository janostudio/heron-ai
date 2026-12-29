package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"unicode"

	"github.com/adrg/frontmatter"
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

// knownFrontmatterFields are the keys the knowledge frontmatter defines. The
// model sometimes drops the colon after one of them (`title Some title`);
// recognizing the key lets the normalizer restore the colon instead of
// appending the whole line to the previous field.
var knownFrontmatterFields = map[string]struct{}{
	"id": {}, "schema_version": {}, "kind": {}, "topic": {}, "title": {},
	"summary": {}, "scope": {}, "confidence": {}, "keys": {}, "keywords": {},
	"tags": {}, "expires_at": {}, "updates": {}, "status": {}, "path": {},
	"basis": {}, "source": {}, "owner": {}, "created_at": {}, "updated_at": {},
}

// normalizeModelFrontmatter repairs common model formatting slips before the
// strict YAML parser runs: a missing leading delimiter, a key written with a
// full-width colon, a known key missing its colon or the space after it, and
// wrapped values or unquoted title/summary values containing ": ".
func normalizeModelFrontmatter(text string) string {
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			start = i
			break
		}
	}
	if start < 0 {
		return text
	}
	if start > 0 {
		lines = lines[start:]
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return strings.Join(lines, "\n")
	}
	fm := make([]string, 0, end-1)
	inBlock := false
	for _, raw := range lines[1:end] {
		line := raw
		if key, value, ok := splitFullWidthColon(line); ok {
			line = key + ": " + value
		}
		if key, value, ok := splitKnownFieldWithoutColon(line); ok {
			line = key + ": " + value
		}
		if key, value, ok := splitKnownFieldTightColon(line); ok {
			line = key + ": " + value
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			fm = append(fm, line)
			continue
		}
		if !strings.Contains(trimmed, ":") && len(fm) > 0 && !inBlock && !strings.HasPrefix(trimmed, "-") {
			// Only scalar text fields take wrapped continuation lines. Folding
			// into another key (for example topic) silently corrupts its value.
			if fieldAllowsWrappedValue(fm[len(fm)-1]) {
				fm[len(fm)-1] = fm[len(fm)-1] + " " + trimmed
				continue
			}
			fm = append(fm, line)
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if ok {
			trimmedValue := strings.TrimSpace(value)
			switch {
			case trimmedValue == "|" || trimmedValue == "|-" || trimmedValue == ">" || trimmedValue == ">-":
				inBlock = true
			case inBlock && strings.HasPrefix(line, " "):
			default:
				inBlock = false
			}
			field := strings.TrimSpace(key)
			if (field == "title" || field == "summary") && needsScalarQuoting(trimmedValue) {
				line = key + ": '" + strings.ReplaceAll(trimmedValue, "'", "''") + "'"
			}
		}
		fm = append(fm, line)
	}
	out := make([]string, 0, len(fm)+2+len(lines)-end-1)
	out = append(out, "---")
	out = append(out, fm...)
	out = append(out, "---")
	out = append(out, lines[end+1:]...)
	return strings.Join(out, "\n")
}

// splitKnownFieldWithoutColon recognizes a line that starts with a known
// frontmatter key followed by whitespace instead of a colon, e.g.
// `title Some title`, and splits it into key and value.
func splitKnownFieldWithoutColon(line string) (key, value string, ok bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return "", "", false
	}
	idx := strings.IndexAny(line, " \t")
	if idx <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:idx])
	if !isKnownFrontmatterField(key) {
		return "", "", false
	}
	value = strings.TrimSpace(line[idx:])
	if value == "" {
		return "", "", false
	}
	return key, value, true
}

// splitKnownFieldTightColon recognizes a known frontmatter key with a colon
// but no space after it, e.g. `topic:guide`, which YAML would otherwise read
// as a plain scalar.
func splitKnownFieldTightColon(line string) (key, value string, ok bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return "", "", false
	}
	idx := strings.Index(line, ":")
	if idx <= 0 || idx+1 >= len(line) {
		return "", "", false
	}
	key = strings.TrimSpace(line[:idx])
	if !isKnownFrontmatterField(key) {
		return "", "", false
	}
	if line[idx+1] == ' ' || line[idx+1] == '\t' {
		return "", "", false
	}
	value = strings.TrimSpace(line[idx+1:])
	if value == "" {
		return "", "", false
	}
	return key, value, true
}

func isKnownFrontmatterField(field string) bool {
	_, ok := knownFrontmatterFields[strings.ToLower(strings.TrimSpace(field))]
	return ok
}

// fieldAllowsWrappedValue reports whether a frontmatter line's key accepts a
// wrapped continuation line.
func fieldAllowsWrappedValue(line string) bool {
	key, _, ok := strings.Cut(line, ":")
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "title", "summary":
		return true
	default:
		return false
	}
}

func splitFullWidthColon(line string) (key, value string, ok bool) {
	idx := strings.Index(line, "：")
	if idx < 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:idx])
	if key == "" || strings.Contains(key, ":") {
		return "", "", false
	}
	for _, r := range key {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' {
			return "", "", false
		}
	}
	return key, strings.TrimSpace(line[idx+len("："):]), true
}

func needsScalarQuoting(value string) bool {
	if value == "" || strings.HasPrefix(value, "'") || strings.HasPrefix(value, "\"") {
		return false
	}
	if strings.HasPrefix(value, "[") || strings.HasPrefix(value, "{") || strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">") {
		return false
	}
	return strings.Contains(value, ": ")
}

// parseFrontmatterTolerant parses a knowledge Markdown file the way the
// strict parser does, and retries once on normalizeModelFrontmatter output
// when the strict parse fails. A file that is already valid is parsed exactly
// as before; out is reset to its zero value before the retry so a partial
// first parse cannot leak into the result.
func parseFrontmatterTolerant(data []byte, out any) ([]byte, error) {
	body, err := frontmatter.Parse(strings.NewReader(string(data)), out)
	if err == nil {
		return body, nil
	}
	text := string(data)
	normalized := normalizeModelFrontmatter(text)
	if normalized == text {
		return nil, err
	}
	if resetErr := zeroFrontmatterTarget(out); resetErr != nil {
		return nil, err
	}
	body, retryErr := frontmatter.Parse(strings.NewReader(normalized), out)
	if retryErr != nil {
		return nil, retryErr
	}
	return body, nil
}

// zeroFrontmatterTarget resets a pointer to a struct so a retried parse
// starts from a clean value.
func zeroFrontmatterTarget(out any) error {
	v := reflect.ValueOf(out)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return fmt.Errorf("frontmatter target must be a non-nil pointer")
	}
	elem := v.Elem()
	if elem.Kind() != reflect.Struct {
		return nil
	}
	elem.Set(reflect.Zero(elem.Type()))
	return nil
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
