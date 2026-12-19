package types

// KnowledgeEntry represents a knowledge base entry
type KnowledgeEntry struct {
	ID            string     `yaml:"id" json:"id"`
	SchemaVersion string     `yaml:"schema_version,omitempty" json:"schema_version,omitempty"`
	Kind          string     `yaml:"kind,omitempty" json:"kind,omitempty"` // fact | rule | preference | procedure | decision | lesson
	Topic         string     `yaml:"topic,omitempty" json:"topic,omitempty"`
	Title         string     `yaml:"title,omitempty" json:"title,omitempty"`
	Summary       string     `yaml:"summary,omitempty" json:"summary,omitempty"`
	Content       string     `yaml:"content,omitempty" json:"content"`
	Keys          []string   `yaml:"keys,omitempty" json:"keys"`
	Tags          []string   `yaml:"tags,omitempty" json:"tags,omitempty"`
	Scope         Scope      `yaml:"scope" json:"scope"`
	Status        string     `yaml:"status,omitempty" json:"status,omitempty"` // active | archived
	Path          string     `yaml:"path,omitempty" json:"path,omitempty"`
	Basis         []BasisRef `yaml:"basis,omitempty" json:"basis,omitempty"`
	Confidence    string     `yaml:"confidence,omitempty" json:"confidence,omitempty"`
	Source        string     `yaml:"source,omitempty" json:"source,omitempty"`
	RoundNum      int        `yaml:"round_num,omitempty" json:"round_num,omitempty"`
	CreatedAt     string     `yaml:"created_at,omitempty" json:"created_at,omitempty"`
	UpdatedAt     string     `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`
	ExpiresAt     string     `yaml:"expires_at,omitempty" json:"expires_at,omitempty"`
}

// Scope defines which agents can see a knowledge entry
type Scope struct {
	Type   string   `yaml:"type" json:"type"` // flow | team | agent
	Teams  []string `yaml:"teams,omitempty" json:"teams,omitempty"`
	Agents []string `yaml:"agents,omitempty" json:"agents,omitempty"`
}
