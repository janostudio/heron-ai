package agent

import (
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestCronSpecFromMap(t *testing.T) {
	spec := cronSpecFromMap(map[string]any{
		"id":      "daily-review",
		"expr":    "0 0 8 * * *",
		"prompt":  "review the day",
		"tz":      "Asia/Shanghai",
		"team":    "worker",
		"enabled": false,
	})
	want := types.CronSpec{
		ID:       "daily-review",
		Expr:     "0 0 8 * * *",
		Prompt:   "review the day",
		Timezone: "Asia/Shanghai",
		Team:     "worker",
	}
	got := spec
	got.Enabled = nil
	if got != want {
		t.Fatalf("spec = %+v, want %+v", got, want)
	}
	if spec.Enabled == nil || *spec.Enabled {
		t.Fatalf("enabled should be false, got %v", spec.Enabled)
	}

	byName := cronSpecFromMap(map[string]any{"name": "via-name", "expr": "0 0 8 * * *", "prompt": "x", "timezone": "UTC"})
	if byName.ID != "via-name" || byName.Timezone != "UTC" {
		t.Fatalf("name/timezone aliases not applied: %+v", byName)
	}
	if byName.Enabled != nil {
		t.Fatalf("omitted enabled should stay nil, got %v", *byName.Enabled)
	}
}

func TestCronUpsertPatchKeepsProvidedFieldsOnly(t *testing.T) {
	patch := cronUpsertPatch(map[string]any{"expr": "*/5 * * * * *"})
	if len(patch) != 1 || patch["expr"] != "*/5 * * * * *" {
		t.Fatalf("patch = %+v, want only expr", patch)
	}
	full := cronUpsertPatch(map[string]any{
		"expr": "0 0 8 * * *", "prompt": "  keep spacing  ", "tz": "UTC", "team": "work", "enabled": true,
	})
	if full["prompt"] != "  keep spacing  " || full["enabled"] != true || full["team"] != "work" {
		t.Fatalf("full patch = %+v", full)
	}
}
