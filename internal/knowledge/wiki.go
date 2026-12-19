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

// parseWikiLinks extracts explicit page links and transclusions from body.
// Duplicate (relation, target, anchor) triples collapse to one.
func parseWikiLinks(body string) []wikiLink {
	matches := wikiLinkPattern.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]bool{}
	links := make([]wikiLink, 0, len(matches))
	for _, match := range matches {
		relation := "link"
		if match[1] == "!" {
			relation = "embed"
		}
		raw := strings.TrimSpace(match[2])
		label := ""
		if idx := strings.Index(raw, "|"); idx >= 0 {
			label = strings.TrimSpace(raw[idx+1:])
			raw = strings.TrimSpace(raw[:idx])
		}
		anchor := ""
		if idx := strings.Index(raw, "#"); idx >= 0 {
			anchor = strings.TrimSpace(raw[idx+1:])
			raw = strings.TrimSpace(raw[:idx])
		}
		if raw == "" {
			continue
		}
		key := relation + "\x00" + raw + "\x00" + anchor
		if seen[key] {
			continue
		}
		seen[key] = true
		links = append(links, wikiLink{Target: raw, Anchor: anchor, Label: label, Relation: relation})
	}
	return links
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
