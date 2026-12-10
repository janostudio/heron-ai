package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Binding 是一个 IM 会话到引擎 FlowSession 的映射。
//
// Scope 由平台决定（Platform.SessionScope）：飞书是 chat 或 chat+thread，
// 企微是 chat 或 chat+user。LastSeq 用于重启后从断点续订事件流。
type Binding struct {
	Instance  string    `json:"instance"`
	Scope     string    `json:"scope"`
	SessionID string    `json:"session_id"`
	LastSeq   int64     `json:"last_seq"`
	UpdatedAt time.Time `json:"updated_at"`

	// 投递目标要一起落盘：Scope 是平台生成的字符串，不能反解出 chat_id。
	// 主动消息（定时唤醒）在重启后仍需要它，否则只能被动等用户先说话。
	ChatID     string `json:"chat_id"`
	ChatType   string `json:"chat_type,omitempty"`
	ThreadID   string `json:"thread_id,omitempty"`
	ReplyToken string `json:"reply_token,omitempty"`
}

func bindingKey(instance, scope string) string {
	return instance + "|" + scope
}

// BindingStore 是绑定表，落盘为一个 JSON 文件。
//
// 落盘的意义：进程重启后 IM 会话要接回原来的 FlowSession，否则每次重启
// 用户都会丢上下文。写盘是同步的，IM 消息频率不足以让写放大成为问题。
type BindingStore struct {
	mu    sync.Mutex
	path  string
	items map[string]*Binding
}

// NewBindingStore 载入已有绑定；文件不存在时返回空表。
func NewBindingStore(path string) (*BindingStore, error) {
	s := &BindingStore{path: path, items: make(map[string]*Binding)}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fmt.Errorf("im: read bindings: %w", err)
	}
	var list []*Binding
	if err := json.Unmarshal(data, &list); err != nil {
		// 绑定表损坏不应阻止启动：丢掉它只是丢上下文，不丢消息处理能力。
		return s, nil
	}
	for _, b := range list {
		if b != nil && b.Instance != "" && b.Scope != "" && b.SessionID != "" {
			s.items[bindingKey(b.Instance, b.Scope)] = b
		}
	}
	return s, nil
}

// Get 返回绑定；不存在时 ok 为 false。
func (s *BindingStore) Get(instance, scope string) (Binding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.items[bindingKey(instance, scope)]
	if !ok {
		return Binding{}, false
	}
	return *b, true
}

// Put 写入或替换一条绑定。
func (s *BindingStore) Put(b Binding) error {
	b.UpdatedAt = time.Now().UTC()
	s.mu.Lock()
	s.items[bindingKey(b.Instance, b.Scope)] = &b
	s.mu.Unlock()
	return s.save()
}

// SetLastSeq 记录已消费到的事件序号，落后时更新。
func (s *BindingStore) SetLastSeq(instance, scope string, seq int64) {
	s.mu.Lock()
	if b, ok := s.items[bindingKey(instance, scope)]; ok && seq > b.LastSeq {
		b.LastSeq = seq
	}
	s.mu.Unlock()
}

// Drop 删除一条绑定（会话失效时用）。
func (s *BindingStore) Drop(instance, scope string) error {
	s.mu.Lock()
	delete(s.items, bindingKey(instance, scope))
	s.mu.Unlock()
	return s.save()
}

// FindByChat 反向查一条绑定：按钮回调只带 chat，没有 scope。
func (s *BindingStore) FindByChat(instance, chatID string) (Binding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.items {
		if b.Instance == instance && b.ChatID == chatID {
			return *b, true
		}
	}
	return Binding{}, false
}

// List 返回当前全部绑定的快照。
func (s *BindingStore) List() []Binding {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Binding, 0, len(s.items))
	for _, b := range s.items {
		out = append(out, *b)
	}
	return out
}

func (s *BindingStore) save() error {
	s.mu.Lock()
	list := make([]Binding, 0, len(s.items))
	for _, b := range s.items {
		list = append(list, *b)
	}
	path := s.path
	s.mu.Unlock()

	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("im: encode bindings: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("im: create binding dir: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("im: write bindings: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("im: commit bindings: %w", err)
	}
	return nil
}
