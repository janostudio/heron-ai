package types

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
	// PermissionMode 来自 settings.json 顶层的 permission_mode：default 保留内置
	// 安全底线，bypass 跳过所有审批（显式 deny 仍拒绝）。缺省 = default。
	PermissionMode PermissionMode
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
