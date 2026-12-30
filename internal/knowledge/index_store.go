package knowledge

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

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
CREATE INDEX IF NOT EXISTS idx_terms_path ON terms(path);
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
CREATE INDEX IF NOT EXISTS idx_tags_path ON tags(path);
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
	var stmts []*sql.Stmt
	closeStmts := func() {
		for _, st := range stmts {
			_ = st.Close()
		}
		stmts = nil
	}
	defer closeStmts()
	prepare := func(query string) (*sql.Stmt, error) {
		st, err := tx.PrepareContext(ctx, query)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, st)
		return st, nil
	}
	delTerms, err := prepare(`DELETE FROM terms WHERE path = ?`)
	if err != nil {
		return err
	}
	delLinks, err := prepare(`DELETE FROM links WHERE from_path = ?`)
	if err != nil {
		return err
	}
	delTags, err := prepare(`DELETE FROM tags WHERE path = ?`)
	if err != nil {
		return err
	}
	delPages, err := prepare(`DELETE FROM pages WHERE path = ?`)
	if err != nil {
		return err
	}
	insPage, err := prepare(`INSERT INTO pages
		(path, root, id, kind, topic, title, summary, scope_type, owner, confidence, status,
		 keys_json, tags_json, created_at, updated_at, expires_at, source, size, mtime_ns)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	insTerm, err := prepare(`INSERT INTO terms (term, path) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	insLink, err := prepare(`INSERT INTO links (from_path, target, anchor, relation) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	insTag, err := prepare(`INSERT OR IGNORE INTO tags (tag, path) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	deletePage := func(path string) error {
		if _, err := delTerms.ExecContext(ctx, path); err != nil {
			return err
		}
		if _, err := delLinks.ExecContext(ctx, path); err != nil {
			return err
		}
		if _, err := delTags.ExecContext(ctx, path); err != nil {
			return err
		}
		_, err := delPages.ExecContext(ctx, path)
		return err
	}
	for _, path := range removed {
		if err := deletePage(path); err != nil {
			return err
		}
	}
	for path, stamp := range changed {
		root := disk[path]
		data, err := idx.files.Read(path)
		if err != nil {
			if err := deletePage(path); err != nil {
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
			if err := deletePage(path); err != nil {
				return err
			}
			continue
		}
		if err := deletePage(path); err != nil {
			return err
		}
		keysJSON, _ := json.Marshal(page.entry.Keys)
		tagsJSON, _ := json.Marshal(page.entry.Tags)
		scopeType, owner := scopeTypeAndOwner(page.entry)
		if _, err := insPage.ExecContext(ctx,
			page.entry.Path, root, page.entry.ID, strings.ToLower(page.entry.Kind), page.entry.Topic,
			page.entry.Title, page.entry.Summary, scopeType, owner, page.entry.Confidence, page.entry.Status,
			string(keysJSON), string(tagsJSON), page.entry.CreatedAt, page.entry.UpdatedAt, page.entry.ExpiresAt,
			page.entry.Source, stamp.size, stamp.mtime); err != nil {
			return err
		}
		for _, term := range page.terms {
			if _, err := insTerm.ExecContext(ctx, term, page.entry.Path); err != nil {
				return err
			}
		}
		for _, link := range page.links {
			if _, err := insLink.ExecContext(ctx, page.entry.Path, link.Target, link.Anchor, link.Relation); err != nil {
				return err
			}
		}
		for _, tag := range page.entry.Tags {
			if _, err := insTag.ExecContext(ctx, tag, page.entry.Path); err != nil {
				return err
			}
		}
	}
	closeStmts()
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


type indexedPageFile struct {
	entry types.KnowledgeEntry
	terms []string
	links []wikiLink
}

func parseIndexedPage(root, path string, data []byte) (indexedPageFile, error) {
	var entry types.KnowledgeEntry
	bodyBytes, err := parseFrontmatterTolerant(data, &entry)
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
