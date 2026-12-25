package flow

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestReadFilesLedgerKeepsLatestRevisionAndScopesToTeam(t *testing.T) {
	ctx := context.Background()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)

	appendCall := func(teamSession, tool, file, revision string) {
		_, err := writer.Append(ctx, "fs-read-ledger", storage.LayerAgent, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          types.EventToolCallCompleted,
				FlowSessionID: "fs-read-ledger",
				TeamSessionID: teamSession,
			},
			Payload: map[string]any{"tool_name": tool, "file": file, "revision": revision},
		})
		require.NoError(t, err)
	}
	appendCall("fs-read-ledger:main", "Read", "docs/spec.md", "sha256:aaa")
	appendCall("fs-read-ledger:main", "Read", "internal/config/config.go", "sha256:bbb")
	appendCall("fs-read-ledger:main", "Write", "internal/config/config.go", "sha256:ccc")
	appendCall("fs-read-ledger:other", "Read", "other/secret.md", "sha256:ddd")

	ledger := rt.ReadFilesLedger(ctx, "fs-read-ledger", "fs-read-ledger:main")
	require.Contains(t, ledger, "docs/spec.md")
	require.Contains(t, ledger, "internal/config/config.go (written, revision sha256:ccc)",
		"同一个文件只留一行，并带上最近一次调用留下的 revision")
	require.NotContains(t, ledger, "other/secret.md", "别的会话实例读过的文件不进这条记录")
	require.Less(t, strings.Index(ledger, "docs/spec.md"), strings.Index(ledger, "internal/config/config.go"))
	require.NotContains(t, rt.ReadFilesLedger(ctx, "fs-read-ledger", "fs-read-ledger:none"), "docs/spec.md")
}
