package types

// ToolApprovalFloor 来自 settings.json 的 tools.approval_floor 段：内置安全底线的
// 显式开关。
//
// 两个字段都是 *bool：nil（键缺失）表示 true，内置底线生效，与没有这个配置项之前
// 的行为完全一致；显式 false 关闭对应的内置底线。用 *bool 而不是 bool，是因为 bool
// 的零值是 false——漏传一处（例如热重载回调少传参数）就会静默关掉底线，而 *bool 的
// 零值是 nil，漏传只会退回默认的「底线生效」。
//
// 这是运维冷配置：settingsHotToolKeys 刻意不含 approval_floor，模型不能通过
// update_settings 把它关掉，改 settings.json 后重启才生效。
type ToolApprovalFloor struct {
	// Bash 控制内置 Bash 短语底线（rm -rf / sudo / shutdown / mkfs / git reset --hard）。
	Bash *bool `json:"bash,omitempty"`
	// EnvFileWrite 控制写 .env* 文件的内置底线。
	EnvFileWrite *bool `json:"env_file_write,omitempty"`
}

// BashFloorEnabled 报告 Bash 内置底线是否生效：未配置（nil）= 生效。
func (f ToolApprovalFloor) BashFloorEnabled() bool { return f.Bash == nil || *f.Bash }

// EnvFileWriteFloorEnabled 报告写 .env* 文件的内置底线是否生效：未配置（nil）= 生效。
func (f ToolApprovalFloor) EnvFileWriteFloorEnabled() bool {
	return f.EnvFileWrite == nil || *f.EnvFileWrite
}

// Definitions is the normalized global current configuration used by the
// Flow/Team/Call runtime.
type Definitions struct {
	Flow      Flow
	Teams     map[string]Team
	Agents    map[string]AgentConfig
	Skills    map[string]Skill
	Rules     map[string]RuleItem
	Crons     []CronSpec
	Limits    RuntimeLimits
	Knowledge KnowledgeConfig
	// Permissions 来自 settings.json 的 permissions 段：全局权限 posture。
	// 每轮 TurnLoop 从快照读取，使 update_settings 后下一轮生效。
	Permissions PermissionsConfig
	// ToolPolicyPhrases 来自 settings.json 的 tools.restricted_bash_phrases：
	// 附加的 Bash 受限短语，与内置底线合并、只增不减。
	ToolPolicyPhrases []string
	// ApprovalFloor 来自 settings.json 的 tools.approval_floor：内置安全底线的
	// 显式开关。零值（两个 *bool 都是 nil）= 底线全部生效。
	ApprovalFloor ToolApprovalFloor
	// Web 来自 settings.json 的 web 段，已过 WithDefaults（provider / endpoint /
	// 超时 / format 的空值都已补齐），运行时直接用来构造 web 工具。
	Web       WebConfig
	Workspace *WorkspaceConfig
	// Env 是解析后的全局环境变量（settings.json 的 env 段，相对路径已按配置
	// 目录展开为绝对路径）。运行时把它注入所有子进程。
	Env map[string]string
	// Script 来自 settings.json 的 tools.repl 段。零值 = 关闭：不注册
	// REPL 工具、不采集目录，代码路径完全旁路。
	Script ScriptConfig
	// Bash 来自 settings.json 的 tools.bash 段（已过默认值填充）。
	Bash BashConfig
	// Image 来自 settings.json 的 tools.image 段。零值 = 关闭：不注册 Image
	// 工具，模型看不到它，也就不会为一次生成付费。
	Image ImageToolConfig
	// Judge 来自 settings.json 的 tools.judge 段。零值 = 关闭：不注册 Judge
	// 工具，模型看不到它。
	Judge JudgeToolConfig
	// Speech 来自 settings.json 的 tools.speech 段（语音生成）。零值 = 关闭。
	Speech SpeechToolConfig
}
