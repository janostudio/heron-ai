package wecom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

type fakeServer struct {
	server *httptest.Server
	msgs   chan map[string]any
}

func newFakeServer(t *testing.T, reply func(req map[string]any) map[string]any) *fakeServer {
	t.Helper()
	fs := &fakeServer{msgs: make(chan map[string]any, 8)}
	upgrader := websocket.Upgrader{}
	fs.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req map[string]any
			if json.Unmarshal(data, &req) != nil {
				continue
			}
			fs.msgs <- req
			if reply == nil {
				continue
			}
			resp := reply(req)
			if resp == nil {
				continue
			}
			out, err := json.Marshal(resp)
			if err != nil {
				return
			}
			if err := conn.WriteMessage(websocket.TextMessage, out); err != nil {
				return
			}
		}
	}))
	t.Cleanup(fs.server.Close)
	return fs
}

func (fs *fakeServer) endpoint() string {
	return "ws" + strings.TrimPrefix(fs.server.URL, "http")
}

func ack(req map[string]any, errcode int, errmsg string) map[string]any {
	headers, _ := req["headers"].(map[string]any)
	id, _ := headers["req_id"].(string)
	return map[string]any{
		"headers": map[string]any{"req_id": id},
		"errcode": errcode,
		"errmsg":  errmsg,
	}
}

func TestSendOnceSuccess(t *testing.T) {
	fs := newFakeServer(t, func(req map[string]any) map[string]any {
		return ack(req, 0, "")
	})
	ref, err := sendOnce(context.Background(), fs.endpoint(), "bot-1", "secret-1", "wecom:abc", "chat-1", "group", "hello", 2*time.Second)
	require.NoError(t, err)
	require.Equal(t, "wecom:abc", ref.Instance)
	require.Equal(t, "chat-1", ref.ChatID)
	require.Empty(t, ref.MessageID, "wecom proactive send has no message id")

	sub := <-fs.msgs
	require.Equal(t, "aibot_subscribe", sub["cmd"])
	send := <-fs.msgs
	require.Equal(t, "aibot_send_msg", send["cmd"])
	body, ok := send["body"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "chat-1", body["chatid"])
	require.Equal(t, float64(2), body["chat_type"], "group maps to chat_type 2")
	require.Equal(t, "markdown", body["msgtype"])
}

func TestSendOnceSingleChatType(t *testing.T) {
	fs := newFakeServer(t, func(req map[string]any) map[string]any { return ack(req, 0, "") })
	_, err := sendOnce(context.Background(), fs.endpoint(), "b", "s", "wecom:abc", "chat-1", "single", "hi", 2*time.Second)
	require.NoError(t, err)
	<-fs.msgs
	send := <-fs.msgs
	body := send["body"].(map[string]any)
	require.Equal(t, float64(1), body["chat_type"])
}

func TestSendOnceErrcodeFails(t *testing.T) {
	fs := newFakeServer(t, func(req map[string]any) map[string]any {
		if req["cmd"] == "aibot_send_msg" {
			return ack(req, 40001, "bad chat")
		}
		return ack(req, 0, "")
	})
	_, err := sendOnce(context.Background(), fs.endpoint(), "b", "s", "wecom:abc", "chat-1", "group", "hi", 2*time.Second)
	require.Error(t, err)
	require.Contains(t, err.Error(), "errcode=40001")
}

func TestSendOnceSubscribeErrcodeFails(t *testing.T) {
	fs := newFakeServer(t, func(req map[string]any) map[string]any {
		return ack(req, 40014, "invalid secret")
	})
	_, err := sendOnce(context.Background(), fs.endpoint(), "b", "s", "wecom:abc", "chat-1", "group", "hi", 2*time.Second)
	require.Error(t, err)
	require.Contains(t, err.Error(), "subscribe")
	require.Contains(t, err.Error(), "errcode=40014")
}

func TestSendOnceNoResponseTimesOut(t *testing.T) {
	fs := newFakeServer(t, nil)
	_, err := sendOnce(context.Background(), fs.endpoint(), "b", "s", "wecom:abc", "chat-1", "group", "hi", 200*time.Millisecond)
	require.Error(t, err)
	require.Contains(t, err.Error(), "timed out")
}

// Some servers answer without echoing req_id in headers; that reply is still
// the answer to the request in flight, not something to wait past.
func TestSendOnceAcceptsAckWithoutReqID(t *testing.T) {
	fs := newFakeServer(t, func(req map[string]any) map[string]any {
		return map[string]any{"errcode": 0, "errmsg": ""}
	})
	ref, err := sendOnce(context.Background(), fs.endpoint(), "b", "s", "wecom:abc", "chat-1", "group", "hi", 2*time.Second)
	require.NoError(t, err)
	require.Equal(t, "chat-1", ref.ChatID)
}

func TestSendOnceAckWithoutReqIDStillFailsOnErrcode(t *testing.T) {
	fs := newFakeServer(t, func(req map[string]any) map[string]any {
		if req["cmd"] == "aibot_send_msg" {
			return map[string]any{"errcode": 40001, "errmsg": "bad chat"}
		}
		return map[string]any{"errcode": 0}
	})
	_, err := sendOnce(context.Background(), fs.endpoint(), "b", "s", "wecom:abc", "chat-1", "group", "hi", 2*time.Second)
	require.Error(t, err)
	require.Contains(t, err.Error(), "errcode=40001")
}

// A frame carrying another request's req_id is not this request's answer.
func TestSendOnceSkipsMismatchedReqID(t *testing.T) {
	fs := newFakeServer(t, func(req map[string]any) map[string]any {
		return map[string]any{
			"headers": map[string]any{"req_id": "some-other-request"},
			"errcode": 0,
		}
	})
	_, err := sendOnce(context.Background(), fs.endpoint(), "b", "s", "wecom:abc", "chat-1", "group", "hi", 200*time.Millisecond)
	require.Error(t, err)
	require.Contains(t, err.Error(), "timed out")
}

func TestSendOnceRejectsEmptyAndTooLong(t *testing.T) {
	_, err := sendOnce(context.Background(), "ws://127.0.0.1:1", "b", "s", "wecom:abc", "chat-1", "group", "  ", time.Second)
	require.Error(t, err)

	_, err = sendOnce(context.Background(), "ws://127.0.0.1:1", "b", "s", "wecom:abc", "chat-1", "group", strings.Repeat("x", 20481), time.Second)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds limit")
}
