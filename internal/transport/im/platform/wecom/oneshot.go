package wecom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	oneshotDialTimeout = 15 * time.Second
	oneshotTimeout     = 10 * time.Second
)

// SendOnce 用一次短连接发出一条主动消息：dial → 订阅 → aibot_send_msg → 关闭。
//
// 主动发送不依赖常驻的 Start 连接：CLI 与工具在单次进程里没有长连接可用，
// 而 Platform.sendProactive 要求 p.conn 已由 Start 建立。用完即关也意味着
// 调用方不能与一条常驻的 --im 连接共用同一个 bot（见 send 的 bot 连接唯一性）。
func SendOnce(ctx context.Context, cfg types.IMConfig, chatID, chatType, text string) (port.MessageRef, error) {
	botID := strings.TrimSpace(cfg.Credentials["bot_id"])
	botSecret := strings.TrimSpace(cfg.Credentials["bot_secret"])
	if botID == "" || botSecret == "" {
		return port.MessageRef{}, fmt.Errorf("wecom: credentials.bot_id and credentials.bot_secret are required")
	}
	return sendOnce(ctx, wsEndpoint, botID, botSecret, cfg.InstanceID(), chatID, chatType, text, oneshotTimeout)
}

func sendOnce(ctx context.Context, endpoint, botID, botSecret, instance, chatID, chatType, text string, timeout time.Duration) (port.MessageRef, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return port.MessageRef{}, fmt.Errorf("wecom: empty message")
	}
	if limit := (&Platform{}).Limits().MaxTextBytes; limit > 0 && len(text) > limit {
		return port.MessageRef{}, fmt.Errorf("wecom: message is %d bytes, exceeds limit %d: %w", len(text), limit, port.ErrTooLong)
	}
	if timeout <= 0 {
		timeout = oneshotTimeout
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	dialer := websocket.Dialer{HandshakeTimeout: oneshotDialTimeout}
	conn, _, err := dialer.DialContext(opCtx, endpoint, nil)
	if err != nil {
		return port.MessageRef{}, fmt.Errorf("wecom: dial: %w", err)
	}
	defer func() { _ = conn.Close() }()
	conn.SetReadLimit(maxFrameBytes)
	if deadline, ok := opCtx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
	}

	wc := &wsConn{c: conn}
	subReq := wc.nextReqID("aibot_subscribe")
	if err := wc.writeJSON(map[string]any{
		"cmd":     "aibot_subscribe",
		"headers": map[string]string{"req_id": subReq},
		"body":    map[string]string{"bot_id": botID, "secret": botSecret},
	}); err != nil {
		return port.MessageRef{}, fmt.Errorf("wecom: subscribe: %w", err)
	}
	if err := awaitAck(conn, subReq, "subscribe"); err != nil {
		return port.MessageRef{}, err
	}

	chatTypeCode := 1
	if chatType == "group" {
		chatTypeCode = 2
	}
	sendReq := wc.nextReqID("aibot_send_msg")
	if err := wc.writeJSON(map[string]any{
		"cmd":     "aibot_send_msg",
		"headers": map[string]string{"req_id": sendReq},
		"body": map[string]any{
			"chatid":    chatID,
			"chat_type": chatTypeCode,
			"msgtype":   "markdown",
			"markdown":  map[string]string{"content": text},
		},
	}); err != nil {
		return port.MessageRef{}, fmt.Errorf("wecom: send: %w", err)
	}
	if err := awaitAck(conn, sendReq, "send"); err != nil {
		return port.MessageRef{}, err
	}
	return port.MessageRef{Instance: instance, ChatID: chatID}, nil
}

// awaitAck 读到与 reqID 匹配的应答为止；回调帧（带 cmd）跳过。
//
// 有的服务端应答帧不回带 req_id（headers.req_id 为空）：此时把它当作本次
// 请求的应答，而不是等到超时。req_id 非空但不匹配的帧仍跳过。
func awaitAck(conn *websocket.Conn, reqID, step string) error {
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return fmt.Errorf("wecom: %s timed out waiting for response: %w", step, err)
			}
			return fmt.Errorf("wecom: %s waiting for response: %w", step, err)
		}
		var f frame
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		if f.Cmd != "" {
			continue
		}
		if f.Headers.ReqID != "" && f.Headers.ReqID != reqID {
			continue
		}
		if f.ErrCode != nil && *f.ErrCode != 0 {
			return fmt.Errorf("wecom: %s failed (errcode=%d errmsg=%s)", step, *f.ErrCode, f.ErrMsg)
		}
		return nil
	}
}
