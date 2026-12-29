package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// clientName identifies this engine in the MCP handshake. Servers use it for
// logging and for capability negotiation, so it is a fixed product name rather
// than something the config can rename.
const clientName = "heron-engine"

// maxToolPages bounds tools/list pagination. A server that keeps returning a
// cursor forever would otherwise hang the handshake.
const maxToolPages = 100

// Image blocks arrive inline as base64, so they are capped and stored as media
// references before the result reaches a task record, a checkpoint or a model
// request.
const (
	// MaxToolImageBytes bounds one stored image returned by a tool call.
	MaxToolImageBytes = 5 << 20
	// MaxToolImagesPerResult bounds the images kept from one tool result; any
	// beyond it are dropped and noted in the result text.
	MaxToolImagesPerResult = 4
)

// ToolDefinition is one tool as an MCP server describes it.
type ToolDefinition struct {
	// Server is the name of the MCP server that provides the tool. It is what
	// CallTool routes on and what a tool result reports back.
	Server      string
	Name        string
	Description string
	// InputSchema is the raw JSON Schema from the server. It is kept verbatim
	// because the engine's own schema type is a lossy projection; the server's
	// copy is what the arguments are eventually validated against.
	InputSchema map[string]any
}

// Client is one connection to one MCP server.
//
// A Client is safe for concurrent use: concurrent tools/call requests are
// identified by their JSON-RPC id and demultiplexed by the transport.
type Client struct {
	name      string
	transport Transport

	// reconnect rebuilds the transport when the server died, and
	// reconnectAttempts bounds how many times Connect is retried. Nil / zero
	// keeps the previous behaviour: report the failure and stay down.
	reconnect         func(ctx context.Context) (Transport, error)
	reconnectAttempts int
	reconnectMu       sync.Mutex

	nextID  atomic.Int64
	mu      sync.RWMutex
	tools   []ToolDefinition
	server  ServerInfo
	version string
	// toolsStale is set by notifications/tools/list_changed and cleared when
	// a fetch commits. toolsExpires is the server-supplied ttlMs deadline;
	// zero means "never expires" and invalidation relies on list_changed,
	// reconnect or an explicit refresh. transportGen guards tool-list writes:
	// a fetch that started before a notification or a reconnect must not
	// overwrite the newer list.
	toolsStale     bool
	toolsExpires   time.Time
	transportGen   uint64
	onToolsChanged func()
	onReconnected  func()
	// mediaStore persists image blocks returned by tools. Nil drops them with
	// a note in the result text.
	mediaStore types.MediaStore

	// progress maps a tools/call progressToken to the callback waiting for it.
	// notifications/progress arrives on the transport without a request id, so
	// the token is the only way to route it back to the call that asked.
	progressMu  sync.Mutex
	progress    map[string]func(progress, total float64, message string)
	progressSeq atomic.Int64
}

// ServerInfo is what a server reports about itself in the handshake. It is
// diagnostic only — nothing in the engine branches on it.
type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// NewClient builds a client for a server. The transport is started by Connect,
// not here, so a caller that fails to connect never owns a running child.
func NewClient(name string, transport Transport) *Client {
	return &Client{name: name, transport: transport}
}

// SetMediaStore lets a client persist image blocks returned by tool calls.
// Without a store the image blocks are dropped and the result text says so.
func (c *Client) SetMediaStore(store types.MediaStore) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.mediaStore = store
	c.mu.Unlock()
}

// EnableReconnect lets the client rebuild its transport when the server dies.
//
// A stdio MCP server is a child process: it can crash, be OOM-killed, or exit
// after a config reload. Without this the adapter still believes the connection
// is up and every later call fails with "server exited" until the whole engine
// restarts — from the user's side a tool silently disappears mid-session.
//
// attempts <= 0 keeps the previous behaviour (no reconnection).
func (c *Client) EnableReconnect(factory func(ctx context.Context) (Transport, error), attempts int) {
	if c == nil || factory == nil || attempts <= 0 {
		return
	}
	c.reconnect = factory
	c.reconnectAttempts = attempts
}

// Connect starts the transport and completes the handshake: initialize,
// notifications/initialized, then tool discovery.
//
// A partially connected client is never returned usable: if any step fails the
// transport is closed before Connect returns, which is what keeps a failed
// stdio server from leaving a child process behind.
func (c *Client) Connect(ctx context.Context) error {
	if c == nil || c.transport == nil {
		return errors.New("mcp client: no transport")
	}
	c.bindNotifications(c.transport)
	if err := c.transport.Start(ctx); err != nil {
		return err
	}
	if err := c.handshake(ctx); err != nil {
		_ = c.transport.Close()
		return err
	}
	return nil
}

func (c *Client) handshake(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": true},
		},
		"clientInfo": map[string]any{"name": clientName},
	}
	res, err := c.call(ctx, "initialize", params)
	if err != nil {
		return fmt.Errorf("mcp server %q: initialize: %w", c.name, err)
	}
	var init struct {
		ProtocolVersion string     `json:"protocolVersion"`
		ServerInfo      ServerInfo `json:"serverInfo"`
	}
	if err := json.Unmarshal(res.Result, &init); err != nil {
		return fmt.Errorf("mcp server %q: decode initialize result: %w", c.name, err)
	}
	c.mu.Lock()
	c.server = init.ServerInfo
	c.version = init.ProtocolVersion
	c.mu.Unlock()

	// notifications/initialized completes the handshake. Best-effort: a server
	// that ignores it still has to answer tools/list, and failing the whole
	// connection over an acknowledgement would be a poor trade.
	_ = c.transport.Notify(ctx, Notification{JSONRPC: jsonrpcVersion, Method: "notifications/initialized"})

	tools, ttl, err := c.listTools(ctx)
	if err != nil {
		return fmt.Errorf("mcp server %q: tools/list: %w", c.name, err)
	}
	c.mu.Lock()
	c.tools = tools
	c.toolsStale = false
	c.transportGen++
	if ttl > 0 {
		c.toolsExpires = time.Now().Add(ttl)
	} else {
		c.toolsExpires = time.Time{}
	}
	c.mu.Unlock()
	return nil
}

// SetToolsChangedHandler installs the callback for
// notifications/tools/list_changed. It is invoked from the transport's read
// loop, so the handler must not perform any transport I/O; it is expected to
// wake something else up (for example, start a goroutine).
func (c *Client) SetToolsChangedHandler(handler func()) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.onToolsChanged = handler
	c.mu.Unlock()
}

// SetReconnectedHandler installs the callback invoked after a reconnect
// finishes its handshake with a fresh tool list. It runs on the reconnecting
// caller's goroutine, not on a read loop.
func (c *Client) SetReconnectedHandler(handler func()) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.onReconnected = handler
	c.mu.Unlock()
}

// RefreshTools re-reads the tool list when the cache is stale or expired, or
// when refresh is true. A cache hit returns without any request. A failed
// fetch leaves the previous list in place; a fetch superseded by a newer
// generation (a list_changed notification or a reconnect) is discarded.
func (c *Client) RefreshTools(ctx context.Context, refresh bool) error {
	if c == nil || c.transport == nil {
		return errors.New("mcp client: not connected")
	}
	c.mu.RLock()
	gen := c.transportGen
	have := c.tools != nil
	stale := c.toolsStale
	expires := c.toolsExpires
	c.mu.RUnlock()
	if !refresh && have && !stale && (expires.IsZero() || time.Now().Before(expires)) {
		return nil
	}
	tools, ttl, err := c.listTools(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.transportGen != gen {
		return nil
	}
	c.tools = tools
	c.toolsStale = false
	c.transportGen++
	if ttl > 0 {
		c.toolsExpires = time.Now().Add(ttl)
	} else {
		c.toolsExpires = time.Time{}
	}
	return nil
}

// listTools walks tools/list to exhaustion, following cursors. It also
// returns the cache lifetime the server advertised (ttlMs, zero when absent).
func (c *Client) listTools(ctx context.Context) ([]ToolDefinition, time.Duration, error) {
	tools := make([]ToolDefinition, 0, 16)
	cursor := ""
	ttl := time.Duration(0)
	for page := 0; page < maxToolPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := c.call(ctx, "tools/list", params)
		if err != nil {
			return nil, 0, err
		}
		var pageResult struct {
			Tools      []mcpTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
			TTLMs      *int      `json:"ttlMs"`
		}
		if err := json.Unmarshal(res.Result, &pageResult); err != nil {
			return nil, 0, fmt.Errorf("decode tools/list result: %w", err)
		}
		if page == 0 && pageResult.TTLMs != nil && *pageResult.TTLMs > 0 {
			ttl = time.Duration(*pageResult.TTLMs) * time.Millisecond
		}
		for _, tool := range pageResult.Tools {
			if tool.Name == "" {
				continue
			}
			tools = append(tools, ToolDefinition{
				Server:      c.name,
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: tool.InputSchema,
			})
		}
		if pageResult.NextCursor == "" || len(pageResult.Tools) == 0 {
			return tools, ttl, nil
		}
		cursor = pageResult.NextCursor
	}
	return tools, 0, errors.New("tools/list did not finish within the page limit")
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Tools returns the tools discovered during Connect, in discovery order.
func (c *Client) Tools() []ToolDefinition {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]ToolDefinition(nil), c.tools...)
}

// ServerInfo returns what the server said about itself.
func (c *Client) ServerInfo() ServerInfo {
	if c == nil {
		return ServerInfo{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.server
}

// ProtocolVersion returns the revision the server negotiated.
func (c *Client) ProtocolVersion() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.version
}

// CallTool invokes tools/call and converts the MCP result into the engine's
// ToolResult.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (*types.ToolResult, error) {
	return c.CallToolWithProgress(ctx, name, args, nil)
}

// CallToolWithProgress sends tools/call and reports notifications/progress for
// that one request to onProgress. A per-request progress token is attached in
// params._meta per the MCP spec; a server that emits no progress simply never
// calls the handler. Concurrent calls each get their own token.
func (c *Client) CallToolWithProgress(
	ctx context.Context,
	name string,
	args map[string]any,
	onProgress func(progress, total float64, message string),
) (*types.ToolResult, error) {
	if c == nil || c.transport == nil {
		return nil, errors.New("mcp client: not connected")
	}
	if args == nil {
		args = map[string]any{}
	}
	params := map[string]any{"name": name, "arguments": args}
	if onProgress != nil {
		token := fmt.Sprintf("progress-%d", c.progressSeq.Add(1))
		params["_meta"] = map[string]any{"progressToken": token}
		c.progressMu.Lock()
		if c.progress == nil {
			c.progress = make(map[string]func(progress, total float64, message string))
		}
		c.progress[token] = onProgress
		c.progressMu.Unlock()
		defer func() {
			c.progressMu.Lock()
			delete(c.progress, token)
			c.progressMu.Unlock()
		}()
	}
	transport := c.currentTransport()
	res, err := c.send(ctx, transport, "tools/call", params)
	if err != nil && c.canReconnect() && isTransportGone(err) {
		if recErr := c.reconnectServer(ctx, transport); recErr != nil {
			return nil, fmt.Errorf("mcp server %q: %w (reconnect failed: %v)", c.name, err, recErr)
		}
		transport = c.currentTransport()
		res, err = c.send(ctx, transport, "tools/call", params)
	}
	if err != nil {
		return nil, err
	}
	var out callToolResult
	if err := json.Unmarshal(res.Result, &out); err != nil {
		return nil, fmt.Errorf("mcp server %q: decode tools/call result: %w", c.name, err)
	}
	return out.toToolResult(ctx, c.name, c.currentMediaStore()), nil
}

// bindNotifications routes server notifications from the transport to this
// client. Transports that have no server-initiated messages ignore it.
func (c *Client) bindNotifications(transport Transport) {
	if c == nil || transport == nil {
		return
	}
	receiver, ok := transport.(NotificationReceiver)
	if !ok {
		return
	}
	receiver.SetNotificationHandler(c.handleNotification)
}

// notificationProgress is the notifications/progress payload shape.
type notificationProgress struct {
	ProgressToken any     `json:"progressToken"`
	Progress      float64 `json:"progress"`
	Total         float64 `json:"total"`
	Message       string  `json:"message"`
}

func (c *Client) handleNotification(method string, params json.RawMessage) {
	// This runs on the transport's read loop, so nothing here may do I/O: no
	// tools/list, no write to the server. Only mark the cache stale, bump the
	// generation so in-flight fetches are discarded, and hand off to the
	// callback, which is expected to start a goroutine.
	if method == "notifications/tools/list_changed" {
		c.mu.Lock()
		c.toolsStale = true
		c.transportGen++
		handler := c.onToolsChanged
		c.mu.Unlock()
		if handler != nil {
			handler()
		}
		return
	}
	if method != "notifications/progress" {
		return
	}
	var note notificationProgress
	if err := json.Unmarshal(params, &note); err != nil {
		return
	}
	token := progressTokenString(note.ProgressToken)
	if token == "" {
		return
	}
	c.progressMu.Lock()
	callback := c.progress[token]
	c.progressMu.Unlock()
	if callback != nil {
		callback(note.Progress, note.Total, note.Message)
	}
}

// progressTokenString accepts both forms the spec allows (string or integer);
// the client sends strings, but a server may echo a numeric token.
func progressTokenString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		if typed == float64(int64(typed)) {
			return fmt.Sprintf("%d", int64(typed))
		}
		return fmt.Sprintf("%v", typed)
	case int64:
		return fmt.Sprintf("%d", typed)
	case int:
		return fmt.Sprintf("%d", typed)
	default:
		return ""
	}
}

// Close shuts the transport down. For a stdio server this reaps the child.
func (c *Client) Close() error {
	if c == nil || c.transport == nil {
		return nil
	}
	return c.transport.Close()
}

func (c *Client) call(ctx context.Context, method string, params any) (*Response, error) {
	return c.send(ctx, c.currentTransport(), method, params)
}

func (c *Client) send(ctx context.Context, transport Transport, method string, params any) (*Response, error) {
	if transport == nil {
		return nil, errors.New("mcp client: not connected")
	}
	raw, err := encodeParams(params)
	if err != nil {
		return nil, err
	}
	id := c.nextID.Add(1)
	return transport.Send(ctx, Request{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Method:  method,
		Params:  raw,
	})
}

func (c *Client) currentTransport() Transport {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.transport
}

func (c *Client) currentMediaStore() types.MediaStore {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.mediaStore
}

func (c *Client) canReconnect() bool {
	return c != nil && c.reconnect != nil && c.reconnectAttempts > 0
}

// reconnectServer rebuilds the transport and repeats the handshake, so the tool
// list reflects whatever the restarted server advertises now.
//
// failed is the transport the caller saw fail. If someone else already
// replaced it, this call has nothing to do: several concurrent tool calls hit
// the same dead child, and only one may restart it.
func (c *Client) reconnectServer(ctx context.Context, failed Transport) error {
	c.reconnectMu.Lock()
	defer c.reconnectMu.Unlock()

	if current := c.currentTransport(); current != failed {
		return nil
	}

	var lastErr error
	for attempt := 1; attempt <= c.reconnectAttempts; attempt++ {
		if attempt > 1 {
			backoff := time.Duration(attempt-1) * 200 * time.Millisecond
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
		}
		transport, err := c.reconnect(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		c.bindNotifications(transport)
		if err := transport.Start(ctx); err != nil {
			_ = transport.Close()
			lastErr = err
			continue
		}
		c.mu.Lock()
		c.transport = transport
		c.mu.Unlock()
		if err := c.handshake(ctx); err != nil {
			_ = transport.Close()
			lastErr = err
			continue
		}
		logging.Info("mcp server reconnected", map[string]any{
			"server": c.name, "attempt": attempt,
		})
		c.mu.RLock()
		handler := c.onReconnected
		c.mu.RUnlock()
		if handler != nil {
			handler()
		}
		return nil
	}
	return lastErr
}

// isTransportGone reports whether err means the child process (or the socket)
// is no longer there. Reconnecting is only right for this class of failure: a
// tool that returned an error answered fine.
func isTransportGone(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, marker := range []string{
		"exited",
		"broken pipe",
		"connection reset by peer",
		"use of closed network connection",
		"eof",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// callToolResult is the result member of a tools/call response.
type callToolResult struct {
	Content           []contentBlock `json:"content"`
	IsError           bool           `json:"isError"`
	StructuredContent any            `json:"structuredContent,omitempty"`
}

type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
	Resource *struct {
		URI      string `json:"uri"`
		MimeType string `json:"mimeType"`
		Text     string `json:"text"`
	} `json:"resource,omitempty"`
}

// toToolResult flattens an MCP result into the engine's shape.
//
// The content list is joined rather than kept structured: the engine hands a
// tool result to a model as text, and a model reading five text blocks reads
// exactly the same sentence whether they arrived as one string or five. A
// result flagged isError is moved into Error and its text cleared, because a
// failed call whose "content" also looks successful is how an agent ends up
// treating a stack trace as evidence.
//
// Image blocks are stored as media references instead of being inlined into
// the text: Content stays a model-facing string, and the runtime decides
// whether the selected model can see the images. Anything dropped on the way
// is noted in the text so the model knows something was omitted.
func (r callToolResult) toToolResult(ctx context.Context, server string, store types.MediaStore) *types.ToolResult {
	parts := make([]string, 0, len(r.Content))
	var imageBlocks []contentBlock
	for _, block := range r.Content {
		switch {
		case block.Type == "image":
			imageBlocks = append(imageBlocks, block)
		case block.Text != "":
			parts = append(parts, block.Text)
		case block.Resource != nil && block.Resource.Text != "":
			parts = append(parts, block.Resource.Text)
		}
	}
	var media []types.MediaAttachment
	if r.IsError {
		if len(imageBlocks) > 0 {
			parts = append(parts, fmt.Sprintf("[%d image(s) omitted from failed result]", len(imageBlocks)))
		}
	} else {
		var notes []string
		media, notes = storeToolImages(ctx, store, imageBlocks)
		parts = append(parts, notes...)
	}
	content := strings.Join(parts, "\n")
	if content == "" && r.StructuredContent != nil {
		if encoded, err := json.Marshal(r.StructuredContent); err == nil {
			content = string(encoded)
		}
	}
	result := &types.ToolResult{
		Success:  !r.IsError,
		Content:  content,
		Metadata: map[string]any{"mcp_server": server},
		Media:    media,
	}
	if r.IsError {
		result.Error = content
		if result.Error == "" {
			result.Error = "MCP tool reported an error without a message"
		}
		result.Content = ""
		result.Media = nil
	}
	return result
}

// storeToolImages persists the image blocks of one result as media references.
// It returns the stored attachments and the notes that tell the model about any
// image that could not be stored, so a missing image is visible in the result
// instead of silently gone.
func storeToolImages(ctx context.Context, store types.MediaStore, blocks []contentBlock) ([]types.MediaAttachment, []string) {
	if len(blocks) == 0 {
		return nil, nil
	}
	if store == nil {
		return nil, []string{"[image omitted: media storage is not configured]"}
	}
	media := make([]types.MediaAttachment, 0, len(blocks))
	var notes []string
	for index, block := range blocks {
		if len(media) >= MaxToolImagesPerResult {
			notes = append(notes, fmt.Sprintf("[%d image(s) omitted: at most %d are kept per tool result]",
				len(blocks)-index, MaxToolImagesPerResult))
			break
		}
		if block.Data == "" {
			notes = append(notes, "[image omitted: empty image data]")
			continue
		}
		if size := base64.StdEncoding.DecodedLen(len(block.Data)); size > MaxToolImageBytes {
			notes = append(notes, fmt.Sprintf("[image omitted: %d bytes exceeds the %d byte limit]", size, MaxToolImageBytes))
			continue
		}
		stored, err := store.Store(ctx, types.MediaAttachment{
			Kind:       "image",
			MIMEType:   block.MimeType,
			Name:       fmt.Sprintf("tool-image-%d", index+1),
			DataBase64: block.Data,
		})
		if err != nil {
			notes = append(notes, "[image omitted: "+err.Error()+"]")
			continue
		}
		media = append(media, stored)
	}
	if len(media) == 0 {
		return nil, notes
	}
	return media, notes
}
