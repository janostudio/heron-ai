package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/adrg/frontmatter"
	_ "modernc.org/sqlite"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const knowledgeIndexRelPath = ".agents/data/knowledge-index/knowledge.db"

// ErrPageNotFound is returned when a page id cannot be resolved in the
// caller's visible knowledge trees.
var ErrPageNotFound = errors.New("knowledge page not found")

type fileStamp struct {
	size  int64
	mtime int64
}

type knowledgeIndex struct {
	db         *sql.DB
	files      storage.FileStore
	baseDir    string
	persistent bool
	globalRoot string
}

func (s *DigestService) indexBaseDir() (string, bool) {
	rootProvider, ok := s.files.(interface{ Root() string })
	if !ok {
		return "", false
	}
	base := rootProvider.Root()
	if base == "" {
		return "", false
	}
	return base, true
}

// openIndex opens the derived SQLite index and ensures its schema.
func (s *DigestService) openIndex(ctx context.Context) (*knowledgeIndex, error) {
	base, persistent := s.indexBaseDir()
	dsn := ":memory:"
	if persistent {
		path := filepath.Join(base, filepath.FromSlash(knowledgeIndexRelPath))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create knowledge index directory: %w", err)
		}
		dsn = path
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open knowledge index: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 5000;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("configure knowledge index: %w", err)
	}
	if persistent {
		_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = WAL;`)
	}
	idx := &knowledgeIndex{db: db, files: s.files, baseDir: base, persistent: persistent, globalRoot: s.root}
	if err := idx.ensureSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return idx, nil
}

func (idx *knowledgeIndex) Close() error {
	if idx == nil || idx.db == nil {
		return nil
	}
	return idx.db.Close()
}

// withIndex opens the derived SQLite index, refreshes it from the knowledge
// trees visible to the caller, runs fn, and closes it. The index is always
// rebuilt from files: losing the database only costs a scan.
func (s *DigestService) withIndex(ctx context.Context, fn func(idx *knowledgeIndex) error) error {
	idx, err := s.openIndex(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = idx.Close() }()
	roots := s.allKnowledgeRoots()
	scoped := false
	if _, ok := types.ToolScopeFromContext(ctx); ok {
		// A scoped caller may only refresh rows for the trees it can see; rows
		// belonging to other owners stay untouched.
		scoped = true
		roots = s.visibleRoots(ctx)
	}
	if err := idx.sync(ctx, roots, scoped); err != nil {
		return err
	}
	return fn(idx)
}

func (idx *knowledgeIndex) ensureSchema(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS pages (
	path TEXT PRIMARY KEY,
	root TEXT NOT NULL,
	id TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	topic TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	scope_type TEXT NOT NULL DEFAULT 'flow',
	owner TEXT NOT NULL DEFAULT '',
	confidence TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'active',
	keys_json TEXT NOT NULL DEFAULT '[]',
	tags_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT '',
	size INTEGER NOT NULL DEFAULT 0,
	mtime_ns INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_pages_id ON pages(id);
CREATE INDEX IF NOT EXISTS idx_pages_root_status ON pages(root, status);
CREATE INDEX IF NOT EXISTS idx_pages_topic ON pages(topic);
CREATE INDEX IF NOT EXISTS idx_pages_updated ON pages(updated_at);
CREATE TABLE IF NOT EXISTS terms (
	term TEXT NOT NULL,
	path TEXT NOT NULL,
	PRIMARY KEY (term, path)
);
CREATE INDEX IF NOT EXISTS idx_terms_term ON terms(term);
CREATE TABLE IF NOT EXISTS links (
	from_path TEXT NOT NULL,
	target TEXT NOT NULL,
	anchor TEXT NOT NULL DEFAULT '',
	relation TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_links_from ON links(from_path);
CREATE INDEX IF NOT EXISTS idx_links_target ON links(target);
CREATE TABLE IF NOT EXISTS tags (
	tag TEXT NOT NULL,
	path TEXT NOT NULL,
	PRIMARY KEY (tag, path)
);
CREATE INDEX IF NOT EXISTS idx_tags_tag ON tags(tag);
`
	_, err := idx.db.ExecContext(ctx, schema)
	return err
}

func (idx *knowledgeIndex) sync(ctx context.Context, roots []string, scoped bool) error {
	disk := map[string]string{} // path -> root
	scannedRoots := make(map[string]bool, len(roots))
	for _, root := range roots {
		scannedRoots[root] = true
		store := NewMarkdownStore(idx.files, root)
		paths, err := store.listMarkdown(root)
		if err != nil {
			return fmt.Errorf("list knowledge %s: %w", root, err)
		}
		for _, path := range paths {
			if filepath.Base(path) == "index.md" {
				continue
			}
			disk[path] = root
		}
	}

	type existingPage struct {
		stamp fileStamp
		root  string
	}
	existing := map[string]existingPage{}
	rows, err := idx.db.QueryContext(ctx, `SELECT path, root, size, mtime_ns FROM pages`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var path string
		var info existingPage
		if err := rows.Scan(&path, &info.root, &info.stamp.size, &info.stamp.mtime); err != nil {
			_ = rows.Close()
			return err
		}
		existing[path] = info
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	changed := map[string]fileStamp{}
	for path := range disk {
		stamp, ok := idx.fileStamp(path)
		if !idx.persistent || !ok {
			changed[path] = fileStamp{size: -1}
			continue
		}
		if prev, exists := existing[path]; !exists || prev.stamp != stamp {
			changed[path] = stamp
		}
	}
	var removed []string
	for path, info := range existing {
		if _, ok := disk[path]; ok {
			continue
		}
		if scoped && !scannedRoots[info.root] {
			continue
		}
		removed = append(removed, path)
	}
	if len(changed) == 0 && len(removed) == 0 {
		return nil
	}

	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, path := range removed {
		if err := deleteIndexedPage(ctx, tx, path); err != nil {
			return err
		}
	}
	for path, stamp := range changed {
		root := disk[path]
		data, err := idx.files.Read(path)
		if err != nil {
			if err := deleteIndexedPage(ctx, tx, path); err != nil {
				return err
			}
			continue
		}
		page, err := parseIndexedPage(root, path, data)
		if err != nil {
			logging.Warn("skip invalid knowledge page in derived index", map[string]any{
				"path":  path,
				"error": err.Error(),
			})
			if err := deleteIndexedPage(ctx, tx, path); err != nil {
				return err
			}
			continue
		}
		if err := deleteIndexedPage(ctx, tx, path); err != nil {
			return err
		}
		keysJSON, _ := json.Marshal(page.entry.Keys)
		tagsJSON, _ := json.Marshal(page.entry.Tags)
		scopeType, owner := scopeTypeAndOwner(page.entry)
		_, err = tx.ExecContext(ctx, `INSERT INTO pages
			(path, root, id, kind, topic, title, summary, scope_type, owner, confidence, status,
			 keys_json, tags_json, created_at, updated_at, expires_at, source, size, mtime_ns)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			page.entry.Path, root, page.entry.ID, strings.ToLower(page.entry.Kind), page.entry.Topic,
			page.entry.Title, page.entry.Summary, scopeType, owner, page.entry.Confidence, page.entry.Status,
			string(keysJSON), string(tagsJSON), page.entry.CreatedAt, page.entry.UpdatedAt, page.entry.ExpiresAt,
			page.entry.Source, stamp.size, stamp.mtime)
		if err != nil {
			return err
		}
		for _, term := range page.terms {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO terms (term, path) VALUES (?, ?)`, term, page.entry.Path); err != nil {
				return err
			}
		}
		for _, link := range page.links {
			if _, err := tx.ExecContext(ctx, `INSERT INTO links (from_path, target, anchor, relation) VALUES (?, ?, ?, ?)`,
				page.entry.Path, link.Target, link.Anchor, link.Relation); err != nil {
				return err
			}
		}
		for _, tag := range page.entry.Tags {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO tags (tag, path) VALUES (?, ?)`, tag, page.entry.Path); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (idx *knowledgeIndex) fileStamp(path string) (fileStamp, bool) {
	if !idx.persistent {
		return fileStamp{}, false
	}
	info, err := os.Stat(filepath.Join(idx.baseDir, path))
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{size: info.Size(), mtime: info.ModTime().UnixNano()}, true
}

func deleteIndexedPage(ctx context.Context, tx *sql.Tx, path string) error {
	for _, statement := range []string{
		`DELETE FROM terms WHERE path = ?`,
		`DELETE FROM links WHERE from_path = ?`,
		`DELETE FROM tags WHERE path = ?`,
		`DELETE FROM pages WHERE path = ?`,
	} {
		if _, err := tx.ExecContext(ctx, statement, path); err != nil {
			return err
		}
	}
	return nil
}

type indexedPageFile struct {
	entry types.KnowledgeEntry
	terms []string
	links []wikiLink
}

func parseIndexedPage(root, path string, data []byte) (indexedPageFile, error) {
	var entry types.KnowledgeEntry
	bodyBytes, err := frontmatter.Parse(strings.NewReader(string(data)), &entry)
	if err != nil {
		return indexedPageFile{}, err
	}
	content := strings.TrimSpace(string(bodyBytes))
	if entry.Summary == "" {
		entry.Summary = deriveSummaryFromBody(content)
	}
	entry.Path = path
	store := NewMarkdownStore(nil, root)
	if err := store.reconcileScope(&entry); err != nil {
		return indexedPageFile{}, err
	}
	if entry.Status == "" {
		entry.Status = "active"
	}
	if entry.ID == "" {
		entry.ID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	entry.Kind = strings.ToLower(strings.TrimSpace(entry.Kind))
	entry.Topic = normalizeTopic(entry.Topic)
	if entry.Topic == "" {
		entry.Topic = normalizeTopic(topicFromPath(root, path))
	}
	entry.Keys = nonEmptyStrings(entry.Keys)
	entry.Tags = normalizeTags(entry.Tags)
	links := parseWikiLinks(content)
	termSource := strings.Join([]string{
		entry.ID, entry.Kind, entry.Topic, entry.Title, entry.Summary,
		strings.Join(entry.Keys, " "), strings.Join(entry.Tags, " "), content,
	}, " ")
	return indexedPageFile{entry: entry, terms: indexTokens(termSource), links: links}, nil
}

func scopeTypeAndOwner(entry types.KnowledgeEntry) (string, string) {
	scopeType := normalizeScope(entry.Scope.Type)
	owner := ""
	switch scopeType {
	case "team":
		if len(entry.Scope.Teams) > 0 {
			owner = entry.Scope.Teams[0]
		}
	case "agent":
		if len(entry.Scope.Agents) > 0 {
			owner = entry.Scope.Agents[0]
		}
	}
	return scopeType, owner
}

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
