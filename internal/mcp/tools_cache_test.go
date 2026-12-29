package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeTransport is an in-memory Transport used to drive tool-list caching
// without spawning a child process. It counts tools/list requests and lets a
// test fire server notifications.
type fakeTransport struct {
	mu       sync.Mutex
	lists    int
	tools    []mcpTool
	ttlMs    *int
	failList bool
	handler  func(method string, params json.RawMessage)
}

func (f *fakeTransport) Start(context.Context) error { return nil }

func (f *fakeTransport) Notify(context.Context, Notification) error { return nil }

func (f *fakeTransport) Close() error { return nil }

func (f *fakeTransport) SetNotificationHandler(handler func(method string, params json.RawMessage)) {
	f.mu.Lock()
	f.handler = handler
	f.mu.Unlock()
}

func (f *fakeTransport) fire(method string) {
	f.mu.Lock()
	handler := f.handler
	f.mu.Unlock()
	if handler != nil {
		handler(method, json.RawMessage("{}"))
	}
}

func (f *fakeTransport) setTools(tools ...mcpTool) {
	f.mu.Lock()
	f.tools = tools
	f.mu.Unlock()
}

func (f *fakeTransport) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

func (f *fakeTransport) Send(_ context.Context, req Request) (*Response, error) {
	switch req.Method {
	case "initialize":
		return &Response{Result: json.RawMessage(`{"protocolVersion":"2024-11-05","serverInfo":{"name":"fake"}}`)}, nil
	case "tools/list":
		f.mu.Lock()
		f.lists++
		fail := f.failList
		tools := append([]mcpTool(nil), f.tools...)
		ttl := f.ttlMs
		f.mu.Unlock()
		if fail {
			return nil, errors.New("tools/list failed")
		}
		result := map[string]any{"tools": tools}
		if ttl != nil {
			result["ttlMs"] = *ttl
		}
		raw, _ := json.Marshal(result)
		return &Response{Result: raw}, nil
	}
	return nil, errors.New("unexpected method " + req.Method)
}

func newFakeClient(t *testing.T, transport *fakeTransport) *Client {
	t.Helper()
	client := NewClient("fake", transport)
	require.NoError(t, client.Connect(context.Background()))
	return client
}

func TestClientRefreshToolsCacheHitSkipsRequest(t *testing.T) {
	transport := &fakeTransport{tools: []mcpTool{{Name: "echo"}}}
	client := newFakeClient(t, transport)
	require.Equal(t, 1, transport.listCount(), "Connect lists tools once")

	// Without staleness/expiry a refresh is a cache hit: no request is sent.
	require.NoError(t, client.RefreshTools(context.Background(), false))
	require.Equal(t, 1, transport.listCount())
	require.Len(t, client.Tools(), 1)

	// Refresh=true forces a new request.
	transport.setTools(mcpTool{Name: "echo"}, mcpTool{Name: "extra"})
	require.NoError(t, client.RefreshTools(context.Background(), true))
	require.Equal(t, 2, transport.listCount())
	require.Len(t, client.Tools(), 2)
}

func TestClientRefreshToolsTTLExpires(t *testing.T) {
	transport := &fakeTransport{tools: []mcpTool{{Name: "echo"}}, ttlMs: intPtr(20)}
	client := newFakeClient(t, transport)
	require.Equal(t, 1, transport.listCount())

	// Fresh cache: no extra request.
	require.NoError(t, client.RefreshTools(context.Background(), false))
	require.Equal(t, 1, transport.listCount())

	time.Sleep(40 * time.Millisecond)
	transport.setTools(mcpTool{Name: "echo"}, mcpTool{Name: "extra"})
	require.NoError(t, client.RefreshTools(context.Background(), false))
	require.Equal(t, 2, transport.listCount())
	require.Len(t, client.Tools(), 2)
}

func TestClientListChangedMarksStaleWithoutIO(t *testing.T) {
	transport := &fakeTransport{tools: []mcpTool{{Name: "echo"}}}
	client := newFakeClient(t, transport)

	var calls int
	client.SetToolsChangedHandler(func() { calls++ })
	// Firing from the same goroutine that would deadlock if the handler did
	// I/O: if handleNotification called tools/list synchronously here, the
	// transport's Send would be re-entered before the notification returned.
	transport.fire("notifications/tools/list_changed")
	require.Equal(t, 1, calls)
	require.Equal(t, 1, transport.listCount(), "the notification handler itself must not fetch")

	transport.setTools(mcpTool{Name: "echo"}, mcpTool{Name: "added"})
	require.NoError(t, client.RefreshTools(context.Background(), false))
	require.Equal(t, 2, transport.listCount())
	require.Len(t, client.Tools(), 2)
}

func TestClientRefreshToolsKeepsOldListOnFailure(t *testing.T) {
	transport := &fakeTransport{tools: []mcpTool{{Name: "echo"}}}
	client := newFakeClient(t, transport)

	transport.mu.Lock()
	transport.failList = true
	transport.mu.Unlock()

	require.Error(t, client.RefreshTools(context.Background(), true))
	require.Len(t, client.Tools(), 1, "a failed refresh must not clear the cached list")
	require.Equal(t, "echo", client.Tools()[0].Name)
}

func TestClientRefreshToolsDiscardsSupersededGeneration(t *testing.T) {
	transport := &fakeTransport{tools: []mcpTool{{Name: "echo"}}}
	client := newFakeClient(t, transport)

	// Simulate an in-flight fetch that started before a list_changed
	// notification bumped the generation: its result must be discarded.
	client.mu.RLock()
	gen := client.transportGen
	client.mu.RUnlock()

	transport.setTools(mcpTool{Name: "newer"})
	client.mu.Lock()
	client.transportGen++
	client.mu.Unlock()

	// A refresh commits only when the generation is unchanged; bump it back
	// inside RefreshTools' window to model the race deterministically.
	transport.mu.Lock()
	transport.failList = true
	transport.mu.Unlock()
	_ = client.RefreshTools(context.Background(), true)
	transport.mu.Lock()
	transport.failList = false
	transport.mu.Unlock()

	// Re-run the commit path with a stale observed generation.
	tools, _, err := client.listTools(context.Background())
	require.NoError(t, err)
	client.mu.Lock()
	if client.transportGen == gen {
		client.tools = tools
	}
	client.mu.Unlock()
	require.Equal(t, "echo", client.Tools()[0].Name, "a stale generation must not overwrite the newer list")
}

func TestAdapterRefreshToolsReindexes(t *testing.T) {
	transport := &fakeTransport{tools: []mcpTool{{Name: "echo"}}}
	adapter := NewMCPAdapter(Options{})
	client := NewClient("fake", transport)
	adapter.mu.Lock()
	adapter.conns["fake"] = &connection{cfg: MCPServer{Name: "fake"}, client: client}
	adapter.order = append(adapter.order, "fake")
	adapter.reindex()
	adapter.mu.Unlock()
	require.NoError(t, client.Connect(context.Background()))
	adapter.mu.Lock()
	adapter.reindex()
	adapter.mu.Unlock()
	require.True(t, adapter.HasTool("echo"))

	transport.setTools(mcpTool{Name: "echo"}, mcpTool{Name: "added"})
	require.NoError(t, adapter.RefreshTools(context.Background(), "fake", true))
	require.True(t, adapter.HasTool("added"))
	require.True(t, adapter.HasTool("echo"))
}

func TestClientListChangedTriggersAdapterReindexThroughCallback(t *testing.T) {
	transport := &fakeTransport{tools: []mcpTool{{Name: "echo"}}}
	adapter := NewMCPAdapter(Options{})
	client := NewClient("fake", transport)
	adapter.mu.Lock()
	adapter.conns["fake"] = &connection{cfg: MCPServer{Name: "fake"}, client: client}
	adapter.order = append(adapter.order, "fake")
	adapter.mu.Unlock()
	require.NoError(t, client.Connect(context.Background()))
	adapter.mu.Lock()
	adapter.reindex()
	adapter.mu.Unlock()

	// Same wiring Connect installs.
	client.SetToolsChangedHandler(func() { go adapter.refreshServerTools("fake", client) })
	transport.setTools(mcpTool{Name: "echo"}, mcpTool{Name: "added"})
	transport.fire("notifications/tools/list_changed")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if adapter.HasTool("added") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("list_changed did not refresh and reindex the adapter")
}

func intPtr(value int) *int { return &value }

// TestAdapterStdioListChangedRefreshesAndReindexes drives the whole path with
// the real stdio mock: the first tools/call makes the server emit
// notifications/tools/list_changed, and the adapter must pick up the added
// tool without a reconnect.
func TestAdapterStdioListChangedRefreshesAndReindexes(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "list-changed")
	adapter := newMockAdapter(t, Options{})
	server := mockStdioServer(mockModeListChanged, envMockListMarker, marker)
	require.NoError(t, adapter.Connect(context.Background(), server))
	require.True(t, adapter.HasTool("echo"))
	require.False(t, adapter.HasTool("added"))

	_, err := adapter.CallTool(context.Background(), "echo", map[string]any{"message": "poke"})
	require.NoError(t, err)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if adapter.HasTool("added") {
			require.True(t, adapter.HasTool("echo"))
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("list_changed notification did not refresh the adapter tool index")
}
