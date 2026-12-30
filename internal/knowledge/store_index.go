package knowledge

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Index size thresholds. A topic index lists at most topicIndexEntryLimit
// entries; a larger index logs a warning after it is written.
//
// rootIndexTopicLimit is how many topics the root index lists inline. Above it
// the full list moves into per-letter shards under index/<letter>.md and the
// root index only links the shards, so the root index stays bounded however
// many topics the workspace accumulates (661 topics = 138 KB in one file).
const (
	topicIndexEntryLimit = 30
	topicIndexWarnBytes  = 8 * 1024
	rootIndexTopicLimit  = 200
	// generatedTopicIndexPrefix marks topic pages this store generated, so
	// cleanupStaleGeneratedIndexes can delete abandoned ones without touching
	// a page a person wrote.
	generatedTopicIndexPrefix = "<!-- generated-topic-index: "
)

func (s *MarkdownStore) RebuildIndex(ctx context.Context) error {
	entries, err := s.Load(ctx)
	if err != nil {
		return err
	}

	byTopic := map[string][]types.KnowledgeEntry{}
	tagGroups := map[string][]types.KnowledgeEntry{}
	var untopiced []types.KnowledgeEntry
	for _, entry := range entries {
		if entry.Status != "" && entry.Status != "active" {
			continue
		}
		for _, tag := range normalizeTags(entry.Tags) {
			tagGroups[tag] = append(tagGroups[tag], entry)
		}
		topic := normalizeTopic(entry.Topic)
		if topic == "" {
			topic = topicFromPath(s.root, entry.Path)
		}
		if topic == "" {
			untopiced = append(untopiced, entry)
			continue
		}
		byTopic[topic] = append(byTopic[topic], entry)
	}

	topics := make([]string, 0, len(byTopic))
	for topic := range byTopic {
		topics = append(topics, topic)
	}
	sort.Strings(topics)

	var rootIndex strings.Builder
	rootIndex.WriteString("# Knowledge Index\n\n")
	rootIndex.WriteString("> Generated index. Topics live under <topic>/index.md; entries are Markdown files beside the topic index.\n\n")
	defs := loadClusterDefs(s.files, s.root)
	for _, topic := range topics {
		group := byTopic[topic]
		sort.SliceStable(group, func(i, j int) bool { return group[i].ID < group[j].ID })
		var def *ClusterDef
		if d, ok := defs[topic]; ok {
			def = &d
		}
		if err := s.rebuildTopicIndex(topic, group, def); err != nil {
			return err
		}
	}
	if len(topics) > rootIndexTopicLimit {
		// Large workspace: shard the topic list by first letter under index/.
		// The root index only links the shards, keeping it small.
		shards := map[string][]string{}
		for _, topic := range topics {
			key := shardKey(topic)
			shards[key] = append(shards[key], topic)
		}
		keys := make([]string, 0, len(shards))
		for key := range shards {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			var shard strings.Builder
			_, _ = fmt.Fprintf(&shard, "# Knowledge Index · %s\n\n", key)
			for _, topic := range shards[key] {
				_, _ = fmt.Fprintf(&shard, "- [%s](%s/index.md) — %d %s\n", topic, topic, len(byTopic[topic]), pluralEntries(len(byTopic[topic])))
			}
			if err := s.files.Write(filepath.Join(s.root, "index", key+".md"), []byte(shard.String())); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(&rootIndex, "- [%s](index/%s.md) — %d topics\n", key, key, len(shards[key]))
		}
		rootIndex.WriteString("\n> The topic list is split by first letter under index/<letter>.md; each topic lives at <topic>/index.md.\n")
	} else {
		for _, topic := range topics {
			_, _ = fmt.Fprintf(&rootIndex, "- [%s](%s/index.md) — %d %s\n", topic, topic, len(byTopic[topic]), pluralEntries(len(byTopic[topic])))
		}
	}
	if len(tagGroups) > 0 {
		tags := make([]string, 0, len(tagGroups))
		for tag := range tagGroups {
			tags = append(tags, tag)
		}
		sort.Strings(tags)
		// Tag pages live under .tags/ and their index is .tags/index.md: the
		// root index only lists topics. Listing every tag slug in the root
		// index made it grow with the number of tags (1700+ pages in a large
		// workspace) rather than with the number of topics.
		var tagIndex strings.Builder
		tagIndex.WriteString("# Knowledge Tags\n\n")
		tagIndex.WriteString("> Generated index of tag pages under .tags/.\n\n")
		for _, tag := range tags {
			group := tagGroups[tag]
			sort.SliceStable(group, func(i, j int) bool { return group[i].ID < group[j].ID })
			if err := s.rebuildTagPage(tag, group); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(&tagIndex, "- [%s](.tags/%s.md) — %d %s\n", tag, tag, len(group), pluralEntries(len(group)))
		}
		if err := s.files.Write(filepath.Join(s.root, ".tags", "index.md"), []byte(tagIndex.String())); err != nil {
			return err
		}
	}
	if len(untopiced) > 0 {
		sort.SliceStable(untopiced, func(i, j int) bool { return untopiced[i].ID < untopiced[j].ID })
		rootIndex.WriteString("\n")
		for _, entry := range untopiced {
			title := entry.Title
			if title == "" {
				title = entry.ID
			}
			relative, relErr := filepath.Rel(s.root, entry.Path)
			if relErr != nil {
				relative = entry.Path
			}
			_, _ = fmt.Fprintf(&rootIndex, "- [%s](%s) — %s\n", title, filepath.ToSlash(relative), entry.Summary)
		}
	}
	if err := s.cleanupStaleGeneratedIndexes(byTopic, tagGroups); err != nil {
		return err
	}
	indexData := []byte(rootIndex.String())
	if err := s.files.Write(filepath.Join(s.root, "index.md"), indexData); err != nil {
		return err
	}
	if len(indexData) > maxRootIndexBytes {
		logging.Warn("knowledge root index over threshold", map[string]any{
			"root": s.root, "bytes": len(indexData),
		})
	}
	return nil
}

// cleanupStaleGeneratedIndexes removes generated tag pages and topic indexes
// whose only entries are no longer active. Only files carrying the generated
// header are removed; anything a person wrote under the same directory stays.
func (s *MarkdownStore) cleanupStaleGeneratedIndexes(activeTopics, activeTags map[string][]types.KnowledgeEntry) error {
	tagsDir := filepath.Join(s.root, ".tags")
	tagFiles, err := s.files.List(tagsDir)
	if err != nil {
		return err
	}
	for _, name := range tagFiles {
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		tag := strings.TrimSuffix(name, ".md")
		if _, ok := activeTags[tag]; ok {
			continue
		}
		path := filepath.Join(tagsDir, name)
		data, readErr := s.files.Read(path)
		if readErr != nil {
			continue
		}
		if strings.HasPrefix(string(data), "# Tag: ") {
			if err := s.files.Delete(path); err != nil {
				return err
			}
		}
	}
	topicDirs, err := s.files.List(s.root)
	if err != nil {
		return err
	}
	for _, name := range topicDirs {
		if strings.HasPrefix(name, ".") || filepath.Ext(name) != "" {
			continue
		}
		topic := normalizeTopic(name)
		if topic == "" {
			continue
		}
		if _, ok := activeTopics[topic]; ok {
			continue
		}
		path := filepath.Join(s.root, name, "index.md")
		if !s.files.Exists(path) {
			continue
		}
		data, readErr := s.files.Read(path)
		if readErr != nil {
			continue
		}
		if strings.HasPrefix(string(data), generatedTopicIndexPrefix) ||
			strings.HasPrefix(string(data), "# Knowledge Index · ") {
			if err := s.files.Delete(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *MarkdownStore) rebuildTopicIndex(topic string, entries []types.KnowledgeEntry, def *ClusterDef) error {
	var builder strings.Builder
	_, _ = fmt.Fprintf(&builder, "%s%s -->\n", generatedTopicIndexPrefix, topic)
	if def != nil && def.Question != "" {
		_, _ = fmt.Fprintf(&builder, "# %s\n\n", def.Question)
	} else {
		_, _ = fmt.Fprintf(&builder, "# Knowledge Index · %s\n\n", topic)
	}
	_, _ = fmt.Fprintf(&builder, "> topic: %s\n", topic)
	if def != nil {
		if len(def.Aliases) > 0 {
			_, _ = fmt.Fprintf(&builder, "> ask as: %s\n", strings.Join(def.Aliases, " / "))
		}
		if len(def.Covers) > 0 {
			_, _ = fmt.Fprintf(&builder, "> covers: %s\n", strings.Join(def.Covers, " ; "))
		}
	}
	_, _ = fmt.Fprintf(&builder, "> entries: %d\n", len(entries))
	listed := entries
	if len(listed) > topicIndexEntryLimit {
		// Newest first, then keep only the head: a topic index is a way in,
		// not a full listing, so its size does not grow with the topic.
		sorted := append([]types.KnowledgeEntry(nil), entries...)
		sort.SliceStable(sorted, func(i, j int) bool {
			return entryUpdatedAt(sorted[i]) > entryUpdatedAt(sorted[j])
		})
		listed = sorted[:topicIndexEntryLimit]
	}
	for _, entry := range listed {
		title := entry.Title
		if title == "" {
			title = entry.ID
		}
		relative, relErr := filepath.Rel(filepath.Join(s.root, topic), entry.Path)
		if relErr != nil {
			relative = entry.Path
		}
		_, _ = fmt.Fprintf(&builder, "- [%s](%s) — %s\n", title, filepath.ToSlash(relative), entry.Summary)
	}
	if rest := len(entries) - len(listed); rest > 0 {
		_, _ = fmt.Fprintf(&builder, "\n- ... 其余 %d 条用 Knowledge(list --topic %s --limit 200) 查看\n", rest, topic)
	}
	data := []byte(builder.String())
	if err := s.files.Write(filepath.Join(s.root, topic, "index.md"), data); err != nil {
		return err
	}
	if len(data) > topicIndexWarnBytes {
		logging.Warn("knowledge topic index over threshold", map[string]any{
			"root": s.root, "topic": topic, "bytes": len(data),
		})
	}
	return nil
}

func entryUpdatedAt(entry types.KnowledgeEntry) string {
	if entry.UpdatedAt != "" {
		return entry.UpdatedAt
	}
	return entry.CreatedAt
}

// rebuildTagPage writes <root>/.tags/<tag>.md, a generated page listing the
// entries carrying the tag. The leading dot keeps it out of Load (which skips
// dot-prefixed names) while leaving it readable by path.
func (s *MarkdownStore) rebuildTagPage(tag string, entries []types.KnowledgeEntry) error {
	var builder strings.Builder
	_, _ = fmt.Fprintf(&builder, "# Tag: %s\n\n", tag)
	for _, entry := range entries {
		title := entry.Title
		if title == "" {
			title = entry.ID
		}
		ref := entry.ID
		if entry.Topic != "" {
			ref = entry.Topic + "/" + entry.ID
		}
		_, _ = fmt.Fprintf(&builder, "- [[%s|%s]] — %s\n", ref, title, entry.Summary)
	}
	return s.files.Write(filepath.Join(s.root, ".tags", tag+".md"), []byte(builder.String()))
}

// shardKey maps a topic slug to its shard file name (first letter or digit).
func shardKey(topic string) string {
	if topic == "" {
		return "_"
	}
	r := rune(topic[0])
	if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return string(r)
	}
	return "_"
}

func pluralEntries(count int) string {
	if count == 1 {
		return "entry"
	}
	return "entries"
}

// topicFromPath derives a topic from the entry's directory relative to the
// store root when frontmatter carries none (flat legacy entries return "").
func topicFromPath(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return ""
	}
	dir := filepath.ToSlash(filepath.Dir(relative))
	if dir == "." || dir == "" || strings.HasPrefix(dir, "..") {
		return ""
	}
	return normalizeTopic(strings.Split(dir, "/")[0])
}

func (s *MarkdownStore) listMarkdown(dir string) ([]string, error) {
	names, err := s.files.List(dir)
	if err != nil {
		return nil, err
	}
	var result []string
	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		if s.files.Exists(path) {
			if filepath.Ext(name) == ".md" {
				result = append(result, path)
				continue
			}
			if filepath.Ext(name) == "" {
				children, err := s.listMarkdown(path)
				if err != nil {
					return nil, err
				}
				result = append(result, children...)
			}
		}
	}
	return result, nil
}

// ensureWithinRoot is the write-path guard: no Save may place a file outside
// the tree the store belongs to.
//
// "The tree the store belongs to" is the *config* root, not the store root.
// The two were the same while every entry lived under the store root, but they
// are not any more: a private knowledge entry belongs at
// .agents/agents/<id>/knowledge/, one level sideways from the global store
// rooted at .agents/knowledge. Rejecting that would make Save unable to write
// the very layout the loader now requires, so the allowed region is widened —
// from "under the store root" to "under the config root that contains it".
//
// The escape this still prevents is the one that matters: a caller passing a
// path that leaves the configuration tree entirely (.agents/../../etc/passwd,
// or an unrelated absolute path). A store whose root is not a recognizable
// knowledge location keeps the old, stricter check, because no wider tree can
// be derived for it and widening to the filesystem root would be no check at
// all.
func (s *MarkdownStore) ensureWithinRoot(path string) error {
	if !s.withinRoot(s.root, path) {
		return fmt.Errorf("knowledge path escapes root: %s", path)
	}
	return nil
}

// withinRoot reports whether path sits at or under root, or under the config
// root that root belongs to.
func (s *MarkdownStore) withinRoot(root, path string) bool {
	if isWithinRoot(root, path) {
		return true
	}
	configRoot, ok := s.configRoot()
	if !ok {
		return false
	}
	return isWithinRoot(configRoot, path)
}

// encodeMarkdown renders the frontmatter from the entry itself, so a field
// added to types.KnowledgeEntry is stored without a second field list to keep
// in step. Content is written as the body, never in the frontmatter.
