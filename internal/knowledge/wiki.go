package knowledge

import (
	"regexp"
	"strings"

	"github.com/heron-ai/heron-engine/internal/searchtext"
)

// wikiLink is one `[[target]]` or `![[target]]` reference in a page body.
type wikiLink struct {
	Target   string // page id or topic/id, stripped of label and anchor
	Anchor   string // optional heading after '#'
	Label    string // optional display text after '|'
	Relation string // "link" or "embed"
}

var wikiLinkPattern = regexp.MustCompile(`(!?)\[\[([^\]\n]+)\]\]`)

type textSpan struct {
	start int
	end   int
}

// codeSpans returns byte ranges occupied by fenced code blocks and inline code
// spans. Wiki syntax inside those ranges is literal text, not a link.
func codeSpans(text string) []textSpan {
	var spans []textSpan
	lineStart := 0
	inFence := false
	var fenceChar byte
	fenceLen := 0
	fenceStart := 0
	for lineStart <= len(text) {
		lineEnd := strings.IndexByte(text[lineStart:], '\n')
		if lineEnd < 0 {
			lineEnd = len(text)
		} else {
			lineEnd += lineStart
		}
		line := text[lineStart:lineEnd]
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if indent <= 3 && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")) {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
				fenceStart = lineStart
			} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
				end := lineEnd
				if end < len(text) && text[end] == '\n' {
					end++
				}
				spans = append(spans, textSpan{fenceStart, end})
			}
		}
		if lineEnd >= len(text) {
			break
		}
		lineStart = lineEnd + 1
	}
	if inFence {
		spans = append(spans, textSpan{fenceStart, len(text)})
	}
	covered := func(pos int) bool {
		for _, span := range spans {
			if pos >= span.start && pos < span.end {
				return true
			}
		}
		return false
	}
	for i := 0; i < len(text); {
		if covered(i) {
			i++
			continue
		}
		if text[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(text) && text[i+n] == '`' {
			n++
		}
		j := i + n
		found := -1
		for j < len(text) {
			if text[j] != '`' {
				j++
				continue
			}
			m := 0
			for j+m < len(text) && text[j+m] == '`' {
				m++
			}
			if m == n {
				found = j
				break
			}
			j += m
		}
		if found >= 0 {
			spans = append(spans, textSpan{i, found + n})
			i = found + n
			continue
		}
		i += n
	}
	return spans
}

func spanContains(spans []textSpan, pos int) bool {
	for _, span := range spans {
		if pos >= span.start && pos < span.end {
			return true
		}
	}
	return false
}

// splitWikiTarget splits a raw wiki target into target, anchor and label.
func splitWikiTarget(raw string) (target, anchor, label string) {
	raw = strings.TrimSpace(raw)
	if idx := strings.Index(raw, "|"); idx >= 0 {
		label = strings.TrimSpace(raw[idx+1:])
		raw = strings.TrimSpace(raw[:idx])
	}
	if idx := strings.Index(raw, "#"); idx >= 0 {
		anchor = strings.TrimSpace(raw[idx+1:])
		raw = strings.TrimSpace(raw[:idx])
	}
	return raw, anchor, label
}

// parseWikiLinks extracts explicit page links and transclusions from body.
// Matches inside fenced code blocks or inline code spans are ignored.
// Duplicate (relation, target, anchor) triples collapse to one.
func parseWikiLinks(body string) []wikiLink {
	matches := wikiLinkPattern.FindAllStringSubmatchIndex(body, -1)
	if len(matches) == 0 {
		return nil
	}
	spans := codeSpans(body)
	seen := map[string]bool{}
	links := make([]wikiLink, 0, len(matches))
	for _, match := range matches {
		if spanContains(spans, match[0]) {
			continue
		}
		relation := "link"
		if match[2] >= 0 && match[3] > match[2] {
			relation = "embed"
		}
		target, anchor, label := splitWikiTarget(body[match[4]:match[5]])
		if target == "" {
			continue
		}
		key := relation + "\x00" + target + "\x00" + anchor
		if seen[key] {
			continue
		}
		seen[key] = true
		links = append(links, wikiLink{Target: target, Anchor: anchor, Label: label, Relation: relation})
	}
	return links
}

// stripSelfWikiLinks replaces wiki links that point at the entry's own id with
// their plain label/target so a learned page never links to itself.
func stripSelfWikiLinks(body, id, topic string) string {
	if strings.TrimSpace(id) == "" {
		return body
	}
	matches := wikiLinkPattern.FindAllStringSubmatchIndex(body, -1)
	if len(matches) == 0 {
		return body
	}
	spans := codeSpans(body)
	var builder strings.Builder
	last := 0
	changed := false
	for _, match := range matches {
		if spanContains(spans, match[0]) {
			continue
		}
		target, _, label := splitWikiTarget(body[match[4]:match[5]])
		self := target == id || (topic != "" && target == topic+"/"+id)
		if !self {
			continue
		}
		builder.WriteString(body[last:match[0]])
		replacement := label
		if replacement == "" {
			replacement = target
		}
		builder.WriteString(replacement)
		last = match[1]
		changed = true
	}
	if !changed {
		return body
	}
	builder.WriteString(body[last:])
	return builder.String()
}

// rewriteWikiLinkTargets rewrites non-code wiki links whose target resolve
// replaces, keeping the embed marker, anchor and label intact.
func rewriteWikiLinkTargets(body string, resolve func(target string) (string, bool)) string {
	matches := wikiLinkPattern.FindAllStringSubmatchIndex(body, -1)
	if len(matches) == 0 {
		return body
	}
	spans := codeSpans(body)
	var builder strings.Builder
	last := 0
	changed := false
	for _, match := range matches {
		if spanContains(spans, match[0]) {
			continue
		}
		target, anchor, label := splitWikiTarget(body[match[4]:match[5]])
		replacement, ok := resolve(target)
		if !ok || replacement == "" || replacement == target {
			continue
		}
		builder.WriteString(body[last:match[0]])
		builder.WriteString(body[match[2]:match[3]])
		builder.WriteString("[[")
		builder.WriteString(replacement)
		if anchor != "" {
			builder.WriteString("#")
			builder.WriteString(anchor)
		}
		if label != "" {
			builder.WriteString("|")
			builder.WriteString(label)
		}
		builder.WriteString("]]")
		last = match[1]
		changed = true
	}
	if !changed {
		return body
	}
	builder.WriteString(body[last:])
	return builder.String()
}

// extractSection returns the Markdown section under a heading matching anchor
// (case-insensitive), ending before the next heading of the same or higher
// level. An empty anchor returns the whole body; a missing heading returns "".
func extractSection(body, anchor string) string {
	anchor = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(anchor), "#"))
	if anchor == "" {
		return strings.TrimSpace(body)
	}
	lines := strings.Split(body, "\n")
	start := -1
	level := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") {
			continue
		}
		hashes := 0
		for hashes < len(trimmed) && trimmed[hashes] == '#' {
			hashes++
		}
		heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		if start < 0 {
			if strings.EqualFold(heading, anchor) {
				start = i
				level = hashes
			}
			continue
		}
		if hashes <= level {
			return strings.TrimSpace(strings.Join(lines[start:i], "\n"))
		}
	}
	if start < 0 {
		return ""
	}
	return strings.TrimSpace(strings.Join(lines[start:], "\n"))
}

// normalizeTags lowercases tag labels into path-safe slugs and deduplicates
// them in input order.
func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		normalized := normalizeTopic(tag)
		if normalized == "" || seen[normalized] {
			continue
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	return out
}

// indexTokens splits text into search tokens using the shared tokenizer.
func indexTokens(text string) []string {
	return searchtext.Tokens(text)
}
