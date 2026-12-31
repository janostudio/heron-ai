package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/agentstore"
	"github.com/heron-ai/heron-engine/internal/config"
	definitionwriter "github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/mcp"
	"github.com/heron-ai/heron-engine/internal/media"
	"github.com/heron-ai/heron-engine/internal/prompt"
	"github.com/heron-ai/heron-engine/internal/runtime/call"
	"github.com/heron-ai/heron-engine/internal/runtime/flow"
	"github.com/heron-ai/heron-engine/internal/runtime/team"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/skill"
	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/tool"
	"github.com/heron-ai/heron-engine/internal/tool/script"
	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// BuildOption adjusts how the runtime is assembled. Options are variadic so
// existing callers keep their signature; only a caller that knows something
// about its own process shape has to say so.
type BuildOption func(*buildOptions)

type buildOptions struct {
	// wakeupTools decides whether the model can see ScheduleWakeup at all.
	// Only the serve mode registers it: every other shape either exits with
	// its turn or has no channel to deliver a wake-up's output, so exposing
	// the tool there would let a model arrange something that never reaches
	// anyone.
	wakeupTools bool
	// capabilities are the non-chat models a tool can call. They arrive from the
	// model layer because only it knows what the provider catalogs reported.
	capabilities []types.CapabilityModel
	// limitOverrides are explicit command-line limits (--max-rounds etc.). They
	// are stored separately from the definitions snapshot and applied on top of
	// it every turn, so a reload does not lose them.
	limitOverrides types.RuntimeLimits
}

// WithLimitOverrides records explicit limit overrides (CLI flags). Non-zero
// fields win over the definitions snapshot for every turn, including after a
// reload.
func WithLimitOverrides(limits types.RuntimeLimits) BuildOption {
	return func(options *buildOptions) { options.limitOverrides = limits }
}

// WithWakeupTools exposes the wake-up tools to models. It is enabled by the
// serve mode, whose process outlives its turns and whose event stream is
// readable by a client.
func WithWakeupTools(enabled bool) BuildOption {
	return func(options *buildOptions) { options.wakeupTools = enabled }
}

// WithCapabilityModels publishes the non-chat models the catalog offered, so the
// tools that call them (image generation today) can resolve an endpoint.
func WithCapabilityModels(models []types.CapabilityModel) BuildOption {
	return func(options *buildOptions) { options.capabilities = models }
}

// RuntimeBundle wires the new FlowRuntime without exposing its internal
// executors to CLI, HTTP, or TUI callers.
type RuntimeBundle struct {
	Flow         types.FlowRuntime
	Definitions  *types.Definitions
	ToolExecutor *tool.ToolExecutor
	Sessions     storage.SessionWriter
	Tasks        types.ToolTaskStore
	TaskControl  types.ToolTaskCanceller
	// CleanSession removes the derived artifacts of one session (transcripts,
	// checkpoints, tasks, temporary directory); archiving and deleting a
	// session use it so derived data does not outlive the conversation.
	CleanSession func(ctx context.Context, sessionID string) error

	// KnowledgeDigest runs incremental knowledge distillation and expiry
	// archiving; the Knowledge tool and the HTTP endpoints share this instance.
	KnowledgeDigest *knowledge.DigestService

	// Files is the same FileStore the session writer writes through. It is
	// exposed for read-only consumers (the web record view) so they can replay
	// a session without going through the runtime: reading history must not
	// touch live turn state.
	Files storage.FileStore

	// DefinitionStore is the live store the runtimes resolve against, and the
	// source of the reload path. Callers that want the tree to act on must
	// read DefinitionStore.Snapshot(); Definitions above is the startup tree
	// and goes stale as soon as a definition is published.
	DefinitionStore *types.DefinitionStore

	// ReloadDefinitions re-reads .agents/ and publishes the result, so a
	// definition created mid-conversation becomes effective on the next turn.
	// It is built here rather than by the caller so the loader and the store
	// cannot disagree about which config root they describe.
	ReloadDefinitions types.DefinitionsReloadFunc

	// MCP holds the live MCP connections. It is exposed so the caller can
	// Close them: a stdio MCP server is a child process, and only the caller
	// knows when the process is about to exit.
	MCP *mcp.MCPAdapter

	// ModelDefault and ModelPool describe the registry this process actually
	// built. They are published because reading models.json cannot answer
	// "which models can be selected": a catalog-discovered model exists only in
	// memory, so a page that re-reads the file would offer an incomplete list.
	ModelDefault string
	ModelPool    []string
	// ModelProfiles is the registry the names in ModelPool point at. A page that
	// lists names without their settings answers "which models exist" and nothing
	// else, while the question a reader actually asks is "what does this one do".
	ModelProfiles map[string]types.ModelProfile
	// ModelDiscovery is what each provider's catalog returned and what the
	// filters kept. Registered names alone cannot explain a model that the
	// provider lists but this deployment does not run.
	ModelDiscovery []types.DiscoverySnapshot
	// ModelOrigins labels each registered model as written, discovered or both.
	ModelOrigins map[string]string

	// Workspace is the execution backend the tools read and write through. It is
	// published for read-only consumers that must see the same files the tools
	// see: same root, same configured read roots, same symlink rules. Nil when
	// this process built without one.
	Workspace workspace.Workspace
}

func BuildRuntime(ctx context.Context, store *types.DefinitionStore, provider types.ModelProvider, workspaceRoot string, logLevelOverride string, options ...BuildOption) (*RuntimeBundle, error) {
	buildOpts := buildOptions{}
	for _, option := range options {
		option(&buildOpts)
	}
	if store == nil {
		return nil, errors.New("definition store is required")
	}
	// The one-time wiring below (workspace backend, skill registry, knowledge
	// index, rule definitions, limits) is build-time state: it describes the
	// process, not a turn, so it reads the startup tree once. Per-turn
	// consumers hold the store and take their own snapshots.
	definitions := store.Snapshot()
	if definitions == nil {
		return nil, errors.New("definition store has no definitions")
	}
	if provider == nil {
		return nil, errors.New("model provider is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// 引擎级全局环境变量（settings.json 的 env 段，相对路径已解析为绝对）。
	// 注入所有起子进程的地方：workspace（command call + Bash）、codenav、
	// MCP stdio server、hooks。
	injectEnv := definitions.Env

	// The workspace tool backend follows the resolved runtime workspace config
	// (agent > team > flow, default local). Engine state (storage/logging)
	// below stays on the local workspaceRoot regardless.
	var workspaceService workspace.Workspace
	var err error
	if definitions.Workspace != nil && definitions.Workspace.Type != "" && definitions.Workspace.Type != "local" {
		workspaceService, err = workspace.New(*definitions.Workspace, workspaceRoot, injectEnv)
	} else {
		var readRoots, writeRoots []string
		if definitions.Workspace != nil {
			readRoots = definitions.Workspace.ReadRoots
			writeRoots = definitions.Workspace.WriteRoots
		}
		workspaceService, err = workspace.NewLocalWithRoots(workspaceRoot, readRoots, writeRoots, injectEnv)
	}
	if err != nil {
		return nil, err
	}
	toolRegistry := tool.NewToolRegistry()
	toolRegistry.Register(tool.NewReadTool(workspaceService))
	toolRegistry.Register(tool.NewWriteTool(workspaceService))
	toolRegistry.Register(tool.NewBashTool(workspaceService, tool.BashOptions{
		DefaultTimeout: time.Duration(definitions.Bash.TimeoutMS) * time.Millisecond,
		YieldTimeout:   time.Duration(definitions.Bash.YieldTimeMS) * time.Millisecond,
		PollTimeout:    time.Duration(definitions.Bash.PollTimeoutMS) * time.Millisecond,
	}))
	toolRegistry.Register(tool.NewGrepTool(workspaceService))
	toolRegistry.Register(tool.NewGlobTool(workspaceService))
	// WebSearch / WebFetch 的数据源来自 settings.json 的 web 段。provider 的
	// 默认值由配置层 WithDefaults 填（duckduckgo，免 key、开箱即用），tool 层
	// 对空 provider 也填同一个默认值，两层一致。需要 key 的 provider（tinyfish /
	// brave / tavily）走 resolveWebAPIKey 的三级来源，无 key 时按 provider 判
	// fail-closed；duckduckgo / direct 免 key 直接放行。
	web := definitions.Web
	webAPIKey := resolveWebAPIKey(definitions)
	webClient := newWebHTTPClient()
	toolRegistry.Register(tool.NewWebSearchTool(webClient, tool.WebSearchConfig{
		Provider:   web.Provider,
		Endpoint:   web.Search.URL,
		APIKey:     webAPIKey,
		Location:   web.Search.Location,
		Language:   web.Search.Language,
		MaxResults: web.Search.MaxResults,
		TimeoutMs:  web.Search.TimeoutMs,
	}))
	toolRegistry.Register(tool.NewWebFetchTool(webClient, tool.WebFetchConfig{
		// fetch.provider 留空 = 跟随 web.provider。
		Provider:  web.FetchProvider(),
		Endpoint:  web.Fetch.URL,
		APIKey:    webAPIKey,
		Format:    web.Fetch.Format,
		TimeoutMs: web.Fetch.TimeoutMs,
	}))
	toolRegistry.Register(tool.NewCodeNavTool(workspaceService, "codels", injectEnv))
	toolRegistry.Register(tool.NewAskUserQuestionTool())
	// Image generation is opt-in twice over: the file has to enable
	// tools.image, and the catalog has to have offered an image model. Without
	// both there is nothing to call, and a tool that always fails is worse than
	// an absent one.
	if imageTool := tool.NewImageTool(workspaceService, buildOpts.capabilities, definitions.Image); imageTool != nil {
		toolRegistry.Register(imageTool)
	}
	// Judge is opt-in the same way: the section has to enable it and the catalog
	// has to have offered a decision model.
	if judgeTool := tool.NewJudgeTool(buildOpts.capabilities, definitions.Judge); judgeTool != nil {
		toolRegistry.Register(judgeTool)
	}
	// Speech carries its own endpoint and key: TTS services are not in the model
	// catalog, so there is no capability entry to resolve a model from.
	if speechTool := tool.NewSpeechTool(workspaceService, definitions.Speech); speechTool != nil {
		toolRegistry.Register(speechTool)
	}
	// One store shared by the pair: TodoWrite and TodoRead must see the same
	// list, or the model writes a plan it can never read back.
	todoStore := tool.NewTodoStore()
	toolRegistry.Register(tool.NewTodoWriteTool(todoStore))
	toolRegistry.Register(tool.NewTodoReadTool(todoStore))
	toolExecutor := tool.NewToolExecutor(toolRegistry)

	promptRenderer := promptAdapter{renderer: prompt.NewPromptRenderer(nil)}
	turnLoop := agent.NewTurnLoop(
		provider,
		toolExecutor,
		nil,
		agent.NewRouteParser(),
		agent.NewHITLGate(0),
		agent.NewHookExecutorWithEnv(injectEnv),
		promptRenderer,
	).WithPermissions(
		definitions.Permissions,
		definitions.ToolPolicyPhrases,
		definitions.PermissionMode,
	)

	executors := call.NewRegistry()
	if err := executors.Register(call.NewAgentExecutor(turnLoop)); err != nil {
		return nil, err
	}
	if err := executors.Register(call.NewCommandExecutor(workspaceService)); err != nil {
		return nil, err
	}
	if err := executors.Register(call.NewWebhookExecutor(http.DefaultClient)); err != nil {
		return nil, err
	}
	// Registered unconditionally: a Flow that names a classify call should be
	// told "no decision model is available" when it runs, not "executor not
	// registered" at load time.
	if err := executors.Register(call.NewClassifyExecutor(buildOpts.capabilities)); err != nil {
		return nil, err
	}

	teamRuntime := team.NewRuntime(executors, store)
	files := storage.NewFileStore(workspaceRoot)

	// Global execution logger: rotating file logs under .agents/data/logs,
	// configured via .agents/settings.json (logging section), with an optional
	// command-line level override. The handle is kept: the Tool wake-up below
	// logs through it explicitly so its diagnostics cannot depend on whoever
	// last called logging.SetDefault.
	execLogger := buildLogger(workspaceRoot, logLevelOverride)
	logging.SetDefault(execLogger)
	// A key no loader reads is invisible by construction: each loader decodes
	// only its own section, so a typo simply disappears and the setting looks
	// applied. Report it once, at startup, with the nearest accepted name —
	// never fatal, because a settings file written for a newer build (or
	// carrying an extension's own section) must still start.
	for _, unknown := range config.NewConfigLoader(workspaceRoot).UnknownSettingsFields() {
		execLogger.Warn(unknown.String(), map[string]any{
			"file": ".agents/settings.json",
		})
	}
	// Same report for flow / team / agent definition files: the YAML decoder
	// drops unknown keys silently, so a typo looks like a field that is simply
	// not applied. Never fatal, for the same forward-compatibility reason.
	if store != nil {
		if flowPath := store.FlowPath(); flowPath != "" {
			for _, unknown := range config.NewConfigLoader(workspaceRoot).UnknownDefinitionFields(flowPath) {
				execLogger.Warn(unknown.String(), map[string]any{
					"file": unknown.File,
				})
			}
		}
	}
	// One agent is one agent: the Spawn tool's inline children, durable
	// SpawnChild tasks, and the Team scheduler's synthetic calls (batch C)
	// share one agent-state lock set so the same dynamic agent never runs two
	// concurrent turns across paths.
	agentStateLocks := agentstore.NewAgentStateLocks()
	teamRuntime.SetAgentStateLocks(agentStateLocks)
	// One shared state.Store backs both the Spawn tool's agent-instance
	// state and the Team runtime's team/agent state, plus the builtin State
	// tool (design doc 26). The store's agent-level write locks guard CRUD
	// atomicity; the shared lock set is reused across paths.
	stateStore := state.NewStore(files, state.Limits{})
	stateStore.SetLocks(agentStateLocks)
	turnLoop.SetStateStore(stateStore)
	// Spawn (design 20/21, batch A): the tool executes child turns through the
	// same TurnLoop and persists agent-instance state under the workspace
	// data dir. Agents must declare Spawn in tools.builtin to see it; everyone
	// else is unaffected. Batch B wires the async task runner and session
	// writer below so wait=false spawns run as durable SpawnChild tasks;
	// batch C wires the shared agent-state locks for Team DAG insertions.
	spawnTool := agent.NewSpawnTool(
		turnLoop,
		store,
		agentstore.NewRegistry(files),
		stateStore,
	)
	spawnTool.SetAgentStateLocks(agentStateLocks)
	toolRegistry.Register(spawnTool)
	// State (design doc 26): the builtin tool lets an Agent CRUD its own
	// cross-session todo state from inside the TurnLoop.
	toolRegistry.Register(agent.NewStateTool(stateStore))
	// Define: the write surface of internal/definitions (design doc 22). The
	// writer is built from the STORE rather than the startup `definitions`
	// snapshot above, because the store is what carries the absolute config
	// root and flow path an apply must write back to — and it is the thing an
	// apply reloads. Registering here, before any turn can run, is only half
	// the wiring: a tool the model cannot see is dead code with no symptom.
	// internal/agent's builtinSchemas + buildToolSchemas must also know the
	// name, and the agent's tools.builtin must list it. See the sync note on
	// builtinSchemas in internal/agent/runtime.go and
	// TestBuildToolSchemasIncludesDefine, which fails if either half is
	// missing.
	defineTool := agent.NewDefineTool(definitionwriter.NewWriter(store), store)
	toolRegistry.Register(defineTool)
	// Config and Record are the read side of the same story: an Agent that is
	// asked why a turn went the way it did needs the published tree and the
	// session's own events, and neither is reachable through the file tools (the
	// definition tree is filtered by ownership, the event files are off limits to
	// every caller). Both read the same sources the HTTP endpoints do, so a
	// report built from them matches what an operator sees.
	toolRegistry.Register(agent.NewConfigTool(store))
	// The Record tool reads through the same replay writer the runtime writes
	// with, so a Record call shares that writer's replay cache and budget
	// charge instead of charging a second copy of the session's timeline.
	sessionWriter := storage.NewJSONLSessionWriterWithBudget(files, storage.DefaultMemoryBudget())
	toolRegistry.Register(agent.NewRecordTool(eval.NewFileFactSourceWithWriter(files, sessionWriter)))
	// Record covers the event stream; Logs covers what never became an event.
	// Both read the runtime data directory the file tools are refused.
	toolRegistry.Register(agent.NewLogsTool(files))
	// Notify sends one IM message with the settings.json im[] credentials,
	// through the same internal/transport/im/notify path the CLI uses.
	toolRegistry.Register(agent.NewNotifyTool(store))
	// Knowledge: the same digest service the CLI and the HTTP endpoints call.
	// The summary model is read from the live snapshot because a reload can
	// change settings.knowledge.summary_model.
	knowledgeDigest := knowledge.NewDigestService(knowledge.DigestOptions{
		Files:    files,
		Provider: provider,
		SummaryModel: func() string {
			if current := store.Snapshot(); current != nil {
				return current.Knowledge.SummaryModel
			}
			return ""
		},
		SystemPrompt: func() string {
			if current := store.Snapshot(); current != nil {
				return current.Knowledge.Prompt
			}
			return ""
		},
		SystemPromptFile: func() string {
			if current := store.Snapshot(); current != nil {
				return current.Knowledge.PromptFile
			}
			return ""
		},
		AgentGoal: func(agentID string) string {
			if agentID == "" {
				return ""
			}
			if current := store.Snapshot(); current != nil {
				if a, ok := current.Agents[agentID]; ok {
					return strings.TrimSpace(a.Persona.Goal)
				}
			}
			return ""
		},
		TeamGoal: func(teamID string) string {
			if teamID == "" {
				return ""
			}
			if current := store.Snapshot(); current != nil {
				if t, ok := current.Teams[teamID]; ok {
					return strings.TrimSpace(t.Goal)
				}
			}
			return ""
		},
		AgentProfile: func(agentID string) knowledge.AgentProfile {
			if agentID == "" {
				return knowledge.AgentProfile{}
			}
			current := store.Snapshot()
			if current == nil {
				return knowledge.AgentProfile{}
			}
			a, ok := current.Agents[agentID]
			if !ok {
				return knowledge.AgentProfile{}
			}
			var tools []string
			tools = append(tools, a.Tools.Builtin...)
			tools = append(tools, a.Tools.Custom...)
			tools = append(tools, a.Tools.MCP...)
			tools = append(tools, a.Tools.Direct...)
			return knowledge.AgentProfile{
				Goal:      strings.TrimSpace(a.Persona.Goal),
				Role:      strings.TrimSpace(a.Persona.Role),
				Backstory: strings.TrimSpace(a.Persona.Backstory),
				Body:      a.Body,
				Tools:     tools,
				Skills:    a.Skills,
				Rules:     a.Rules,
			}
		},
		TeamProfile: func(teamID string) knowledge.TeamProfile {
			if teamID == "" {
				return knowledge.TeamProfile{}
			}
			current := store.Snapshot()
			if current == nil {
				return knowledge.TeamProfile{}
			}
			t, ok := current.Teams[teamID]
			if !ok {
				return knowledge.TeamProfile{}
			}
			var members []string
			for _, call := range t.Calls {
				if agent := strings.TrimSpace(call.AgentID); agent != "" {
					members = append(members, agent)
				}
			}
			return knowledge.TeamProfile{Goal: strings.TrimSpace(t.Goal), Members: members}
		},
		ExtractionRules: func() string {
			if current := store.Snapshot(); current != nil {
				return current.Knowledge.ExtractionRules
			}
			return ""
		},
	})
	toolRegistry.Register(agent.NewKnowledgeTool(knowledgeDigest))

	// REPL (code mode) is opt-in through settings.json tools.repl.
	// Everything it needs is constructed here rather than inside the tool so the
	// feature has exactly one switch and no hidden defaults.
	//
	// The catalog lists every registered builtin except REPL itself, not the
	// per-agent whitelist: the catalog is rendered per session but the agent
	// config is not available at this point. That is safe because visibility is
	// not authorization — an inner call goes back through executeToolCalls,
	// which applies the agent's policy, bash gate and approvals. A tool listed
	// but not permitted is refused there with a readable error.
	if definitions.Script.Enabled {
		stepStore := script.NewFileStepStore(files, ".agents/data/scripts")
		// names is the agent's whitelist, published per turn by the runtime. A
		// nil slice means "not narrowed", which only happens outside a turn.
		catalog := func(names []string) []script.CatalogTool {
			allowed := map[string]struct{}{}
			for _, name := range names {
				allowed[name] = struct{}{}
			}
			all := toolRegistry.List()
			visible := make([]types.Tool, 0, len(all))
			for _, candidate := range all {
				if candidate.Name() == script.ToolName {
					continue
				}
				if len(allowed) > 0 {
					if _, ok := allowed[candidate.Name()]; !ok {
						continue
					}
				}
				visible = append(visible, candidate)
			}
			return script.CatalogFromTools(visible)
		}
		scriptTool := script.NewScriptTool(toolExecutor, stepStore, catalog, script.Options{
			Timeout:       time.Duration(definitions.Script.TimeoutMS) * time.Millisecond,
			MaxSteps:      definitions.Script.MaxSteps,
			MaxOutput:     definitions.Script.MaxOutputBytes,
			CatalogBudget: definitions.Script.CatalogBudget,
			SpecOf: func(name string) types.ToolExecutionSpec {
				return toolRegistry.ExecutionSpec(name)
			},
			Progress: func(step int, tool string) {
				logging.Info("repl step started", map[string]any{"step": step, "tool": tool})
			},
		})
		toolRegistry.Register(scriptTool)
		turnLoop.SetScriptDescription(scriptTool.CodeDescriptionFor)
	}

	mediaStore := media.NewFileStore(files, media.Limits{})
	if setter, ok := provider.(types.MediaResolverSetter); ok {
		setter.SetMediaResolver(mediaStore)
	}
	teamRuntime.SetStateStore(stateStore)
	teamRuntime.SetSkillInjector(skill.NewSkillInjector())
	// 规则正文的解析只在 config 包里有一份定义（config.LoadRuleBody）；
	// 这个闭包只负责把它接到 files 这个 workspace FileStore 上。ctx 未使用
	// 是因为签名由 team runtime 规定，而读取是同步的本地 IO。
	teamRuntime.SetRuleLoader(func(ctx context.Context, path string) (string, error) {
		return config.LoadRuleBody(files, path)
	})
	// Knowledge is validated per location, then handed to the Team runtime as
	// a pointer rather than an index.
	//
	// # Why the load still happens even though nothing is indexed
	//
	// Agentic search means the model finds knowledge with Grep rather than by
	// querying an in-memory index, so there is no index to build. The load is
	// kept for a different reason: MarkdownStore.load is where a knowledge
	// file whose frontmatter scope contradicts where it lives is *rejected*
	// (see reconcileScope), and a rejection is returned, not swallowed.
	//
	// That is the deliberate change from the previous `if entries, loadErr :=
	// ...; loadErr == nil` shape, which treated *any* load failure as "this
	// tree has no knowledge". For an absent directory that is right: every
	// workspace without a knowledge base would otherwise refuse to start. For a
	// validation failure it is exactly backwards — the tree is malformed, and
	// the engine would come up looking healthy while the model, grepping that
	// same tree, would read files whose stated scope is a lie. Absence is
	// detected by asking whether the directory exists; everything else is
	// fatal.
	//
	// So this is a startup validation pass. Its result is discarded on
	// purpose; the pointer re-derives what it needs from the same Store.Load.
	knowledgeStore := knowledge.NewMarkdownStore(files, ".agents/knowledge")
	if _, err := knowledgeStore.Load(ctx); err != nil {
		return nil, fmt.Errorf("load knowledge from .agents/knowledge: %w", err)
	}
	for agentID := range definitions.Agents {
		privateStore := knowledge.NewMarkdownStore(
			files,
			filepath.Join(".agents", "agents", agentID, "knowledge"),
		)
		if !privateStore.Exists() {
			// Most agents have no private knowledge directory. That is not an
			// error and must not be: only a directory that exists and then
			// fails to load is.
			continue
		}
		if _, err := privateStore.Load(ctx); err != nil {
			return nil, fmt.Errorf("load knowledge for agent %q: %w", agentID, err)
		}
	}
	// The pointer names the knowledge directories an agent may grep. It reads
	// the same two roots the validation above does, so what it advertises and
	// what was validated cannot diverge.
	// The pointer names the same mounts the tool backend enforces, resolved the
	// same way (a relative entry is relative to the workspace root). Absolute,
	// because a relative example is what made an agent invent "/project/repos"
	// and burn its calls on paths that never existed.
	var readRootPaths []string
	if definitions.Workspace != nil {
		roots := append(append([]string(nil), definitions.Workspace.ReadRoots...), definitions.Workspace.WriteRoots...)
		for _, root := range roots {
			root = strings.TrimSpace(root)
			if root == "" {
				continue
			}
			if !filepath.IsAbs(root) {
				root = filepath.Join(workspaceRoot, root)
			}
			readRootPaths = append(readRootPaths, filepath.Clean(root))
		}
	}
	teamRuntime.SetKnowledgePointer(knowledge.NewKnowledgePointer(files, ".agents/knowledge", ".agents", readRootPaths...))
	checkpointStore := agent.NewFileCheckpointStore(files)
	// Transcripts are the running conversation of one Agent inside one Flow
	// session: a later turn appends to it instead of rebuilding history from
	// events. Checkpoints stay separate — they are resume points of a single
	// interrupted turn.
	transcriptStore := agent.NewFileTranscriptStore(files)
	taskStore := agent.NewFileToolTaskStore(files)
	turnLoop.SetSessionWriter(sessionWriter)
	// Durable SpawnChild tasks (asynchronous Spawn, batch B) route through the
	// dispatcher into the Spawn tool; every other async tool keeps its normal
	// execution path. The shared executor gives spawned children the same
	// persistence, progress and recovery as ordinary async tool tasks.
	// Collaboration is an asynchronous tool: Team calls join the same durable
	// task system as spawned children, so they get persistence, progress and
	// recovery for free. TeamRun is internal — only a task created by TeamTool
	// reaches it.
	teamTool := agent.NewTeamTool(nil)
	teamTool.SetStateStore(stateStore)
	// The catalog is the model's view of the Flow's edges: what it may hand work
	// to, and why it would pick each one.
	listTeamsTool := agent.NewListTeamsTool(nil)
	// Self-scheduled wake-ups. The model leaves itself a note and the session
	// starts a turn when it comes due; this is the only turn entry that is not
	// a response to something that already happened. Both tools are registered
	// here because the registry is snapshotted into every Agent's schema, and
	// the scheduler is wired once the flow runtime exists.
	scheduleWakeupTool := agent.NewScheduleWakeupTool(nil)
	cancelWakeupTool := agent.NewCancelWakeupTool(nil)
	registerWakeupTools := buildOpts.wakeupTools
	asyncDispatcher := agent.NewTeamTaskDispatcher(teamTool, agent.NewSpawnTaskDispatcher(spawnTool, toolExecutor))
	taskRunner := agent.NewAsyncToolExecutor(taskStore, asyncDispatcher)
	teamTool.SetTaskRunner(taskRunner)
	// Registered here, not after the flow runtime exists: the tool registry is
	// snapshotted into every Agent's schema when the runtime is built, and a
	// registration after that point never reaches a model.
	toolRegistry.Register(teamTool)
	toolRegistry.Register(listTeamsTool)
	teamSessionTool := agent.NewTeamSessionTool(nil)
	toolRegistry.Register(teamSessionTool)
	if registerWakeupTools {
		toolRegistry.Register(scheduleWakeupTool)
		toolRegistry.Register(cancelWakeupTool)
	}
	spawnTool.SetTaskRunner(taskRunner)
	spawnTool.SetSessionWriter(sessionWriter)
	// The publish event goes on the session the change was made from, which is
	// the only place a reader would look for "what changed under me".
	defineTool.SetSessionWriter(sessionWriter)
	toolRegistry.Register(agent.NewCollectTool(taskRunner))
	turnLoop.SetCheckpointStore(checkpointStore)
	turnLoop.SetTranscriptStore(transcriptStore)
	turnLoop.SetTaskRunner(taskRunner)
	// MCP (design 04E): servers are declared in .agents/settings.json under
	// "mcp" and connected once at startup. Three separate wirings are needed
	// before a model can actually call one, and missing any of them is
	// silent — the server connects, discovery succeeds, and the tool simply
	// never appears:
	//
	//   1. toolExecutor.SetMCPDispatcher — makes the name EXECUTABLE.
	//   2. turnLoop.SetMCPTools          — makes it VISIBLE in the schema.
	//   3. the agent's own tools.mcp     — declares it USES the tool.
	//
	// A server that fails to connect is reported and skipped rather than
	// aborting startup: a broken MCP server should not make the engine
	// unusable, but it must not be silent either, so every failure is logged
	// with the server name and the reason.
	mcpAdapter := mcp.NewMCPAdapter(mcp.Options{
		GlobalEnv:  injectEnv,
		MediaStore: mediaStore,
		OnProgress: func(server, tool string, progress, total float64, message string) {
			logging.Info("mcp tool progress", map[string]any{
				"server":   server,
				"tool":     tool,
				"progress": progress,
				"total":    total,
				"message":  message,
			})
		},
		Background: mcpBackgroundRunner(taskRunner),
	})
	mcpConfigs, mcpConfigErr := config.NewConfigLoader(workspaceRoot).LoadMCPServers()
	switch {
	case mcpConfigErr != nil:
		logging.Warn("mcp: config is unreadable, no MCP tools will be available",
			map[string]any{"error": mcpConfigErr.Error()})
	case len(mcpConfigs) > 0:
		if err := mcpAdapter.ConnectConfigs(ctx, mcpConfigs); err != nil {
			logging.Warn("mcp: some servers failed to connect", map[string]any{"error": err.Error()})
		}
		for _, issue := range mcpAdapter.Issues() {
			logging.Warn("mcp: "+issue, nil)
		}
		logging.Info("mcp: connected", map[string]any{
			"servers": strings.Join(mcpAdapter.ListServers(), ","),
			"tools":   len(mcpAdapter.Tools()),
		})
	}
	toolExecutor.SetMCPDispatcher(mcpAdapter)
	turnLoop.SetMCPTools(mcpAdapter)
	if _, err := agent.RecoverCheckpoints(ctx, checkpointStore, taskStore, agent.CheckpointPruneOptions{
		ObsoleteSession: func(sessionID string) bool {
			if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
				return false
			}
			return files.Exists(".agents/data/sessions/" + sessionID + "/archived")
		},
		MaxAge: 7 * 24 * time.Hour,
		Now:    time.Now().UTC(),
	}); err != nil {
		return nil, err
	}
	teamRuntime.SetSessionWriter(sessionWriter)
	evidenceStore := storage.NewJSONLEvidenceStore(files)
	flowRuntime := flow.NewRuntime(
		store,
		teamRuntime,
		sessionWriter,
		evidenceStore,
	)
	flowRuntime.SetLimits(buildOpts.limitOverrides)
	flowRuntime.SetDerivedRecoverySource(derivedRecoverySource{files: files})
	// One refresh point for everything that is not resolved from the snapshot
	// on its own: permissions (TurnLoop's policy) and cron reconciliation.
	// permission_mode is deliberately absent from this callback: it is cold
	// configuration, captured once by WithPermissions at startup, so a reload
	// cannot change it. Registered here so every Reload/Swap — Writer's reload,
	// Web edits, cron edits — refreshes these too, and the callback runs after
	// the store's publish lock is released.
	store.OnChange(func(defs *types.Definitions) {
		if defs == nil {
			return
		}
		turnLoop.SetPermissions(defs.Permissions, defs.ToolPolicyPhrases)
		flowRuntime.SignalCronReload()
	})
	// The flow runtime is the only place that knows the session, the Team
	// bindings and how to persist a Team turn, so it is the Team tool's
	// executor. It is built after the tool registry, hence the late wiring.
	teamTool.SetRunner(flowRuntime)
	// The Team tool needs the same catalog for a different reason: it stamps the
	// callee's lifecycle onto the queued task, so the executor can tell "second
	// instance of an isolated Team" from "second task for a shared one".
	teamTool.SetCatalog(flowRuntime)
	listTeamsTool.SetCatalog(flowRuntime)
	teamSessionTool.SetCatalog(flowRuntime)
	teamSessionTool.SetCloser(flowRuntime)
	// The flow runtime owns the wake-up records: it is what can append the
	// events, read the session back after a restart, and start the turn. The
	// tools only translate a model call into a request.
	scheduleWakeupTool.SetScheduler(flowRuntime)
	cancelWakeupTool.SetScheduler(flowRuntime)
	// Recovery needs the list of sessions that might still owe a wake-up. The
	// flow package deliberately does not know the sessions directory, so the
	// app layer supplies it.
	flowRuntime.SetSessionLister(func(listCtx context.Context) ([]string, error) {
		// Only what could still owe a wake-up: a running turn, a person who has not
		// answered, a turn a previous process left unfinished. Everything else is
		// history and is read when someone opens it.
		sessions, err := sessionlist.ListPending(files, sessionlist.SessionsDir)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(sessions))
		for _, session := range sessions {
			ids = append(ids, session.ID)
		}
		return ids, nil
	})
	// A finished Team call enters the conversation that made it as a tool
	// result. The flow needs the store directly: the caller's transcript is the
	// only place the answer belongs.
	flowRuntime.SetTranscriptStore(transcriptStore)
	flowRuntime.SetTaskStore(taskStore)
	// The flow closes the caller's todo items a finished Team result reports as
	// done. Same shared store the State tool and the Spawn/Team paths write
	// through, so both sides read the same instance directory.
	flowRuntime.SetStateStore(stateStore)
	// A recall deletes the checkpoints its turn left behind; a checkpoint holds
	// that turn's messages, and leaving it would let a resume bring the recalled
	// turn back to the model.
	flowRuntime.SetCheckpointStore(checkpointStore)
	// The store records what a durable task is doing; only the executor can stop
	// it. Without this handle a session cancel leaves its async Tools running.
	flowRuntime.SetTaskControl(taskRunner)
	flowRuntime.SetMediaStore(mediaStore)
	// P0 mailbox dispatch: the entry team's activate hands the work to a
	// background team and the FlowTurn ends immediately. When that team
	// finishes, the result is posted to the entry team's inbox and the
	// session is woken so the entry team can act on it. The wake runs in
	// its own goroutine — the dispatch goroutine must not block on a whole
	// turn — and logs, never panics, on failure.
	flowRuntime.SetAsyncDispatch(true)
	// Event idempotency lives in the workspace, which the flow package does not
	// know about: the consumed log is wired in here, next to the file store
	// everything else under .agents/data is read through.
	flowRuntime.SetEventDedupe(flow.NewFileEventDedupe(files))
	// Cron data (leader.lock, state.json, claims/) lives under .agents/data in
	// the workspace root, which the flow package does not know.
	flowRuntime.SetCronRoot(workspaceRoot)
	flowRuntime.SetWaker(func(sessionID string) {
		go func() {
			if _, err := flowRuntime.ResumeForMailbox(context.Background(), sessionID); err != nil {
				execLogger.Error("resume for mailbox", map[string]any{
					"flow_session_id": sessionID,
					"error":           err.Error(),
				})
			}
		}()
	})
	// The wake-up loop is started only when this process actually owes a
	// timer: recovered records with a deadline, or a registration made later.
	// A process with nothing to wait for holds no goroutine for it.
	//
	// Recovery runs before the loop so an overdue wake-up survives a restart:
	// the record is in the event stream, and this is the process that reads it
	// back.
	if pending := flowRuntime.RecoverWakeups(ctx); pending > 0 {
		flowRuntime.StartWakeupSchedulerAsync()
	}
	// The cron scheduler elects a workspace leader itself; a process that does
	// not win the lock returns immediately and serves only requests.
	flowRuntime.StartCronSchedulerAsync()
	onTaskDone := func(doneCtx context.Context, task types.ToolTask) {
		if task.ToolName == agent.TeamRunToolName {
			// The startup re-scan replays every terminal task so an answer
			// finished just before a restart is not lost. Past this window the
			// replay is noise: the conversation has moved on, or the session is
			// long gone and would sit in "still running" until the wait limit.
			if !teamResultReplayable(task) {
				return
			}
			// The caller already returned a handle to the model and its loop
			// ended; the answer re-enters as a tool result and runs the loop
			// again. Failures here are logged, never panic: the task record
			// keeps the answer for a later turn.
			signal := teamResultSignal(task)
			if err := flowRuntime.ResumeForToolResult(doneCtx, task.FlowSessionID, signal); err != nil {
				execLogger.Error("resume for team result", map[string]any{
					"flow_session_id": task.FlowSessionID,
					"task_id":         task.ID,
					"error":           err.Error(),
				})
			}
			return
		}
		if task.ToolName == agent.SpawnChildToolName {
			// Spawned children deliver their results through Collect handles
			// (durable task store), not through the Flow waiting-tool wake-up:
			// the parent keeps running or has already finished its turn.
			return
		}
		if task.FlowSessionID == "" {
			return
		}
		// The callback signature carries no error, so the wake-up logs its
		// own failure; the returned error exists for tests and for callers
		// that can act on it.
		_ = wakeFlowOnToolTaskDone(doneCtx, flowRuntime, execLogger, task)
	}
	taskRunner.SetCompletionHandler(onTaskDone)
	// A previous process may have completed a durable task before this
	// runtime installed its callback. Re-scan terminal tasks on startup.
	//
	// The replay is bounded: onTaskDone can resume a session, and a long-lived
	// store accumulates terminal tasks, so launching one goroutine per task
	// turned a restart into a burst of concurrent turns. A small worker pool
	// keeps the replay off the startup path's critical section while staying
	// within what the store and the model provider can absorb.
	if tasks, listErr := taskStore.List(ctx); listErr == nil {
		replay := make([]types.ToolTask, 0, len(tasks))
		for _, task := range tasks {
			if task.Status == types.ToolTaskCompleted ||
				task.Status == types.ToolTaskFailed ||
				task.Status == types.ToolTaskCancelled {
				if task.ToolName == agent.TeamRunToolName && !teamResultReplayable(task) {
					continue
				}
				replay = append(replay, task)
			}
		}
		if len(replay) > 0 {
			go replayTerminalTasks(replay, onTaskDone)
		}
	}
	// Recover starts queued tasks right away and marks interrupted ones failed:
	// running it before the wiring above sends a recovered TeamRun to a Team
	// tool without its runner, which ends the task as "Team tool is not
	// configured" instead of doing the work.
	if err := taskRunner.Recover(ctx); err != nil {
		return nil, err
	}

	cleaner := &agent.SessionCleaner{
		Files:       files,
		Checkpoints: checkpointStore,
		Transcripts: transcriptStore,
		Tasks:       taskStore,
	}
	return &RuntimeBundle{
		Files:           files,
		Flow:            flowRuntime,
		Definitions:     definitions,
		ToolExecutor:    toolExecutor,
		Sessions:        sessionWriter,
		Tasks:           taskStore,
		TaskControl:     taskRunner,
		CleanSession:    cleaner.CleanSession,
		DefinitionStore: store,
		ReloadDefinitions: func(ctx context.Context) (*types.Definitions, error) {
			loaded, err := reloadDefinitions(store)(ctx)
			if err == nil {
				flowRuntime.SignalCronReload()
			}
			return loaded, err
		},
		KnowledgeDigest: knowledgeDigest,
		MCP:             mcpAdapter,
		Workspace:       workspaceService,
	}, nil
}

// Close releases everything the bundle owns that outlives a turn. Today that
// is only the MCP servers, and it matters: a stdio MCP server is a child
// process, and a heron run that exits without closing them leaves the servers
// (and whatever they forked) running.
// webAPIKeyEnv 是 web 工具 API Key 的环境变量名，与 internal/config 的
// webAPIKeyEnv 同名同义（那边管「进程环境变量」这一级，这里管 env 段这一级）。
const webAPIKeyEnv = "WEB_SEARCH_API_KEY"

// resolveWebAPIKey 决定 web 工具最终使用的 API Key，三级优先级：
//  1. settings.json 的 web.api_key 明文；
//  2. 进程环境变量 WEB_SEARCH_API_KEY；
//  3. settings.json env 段的 WEB_SEARCH_API_KEY。
//
// 前两级已由 config.LoadWebSettings 填进 definitions.Web.APIKey，这里只需要补
// 第三级：env 段的语义是「注入子进程」，而 WebSearch / WebFetch 是同进程内的
// 工具，读不到子进程环境，所以写在 env 段里的 key 必须在这里显式抬上来才生效。

// derivedRecoverySource answers the batch recovery question from the session
// index's persisted session_state, so a list of sessions does not replay every
// log; sessions without a usable derived row fall back to the runtime's fold.
type derivedRecoverySource struct {
	files storage.FileStore
}

func (s derivedRecoverySource) RecoveryFlags(sessionIDs []string) map[string]types.RecoveryFlag {
	rows := sessionlist.SessionStatesFor(s.files, sessionIDs)
	out := make(map[string]types.RecoveryFlag, len(rows))
	for id, row := range rows {
		out[id] = types.RecoveryFlag{Interrupted: row.Interrupted, Count: row.RecoveryCount}
	}
	return out
}
