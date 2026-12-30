package knowledge

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// ClusterDef describes a topic as a question cluster: the question a reader
// would ask, the other phrasings they might type, and the sub-questions the
// cluster answers. Definitions live in <root>/.clusters.json so regenerating
// the topic page does not lose them; a missing file leaves ranking and pages
// working off entry content alone.
type ClusterDef struct {
	Topic    string   `json:"topic"`
	Question string   `json:"question"`
	Aliases  []string `json:"aliases,omitempty"`
	Covers   []string `json:"covers,omitempty"`
}

type clusterFile struct {
	Clusters []ClusterDef `json:"clusters"`
}

const clusterFileName = ".clusters.json"

func clusterFilePath(root string) string {
	return filepath.Join(root, clusterFileName)
}

// loadClusterDefs reads one root's optional cluster definitions. Malformed or
// unreadable files yield nil rather than an error: definitions only enrich
// ranking, a broken file must not break search or reads.
func loadClusterDefs(files storage.FileStore, root string) map[string]ClusterDef {
	if files == nil {
		return nil
	}
	path := clusterFilePath(root)
	if !files.Exists(path) {
		return nil
	}
	data, err := files.Read(path)
	if err != nil {
		return nil
	}
	var parsed clusterFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil
	}
	out := make(map[string]ClusterDef, len(parsed.Clusters))
	for _, def := range parsed.Clusters {
		topic := normalizeTopic(def.Topic)
		if topic == "" {
			continue
		}
		def.Topic = topic
		def.Question = strings.TrimSpace(def.Question)
		out[topic] = def
	}
	return out
}

// phrasing returns the cluster's user-facing question text, used both for
// ranking aliases and for the cluster page header.
func (d ClusterDef) phrasing() string {
	parts := make([]string, 0, 1+len(d.Aliases)+len(d.Covers))
	if d.Question != "" {
		parts = append(parts, d.Question)
	}
	parts = append(parts, d.Aliases...)
	parts = append(parts, d.Covers...)
	return strings.Join(parts, " ")
}
