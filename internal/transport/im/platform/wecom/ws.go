package wecom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// wsEndpoint 是智能机器人长连接地址（官方文档给出，无区域差异）。
const wsEndpoint = "wss://openws.work.weixin.qq.com"

// heartbeatInterval 是官方建议的心跳间隔。
const heartbeatInterval = 30 * time.Second

// maxFrameBytes 是单帧上限：消息体带全量内容，留出余量。
const maxFrameBytes = 4 * 1024 * 1024

// wsConn 是一条已订阅的连接。
type wsConn struct {
	c *websocket.Conn

	writeMu sync.Mutex
	seq     atomic.Int64
}

type frameHeaders struct {
	ReqID string `json:"req_id"`
}

type frame struct {
	Cmd     string          `json:"cmd,omitempty"`
	Headers frameHeaders    `json:"headers"`
	Body    json.RawMessage `json:"body,omitempty"`
	ErrCode *int            `json:"errcode,omitempty"`
	ErrMsg  string          `json:"errmsg,omitempty"`
}

// Start 建连、订阅并持续读取；断线后按退避重连，直到 ctx 取消。
func (p *Platform) Start(ctx context.Context, h port.Handler) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.handler = h
	runCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.mu.Unlock()
	defer cancel()

	backoff := time.Second
	for runCtx.Err() == nil {
		err := p.runOnce(runCtx)
		if runCtx.Err() != nil {
			return nil
		}
		logging.Warn("wecom: connection ended, reconnecting", map[string]any{
			"instance": p.instance,
			"error":    errString(err),
			"retry_in": backoff.String(),
		})
		select {
		case <-time.After(backoff):
		case <-runCtx.Done():
			return nil
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
	return nil
}

func (p *Platform) runOnce(ctx context.Context) error {
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsEndpoint, nil)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	wc := &wsConn{c: conn}
	p.mu.Lock()
	p.conn = wc
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.conn == wc {
			p.conn = nil
		}
		p.mu.Unlock()
		_ = conn.Close()
	}()

	conn.SetReadLimit(maxFrameBytes)
	if err := wc.subscribe(p.botID, p.botSecret); err != nil {
		return err
	}
	logging.Info("wecom: subscribed", map[string]any{
		"instance": p.instance,
		"endpoint": wsEndpoint,
	})

	stopHeartbeat := make(chan struct{})
	defer close(stopHeartbeat)
	go wc.heartbeat(ctx, stopHeartbeat)

	// 读到错误或 ctx 取消就退出，由外层决定是否重连。
	_ = conn.SetReadDeadline(time.Time{})
	for {
		if ctx.Err() != nil {
			return nil
		}
		_, data, readErr := conn.ReadMessage()
		if readErr != nil {
			return readErr
		}
		p.handleFrame(ctx, data)
	}
}

func (wc *wsConn) subscribe(botID, secret string) error {
	reqID := wc.nextReqID("aibot_subscribe")
	payload := map[string]any{
		"cmd":     "aibot_subscribe",
		"headers": map[string]string{"req_id": reqID},
		"body":    map[string]string{"bot_id": botID, "secret": secret},
	}
	if err := wc.writeJSON(payload); err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	return nil
}

// heartbeat 定期发 ping。企微按连接空闲时间断开，间隔按官方建议 30 秒。
func (wc *wsConn) heartbeat(ctx context.Context, stop <-chan struct{}) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
			reqID := wc.nextReqID("ping")
			if err := wc.writeJSON(map[string]any{
				"cmd":     "ping",
				"headers": map[string]string{"req_id": reqID},
			}); err != nil {
				return
			}
		}
	}
}

func (wc *wsConn) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	wc.writeMu.Lock()
	defer wc.writeMu.Unlock()
	return wc.c.WriteMessage(websocket.TextMessage, data)
}

func (wc *wsConn) nextReqID(prefix string) string {
	return fmt.Sprintf("%s_%d_%d", prefix, time.Now().UnixNano(), wc.seq.Add(1))
}

// handleFrame 分发入站帧：有 cmd 的是回调，没有的是对请求的应答。
func (p *Platform) handleFrame(ctx context.Context, data []byte) {
	var f frame
	if err := json.Unmarshal(data, &f); err != nil {
		logging.Debug("wecom: decode frame failed", map[string]any{"error": err.Error()})
		return
	}
	switch f.Cmd {
	case "aibot_msg_callback":
		p.handleMessageCallback(ctx, f)
	case "aibot_event_callback":
		// 模板卡片交互在接入卡片后处理；当前审批走文本。
		logging.Debug("wecom: event callback ignored", map[string]any{"req_id": f.Headers.ReqID})
	default:
		if f.ErrCode != nil && *f.ErrCode != 0 {
			logging.Warn("wecom: request failed", map[string]any{
				"req_id":  f.Headers.ReqID,
				"errcode": *f.ErrCode,
				"errmsg":  f.ErrMsg,
			})
		}
	}
}

// callbackBody 是 aibot_msg_callback 的消息体。
type callbackBody struct {
	MsgID    string `json:"msgid"`
	ChatID   string `json:"chatid"`
	ChatType string `json:"chattype"`
	From     struct {
		UserID string `json:"userid"`
	} `json:"from"`
	MsgType string `json:"msgtype"`
	Text    struct {
		Content string `json:"content"`
	} `json:"text"`
	Image struct {
		URL string `json:"url"`
	} `json:"image"`
	File struct {
		URL string `json:"url"`
	} `json:"file"`
	Quote *struct {
		MsgType string `json:"msgtype"`
		Text    struct {
			Content string `json:"content"`
		} `json:"text"`
		Image struct {
			URL string `json:"url"`
		} `json:"image"`
	} `json:"quote"`
}

func (p *Platform) handleMessageCallback(ctx context.Context, f frame) {
	var body callbackBody
	if err := json.Unmarshal(f.Body, &body); err != nil {
		logging.Debug("wecom: decode callback failed", map[string]any{"error": err.Error()})
		return
	}
	text := strings.TrimSpace(body.Text.Content)
	var media []port.Media
	switch body.MsgType {
	case "text", "mixed":
	case "image":
		if data := fetchURL(ctx, body.Image.URL); len(data) > 0 {
			media = append(media, port.Media{Kind: port.MediaImage, MimeType: "image/png", Data: data})
			text = "（用户发来一张图片）"
		}
	case "file":
		if data := fetchURL(ctx, body.File.URL); len(data) > 0 {
			media = append(media, port.Media{Kind: port.MediaFile, Data: data})
		}
	default:
		return
	}
	// 群里 @机器人 时正文带 @占位，去掉前后空白即可。
	text = stripAtPrefix(text)
	if text == "" && len(media) == 0 {
		return
	}

	inbound := port.InboundMessage{
		Instance: p.instance,
		Chat: port.ChatTarget{
			Instance:   p.instance,
			ChatID:     body.ChatID,
			ChatType:   body.ChatType,
			ReplyToken: f.Headers.ReqID,
		},
		User:     port.User{ID: body.From.UserID},
		Text:     text,
		Media:    media,
		EventID:  body.MsgID,
		ReceivedAt: time.Now(),
	}
	if body.Quote != nil {
		quote := &port.Quote{Text: strings.TrimSpace(body.Quote.Text.Content)}
		if quote.Text != "" || quote.Media != nil {
			inbound.Quote = quote
		}
	}
	if p.handler != nil {
		p.handler.OnMessage(ctx, inbound)
	}
}

// stripAtPrefix 去掉正文开头的 @xxx 占位。
func stripAtPrefix(text string) string {
	for strings.HasPrefix(text, "@") {
		if i := strings.IndexAny(text, " \u00a0"); i > 0 {
			text = strings.TrimSpace(text[i+1:])
			continue
		}
		break
	}
	return strings.TrimSpace(text)
}

func fetchURL(ctx context.Context, url string) []byte {
	if strings.TrimSpace(url) == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		logging.Warn("wecom: fetch media failed", map[string]any{"error": err.Error()})
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil
	}
	return data
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
