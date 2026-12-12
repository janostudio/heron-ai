package types

// Skill is an optional, self-contained capability package loaded by the Skill
// extension. Scripts are package-relative paths (for example
// "scripts/verify.sh"). The core never executes them implicitly.
type Skill struct {
	Name         string   `yaml:"name" json:"name"`
	Description  string   `yaml:"description" json:"description"`
	Tools        []string `yaml:"tools" json:"tools"`
	AllowedTools string   `yaml:"allowed-tools,omitempty" json:"allowed_tools,omitempty"`
	// A Skill declares no knowledge. What an agent may read is decided by
	// where the entries live and by the caller's identity (see
	// internal/knowledge/pointer.go), so a list here would either do nothing
	// or become a second, contradicting rule. A Skill that needs knowledge
	// points at the directory in its body and the model searches it.
	// Scripts lists deterministic helpers shipped in the Skill directory.
	// Keep paths relative to the Skill directory so the whole directory can
	// be copied without changing the script itself.
	Scripts []string `yaml:"scripts,omitempty" json:"scripts,omitempty"`
	Prompt  string   `yaml:"-" json:"prompt"`
	Body    string   `yaml:"-" json:"body"`
	// Path is where the Skill's SKILL.md lives. For a workspace Skill it is
	// relative to the workspace; for a built-in one it is a virtual path into
	// the binary (see builtin.SkillScheme), and the file tools resolve it
	// there instead of on disk. The system prompt carries this path and the
	// description instead of the body: a Skill whose instructions are not
	// needed costs one index line per call rather than its whole text, and the
	// model reads the file when the task matches it.
	Path string `yaml:"-" json:"path,omitempty"`
	// Source is "builtin" for a Skill compiled into the engine and empty for
	// one in the workspace. It is what tells a reader whether an edit to the
	// file it names could possibly take effect.
	Source string `yaml:"-" json:"source,omitempty"`
}

type SkillSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}
