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
	// A whole frontmatter block written on the opening line (possibly with
	// its closing fence on that same line) is expanded before the usual
	// per-line repair runs.
	if expanded, ok := expandInlineFenceLine(lines); ok {
		lines = expanded
	}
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
	for _, raw := range expandInlineFrontmatterLines(lines[1:end]) {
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
		if key, value, ok := splitKnownFieldEquals(line); ok {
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
			field := strings.ToLower(strings.TrimSpace(key))
			if isScalarQuotableField(field) && needsScalarQuoting(trimmedValue) {
				line = key + ": '" + strings.ReplaceAll(trimmedValue, "'", "''") + "'"
			}
			if isListFrontmatterField(field) {
				if quoted, ok := quoteFlowListElements(trimmedValue); ok {
					line = key + ": " + quoted
				}
			}
		}
		line = closeBracketKeys(line)
		fm = append(fm, line)
	}
	out := make([]string, 0, len(fm)+2+len(lines)-end-1)
	out = append(out, "---")
	out = append(out, fm...)
	out = append(out, "---")
	out = append(out, lines[end+1:]...)
	return strings.Join(out, "\n")
}

// isListFrontmatterField reports whether a frontmatter key holds a YAML list.
func isListFrontmatterField(field string) bool {
	switch strings.ToLower(strings.TrimSpace(field)) {
	case "keys", "keywords", "tags", "updates":
		return true
	default:
		return false
	}
}

// isScalarQuotableField reports whether a frontmatter key holds a plain
// scalar that must be quoted when it contains YAML-significant characters.
// List-valued keys (keys/tags/updates/basis) and block-valued keys are not
// quoted here.
func isScalarQuotableField(field string) bool {
	switch field {
	case "title", "summary", "topic", "kind", "confidence", "status", "expires_at", "source", "updated_at", "created_at", "owner":
		return true
	default:
		return false
	}
}

// closeBracketKeys repairs a list-valued keys/tags line whose flow sequence
// is missing its closing `]` (the model sometimes stops mid-list).
func closeBracketKeys(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "-") {
		return line
	}
	key, _, ok := strings.Cut(line, ":")
	if !ok {
		return line
	}
	k := strings.ToLower(strings.TrimSpace(key))
	if k != "keys" && k != "tags" && k != "keywords" && k != "updates" {
		return line
	}
	v := strings.TrimSpace(strings.SplitN(line, ":", 2)[1])
	if !strings.HasPrefix(v, "[") {
		return line
	}
	if strings.HasSuffix(v, "]") {
		return line
	}
	return strings.TrimRight(line, " \t") + "]"
}

// quoteFlowListElements rewrites a one-line flow list so elements carrying
// YAML flow syntax are single-quoted, e.g. keys: [a: b, c] -> keys: ['a: b', c].
// It returns ok=false for block lists, empty lists and anything it cannot
// split safely.
func quoteFlowListElements(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if len(trimmed) < 2 || trimmed[0] != '[' || trimmed[len(trimmed)-1] != ']' {
		return "", false
	}
	inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	if inner == "" {
		return "", false
	}
	parts, ok := splitFlowListElements(inner)
	if !ok {
		return "", false
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		elem := strings.TrimSpace(part)
		if elem == "" {
			return "", false
		}
		if elem[0] == '"' || elem[0] == '\'' {
			out = append(out, elem)
			continue
		}
		if strings.ContainsAny(elem, ":#[]@") {
			elem = "'" + strings.ReplaceAll(elem, "'", "''") + "'"
		}
		out = append(out, elem)
	}
	return "[" + strings.Join(out, ", ") + "]", true
}

// splitFlowListElements splits a flow-list body on commas outside quotes.
// It returns ok=false when a quote is left unbalanced.
func splitFlowListElements(inner string) ([]string, bool) {
	var parts []string
	start := 0
	var quote byte
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == ',' {
			parts = append(parts, inner[start:i])
			start = i + 1
		}
	}
	if quote != 0 {
		return nil, false
	}
	parts = append(parts, inner[start:])
	return parts, true
}

// startsWithKnownField reports whether the line begins with a known frontmatter
// key followed by a colon or equals sign, so inline splitting only starts on a
// real field line and never inside a free-text value.
func startsWithKnownField(line string) bool {
	i := 0
	for i < len(line) && line[i] != ':' && line[i] != '=' && line[i] != ' ' && line[i] != '\t' {
		i++
	}
	if i >= len(line) || (line[i] != ':' && line[i] != '=') {
		return false
	}
	return isKnownFrontmatterField(line[:i])
}

// expandInlineFenceLine rewrites an opening delimiter line that also carries
// the frontmatter ("--- schema_version: v1 kind: fact ...", optionally ending
// with a closing "---") into a normal multi-line fenced block.
func expandInlineFenceLine(lines []string) ([]string, bool) {
	idx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "---") {
			idx = i
		}
		break
	}
	if idx < 0 {
		return nil, false
	}
	trimmed := strings.TrimSpace(lines[idx])
	if trimmed == "---" {
		return nil, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "---"))
	closedInline := false
	if strings.HasSuffix(rest, "---") {
		closedInline = true
		rest = strings.TrimSpace(strings.TrimSuffix(rest, "---"))
	}
	parts := splitInlineFrontmatterLine(rest, false)
	if len(parts) < 2 {
		return nil, false
	}
	tail := lines[idx+1:]
	closedLater := false
	for _, later := range tail {
		if strings.TrimSpace(later) == "---" {
			closedLater = true
			break
		}
	}
	if closedInline {
		// The closing fence was on the opening line; drop a duplicate
		// standalone fence if the block also repeats one.
		if closedLater {
			for i, later := range tail {
				if strings.TrimSpace(later) == "---" {
					tail = append(append([]string{}, tail[:i]...), tail[i+1:]...)
					break
				}
			}
		}
	}
	out := make([]string, 0, len(lines)+len(parts)+1)
	out = append(out, lines[:idx]...)
	out = append(out, "---")
	out = append(out, parts...)
	if closedInline || !closedLater {
		out = append(out, "---")
	}
	out = append(out, tail...)
	return out, true
}

// expandInlineFrontmatterLines splits a frontmatter block written on one line
// (for example "--- schema_version: v1 kind: fact topic: x") back into one
// line per key. It only splits before a known key preceded by whitespace and
// followed by a colon or equals sign, and only when at least two parts result.
// A line inside the block is split only at boundaries that open a quoted value:
// a plain value with a prose mention such as "status=completed" is one field,
// not two.
func expandInlineFrontmatterLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "---") && strings.TrimSpace(strings.TrimPrefix(trimmed, "---")) != "" {
			parts := splitInlineFrontmatterLine(strings.TrimSpace(strings.TrimPrefix(trimmed, "---")), false)
			if len(parts) >= 2 {
				out = append(out, "---")
				out = append(out, parts...)
				continue
			}
			out = append(out, line)
			continue
		}
		if parts := splitInlineFrontmatterLine(trimmed, true); len(parts) >= 2 && startsWithKnownField(trimmed) {
			out = append(out, parts...)
			continue
		}
		out = append(out, line)
	}
	return out
}

// splitInlineFrontmatterLine splits the text after "---" at known-key
// boundaries: whitespace, a known frontmatter key, then ":" or "=".
// Boundaries inside a quoted value are ignored; with quotedOnly a boundary
// also has to open a quoted value.
func splitInlineFrontmatterLine(rest string, quotedOnly bool) []string {
	var cut []int
	var quote byte
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if i == 0 || (rest[i-1] != ' ' && rest[i-1] != '\t') {
			continue
		}
		start := i
		for i < len(rest) && rest[i] != ' ' && rest[i] != '\t' && rest[i] != ':' && rest[i] != '=' {
			i++
		}
		if i >= len(rest) || (rest[i] != ':' && rest[i] != '=') {
			continue
		}
		if !isKnownFrontmatterField(rest[start:i]) {
			continue
		}
		if quotedOnly && !opensQuotedValue(rest[i+1:]) {
			continue
		}
		cut = append(cut, start)
	}
	if len(cut) == 0 {
		return nil
	}
	parts := make([]string, 0, len(cut)+1)
	if first := strings.TrimSpace(rest[:cut[0]]); first != "" {
		parts = append(parts, first)
	}
	for idx, pos := range cut {
		endPos := len(rest)
		if idx+1 < len(cut) {
			endPos = cut[idx+1]
		}
		parts = append(parts, strings.TrimSpace(rest[pos:endPos]))
	}
	return parts
}

// opensQuotedValue reports whether the text after a key separator starts a
// quoted scalar.
func opensQuotedValue(rest string) bool {
	trimmed := strings.TrimLeft(rest, " \t")
	return strings.HasPrefix(trimmed, "\"") || strings.HasPrefix(trimmed, "'")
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

// splitKnownFieldEquals recognizes a known frontmatter key joined to its value
// by "=" instead of a colon, e.g. title="X" or topic=payments.
func splitKnownFieldEquals(line string) (key, value string, ok bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return "", "", false
	}
	idx := strings.Index(line, "=")
	if idx <= 0 || idx+1 >= len(line) {
		return "", "", false
	}
	key = strings.TrimSpace(line[:idx])
	if !isKnownFrontmatterField(key) {
		return "", "", false
	}
	value = strings.TrimSpace(line[idx+1:])
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		value = value[1 : len(value)-1]
	}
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
	if strings.IndexByte("@%*&!?-:{,#>|", value[0]) >= 0 {
		return true
	}
	return strings.Contains(value, ": ") || strings.Contains(value, " #")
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
