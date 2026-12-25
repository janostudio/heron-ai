package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// 启动恢复会立刻启动 queued 任务：如果它跑在工具装配之前，恢复的 TeamRun
// 拿不到 runner，会被写成 completed 的 "Team tool is not configured" 失败，
// 排队的工作就丢了。
func TestQueuedTeamRunRecoversWithItsRunner(t *testing.T) {
	_, flowPath, definitions := fixtureConfigRoot(t, t.TempDir())
	workspaceRoot := t.TempDir()
	store := types.NewDefinitionStore(definitions, filepath.Dir(flowPath), flowPath)

	taskID := "tt_test_recover:caller:team:target:1"
	task := types.ToolTask{
		Version:       1,
		ID:            taskID,
		FlowSessionID: "fs_test_recover",
		ToolName:      agent.TeamRunToolName,
		Status:        types.ToolTaskQueued,
		Arguments: map[string]any{
			"flow_session_id": "fs_test_recover",
			"caller_team":     "main",
			"team_id":         "target",
			"call_id":         "caller",
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	dir := filepath.Join(workspaceRoot, ".agents", "data", "sessions", "fs_test_recover", "tool-tasks")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	data, err := json.MarshalIndent(task, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, taskID+".json"), data, 0o644))
	// Checkpoint recovery runs between the old Recover call and the Team tool's
	// runner wiring. Seeding it keeps that gap wide enough for a task started
	// too early to run during startup, which is what the ordering guards
	// against.
	checkpointsDir := filepath.Join(workspaceRoot, ".agents", "data", "sessions", "fs_test_recover", "checkpoints")
	require.NoError(t, os.MkdirAll(checkpointsDir, 0o755))
	for i := 0; i < 200; i++ {
		cp := types.AgentCheckpoint{
			Version:       1,
			ID:            fmt.Sprintf("cp_%04d", i),
			FlowSessionID: "fs_test_recover",
			Status:        types.TurnWaitingTool,
			PendingTool: &types.AgentPendingTool{
				TaskID:   fmt.Sprintf("missing_task_%04d", i),
				ToolName: "TeamRun",
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}
		payload, err := json.Marshal(cp)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(checkpointsDir, cp.ID+".json"), payload, 0o644))
	}

	bundle, err := BuildRuntime(context.Background(), store, &inertModel{}, workspaceRoot, "error")
	require.NoError(t, err)
	t.Cleanup(func() { _ = bundle.Close() })

	var final *types.ToolTask
	require.Eventually(t, func() bool {
		loaded, loadErr := bundle.Tasks.Load(context.Background(), taskID)
		if loadErr != nil || loaded == nil {
			return false
		}
		if loaded.Status != types.ToolTaskCompleted &&
			loaded.Status != types.ToolTaskFailed &&
			loaded.Status != types.ToolTaskCancelled {
			return false
		}
		final = loaded
		return true
	}, 3*time.Second, 20*time.Millisecond, "the queued task must finish")

	encoded, err := json.Marshal(final)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "Team tool is not configured")
}
