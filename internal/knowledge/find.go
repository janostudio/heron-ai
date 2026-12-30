package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// ClusterHit is one question cluster returned by Find: the cluster's question
// metadata, how well the query matched it, and its best matching entries.
type ClusterHit struct {
	Topic    string         `json:"topic"`
	Question string         `json:"question,omitempty"`
	Aliases  []string       `json:"aliases,omitempty"`
	Covers   []string       `json:"covers,omitempty"`
	Score    float64        `json:"score"`
	Matched  int            `json:"matched_entries"`
	Total    int            `json:"total_entries"`
	Entries  []EntrySummary `json:"entries"`
}

// FindResult is the answer of one Find call. Clusters are ordered by how much
// of the query each cluster covers, not by recency.
type FindResult struct {
	Query         string       `json:"query"`
	Clusters      []ClusterHit `json:"clusters"`
	TotalClusters int          `json:"total_clusters"`
	TotalMatched  int          `json:"total_matched"`
	Truncated     bool         `json:"truncated,omitempty"`
}

const (
	findDefaultClusters = 5
	findMaxClusters     = 20
	findEntriesPerHit   = 3
	// maxFindTokens bounds the SQL variables and the scoring work one query
	// can spend tokens on.
	maxFindTokens = 64
)

type findPage struct {
	page  indexedPage
	score float64
}

// Find ranks question clusters (topics) for a free-text query instead of
// listing every matching entry. A query token counts for a cluster when any
// entry of the cluster holds it, so a query phrased differently from the
// entries still lands on the right cluster; the caller then reads the cluster
// page in one call.
func (s *DigestService) Find(ctx context.Context, req ListRequest) (FindResult, error) {
	if s == nil || s.files == nil {
		return FindResult{}, errors.New("knowledge digest service is not configured")
	}
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return FindResult{}, errors.New("find requires a non-empty query")
	}
	statusFilter := strings.ToLower(strings.TrimSpace(req.Status))
	switch statusFilter {
	case "", "active", "archived", "all":
	default:
		return FindResult{}, fmt.Errorf("unknown status %q; use active, archived or all", req.Status)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = findDefaultClusters
	}
	if limit > findMaxClusters {
		limit = findMaxClusters
	}
	tokens := indexTokens(query)
	if len(tokens) == 0 {
		tokens = []string{strings.ToLower(query)}
	}
	if len(tokens) > maxFindTokens {
		tokens = tokens[:maxFindTokens]
	}
	result := FindResult{Query: query}
	err := s.withIndex(ctx, func(idx *knowledgeIndex) error {
		roots := s.visibleRoots(ctx)
		if len(roots) == 0 {
			return nil
		}
		base := pageQuery{
			Roots: roots, Status: statusFilter, Scope: req.Scope,
			Kind: req.Kind, Topic: req.Topic, Tag: req.Tag,
		}
		where, args, err := base.whereClause()
		if err != nil {
			return err
		}
		totals, err := idx.topicTotals(ctx, where, args)
		if err != nil {
			return err
		}
		if len(totals) == 0 {
			return nil
		}
		matchedByPath, err := idx.termsByPath(ctx, tokens)
		if err != nil {
			return err
		}
		defs := map[string]ClusterDef{}
		for _, root := range roots {
			for topic, def := range loadClusterDefs(s.files, root) {
				if _, exists := defs[topic]; !exists {
					defs[topic] = def
				}
			}
		}
		pages, err := idx.matchedPages(ctx, where, args, tokens)
		if err != nil {
			return err
		}
		result = rankClusters(query, tokens, pages, matchedByPath, totals, defs)
		result.Query = query
		result.Truncated = len(result.Clusters) > limit
		if result.Truncated {
			result.Clusters = result.Clusters[:limit]
		}
		return nil
	})
	if err != nil {
		return FindResult{}, err
	}
	return result, nil
}

// topicTotals counts the filtered pages of every topic, so a cluster's total
// entry count is known even when only some of its entries matched.
func (idx *knowledgeIndex) topicTotals(ctx context.Context, where string, args []any) (map[string]int, error) {
	rows, err := idx.db.QueryContext(ctx, `SELECT p.topic, COUNT(*) FROM pages p`+where+` GROUP BY p.topic`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var topic string
		var count int
		if err := rows.Scan(&topic, &count); err != nil {
			return nil, err
		}
		topic = normalizeTopic(topic)
		if topic == "" {
			topic = "untopiced"
		}
		out[topic] += count
	}
	return out, rows.Err()
}

// termsByPath maps each indexed path to the subset of query tokens it holds.
func (idx *knowledgeIndex) termsByPath(ctx context.Context, tokens []string) (map[string]map[string]struct{}, error) {
	args := make([]any, 0, len(tokens))
	for _, token := range tokens {
		args = append(args, token)
	}
	rows, err := idx.db.QueryContext(ctx,
		`SELECT term, path FROM terms WHERE term IN (`+placeholders(len(tokens))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]map[string]struct{}{}
	for rows.Next() {
		var term, path string
		if err := rows.Scan(&term, &path); err != nil {
			return nil, err
		}
		set := out[path]
		if set == nil {
			set = map[string]struct{}{}
			out[path] = set
		}
		set[term] = struct{}{}
	}
	return out, rows.Err()
}

// matchedPages loads only the filtered pages whose path holds at least one
// query token; the term subquery keeps the scan to matching pages instead of
// the whole corpus.
func (idx *knowledgeIndex) matchedPages(ctx context.Context, where string, args []any, tokens []string) ([]indexedPage, error) {
	clause := ` AND p.path IN (SELECT t.path FROM terms t WHERE t.term IN (` + placeholders(len(tokens)) + `))`
	sqlQuery := `SELECT p.path, p.root, p.id, p.kind, p.topic, p.title, p.summary, p.scope_type, p.owner,
		p.confidence, p.status, p.keys_json, p.tags_json, p.created_at, p.updated_at, p.expires_at, p.source
		FROM pages p` + where + clause
	queryArgs := append([]any{}, args...)
	for _, token := range tokens {
		queryArgs = append(queryArgs, token)
	}
	rows, err := idx.db.QueryContext(ctx, sqlQuery, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []indexedPage
	for rows.Next() {
		var (
			path, root, id, kind, topic, title, summary string
			scopeType, owner, confidence, status        string
			keysJSON, tagsJSON                          string
			createdAt, updatedAt, expiresAt, source     string
		)
		if err := rows.Scan(&path, &root, &id, &kind, &topic, &title, &summary, &scopeType, &owner,
			&confidence, &status, &keysJSON, &tagsJSON, &createdAt, &updatedAt, &expiresAt, &source); err != nil {
			return nil, err
		}
		var keys, tags []string
		_ = json.Unmarshal([]byte(keysJSON), &keys)
		_ = json.Unmarshal([]byte(tagsJSON), &tags)
		scope := types.Scope{Type: scopeType}
		if scopeType == "team" && owner != "" {
			scope.Teams = []string{owner}
		}
		if scopeType == "agent" && owner != "" {
			scope.Agents = []string{owner}
		}
		out = append(out, indexedPage{Root: root, Entry: types.KnowledgeEntry{
			Path: path, ID: id, Kind: kind, Topic: topic, Title: title, Summary: summary,
			Scope: scope, Confidence: confidence, Status: status, Keys: keys, Tags: tags,
			CreatedAt: createdAt, UpdatedAt: updatedAt, ExpiresAt: expiresAt, Source: source,
		}})
	}
	return out, rows.Err()
}

// rankClusters groups matched pages by topic and scores each cluster on how
// many query tokens it covers as a whole (not per page), with metadata and
// cluster-phrasing matches weighted above body-only matches.
func rankClusters(query string, tokens []string, pages []indexedPage, matchedByPath map[string]map[string]struct{}, totals map[string]int, defs map[string]ClusterDef) FindResult {
	tokenCount := len(tokens)
	queryLower := strings.ToLower(query)
	byTopic := make(map[string]*clusterAccum, len(totals))
	for topic, total := range totals {
		byTopic[topic] = &clusterAccum{topic: topic, total: total, tokenUnion: map[string]struct{}{}}
	}
	for _, page := range pages {
		topic := normalizeTopic(page.Entry.Topic)
		if topic == "" {
			topic = "untopiced"
		}
		acc := byTopic[topic]
		if acc == nil {
			acc = &clusterAccum{topic: topic, tokenUnion: map[string]struct{}{}}
			byTopic[topic] = acc
		}
		matchedSet := matchedByPath[page.Entry.Path]
		if len(matchedSet) == 0 {
			// Tokenless queries (punctuation only) fall back to a literal
			// substring match so the cluster can still be found.
			if strings.Contains(strings.ToLower(page.Entry.Title+" "+page.Entry.Summary), queryLower) {
				matchedSet = map[string]struct{}{tokens[0]: {}}
			}
		}
		if len(matchedSet) == 0 {
			continue
		}
		metaTokens := tokenSet(indexTokens(page.Entry.Title + " " + page.Entry.Summary + " " + strings.Join(page.Entry.Keys, " ")))
		metaMatched := 0
		for token := range matchedSet {
			if _, ok := metaTokens[token]; ok {
				metaMatched++
			}
		}
		coverage := float64(len(matchedSet)) / float64(tokenCount)
		metaCoverage := float64(metaMatched) / float64(tokenCount)
		score := coverage + 0.5*metaCoverage
		acc.matched++
		acc.pages = append(acc.pages, findPage{page: page, score: score})
		for token := range matchedSet {
			acc.tokenUnion[token] = struct{}{}
		}
	}

	hit := make([]ClusterHit, 0, len(byTopic))
	totalMatched := 0
	for _, acc := range byTopic {
		def := defs[acc.topic]
		aliasCoverage := clusterPhrasingCoverage(def, tokens)
		if len(acc.pages) == 0 {
			// A cluster whose question, aliases or covered sub-questions match
			// the query is still an answer even when no entry body repeats the
			// user's wording.
			if aliasCoverage >= 0.5 {
				hit = append(hit, ClusterHit{
					Topic:    acc.topic,
					Question: def.Question,
					Aliases:  def.Aliases,
					Covers:   def.Covers,
					Score:    2.0 * aliasCoverage,
					Matched:  0,
					Total:    acc.total,
					Entries:  []EntrySummary{},
				})
			}
			continue
		}
		totalMatched += acc.matched
		best := 0.0
		for _, p := range acc.pages {
			if p.score > best {
				best = p.score
			}
		}
		score := 1.5*float64(len(acc.tokenUnion))/float64(tokenCount) + best + 3.0*aliasCoverage
		sort.SliceStable(acc.pages, func(i, j int) bool {
			if acc.pages[i].score != acc.pages[j].score {
				return acc.pages[i].score > acc.pages[j].score
			}
			if acc.pages[i].page.Entry.UpdatedAt != acc.pages[j].page.Entry.UpdatedAt {
				return acc.pages[i].page.Entry.UpdatedAt > acc.pages[j].page.Entry.UpdatedAt
			}
			return acc.pages[i].page.Entry.ID < acc.pages[j].page.Entry.ID
		})
		entries := make([]EntrySummary, 0, findEntriesPerHit)
		for _, p := range acc.pages {
			if len(entries) >= findEntriesPerHit {
				break
			}
			entries = append(entries, summaryFor(p.page.Entry))
		}
		hit = append(hit, ClusterHit{
			Topic:    acc.topic,
			Question: def.Question,
			Aliases:  def.Aliases,
			Covers:   def.Covers,
			Score:    score,
			Matched:  acc.matched,
			Total:    acc.total,
			Entries:  entries,
		})
	}
	sort.SliceStable(hit, func(i, j int) bool {
		if hit[i].Score != hit[j].Score {
			return hit[i].Score > hit[j].Score
		}
		if hit[i].Matched != hit[j].Matched {
			return hit[i].Matched > hit[j].Matched
		}
		if hit[i].Total != hit[j].Total {
			return hit[i].Total > hit[j].Total
		}
		return hit[i].Topic < hit[j].Topic
	})
	return FindResult{Clusters: hit, TotalClusters: len(hit), TotalMatched: totalMatched}
}

// clusterPhrasingCoverage is how much of the query the cluster's recorded
// phrasing (question, aliases, covered sub-questions) accounts for. The
// denominator is the smaller side so a long question is not diluted by a short
// alias and vice versa.
func clusterPhrasingCoverage(def ClusterDef, tokens []string) float64 {
	if def.Topic == "" {
		return 0
	}
	phrasing := tokenSet(indexTokens(def.phrasing()))
	if len(phrasing) == 0 {
		return 0
	}
	overlap := 0
	for token := range phrasing {
		if hasToken(tokens, token) {
			overlap++
		}
	}
	denom := len(tokens)
	if len(phrasing) < denom {
		denom = len(phrasing)
	}
	return float64(overlap) / float64(denom)
}

type clusterAccum struct {
	topic      string
	total      int
	matched    int
	pages      []findPage
	tokenUnion map[string]struct{}
}

func tokenSet(tokens []string) map[string]struct{} {
	out := make(map[string]struct{}, len(tokens))
	for _, token := range tokens {
		out[token] = struct{}{}
	}
	return out
}

func hasToken(tokens []string, target string) bool {
	for _, token := range tokens {
		if token == target {
			return true
		}
	}
	return false
}
