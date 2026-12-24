package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/adrg/frontmatter"
	_ "modernc.org/sqlite"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const knowledgeIndexRelPath = ".agents/data/knowledge-index/knowledge.db"

// ErrPageNotFound is returned when a page id cannot be resolved in the
// caller's visible knowledge trees.
var ErrPageNotFound = errors.New("knowledge page not found")

type indexedPage struct {
	Root  string
	Entry types.KnowledgeEntry
}

type pageQuery struct {
	Roots  []string
	Status string
	Scope  string
	Kind   string
	Topic  string
	Tag    string
	Query  string
	Limit  int
}

func (q pageQuery) whereClause() (string, []any, error) {
	if len(q.Roots) == 0 {
		return "", nil, nil
	}
	var clauses []string
	var args []any
	clauses = append(clauses, "p.root IN ("+placeholders(len(q.Roots))+")")
	for _, root := range q.Roots {
		args = append(args, root)
	}
	switch strings.ToLower(strings.TrimSpace(q.Status)) {
	case "", "active":
		clauses = append(clauses, "p.status = 'active'")
	case "archived":
		clauses = append(clauses, "p.status = 'archived'")
	case "all":
	default:
		return "", nil, fmt.Errorf("unknown status %q; use active, archived or all", q.Status)
	}
	if scope := strings.ToLower(strings.TrimSpace(q.Scope)); scope != "" {
		clauses = append(clauses, "p.scope_type = ?")
		args = append(args, scope)
	}
	if kind := strings.ToLower(strings.TrimSpace(q.Kind)); kind != "" {
		clauses = append(clauses, "p.kind = ?")
		args = append(args, kind)
	}
	if topic := normalizeTopic(q.Topic); topic != "" {
		clauses = append(clauses, "p.topic = ?")
		args = append(args, topic)
	}
	if tag := normalizeTopic(q.Tag); tag != "" {
		clauses = append(clauses, "EXISTS (SELECT 1 FROM tags tg WHERE tg.path = p.path AND tg.tag = ?)")
		args = append(args, tag)
	}
	query := strings.TrimSpace(q.Query)
	if query != "" {
		tokens := indexTokens(query)
		if len(tokens) > 0 {
			clauses = append(clauses, "p.path IN (SELECT path FROM terms WHERE term IN ("+placeholders(len(tokens))+") GROUP BY path HAVING COUNT(DISTINCT term) = ?)")
			for _, token := range tokens {
				args = append(args, token)
			}
			args = append(args, len(tokens))
		} else {
			clauses = append(clauses, "(LOWER(p.id) LIKE ? OR LOWER(p.title) LIKE ? OR LOWER(p.summary) LIKE ? OR LOWER(p.keys_json) LIKE ?)")
			needle := "%" + strings.ToLower(query) + "%"
			for i := 0; i < 4; i++ {
				args = append(args, needle)
			}
		}
	}
	return " WHERE " + strings.Join(clauses, " AND "), args, nil
}

func (idx *knowledgeIndex) queryPages(ctx context.Context, query pageQuery) ([]indexedPage, int, error) {
	where, args, err := query.whereClause()
	if err != nil {
		return nil, 0, err
	}
	if where == "" {
		return nil, 0, nil
	}
	var total int
	if err := idx.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pages p"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := query.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	sqlQuery := `SELECT p.path, p.root, p.id, p.kind, p.topic, p.title, p.summary, p.scope_type, p.owner,
		p.confidence, p.status, p.keys_json, p.tags_json, p.created_at, p.updated_at, p.expires_at, p.source
		FROM pages p` + where + ` ORDER BY p.updated_at DESC, p.id ASC LIMIT ?`
	queryArgs := append(append([]any{}, args...), limit)
	rows, err := idx.db.QueryContext(ctx, sqlQuery, queryArgs...)
	if err != nil {
		return nil, 0, err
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
			return nil, 0, err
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
	return out, total, rows.Err()
}

func placeholders(count int) string {
	if count <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

func (idx *knowledgeIndex) findVisiblePage(ctx context.Context, roots []string, spec string) (indexedPage, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return indexedPage{}, ErrPageNotFound
	}
	if len(roots) == 0 {
		return indexedPage{}, ErrPageNotFound
	}
	baseSelect := `SELECT p.path, p.root, p.id, p.kind, p.topic, p.title, p.summary, p.scope_type, p.owner,
		p.confidence, p.status, p.keys_json, p.tags_json, p.created_at, p.updated_at, p.expires_at, p.source
		FROM pages p WHERE `
	var query string
	var args []any
	if strings.Contains(spec, "/knowledge/") || strings.HasSuffix(spec, ".md") || strings.HasPrefix(spec, ".agents/") {
		query = baseSelect + `p.path = ? AND p.root IN (` + placeholders(len(roots)) + `)`
		args = append(args, spec)
	} else {
		topicPart, idPart := "", spec
		if idx := strings.Index(spec, "/"); idx > 0 {
			topicPart = normalizeTopic(spec[:idx])
			idPart = specsTrim(spec[idx+1:])
		}
		query = baseSelect + `p.id = ? AND p.root IN (` + placeholders(len(roots)) + `)`
		args = append(args, idPart)
		for _, root := range roots {
			args = append(args, root)
		}
		if topicPart != "" {
			query += ` AND p.topic = ?`
			args = append(args, topicPart)
		}
		query += ` ORDER BY CASE WHEN p.status = 'active' THEN 0 ELSE 1 END, p.root = ? DESC, p.path ASC LIMIT 1`
		args = append(args, idx.globalRoot)
		row := idx.db.QueryRowContext(ctx, query, args...)
		var (
			path, root, id, kind, topic, title, summary string
			scopeType, owner, confidence, status        string
			keysJSON, tagsJSON                          string
			createdAt, updatedAt, expiresAt, source     string
		)
		if err := row.Scan(&path, &root, &id, &kind, &topic, &title, &summary, &scopeType, &owner,
			&confidence, &status, &keysJSON, &tagsJSON, &createdAt, &updatedAt, &expiresAt, &source); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return indexedPage{}, ErrPageNotFound
			}
			return indexedPage{}, err
		}
		return indexedPageFromRow(path, root, id, kind, topic, title, summary, scopeType, owner,
			confidence, status, keysJSON, tagsJSON, createdAt, updatedAt, expiresAt, source), nil
	}
	for _, root := range roots {
		args = append(args, root)
	}
	query += ` ORDER BY CASE WHEN p.status = 'active' THEN 0 ELSE 1 END, p.root = ? DESC, p.path ASC LIMIT 1`
	args = append(args, idx.globalRoot)
	row := idx.db.QueryRowContext(ctx, query, args...)
	var (
		path, root, id, kind, topic, title, summary string
		scopeType, owner, confidence, status        string
		keysJSON, tagsJSON                          string
		createdAt, updatedAt, expiresAt, source     string
	)
	if err := row.Scan(&path, &root, &id, &kind, &topic, &title, &summary, &scopeType, &owner,
		&confidence, &status, &keysJSON, &tagsJSON, &createdAt, &updatedAt, &expiresAt, &source); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return indexedPage{}, ErrPageNotFound
		}
		return indexedPage{}, err
	}
	return indexedPageFromRow(path, root, id, kind, topic, title, summary, scopeType, owner,
		confidence, status, keysJSON, tagsJSON, createdAt, updatedAt, expiresAt, source), nil
}

func indexedPageFromRow(path, root, id, kind, topic, title, summary, scopeType, owner,
	confidence, status, keysJSON, tagsJSON, createdAt, updatedAt, expiresAt, source string) indexedPage {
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
	return indexedPage{Root: root, Entry: types.KnowledgeEntry{
		Path: path, ID: id, Kind: kind, Topic: topic, Title: title, Summary: summary,
		Scope: scope, Confidence: confidence, Status: status, Keys: keys, Tags: tags,
		CreatedAt: createdAt, UpdatedAt: updatedAt, ExpiresAt: expiresAt, Source: source,
	}}
}

func specsTrim(value string) string {
	return strings.TrimSpace(value)
}

// resolveTarget resolves a wiki target from fromRoot: the same knowledge tree
// first, then the global tree. Targets never resolve into another owner's
// private tree, which keeps links inside the caller's visibility boundary.
func (idx *knowledgeIndex) resolveTarget(ctx context.Context, visible []string, fromRoot, spec string) (indexedPage, bool) {
	visibleSet := make(map[string]bool, len(visible))
	for _, root := range visible {
		visibleSet[root] = true
	}
	var candidates []string
	if fromRoot != "" && visibleSet[fromRoot] {
		candidates = append(candidates, fromRoot)
	}
	if idx.globalRoot != "" && idx.globalRoot != fromRoot && visibleSet[idx.globalRoot] {
		candidates = append(candidates, idx.globalRoot)
	}
	for _, root := range candidates {
		page, err := idx.findVisiblePage(ctx, []string{root}, spec)
		if err == nil {
			return page, true
		}
	}
	return indexedPage{}, false
}

func (idx *knowledgeIndex) rawBody(ctx context.Context, page indexedPage) (string, error) {
	data, err := idx.files.Read(page.Entry.Path)
	if err != nil {
		return "", err
	}
	var discard types.KnowledgeEntry
	body, err := frontmatter.Parse(strings.NewReader(string(data)), &discard)
	if err != nil {
		return strings.TrimSpace(string(data)), nil
	}
	return strings.TrimSpace(string(body)), nil
}

// PageLink is one resolved or unresolved wiki link on a page.
type TagSummary struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

type TagsResult struct {
	Tags []TagSummary `json:"tags"`
}

// Tags lists tags used by active pages visible to the caller.
func (s *DigestService) Tags(ctx context.Context) (TagsResult, error) {
	if s == nil || s.files == nil {
		return TagsResult{}, errors.New("knowledge digest service is not configured")
	}
	var result TagsResult
	err := s.withIndex(ctx, func(idx *knowledgeIndex) error {
		visible := s.visibleRoots(ctx)
		if len(visible) == 0 {
			return nil
		}
		args := make([]any, 0, len(visible))
		for _, root := range visible {
			args = append(args, root)
		}
		rows, err := idx.db.QueryContext(ctx, `SELECT tg.tag, COUNT(*) FROM tags tg
			JOIN pages p ON p.path = tg.path
			WHERE p.status = 'active' AND p.root IN (`+placeholders(len(visible))+`)
			GROUP BY tg.tag ORDER BY COUNT(*) DESC, tg.tag ASC`, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		result.Tags = []TagSummary{}
		for rows.Next() {
			var item TagSummary
			if err := rows.Scan(&item.Tag, &item.Count); err != nil {
				return err
			}
			result.Tags = append(result.Tags, item)
		}
		return rows.Err()
	})
	return result, err
}

// IndexStats reports the derived index size after a rebuild. Pages, terms,
// links and tags count every indexed entry including archived pages; tags and
// active_tags both count distinct tag names, all versus active pages, so
// active_pages and active_tags match what list/tags see by default.
type IndexStats struct {
	Pages       int  `json:"pages"`
	ActivePages int  `json:"active_pages"`
	Terms       int  `json:"terms"`
	Links       int  `json:"links"`
	Tags        int  `json:"tags"`
	ActiveTags  int  `json:"active_tags"`
	Rebuilt     bool `json:"rebuilt"`
}

// Reindex rebuilds the derived index from the knowledge files. Operator calls
// (CLI/HTTP) delete and rebuild the whole database; scoped tool callers rebuild
// only the trees visible to them and leave other owners' rows untouched.
func (s *DigestService) Reindex(ctx context.Context) (IndexStats, error) {
	if s == nil || s.files == nil {
		return IndexStats{}, errors.New("knowledge digest service is not configured")
	}
	if _, scoped := types.ToolScopeFromContext(ctx); scoped {
		return s.reindexVisible(ctx)
	}
	if base, ok := s.indexBaseDir(); ok {
		path := filepath.Join(base, filepath.FromSlash(knowledgeIndexRelPath))
		for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
			_ = os.Remove(candidate)
		}
	}
	idx, err := s.openIndex(ctx)
	if err != nil {
		return IndexStats{}, err
	}
	defer func() { _ = idx.Close() }()
	if err := idx.sync(ctx, s.allKnowledgeRoots(), false); err != nil {
		return IndexStats{}, err
	}
	var stats IndexStats
	for _, item := range []struct {
		table string
		dest  *int
	}{
		{"pages", &stats.Pages},
		{"terms", &stats.Terms},
		{"links", &stats.Links},
	} {
		if err := idx.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+item.table).Scan(item.dest); err != nil {
			return IndexStats{}, err
		}
	}
	if err := idx.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT tag) FROM tags`).Scan(&stats.Tags); err != nil {
		return IndexStats{}, err
	}
	if err := idx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pages WHERE status = 'active'`).Scan(&stats.ActivePages); err != nil {
		return IndexStats{}, err
	}
	if err := idx.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT tg.tag) FROM tags tg
		JOIN pages p ON p.path = tg.path WHERE p.status = 'active'`).Scan(&stats.ActiveTags); err != nil {
		return IndexStats{}, err
	}
	s.rebuildGeneratedIndexes(ctx, s.allKnowledgeRoots())
	stats.Rebuilt = true
	return stats, nil
}

// rebuildGeneratedIndexes refreshes the generated index.md and .tags files so
// a reindex also catches up on-disk indexes that direct edits made stale.
func (s *DigestService) rebuildGeneratedIndexes(ctx context.Context, roots []string) {
	touched := make(map[string]bool, len(roots))
	for _, root := range roots {
		if s.files.Exists(root) {
			touched[root] = true
		}
	}
	if len(touched) == 0 {
		return
	}
	if warnings := s.rebuildIndexes(ctx, touched); len(warnings) > 0 {
		logging.Warn("knowledge generated index refresh failed", map[string]any{"warnings": warnings})
	}
}

func (s *DigestService) reindexVisible(ctx context.Context) (IndexStats, error) {
	visible := s.visibleRoots(ctx)
	if len(visible) == 0 {
		return IndexStats{Rebuilt: true}, nil
	}
	idx, err := s.openIndex(ctx)
	if err != nil {
		return IndexStats{}, err
	}
	defer func() { _ = idx.Close() }()
	if err := idx.resetRoots(ctx, visible); err != nil {
		return IndexStats{}, err
	}
	if err := idx.sync(ctx, visible, true); err != nil {
		return IndexStats{}, err
	}
	stats, err := idx.statsForRoots(ctx, visible)
	if err != nil {
		return IndexStats{}, err
	}
	s.rebuildGeneratedIndexes(ctx, visible)
	return stats, nil
}

func (idx *knowledgeIndex) resetRoots(ctx context.Context, roots []string) error {
	ph := placeholders(len(roots))
	args := make([]any, 0, len(roots))
	for _, root := range roots {
		args = append(args, root)
	}
	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, query := range []string{
		`DELETE FROM terms WHERE path IN (SELECT path FROM pages WHERE root IN (` + ph + `))`,
		`DELETE FROM links WHERE from_path IN (SELECT path FROM pages WHERE root IN (` + ph + `))`,
		`DELETE FROM tags WHERE path IN (SELECT path FROM pages WHERE root IN (` + ph + `))`,
		`DELETE FROM pages WHERE root IN (` + ph + `)`,
	} {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (idx *knowledgeIndex) statsForRoots(ctx context.Context, roots []string) (IndexStats, error) {
	ph := placeholders(len(roots))
	args := make([]any, 0, len(roots))
	for _, root := range roots {
		args = append(args, root)
	}
	stats := IndexStats{Rebuilt: true}
	queries := []struct {
		query string
		dest  *int
	}{
		{`SELECT COUNT(*) FROM pages WHERE root IN (` + ph + `)`, &stats.Pages},
		{`SELECT COUNT(*) FROM terms WHERE path IN (SELECT path FROM pages WHERE root IN (` + ph + `))`, &stats.Terms},
		{`SELECT COUNT(*) FROM links WHERE from_path IN (SELECT path FROM pages WHERE root IN (` + ph + `))`, &stats.Links},
		{`SELECT COUNT(DISTINCT tg.tag) FROM tags tg JOIN pages p ON p.path = tg.path WHERE p.root IN (` + ph + `)`, &stats.Tags},
		{`SELECT COUNT(*) FROM pages WHERE status = 'active' AND root IN (` + ph + `)`, &stats.ActivePages},
		{`SELECT COUNT(DISTINCT tg.tag) FROM tags tg JOIN pages p ON p.path = tg.path WHERE p.status = 'active' AND p.root IN (` + ph + `)`, &stats.ActiveTags},
	}
	for _, item := range queries {
		if err := idx.db.QueryRowContext(ctx, item.query, args...).Scan(item.dest); err != nil {
			return IndexStats{}, err
		}
	}
	return stats, nil
}
