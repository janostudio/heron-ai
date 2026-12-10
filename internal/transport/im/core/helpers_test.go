package core

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// 分片必须落在 UTF-8 边界上，否则平台侧会显示成乱码。
func TestSplitByBytesKeepsRunes(t *testing.T) {
	text := "中文内容测试，长度超过限制。"
	chunks := splitByBytes(text, 7)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	var joined string
	for _, c := range chunks {
		if !utf8.ValidString(c) {
			t.Fatalf("chunk is not valid utf-8: %q", c)
		}
		joined += c
	}
	if joined != text {
		t.Fatalf("join mismatch: %q", joined)
	}
}

func TestSplitByBytesSingleChunk(t *testing.T) {
	if got := splitByBytes("short", 100); len(got) != 1 || got[0] != "short" {
		t.Fatalf("got %v", got)
	}
}

// 文本审批指令：只在两个词时生效，避免把普通对话误判成指令。
func TestParseApprovalCommand(t *testing.T) {
	cases := []struct {
		text   string
		verb   string
		id     string
		wantOK bool
	}{
		{"allow ap_1", "approve", "ap_1", true},
		{"DENY ap_2", "deny", "ap_2", true},
		{"approve ap_3", "approve", "ap_3", true},
		{"允许 ap_4", "", "", false},
		{"allow", "", "", false},
		{"allow a b", "", "", false},
	}
	for _, tc := range cases {
		verb, id, ok := parseApprovalCommand(tc.text)
		if ok != tc.wantOK || verb != tc.verb || id != tc.id {
			t.Fatalf("%q => (%q,%q,%v), want (%q,%q,%v)", tc.text, verb, id, ok, tc.verb, tc.id, tc.wantOK)
		}
	}
}

// 引用内容作为前置上下文注入，不改会话边界。
func TestBuildInputWithQuote(t *testing.T) {
	in := textInbound("fake:1", "u", "c", "那它为什么失败？", "e1")
	in.Quote = &port.Quote{Text: "构建报错：找不到符号"}
	got := buildInput(in)
	if !contains(got, "【引用消息】") || !contains(got, "【我的问题】") || !contains(got, "那它为什么失败？") {
		t.Fatalf("input = %q", got)
	}
}
