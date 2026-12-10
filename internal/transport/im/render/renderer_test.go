package render

import (
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/internal/transport/im/port/testkit"
)

// 能力组合决定渲染路径：接新平台时只填能力位，选择逻辑不变。
func TestSelectByCapabilities(t *testing.T) {
	cases := []struct {
		name string
		caps []port.Capability
		want string
	}{
		{"stream", []port.Capability{port.CapStream}, "*render.streamRenderer"},
		{"card+edit", []port.Capability{port.CapCard, port.CapEdit}, "*render.cardRenderer"},
		{"edit only", []port.Capability{port.CapEdit}, "*render.editRenderer"},
		{"plain", nil, "*render.plainRenderer"},
	}
	for _, tc := range cases {
		got := Select(testkit.New("fake", tc.caps...))
		name := strings.TrimPrefix(strings.TrimPrefix(typeName(got), "render."), "*")
		if name != strings.TrimPrefix(tc.want, "*render.") {
			t.Fatalf("%s: selected %T, want %s", tc.name, got, tc.want)
		}
	}
}

func typeName(v any) string {
	switch v.(type) {
	case *streamRenderer:
		return "render.streamRenderer"
	case *cardRenderer:
		return "render.cardRenderer"
	case *editRenderer:
		return "render.editRenderer"
	case *plainRenderer:
		return "render.plainRenderer"
	}
	return "unknown"
}

// 轨迹在前、正文在后：先看到"在干什么"，读到末尾才是结论。
func TestComposeOrdersStepsBeforeBody(t *testing.T) {
	got := Compose(Intent{
		Phase: PhaseFinal,
		Steps: []Step{{Tool: "read_file", Brief: "a.go", Status: "done"}},
		Note:  "第 2 轮",
		Body:  "结论",
	})
	if !strings.HasPrefix(got, "✓ read_file a.go") {
		t.Fatalf("compose = %q", got)
	}
	if !strings.HasSuffix(got, "结论") {
		t.Fatalf("compose = %q", got)
	}
}

// 没有按钮能力的平台靠文本指令审批。
func TestApprovalHint(t *testing.T) {
	buttons := []port.Button{
		{Text: "允许", Value: "approve:ap_1"},
		{Text: "拒绝", Value: "deny:ap_1"},
	}
	hint := ApprovalHint(buttons)
	if !strings.Contains(hint, "allow ap_1") || !strings.Contains(hint, "deny ap_1") {
		t.Fatalf("hint = %q", hint)
	}
	if ApprovalHint(nil) != "" {
		t.Fatalf("no buttons must produce no hint")
	}
}
