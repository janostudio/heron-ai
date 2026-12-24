package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func writeCronFile(t *testing.T, root, name, content string) {
	t.Helper()
	dir := filepath.Join(root, ".agents", "crons")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadCronDefinitionsDefaultsIDFromFileName(t *testing.T) {
	root := t.TempDir()
	writeCronFile(t, root, "daily-review.yml", "expr: \"0 0 8 * * *\"\nprompt: review\n")
	loader := NewConfigLoader(root)
	crons, err := loader.loadCronDefinitions(filepath.Join(root, ".agents", "crons"))
	if err != nil {
		t.Fatal(err)
	}
	if len(crons) != 1 || crons[0].ID != "daily-review" {
		t.Fatalf("crons = %+v, want one with id daily-review", crons)
	}
	if !crons[0].IsEnabled() {
		t.Fatal("omitted enabled should mean enabled")
	}
}

func TestLoadCronDefinitionsRejectsMismatchedID(t *testing.T) {
	root := t.TempDir()
	writeCronFile(t, root, "daily-review.yml", "id: other\nexpr: \"0 0 8 * * *\"\nprompt: review\n")
	loader := NewConfigLoader(root)
	if _, err := loader.loadCronDefinitions(filepath.Join(root, ".agents", "crons")); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected id/file mismatch error, got %v", err)
	}
}

func TestValidateCronDefinitions(t *testing.T) {
	flow := types.Flow{
		ID:          "test-flow",
		EntryTeamID: "main",
		Teams: map[string]types.FlowTeamBinding{
			"main":   {ID: "main", TeamID: "main"},
			"task":   {ID: "task", TeamID: "task", Lifecycle: types.TeamLifecycleIsolated},
			"humans": {ID: "humans", TeamID: "humans", UserOnly: true},
		},
	}
	enabled := func(spec types.CronSpec) types.CronSpec {
		spec.Expr = "0 0 8 * * *"
		spec.Prompt = "do the thing"
		return spec
	}
	if err := validateCronDefinitions([]types.CronSpec{enabled(types.CronSpec{ID: "ok"})}, flow); err != nil {
		t.Fatalf("cron targeting the entry team should be valid: %v", err)
	}
	if err := validateCronDefinitions([]types.CronSpec{enabled(types.CronSpec{ID: "ok-user-only", Team: "humans"})}, flow); err != nil {
		t.Fatalf("cron targeting a shared user_only binding should be valid: %v", err)
	}
	cases := []struct {
		name string
		spec types.CronSpec
		want string
	}{
		{name: "bad expr", spec: types.CronSpec{ID: "a", Expr: "0 8 * * *", Prompt: "x"}, want: "6 fields"},
		{name: "empty prompt", spec: types.CronSpec{ID: "b", Expr: "0 0 8 * * *", Prompt: "  "}, want: "prompt is required"},
		{name: "bad tz", spec: types.CronSpec{ID: "c", Expr: "0 0 8 * * *", Prompt: "x", Timezone: "Mars/Olympus"}, want: "invalid time zone"},
		{name: "unknown team", spec: types.CronSpec{ID: "d", Expr: "0 0 8 * * *", Prompt: "x", Team: "nope"}, want: "not a binding"},
		{name: "isolated team", spec: types.CronSpec{ID: "e", Expr: "0 0 8 * * *", Prompt: "x", Team: "task"}, want: "isolated"},
	}
	for _, tc := range cases {
		err := validateCronDefinitions([]types.CronSpec{tc.spec}, flow)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want containing %q", tc.name, err, tc.want)
		}
	}
}
