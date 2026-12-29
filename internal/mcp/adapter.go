package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	// DefaultStartTimeout bounds one server's handshake: spawn the child,
	// initialize, discover tools.
	DefaultStartTimeout = 30 * time.Second
	// DefaultCallTimeout bounds one tools/call when neither the server entry
	// nor the caller sets a shorter deadline. It is generous because a tool
	// behind MCP can wrap a browser session, a query or a build whose cost the
	// engine cannot know; a deployment narrows it per server with timeout_ms.
	DefaultCallTimeout = 30 * time.Minute
	// DefaultYieldTimeout is how long a synchronous tools/call waits before the
	// call is handed to a background task and the model gets a handle. The call
	// keeps running; only the waiting stops.
	DefaultYieldTimeout = 2 * time.Minute
	// DefaultReconnectAttempts bounds restarts of a dead stdio server. Three
	// covers a crash plus a reload; more than that is a loop the operator should
	// see as a failure rather than as a slow recovery.
	DefaultReconnectAttempts = 3
)

// Transports this implementation supports.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// MCPServer is one MCP server as configured.
type MCPServer struct {
	Name      string
	Transport string // stdio | http
	Command   string
	Args      []string
	URL       string
	Headers   map[string]string
	Env       map[string]string
	// Timeout bounds one tools/call on this server. Zero falls back to
	// Options.CallTimeout / DefaultCallTimeout.
	Timeout time.Duration
	// Yield is how long a synchronous call waits before it is handed to a
	// background task. Zero uses DefaultYieldTimeout; negative disables the
	// hand-off (the call blocks until Timeout).
	Yield time.Duration
	// Idle cancels a call that produced neither a response nor a progress
	// notification for this long. Zero leaves only Timeout in force.
	Idle time.Duration
}

// yieldTimeout is the effective hand-off window; zero means disabled.
func (s MCPServer) yieldTimeout() time.Duration {
	if s.Yield < 0 {
		return 0
	}
	if s.Yield > 0 {
		return s.Yield
	}
	return DefaultYieldTimeout
}

// ServerFromConfig converts the persisted config shape. It exists so the JSON
// tags and defaults of the config live in one place and the adapter can assume
// a validated value.
func ServerFromConfig(cfg types.MCPServerConfig) MCPServer {
	return MCPServer{
		Name:      cfg.Name,
		Transport: cfg.Transport,
		Command:   cfg.Command,
		Args:      cfg.Args,
		URL:       cfg.URL,
		Headers:   cfg.Headers,
		Env:       cfg.Env,
		Timeout:   time.Duration(cfg.TimeoutMs) * time.Millisecond,
		Yield:     time.Duration(cfg.YieldTimeMs) * time.Millisecond,
		Idle:      time.Duration(cfg.IdleTimeoutMs) * time.Millisecond,
	}
}

// Options tunes connection handling. Zero values fall back to the defaults
// above, so `Options{}` is a valid configuration.
type Options struct {
	// StartTimeout bounds the handshake for one server.
	StartTimeout time.Duration
	// CallTimeout bounds one tools/call for servers that declare no timeout of
	// their own. A shorter caller deadline still wins.
	CallTimeout time.Duration
	// HTTPClient is used by the http transport. Nil uses http.DefaultClient.
	HTTPClient *http.Client
	// GlobalEnv 是引擎级全局环境变量，以最低优先级注入每个 stdio server 子进程。
	GlobalEnv map[string]string
	// ReconnectAttempts bounds restarts of a dead stdio server. Zero uses the
	// default; negative disables reconnection.
	ReconnectAttempts int
	// OnProgress is called when a server reports progress for a tools/call that
	// is still running (notifications/progress). Diagnostic only: it makes a
	// long MCP call observable without changing its result.
	OnProgress func(server, tool string, progress, total float64, message string)
	// Background, when set, turns a call that outlives the server's yield window
	// into a durable background task and returns its handle instead of blocking.
	// Nil keeps every call synchronous.
	Background BackgroundFunc
	// MediaStore persists image blocks returned by tools so they can reach a
	// model as stored references. Nil drops image blocks and notes that in the
	// result text.
	MediaStore types.MediaStore
}

// BackgroundFunc runs one MCP tool call as a durable background task and waits
// up to yield for it to finish. It returns the finished result when the call
// completed in time, or the task id with a nil result while it is still
// running.
type BackgroundFunc func(ctx context.Context, name string, args map[string]any, yield time.Duration) (*types.ToolResult, string, error)

// directExecutionArg marks the inner execution of a call that was handed to a
// background task: the task runner re-enters CallTool with it so that call runs
// directly instead of yielding a second task.
const directExecutionArg = "__heron_mcp_direct"

// WithDirectExecution returns a copy of args marked for the background task's
// inner execution. The marker is consumed by CallTool and never reaches the
// MCP server.
func WithDirectExecution(args map[string]any) map[string]any {
	out := make(map[string]any, len(args)+1)
	for key, value := range args {
		out[key] = value
	}
	out[directExecutionArg] = true
	return out
}

// consumeDirectExecution strips the marker (if present) from args and reports
// whether this call is the inner half of a background task.
func consumeDirectExecution(args map[string]any) (map[string]any, bool) {
	if args == nil {
		return nil, false
	}
	raw, present := args[directExecutionArg]
	if !present {
		return args, false
	}
	flag, _ := raw.(bool)
	clean := make(map[string]any, len(args))
	for key, value := range args {
		if key == directExecutionArg {
			continue
		}
		clean[key] = value
	}
	return clean, flag
}

func (o Options) startTimeout() time.Duration {
	if o.StartTimeout > 0 {
		return o.StartTimeout
	}
	return DefaultStartTimeout
}

func (o Options) callTimeout() time.Duration {
	if o.CallTimeout > 0 {
		return o.CallTimeout
	}
	return DefaultCallTimeout
}

// reconnectAttempts bounds how many times a dead stdio server is restarted
// before the connection is left failing. Zero falls back to the default; a
// negative value disables reconnection.
func (o Options) reconnectAttempts() int {
	if o.ReconnectAttempts != 0 {
		return o.ReconnectAttempts
	}
	return DefaultReconnectAttempts
}

// toolRef remembers which server serves a tool.
type toolRef struct {
	server string
	def    ToolDefinition
}

type connection struct {
	cfg    MCPServer
	client *Client
}

// MCPAdapter owns the set of live MCP connections and the tool names they
// provide.
//
// It is the Extension half of the MCP design (04E): the engine's Core owns
// tool schema, permissions and turn association, and everything here is
// connection lifecycle, discovery and result conversion. The adapter is safe
// for concurrent use — a Team may run several agents that call the same MCP
// tool at once.
type MCPAdapter struct {
	opts Options

	mu     sync.RWMutex
	conns  map[string]*connection
	order  []string
	index  map[string]toolRef
	issues []string
}

// NewMCPAdapter builds an empty adapter. Nothing is connected until Connect or
// ConnectConfigs is called.
func NewMCPAdapter(opts Options) *MCPAdapter {
	return &MCPAdapter{
		opts:  opts,
		conns: make(map[string]*connection),
		index: make(map[string]toolRef),
	}
}

// Connect brings one server up: start the transport, complete the handshake
// and discover its tools.
//
// On any failure nothing is registered and the transport is closed, so a
// server that fails to start costs nothing but the error returned.
func (a *MCPAdapter) Connect(ctx context.Context, server MCPServer) error {
	if a == nil {
		return errors.New("mcp adapter: not initialised")
	}
	if err := validateServer(server); err != nil {
		return err
	}
	transport, err := a.newTransport(server)
	if err != nil {
		return err
	}
	client := NewClient(server.Name, transport)
	client.SetMediaStore(a.opts.MediaStore)
	// list_changed arrives on the transport read loop, so the callback only
	// hands the refresh to a goroutine with its own deadline; doing I/O there
	// would deadlock the loop.
	client.SetToolsChangedHandler(func() {
		go a.refreshServerTools(server.Name, client)
	})
	client.SetReconnectedHandler(func() {
		a.mu.Lock()
		a.reindex()
		a.mu.Unlock()
	})
	// A stdio server is a child process and can die on its own. Only stdio gets
	// a factory: an HTTP endpoint is not restarted by us, and re-running the
	// handshake against a healthy server would be pointless work.
	if strings.EqualFold(strings.TrimSpace(server.Transport), TransportStdio) ||
		strings.TrimSpace(server.Transport) == "" {
		cfg := server
		client.EnableReconnect(func(ctx context.Context) (Transport, error) {
			return a.newTransport(cfg)
		}, a.opts.reconnectAttempts())
	}
	startCtx, cancel := withTimeout(ctx, a.opts.startTimeout())
	defer cancel()
	if err := client.Connect(startCtx); err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if previous, exists := a.conns[server.Name]; exists && previous != nil {
		// Reconnecting a name that is already live must not leak the previous
		// child: it is closed before the new one is installed.
		_ = previous.client.Close()
	} else {
		a.order = append(a.order, server.Name)
	}
	a.conns[server.Name] = &connection{cfg: server, client: client}
	a.reindex()
	return nil
}

// ConnectConfigs connects every configured server.
//
// One broken server does not stop the others: each failure is collected and
// returned together, with the server name attached, so the caller can report
// all of them instead of discovering them one restart at a time.
func (a *MCPAdapter) ConnectConfigs(ctx context.Context, configs []types.MCPServerConfig) error {
	if a == nil {
		return errors.New("mcp adapter: not initialised")
	}
	var errs []error
	for _, cfg := range configs {
		if err := a.Connect(ctx, ServerFromConfig(cfg)); err != nil {
			errs = append(errs, fmt.Errorf("mcp server %q: %w", cfg.Name, err))
		}
	}
	return errors.Join(errs...)
}

// validateServer rejects a config that cannot work before anything is spawned.
func validateServer(server MCPServer) error {
	if strings.TrimSpace(server.Name) == "" {
		return errors.New("mcp server: name is required")
	}
	switch strings.ToLower(strings.TrimSpace(server.Transport)) {
	case "", TransportStdio:
		if strings.TrimSpace(server.Command) == "" {
			return fmt.Errorf("mcp server %q: transport %q requires a command", server.Name, TransportStdio)
		}
	case TransportHTTP:
		if strings.TrimSpace(server.URL) == "" {
			return fmt.Errorf("mcp server %q: transport %q requires a url", server.Name, TransportHTTP)
		}
	case "sse":
		// Named explicitly because it looks plausible: the older MCP
		// transports list reads "stdio | sse | http". The SSE transport — a
		// long-lived GET event stream plus a separate POST endpoint — is not
		// implemented, and silently treating it as http would produce a
		// connection that never works.
		return fmt.Errorf("mcp server %q: transport %q is not supported; use %q (streamable HTTP)",
			server.Name, "sse", TransportHTTP)
	default:
		return fmt.Errorf("mcp server %q: unknown transport %q; supported: %s, %s",
			server.Name, server.Transport, TransportStdio, TransportHTTP)
	}
	return nil
}

func (a *MCPAdapter) newTransport(server MCPServer) (Transport, error) {
	switch strings.ToLower(strings.TrimSpace(server.Transport)) {
	case TransportHTTP:
		return NewHTTPTransport(server.URL, server.Headers, a.opts.HTTPClient), nil
	default:
		return NewStdioTransport(server.Command, server.Args, server.Env, a.opts.GlobalEnv), nil
	}
}

// RefreshTools re-reads one server's tool list and reinstalls its tools in the
// index, bypassing the client-side cache when refresh is true. The tools list
// of other servers is untouched.
func (a *MCPAdapter) RefreshTools(ctx context.Context, server string, refresh bool) error {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	conn := a.conns[server]
	a.mu.RUnlock()
	if conn == nil || conn.client == nil {
		return fmt.Errorf("mcp server %q: not connected", server)
	}
	if err := conn.client.RefreshTools(ctx, refresh); err != nil {
		return err
	}
	a.mu.Lock()
	a.reindex()
	a.mu.Unlock()
	return nil
}

// refreshServerTools refreshes one server's tools after a list_changed
// notification. A failure keeps the previous list; the error is logged and
// nothing is cleared.
func (a *MCPAdapter) refreshServerTools(name string, client *Client) {
	if a == nil || client == nil {
		return
	}
	a.mu.RLock()
	conn := a.conns[name]
	a.mu.RUnlock()
	if conn == nil || conn.client != client {
		return
	}
	ctx, cancel := withTimeout(context.Background(), a.opts.callTimeout())
	defer cancel()
	if err := a.RefreshTools(ctx, name, true); err != nil {
		logging.Warn("mcp tools refresh failed", map[string]any{"server": name, "error": err.Error()})
	}
}

// Disconnect closes one server and forgets its tools.
func (a *MCPAdapter) Disconnect(name string) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	conn, ok := a.conns[name]
	delete(a.conns, name)
	if ok {
		for i, existing := range a.order {
			if existing == name {
				a.order = append(a.order[:i], a.order[i+1:]...)
				break
			}
		}
	}
	a.reindex()
	a.mu.Unlock()
	if !ok || conn == nil {
		return nil
	}
	return conn.client.Close()
}

// Close disconnects every server. It is the shutdown path: without it a stdio
// server outlives the process that started it.
func (a *MCPAdapter) Close() error {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	names := append([]string(nil), a.order...)
	a.mu.RUnlock()
	var errs []error
	for _, name := range names {
		if err := a.Disconnect(name); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ListServers returns the connected server names in connection order.
func (a *MCPAdapter) ListServers() []string {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]string(nil), a.order...)
}

// Tools returns every discovered tool across all servers.
func (a *MCPAdapter) Tools() []ToolDefinition {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	tools := make([]ToolDefinition, 0, len(a.index))
	for _, name := range a.order {
		conn := a.conns[name]
		if conn == nil {
			continue
		}
		tools = append(tools, conn.client.Tools()...)
	}
	return tools
}

// HasTool reports whether a tool name is currently served.
func (a *MCPAdapter) HasTool(name string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	_, ok := a.index[name]
	return ok
}

// ServerForTool returns the server providing a tool, or "" if none does.
func (a *MCPAdapter) ServerForTool(name string) string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.index[name].server
}

// ToolSchemas returns schemas for the named tools.
//
// A name may be either a tool name or a server name; a server name expands to
// every tool that server provides. Both forms are accepted because a
// configuration author writing `tools.mcp: ["github"]` is naming the server
// they just configured, and rejecting that in favour of listing each tool
// would be a needless trap. Unknown names are skipped rather than invented.
func (a *MCPAdapter) ToolSchemas(names []string) []types.JSONSchema {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	schemas := make([]types.JSONSchema, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, ok := a.conns[name]; ok {
			conn := a.conns[name]
			if conn == nil {
				continue
			}
			for _, def := range conn.client.Tools() {
				if _, dup := seen[def.Name]; dup {
					continue
				}
				seen[def.Name] = struct{}{}
				schemas = append(schemas, def.Schema())
			}
			continue
		}
		ref, ok := a.index[name]
		if !ok {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		schemas = append(schemas, ref.def.Schema())
	}
	return schemas
}

// CallTool routes a call to the server that provides it.
//
// A tool nobody provides is a failed ToolResult, not an error: the model is
// the one that asked, and it needs to be told, in the same channel every other
// tool failure arrives on, that the tool is not available. A tool that exists
// but fails on the wire returns an error, which the executor turns into the
// same shape.
func (a *MCPAdapter) CallTool(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	if a == nil {
		return &types.ToolResult{Success: false, Error: "MCP is not configured"}, nil
	}
	a.mu.RLock()
	ref, ok := a.index[name]
	conn := a.conns[ref.server]
	a.mu.RUnlock()
	if !ok || conn == nil {
		return &types.ToolResult{
			Success: false,
			Error: fmt.Sprintf("MCP tool %q is not available; check the mcp section of .agents/settings.json "+
				"and that the agent lists it under tools.mcp", name),
		}, nil
	}
	args, inner := consumeDirectExecution(args)
	if inner || a.opts.Background == nil || conn.cfg.yieldTimeout() == 0 {
		return a.callToolDirect(ctx, ref, conn, name, args)
	}
	yield := conn.cfg.yieldTimeout()
	result, taskID, err := a.opts.Background(ctx, name, args, yield)
	if err != nil {
		return nil, fmt.Errorf("MCP tool %q on server %q: %w", name, ref.server, err)
	}
	if result != nil {
		return result, nil
	}
	return runningMCPReceipt(name, ref.server, taskID, yield), nil
}

// callToolDirect executes one tools/call: wall-clock timeout, optional idle
// watchdog (nothing answers and no progress arrives for Idle), and progress
// forwarded to Options.OnProgress.
func (a *MCPAdapter) callToolDirect(ctx context.Context, ref toolRef, conn *connection, name string, args map[string]any) (*types.ToolResult, error) {
	timeout := a.opts.callTimeout()
	if conn.cfg.Timeout > 0 {
		timeout = conn.cfg.Timeout
	}
	callCtx, cancel := withTimeout(ctx, timeout)
	defer cancel()

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	var idleExceeded atomic.Bool
	if idle := conn.cfg.Idle; idle > 0 {
		idleCtx, cancelIdle := context.WithCancel(callCtx)
		defer cancelIdle()
		callCtx = idleCtx
		interval := idle / 4
		if interval < 50*time.Millisecond {
			interval = 50 * time.Millisecond
		}
		if interval > 5*time.Second {
			interval = 5 * time.Second
		}
		go func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-idleCtx.Done():
					return
				case <-ticker.C:
					if time.Since(time.Unix(0, lastActivity.Load())) >= idle {
						idleExceeded.Store(true)
						cancelIdle()
						return
					}
				}
			}
		}()
	}

	onProgress := func(progress, total float64, message string) {
		lastActivity.Store(time.Now().UnixNano())
		if a.opts.OnProgress != nil {
			a.opts.OnProgress(ref.server, name, progress, total, message)
		}
	}
	result, err := conn.client.CallToolWithProgress(callCtx, name, args, onProgress)
	if err != nil {
		if idleExceeded.Load() {
			return nil, fmt.Errorf("MCP tool %q on server %q: no response or progress for %s: %w",
				name, ref.server, conn.cfg.Idle, err)
		}
		return nil, fmt.Errorf("MCP tool %q on server %q: %w", name, ref.server, err)
	}
	return result, nil
}

// runningMCPReceipt is what the model sees when a call outlived the synchronous
// yield window: the call is still running as a background task and its result
// is collected later instead of lost.
func runningMCPReceipt(name, server, taskID string, yield time.Duration) *types.ToolResult {
	return &types.ToolResult{
		Success: true,
		Content: fmt.Sprintf(
			"MCP tool %q is still running after %s. It continues in the background as task %q: "+
				"wait for its result with Collect(handles=[%q], wait_ms=...) or continue other work and collect it later; "+
				"the result stays in the durable task store.",
			name, yield, taskID, taskID),
		Metadata: map[string]any{
			"status":  "running",
			"task_id": taskID,
			"server":  server,
		},
	}
}

// Issues returns the non-fatal problems found while connecting, currently only
// tool-name collisions between servers. Collisions are reported rather than
// resolved silently: two servers claiming one tool name means whichever the
// model calls, one of them will not answer, and the operator needs to know.
func (a *MCPAdapter) Issues() []string {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]string(nil), a.issues...)
}

// reindex rebuilds the tool-name -> server map. It must be called with the
// write lock held.
//
// Iteration follows connection order, which is configuration order, so the
// winner of a collision is deterministic rather than whichever server
// happened to answer first.
func (a *MCPAdapter) reindex() {
	index := make(map[string]toolRef, len(a.index))
	issues := make([]string, 0)
	for _, name := range a.order {
		conn := a.conns[name]
		if conn == nil {
			continue
		}
		for _, def := range conn.client.Tools() {
			if existing, exists := index[def.Name]; exists {
				issues = append(issues, fmt.Sprintf(
					"MCP tool %q is provided by %q and %q; only %q is callable",
					def.Name, existing.server, name, existing.server))
				continue
			}
			index[def.Name] = toolRef{server: name, def: def}
		}
	}
	a.index = index
	a.issues = issues
}

// withTimeout applies timeout to ctx. context.WithTimeout keeps whichever
// deadline is earlier, so a caller that already bounded the work more tightly
// keeps its own bound while a longer server timeout still applies.
func withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}
