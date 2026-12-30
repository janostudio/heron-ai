package knowledge

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type PageLink struct {
	Target         string `json:"target"`
	Anchor         string `json:"anchor,omitempty"`
	Label          string `json:"label,omitempty"`
	Relation       string `json:"relation"`
	Resolved       bool   `json:"resolved"`
	MissingSection bool   `json:"missing_section,omitempty"`
	ID             string `json:"id,omitempty"`
	Topic          string `json:"topic,omitempty"`
	Title          string `json:"title,omitempty"`
	Path           string `json:"path,omitempty"`
}

// Backlink is a page that links to or embeds the target page.
type Backlink struct {
	SourceID       string `json:"source_id"`
	SourceTopic    string `json:"source_topic,omitempty"`
	SourceTitle    string `json:"source_title,omitempty"`
	SourcePath     string `json:"source_path"`
	Relation       string `json:"relation"`
	Target         string `json:"target"`
	Anchor         string `json:"anchor,omitempty"`
	Resolved       bool   `json:"resolved"`
	MissingSection bool   `json:"missing_section,omitempty"`
}

// PageReadResult is the rendered view of one page.
type PageReadResult struct {
	Entry     EntrySummary `json:"entry"`
	Body      string       `json:"body"`
	Links     []PageLink   `json:"links"`
	Backlinks []Backlink   `json:"backlinks"`
}

// PageLinksResult is a page's link neighborhood without its body.
type PageLinksResult struct {
	ID        string     `json:"id"`
	Topic     string     `json:"topic,omitempty"`
	Title     string     `json:"title,omitempty"`
	Path      string     `json:"path"`
	Links     []PageLink `json:"links"`
	Backlinks []Backlink `json:"backlinks"`
}

// ReadPage returns one page with transclusions expanded and its outbound /
// inbound links resolved.
func (s *DigestService) ReadPage(ctx context.Context, spec string) (PageReadResult, error) {
	if s == nil || s.files == nil {
		return PageReadResult{}, errors.New("knowledge digest service is not configured")
	}
	var result PageReadResult
	err := s.withIndex(ctx, func(idx *knowledgeIndex) error {
		visible := s.visibleRoots(ctx)
		page, err := idx.findVisiblePage(ctx, visible, spec)
		if errors.Is(err, ErrPageNotFound) {
			if clusterPage, ok := s.readClusterPage(visible, spec); ok {
				result = clusterPage
				return nil
			}
		}
		if err != nil {
			return err
		}
		raw, err := idx.rawBody(ctx, page)
		if err != nil {
			return err
		}
		expanded := idx.expandEmbeds(ctx, raw, page.Root, visible, 0, map[string]bool{page.Entry.Path: true})
		links, err := idx.outgoingLinks(ctx, visible, page, raw)
		if err != nil {
			return err
		}
		backlinks, err := idx.backlinks(ctx, visible, page.Entry)
		if err != nil {
			return err
		}
		result = PageReadResult{
			Entry:     summaryFor(page.Entry),
			Body:      expanded,
			Links:     links,
			Backlinks: backlinks,
		}
		return nil
	})
	return result, err
}

// readClusterPage serves a bare topic slug as that topic's cluster page
// (<root>/<topic>/index.md): the question the cluster answers, its phrasings,
// the sub-questions it covers, and its entries. Only a slug with no path
// separators or extension qualifies, so a missing entry id keeps returning
// ErrPageNotFound rather than being mistaken for a topic.
func (s *DigestService) readClusterPage(visible []string, spec string) (PageReadResult, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" || strings.ContainsAny(spec, "/\\.") {
		return PageReadResult{}, false
	}
	topic := normalizeTopic(spec)
	if topic == "" {
		return PageReadResult{}, false
	}
	for _, root := range visible {
		path := filepath.Join(root, topic, "index.md")
		if !s.files.Exists(path) {
			continue
		}
		data, err := s.files.Read(path)
		if err != nil {
			continue
		}
		return PageReadResult{
			Entry: EntrySummary{
				ID:     topic,
				Topic:  topic,
				Title:  topic,
				Status: "active",
				Path:   path,
			},
			Body:      string(data),
			Links:     []PageLink{},
			Backlinks: []Backlink{},
		}, true
	}
	return PageReadResult{}, false
}

func (idx *knowledgeIndex) expandEmbeds(ctx context.Context, body, fromRoot string, visible []string, depth int, visited map[string]bool) string {
	if depth >= 8 {
		return body
	}
	matches := wikiLinkPattern.FindAllStringSubmatchIndex(body, -1)
	if len(matches) == 0 {
		return body
	}
	spans := codeSpans(body)
	var builder strings.Builder
	last := 0
	for _, match := range matches {
		if match[2] < 0 || match[2] == match[3] {
			continue
		}
		if spanContains(spans, match[0]) {
			continue
		}
		rawSpec := body[match[4]:match[5]]
		builder.WriteString(body[last:match[0]])
		last = match[1]
		targetSpec, anchor, _ := splitWikiTarget(rawSpec)
		if targetSpec == "" {
			builder.WriteString(body[match[0]:match[1]])
			continue
		}
		target, ok := idx.resolveTarget(ctx, visible, fromRoot, targetSpec)
		if !ok {
			_, _ = fmt.Fprintf(&builder, "> [missing transclusion: %s]", targetSpec)
			continue
		}
		if visited[target.Entry.Path] {
			_, _ = fmt.Fprintf(&builder, "> [transclusion cycle: %s]", targetSpec)
			continue
		}
		targetBody, err := idx.rawBody(ctx, target)
		if err != nil {
			_, _ = fmt.Fprintf(&builder, "> [missing transclusion: %s]", targetSpec)
			continue
		}
		if anchor != "" {
			targetBody = extractSection(targetBody, anchor)
			if targetBody == "" {
				_, _ = fmt.Fprintf(&builder, "> [missing section: %s#%s]", targetSpec, anchor)
				continue
			}
		}
		visited[target.Entry.Path] = true
		expanded := idx.expandEmbeds(ctx, targetBody, target.Root, visible, depth+1, visited)
		delete(visited, target.Entry.Path)
		builder.WriteString(expanded)
	}
	builder.WriteString(body[last:])
	return builder.String()
}

func (idx *knowledgeIndex) outgoingLinks(ctx context.Context, visible []string, page indexedPage, rawBody string) ([]PageLink, error) {
	links := parseWikiLinks(rawBody)
	out := make([]PageLink, 0, len(links))
	for _, link := range links {
		ref := PageLink{Target: link.Target, Anchor: link.Anchor, Label: link.Label, Relation: link.Relation}
		if target, ok := idx.resolveTarget(ctx, visible, page.Root, link.Target); ok {
			ref.Resolved = true
			ref.ID = target.Entry.ID
			ref.Topic = target.Entry.Topic
			ref.Title = target.Entry.Title
			ref.Path = target.Entry.Path
			if link.Anchor != "" {
				if body, err := idx.rawBody(ctx, target); err != nil || extractSection(body, link.Anchor) == "" {
					ref.MissingSection = true
					ref.Resolved = false
				}
			}
		}
		out = append(out, ref)
	}
	return out, nil
}

func (idx *knowledgeIndex) backlinks(ctx context.Context, visible []string, target types.KnowledgeEntry) ([]Backlink, error) {
	out := make([]Backlink, 0)
	if len(visible) == 0 {
		return out, nil
	}
	targetKeys := []string{target.ID}
	if target.Topic != "" {
		targetKeys = append(targetKeys, target.Topic+"/"+target.ID)
	}
	targetPlaceholders := placeholders(len(targetKeys))
	args := make([]any, 0, len(targetKeys)+len(visible))
	for _, key := range targetKeys {
		args = append(args, key)
	}
	for _, root := range visible {
		args = append(args, root)
	}
	query := `SELECT DISTINCT p.id, p.topic, p.title, p.path, p.root, l.relation, l.target, l.anchor
		FROM links l JOIN pages p ON p.path = l.from_path
		WHERE l.target IN (` + targetPlaceholders + `) AND p.status = 'active' AND p.root IN (` + placeholders(len(visible)) + `)
		ORDER BY p.path ASC, l.relation ASC, l.anchor ASC, l.target ASC`
	rows, err := idx.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	type rawBacklink struct {
		item       Backlink
		sourceRoot string
	}
	var raw []rawBacklink
	for rows.Next() {
		var item Backlink
		var sourceRoot string
		if err := rows.Scan(&item.SourceID, &item.SourceTopic, &item.SourceTitle, &item.SourcePath, &sourceRoot, &item.Relation, &item.Target, &item.Anchor); err != nil {
			_ = rows.Close()
			return nil, err
		}
		raw = append(raw, rawBacklink{item: item, sourceRoot: sourceRoot})
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	bodyCache := map[string]string{}
	for _, candidate := range raw {
		// A raw target can resolve to a same-id page in the source's own tree
		// instead of this one; only links that actually resolve here count.
		resolved, ok := idx.resolveTarget(ctx, visible, candidate.sourceRoot, candidate.item.Target)
		if !ok || resolved.Entry.Path != target.Path {
			continue
		}
		if candidate.item.Anchor != "" {
			body, cached := bodyCache[resolved.Entry.Path]
			if !cached {
				if raw, err := idx.rawBody(ctx, resolved); err == nil {
					body = raw
				}
				bodyCache[resolved.Entry.Path] = body
			}
			if extractSection(body, candidate.item.Anchor) == "" {
				candidate.item.MissingSection = true
			}
		}
		candidate.item.Resolved = !candidate.item.MissingSection
		key := candidate.item.SourcePath + "\x00" + candidate.item.Relation + "\x00" +
			candidate.item.Anchor + "\x00" + resolved.Entry.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, candidate.item)
	}
	return out, nil
}

// Links returns a page's outbound links and backlinks without its body.
func (s *DigestService) Links(ctx context.Context, spec string) (PageLinksResult, error) {
	if s == nil || s.files == nil {
		return PageLinksResult{}, errors.New("knowledge digest service is not configured")
	}
	var result PageLinksResult
	err := s.withIndex(ctx, func(idx *knowledgeIndex) error {
		visible := s.visibleRoots(ctx)
		page, err := idx.findVisiblePage(ctx, visible, spec)
		if err != nil {
			return err
		}
		raw, err := idx.rawBody(ctx, page)
		if err != nil {
			return err
		}
		links, err := idx.outgoingLinks(ctx, visible, page, raw)
		if err != nil {
			return err
		}
		backlinks, err := idx.backlinks(ctx, visible, page.Entry)
		if err != nil {
			return err
		}
		result = PageLinksResult{
			ID: page.Entry.ID, Topic: page.Entry.Topic, Title: page.Entry.Title, Path: page.Entry.Path,
			Links: links, Backlinks: backlinks,
		}
		return nil
	})
	return result, err
}

// GraphRequest filters the link graph.
type GraphRequest struct {
	Scope string `json:"scope,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Topic string `json:"topic,omitempty"`
	Tag   string `json:"tag,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type GraphNode struct {
	ID    string `json:"id"`
	Topic string `json:"topic,omitempty"`
	Title string `json:"title,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Scope string `json:"scope"`
	Path  string `json:"path"`
	Root  string `json:"root,omitempty"`
}

type GraphEdge struct {
	From           string `json:"from"`
	To             string `json:"to"`
	FromPath       string `json:"from_path,omitempty"`
	ToPath         string `json:"to_path,omitempty"`
	FromRoot       string `json:"from_root,omitempty"`
	ToRoot         string `json:"to_root,omitempty"`
	Relation       string `json:"relation"`
	Resolved       bool   `json:"resolved"`
	Anchor         string `json:"anchor,omitempty"`
	MissingSection bool   `json:"missing_section,omitempty"`
}

type GraphResult struct {
	Nodes     []GraphNode `json:"nodes"`
	Edges     []GraphEdge `json:"edges"`
	Total     int         `json:"total"`
	Truncated bool        `json:"truncated,omitempty"`
}

// Graph returns the link graph induced by the visible pages matching the
// filters. Edges only connect nodes present in the result; unresolved and
// cross-boundary links are omitted.
func (s *DigestService) Graph(ctx context.Context, req GraphRequest) (GraphResult, error) {
	if s == nil || s.files == nil {
		return GraphResult{}, errors.New("knowledge digest service is not configured")
	}
	var result GraphResult
	err := s.withIndex(ctx, func(idx *knowledgeIndex) error {
		visible := s.visibleRoots(ctx)
		limit := req.Limit
		if limit <= 0 {
			limit = 200
		}
		if limit > 1000 {
			limit = 1000
		}
		pages, total, err := idx.queryPages(ctx, pageQuery{
			Roots: visible, Status: "active", Scope: req.Scope, Kind: req.Kind, Topic: req.Topic, Tag: req.Tag, Limit: limit,
		})
		if err != nil {
			return err
		}
		// queryPages orders by updated_at; sort by id for a stable graph view.
		sort.SliceStable(pages, func(i, j int) bool { return pages[i].Entry.ID < pages[j].Entry.ID })
		byPath := map[string]indexedPage{}
		byRootID := map[string]indexedPage{}
		byRootTopicID := map[string]indexedPage{}
		result.Nodes = make([]GraphNode, 0, len(pages))
		result.Edges = make([]GraphEdge, 0)
		for _, page := range pages {
			byPath[page.Entry.Path] = page
			byRootID[page.Root+"\x00"+page.Entry.ID] = page
			if page.Entry.Topic != "" {
				byRootTopicID[page.Root+"\x00"+page.Entry.Topic+"/"+page.Entry.ID] = page
			}
			result.Nodes = append(result.Nodes, GraphNode{
				ID: page.Entry.ID, Topic: page.Entry.Topic, Title: page.Entry.Title,
				Kind: page.Entry.Kind, Scope: page.Entry.Scope.Type, Path: page.Entry.Path,
				Root: page.Root,
			})
		}
		result.Total = total
		result.Truncated = total > len(pages)
		if len(pages) == 0 {
			return nil
		}
		type rawEdge struct {
			fromPath string
			target   string
			relation string
			anchor   string
		}
		var rawEdges []rawEdge
		pathPlaceholders := placeholders(len(pages))
		args := make([]any, 0, len(pages))
		for _, page := range pages {
			args = append(args, page.Entry.Path)
		}
		rows, err := idx.db.QueryContext(ctx,
			`SELECT from_path, target, relation, anchor FROM links WHERE from_path IN (`+pathPlaceholders+`) ORDER BY from_path, target, relation, anchor`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item rawEdge
			if err := rows.Scan(&item.fromPath, &item.target, &item.relation, &item.anchor); err != nil {
				_ = rows.Close()
				return err
			}
			rawEdges = append(rawEdges, item)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		seenEdges := map[string]bool{}
		bodyCache := map[string]string{}
		for _, edge := range rawEdges {
			source, ok := byPath[edge.fromPath]
			if !ok {
				continue
			}
			target, ok := resolveIndexedTarget(byRootID, byRootTopicID, source, edge.target, idx.globalRoot)
			if !ok {
				continue
			}
			key := source.Entry.Path + "\x00" + target.Entry.Path + "\x00" + edge.relation + "\x00" + edge.anchor
			if seenEdges[key] {
				continue
			}
			seenEdges[key] = true
			missingSection := false
			if edge.anchor != "" {
				body, cached := bodyCache[target.Entry.Path]
				if !cached {
					if raw, err := idx.rawBody(ctx, target); err == nil {
						body = raw
					}
					bodyCache[target.Entry.Path] = body
				}
				missingSection = extractSection(body, edge.anchor) == ""
			}
			result.Edges = append(result.Edges, GraphEdge{
				From: source.Entry.ID, To: target.Entry.ID,
				FromPath: source.Entry.Path, ToPath: target.Entry.Path,
				FromRoot: source.Root, ToRoot: target.Root,
				Relation: edge.relation, Resolved: !missingSection,
				Anchor: edge.anchor, MissingSection: missingSection,
			})
		}
		return nil
	})
	return result, err
}

func resolveIndexedTarget(byRootID, byRootTopicID map[string]indexedPage, source indexedPage, target, globalRoot string) (indexedPage, bool) {
	lookup := func(root string) (indexedPage, bool) {
		if page, ok := byRootTopicID[root+"\x00"+target]; ok {
			return page, true
		}
		if page, ok := byRootID[root+"\x00"+target]; ok {
			return page, true
		}
		return indexedPage{}, false
	}
	if page, ok := lookup(source.Root); ok {
		return page, true
	}
	if globalRoot != "" && globalRoot != source.Root {
		if page, ok := lookup(globalRoot); ok {
			return page, true
		}
	}
	return indexedPage{}, false
}

// TagSummary is one tag with its active entry count.
